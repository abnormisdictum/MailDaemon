package mailtools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/abnormisdictum/maildaemon/internal/store"
)

// The read tools that only outside AI clients get (see Available). They are
// made for a model that looks at a lot of mail with little context: find
// where words are, then ask for what is worth reading.

type findArgs struct {
	Filter
	Limit       int  `json:"limit,omitempty"`
	Offset      int  `json:"offset,omitempty"`
	OldestFirst bool `json:"oldest_first,omitempty"`
	Context     int  `json:"context_lines,omitempty"`
	MaxExcerpts int  `json:"max_excerpts,omitempty"`
}

// Found is a message that matched, with the lines around the words.
type Found struct {
	Header
	InSubject    bool     `json:"in_subject,omitempty"`
	Excerpts     []string `json:"excerpts,omitempty"`
	MoreExcerpts int      `json:"more_matches,omitempty"`
}

type idArgs struct {
	ID string `json:"id"`
}

type readAttachmentArgs struct {
	PartID   string `json:"part_id"`
	Offset   int    `json:"offset,omitempty"`
	MaxChars int    `json:"max_chars,omitempty"`
}

var idSchema = map[string]any{
	"type":                 "object",
	"properties":           map[string]any{"id": prop("string", "The message's id, from find_in_messages or search_messages.")},
	"required":             []string{"id"},
	"additionalProperties": false,
}

var readTools = []Tool{
	{
		Name:  "find_in_messages",
		Title: "Find words in messages",
		Description: "Filtered search that returns only where the words are: for each matching message its id, date, sender, subject and a few lines " +
			"around each place the words occur (not the whole message). Filter by words, sender, recipient, folder, tag, date and flags. " +
			"Use read_message with an id to read a whole message, and list_attachments for its attachments.",
		Input: schema(map[string]any{
			"limit":         map[string]any{"type": "integer", "minimum": 1, "maximum": maxList, "description": fmt.Sprintf("How many messages to return (default %d, at most %d).", defaultList, maxList)},
			"offset":        map[string]any{"type": "integer", "minimum": 0, "maximum": maxOffset, "description": "Skip this many matches, for the next page."},
			"oldest_first":  prop("boolean", "List the oldest matches first."),
			"context_lines": map[string]any{"type": "integer", "minimum": 0, "maximum": maxContext, "description": fmt.Sprintf("Lines of text before and after each match (default %d).", defaultContext)},
			"max_excerpts":  map[string]any{"type": "integer", "minimum": 1, "maximum": maxExcerpts, "description": fmt.Sprintf("Excerpts per message (default %d).", defaultExcerpts)},
		}),
		run: runFind,
	},
	{
		Name:        "list_attachments",
		Title:       "List a message's attachments",
		Description: "List the attachments of one message: file name, type and size, and whether read_attachment can read it as text. The id comes from find_in_messages or search_messages.",
		Input:       idSchema,
		run:         runListAttachments,
	},
	{
		Name:  "read_attachment",
		Title: "Read an attachment",
		Description: "Read the text of one attachment, by the part_id from list_attachments. Only text files can be read (such as .txt, .csv, .md, .ics, .html); " +
			"for other types the tool says so. Long files are read in pages with offset.",
		Input: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"part_id":   prop("string", "The attachment's part_id, from list_attachments."),
				"offset":    map[string]any{"type": "integer", "minimum": 0, "description": "Start this many characters into the text, to read the next page."},
				"max_chars": map[string]any{"type": "integer", "minimum": 500, "maximum": maxRead, "description": fmt.Sprintf("How much text to return (default %d).", defaultRead)},
			},
			"required":             []string{"part_id"},
			"additionalProperties": false,
		},
		run: runReadAttachment,
	},
}

func runFind(ctx context.Context, e *Env, raw json.RawMessage) (any, error) {
	var a findArgs
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	if a.Limit <= 0 {
		a.Limit = defaultList
	}
	if a.Context == 0 {
		a.Context = defaultContext
	}
	if a.MaxExcerpts == 0 {
		a.MaxExcerpts = defaultExcerpts
	}
	if a.Limit > maxList || a.Offset < 0 || a.Offset > maxOffset || a.Context < 0 || a.Context > maxContext || a.MaxExcerpts < 1 || a.MaxExcerpts > maxExcerpts {
		return nil, argErr("limit must be 1 to %d, offset 0 to %d, context_lines 0 to %d and max_excerpts 1 to %d.", maxList, maxOffset, maxContext, maxExcerpts)
	}
	o, err := e.options(a.Filter)
	if err != nil {
		return nil, err
	}
	o.Asc, o.Limit, o.Offset = a.OldestFirst, a.Limit, a.Offset
	total, list, err := e.list(ctx, o, false)
	if err != nil {
		return nil, err
	}
	found, err := e.withExcerpts(ctx, list, o.Words, a.Context, a.MaxExcerpts)
	if err != nil {
		return nil, err
	}
	return map[string]any{"total": total, "offset": a.Offset, "messages": found}, nil
}

// withExcerpts adds to each message the lines where the words occur.
func (e *Env) withExcerpts(ctx context.Context, list []Header, words []string, lines, limit int) ([]Found, error) {
	found := make([]Found, len(list))
	texts := map[string]string{}
	if len(words) > 0 && len(list) > 0 {
		ids := make([]string, len(list))
		for i, h := range list {
			ids[i] = h.ID
		}
		if err := e.tx(ctx, func(tx *store.Tx) (err error) {
			texts, err = tx.MessageTexts(ids)
			return err
		}); err != nil {
			return nil, err
		}
	}
	for i, h := range list {
		found[i] = Found{Header: h, InSubject: indexAny([]rune(h.Subject), words) >= 0}
		found[i].Excerpts, found[i].MoreExcerpts = Excerpts(texts[h.ID], words, lines, limit)
	}
	return found, nil
}

// attachment is a message's attachment as listed.
type attachment struct {
	PartID      string `json:"part_id"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Size        int    `json:"size"`
	Readable    bool   `json:"readable_as_text"`
}

func isAttachmentPart(p store.PartRow) bool {
	return !p.Multipart && (p.Disposition == "attachment" || p.Filename != "" && p.Disposition != "inline")
}

func readableAsText(contentType string) bool {
	return strings.HasPrefix(strings.ToLower(contentType), "text/")
}

func attachmentsOf(d *store.MessageDetail) []attachment {
	list := []attachment{}
	for _, p := range d.Parts {
		if isAttachmentPart(p) {
			list = append(list, attachment{p.ID, p.Filename, p.ContentType, p.ContentSize, readableAsText(p.ContentType)})
		}
	}
	return list
}

func runListAttachments(ctx context.Context, e *Env, raw json.RawMessage) (any, error) {
	var a idArgs
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	d, err := e.message(ctx, a.ID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"message": e.header(d.MessageSummary, false), "attachments": attachmentsOf(d)}, nil
}

func runReadAttachment(ctx context.Context, e *Env, raw json.RawMessage) (any, error) {
	var a readAttachmentArgs
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	if a.MaxChars == 0 {
		a.MaxChars = defaultRead
	}
	if a.MaxChars < 500 || a.MaxChars > maxRead || a.Offset < 0 {
		return nil, argErr("max_chars must be 500 to %d and offset 0 or more.", maxRead)
	}
	part, text, err := e.attachmentText(ctx, a.PartID)
	if err != nil {
		return nil, err
	}
	r := []rune(text)
	if a.Offset > len(r) {
		return nil, argErr("The attachment has only %d characters.", len(r))
	}
	r = r[a.Offset:]
	out := map[string]any{"filename": part.Filename, "content_type": part.ContentType, "offset": a.Offset}
	if len(r) > a.MaxChars {
		r = r[:a.MaxChars]
		out["next_offset"] = a.Offset + a.MaxChars
	}
	out["text"] = string(r)
	return out, nil
}

// attachmentText returns an attachment's text, if the assistant may use its
// message and the attachment is a text file.
func (e *Env) attachmentText(ctx context.Context, partID string) (store.PartRow, string, error) {
	var d *store.MessageDetail
	var text string
	err := e.tx(ctx, func(tx *store.Tx) (err error) {
		if d, err = tx.MessageByPart(strings.TrimSpace(partID)); err != nil {
			return err
		}
		text, err = tx.PartText(strings.TrimSpace(partID))
		return err
	})
	if isMissing(err) {
		return store.PartRow{}, "", argErr("There is no attachment with part_id %q.", partID)
	}
	if err != nil {
		return store.PartRow{}, "", err
	}
	if !e.Scope.Allows(d.AccountID, d.MailboxID) {
		return store.PartRow{}, "", argErr("This attachment is outside the mail the assistant may use.")
	}
	for _, p := range d.Parts {
		if p.ID != strings.TrimSpace(partID) {
			continue
		}
		if !isAttachmentPart(p) {
			return p, "", argErr("That part is not an attachment. Use list_attachments for the part_id of an attachment.")
		}
		if !readableAsText(p.ContentType) {
			return p, "", argErr("%s (%s, %d bytes) cannot be read as text here: only text files can.", p.Filename, p.ContentType, p.ContentSize)
		}
		return p, text, nil
	}
	return store.PartRow{}, "", argErr("There is no attachment with part_id %q.", partID)
}
