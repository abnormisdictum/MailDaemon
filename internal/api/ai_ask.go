package api

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/ai"
	"github.com/abnormisdictum/maildaemon/internal/mailtools"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

// Ask AI. MailDaemon first finds messages for the question: by meaning
// (semantic search) and by keywords, within any period, sender or
// recipient the question names ("from Anna last week"). The model gets the
// best of them in full and, for questions about many messages ("how
// many", "summarize November"), the exact number of matches and a list of
// up to askList of them. With tools turned on (System settings → AI), the
// model can also search, count and read messages itself (see ai_agent.go).

const askList = 60 // messages listed (date, sender, subject) for questions about many messages

type askRequest struct {
	Question  string `json:"question"`
	Model     string `json:"model"`
	MessageID string `json:"message_id"` // optional: the message the user has open
	Stream    bool   `json:"stream"`     // send the answer as it is written (see aiReply)
	// Optional: ask about one account or one folder only.
	AccountID string `json:"account_id"`
	MailboxID string `json:"mailbox_id"`
	// The user's time zone (IANA, such as Europe/Stockholm), for dates in
	// the question and the answer. UTC if empty or unknown.
	TimeZone string `json:"time_zone"`
}

// userLocation returns the named time zone, or UTC.
func userLocation(name string) *time.Location {
	if name == "" || len(name) > 64 {
		return time.UTC
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return time.UTC
	}
	return loc
}

// searchWords are the keywords of a question, shortened to stems.
func searchWords(q string) []string {
	words := questionWords(q)
	for i, w := range words {
		words[i] = mailtools.Stem(w)
	}
	return words
}

// describeFilter says in words what a question's filter selects.
func describeFilter(f mailtools.Filter, words []string) string {
	var parts []string
	if len(words) > 0 {
		parts = append(parts, "containing all of the words "+strings.Join(words, ", ")+" (as word beginnings)")
	}
	if f.From != "" {
		parts = append(parts, "from a sender matching “"+f.From+"”")
	}
	if f.To != "" {
		parts = append(parts, "sent to a recipient matching “"+f.To+"”")
	}
	if f.After != "" {
		parts = append(parts, "dated from "+f.After+" up to (not including) "+f.Before)
	}
	if len(parts) == 0 {
		return "all messages"
	}
	return "messages " + strings.Join(parts, ", ")
}

var reCite = regexp.MustCompile(`\[(\d{1,4}(?:\s*,\s*\d{1,4})*)\]`)

// cited returns the messages an answer cites as [n] or [n, m], in order.
func cited(answer string, refs *mailtools.Refs) []mailtools.Source {
	out := []mailtools.Source{}
	seen := map[int]bool{}
	for _, m := range reCite.FindAllStringSubmatch(answer, -1) {
		for _, part := range strings.Split(m[1], ",") {
			n, _ := strconv.Atoi(strings.TrimSpace(part))
			if src, ok := refs.Get(n); ok && !seen[n] && len(out) < 20 {
				seen[n] = true
				out = append(out, src)
			}
		}
	}
	return out
}

// askContext is what was found for a question before the model runs.
type askContext struct {
	docs      []store.AIDoc // given in full
	listTotal int           // messages matching the question's filter
	list      []mailtools.Header
	listDesc  string
	listNote  string
	mode      string // how docs were found: "semantic" or "keyword"
	note      string // a problem with the search, for the user
}

// findForQuestion runs the searches for a question.
func (s *Server) findForQuestion(r *http.Request, req askRequest, q string, qp mailtools.Question, env *mailtools.Env) (*askContext, error) {
	p := current(r)
	out := &askContext{mode: "keyword"}
	filter, err := env.Options(r.Context(), qp.Filter)
	if err != nil {
		return nil, err
	}
	words := searchWords(qp.Rest)

	// Semantic search: embed the question with the embedding model.
	var qvec []float32
	var embedModel string
	if cfg, err := s.embed.Config(r.Context()); err == nil && s.embed.Ready(cfg) {
		if _, _, reason, _ := s.aiAccess(r, ""); reason == "" {
			ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
			vecs, err := cfg.Client.Embed(ctx, cfg.Model, cfg.Dims, []string{cfg.Truncate(q)})
			cancel()
			if err == nil {
				qvec, embedModel, out.mode = vecs[0], cfg.Model, "semantic"
			} else {
				out.note = "Semantic search failed, so messages were found by keywords only: " + err.Error()
			}
		}
	}
	err = s.withMail(r, func(tx *store.Tx) error {
		if req.MessageID != "" {
			open, err := tx.MessageByID(req.MessageID)
			if err != nil {
				return err
			}
			if !env.Scope.Allows(open.AccountID, open.MailboxID) {
				return forbidden(outsideScope)
			}
			text := open.TextBody
			if len([]rune(text)) > openDocChars {
				text = string([]rune(text)[:openDocChars])
			}
			out.docs = append(out.docs, store.AIDoc{ID: open.ID, Subject: open.Subject, FromName: open.FromName,
				FromAddress: open.FromAddress, Date: open.SortDate, Text: text})
		}
		seen := map[string]bool{}
		for _, d := range out.docs {
			seen[d.ID] = true
		}
		add := func(found []store.AIDoc, max int) {
			for _, d := range found {
				if len(out.docs) >= max {
					return
				}
				if !seen[d.ID] {
					seen[d.ID] = true
					out.docs = append(out.docs, d)
				}
			}
		}
		limit := len(out.docs) + askDocs
		// Messages close in meaning first, leaving room for exact keyword matches.
		if qvec != nil {
			near, err := tx.SemanticSearch(p.User.ID, embedModel, qvec, askDocs, askDocChars, filter)
			if err != nil {
				return err
			}
			add(near, limit-askDocs/4)
		}
		found, err := tx.SearchForAI(p.User.ID, words, askDocs, askDocChars, filter)
		if err != nil {
			return err
		}
		add(found, limit)
		if len(out.docs) == 0 && qp.HasFilter() && len(words) > 0 {
			// Nothing has the words: give the newest of the period or sender.
			recent, err := tx.SearchForAI(p.User.ID, nil, askDocs, askDocChars, filter)
			if err != nil {
				return err
			}
			add(recent, limit)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// Number the full messages first, so they are [1] … [n].
	for _, d := range out.docs {
		env.Refs.Add(mailtools.Source{ID: d.ID, Subject: d.Subject, FromName: d.FromName, FromAddress: d.FromAddress, Date: d.Date})
	}
	if qp.Broad {
		f := qp.Filter
		f.Query = strings.Join(words, " ")
		out.listDesc = describeFilter(f, words)
		if out.listTotal, out.list, err = env.Search(r.Context(), f, askList, false); err != nil {
			return nil, err
		}
		if out.listTotal == 0 && len(words) > 0 && qp.HasFilter() {
			f.Query = ""
			out.listDesc = describeFilter(f, nil)
			out.listNote = "No message there contains all the words of the question, so all of them are counted and listed."
			if out.listTotal, out.list, err = env.Search(r.Context(), f, askList, false); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

// text writes what was found for the model. full is how much of each
// message's text to include.
func (a *askContext) text(env *mailtools.Env, openFirst bool, full int) string {
	var b strings.Builder
	if openFirst && len(a.docs) > 0 {
		b.WriteString("Email [1] is the one the user has open.\n\n")
	}
	for _, d := range a.docs {
		n, _ := env.Refs.Lookup(d.ID)
		d.Date = d.Date.In(env.Loc)
		if r := []rune(d.Text); len(r) > full {
			d.Text = string(r[:full]) + " […]"
		}
		b.WriteString(formatDoc(n.Ref, d))
		b.WriteString("\n")
	}
	if len(a.docs) == 0 {
		b.WriteString("(No emails matched the question.)\n")
	}
	if a.listDesc != "" {
		fmt.Fprintf(&b, "\nCount: exactly %d %s.", a.listTotal, a.listDesc)
		if a.listNote != "" {
			b.WriteString(" " + a.listNote)
		}
		if a.listTotal > len(a.list) {
			fmt.Fprintf(&b, " The newest %d are listed (date | sender | subject):\n", len(a.list))
		} else if len(a.list) > 0 {
			b.WriteString(" All are listed (date | sender | subject):\n")
		} else {
			b.WriteString("\n")
		}
		for _, h := range a.list {
			fmt.Fprintf(&b, "[%d] %s | %s | %s\n", h.Ref, h.Date, h.From, h.Subject)
		}
	}
	return b.String()
}

func (s *Server) aiAsk(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	var req askRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	q, err := clean("question", "Question", req.Question, 1, 2000)
	if err != nil {
		return err
	}
	scope, err := s.aiScope(r, req.AccountID, req.MailboxID)
	if err != nil {
		return err
	}
	policy, err := s.aiPolicy(r.Context(), p.User.TenantID)
	if err != nil {
		return err
	}
	loc := userLocation(req.TimeZone)
	now := time.Now().In(loc)
	qp := mailtools.ParseQuestion(q, now)
	env := &mailtools.Env{Store: s.store, TenantID: p.User.TenantID, UserID: p.User.ID, Scope: scope, Loc: loc, Refs: &mailtools.Refs{}}
	found, err := s.findForQuestion(r, req, q, qp, env)
	if err != nil {
		return err
	}
	tools, err := s.toolPrompt(r, policy, scope)
	if err != nil {
		return err
	}
	today := "Today is " + now.Format("Monday 2 January 2006") + " (time zone " + loc.String() + ")."
	var agent *agentRun
	var toolNote string // why tools were not used, for the user
	gen := func(ctx context.Context, c ai.Client, model, extra string, onEvent func(ai.Event), status func(string)) (string, error) {
		if steps := s.toolSteps(ctx, model); steps > 0 {
			agent = &agentRun{env: env, steps: steps}
			text, err := agent.run(ctx, c, model, withAdminPrompt([]ai.Message{
				{Role: "system", Content: agentPrompt(p.User.Name, today) + tools},
				{Role: "user", Content: "Found by a first search (use the tools for more):\n\n" + found.text(env, req.MessageID != "", 600) + "\nRequest: " + q},
			}, extra), status)
			if err == nil || !agent.fallback {
				return text, err
			}
			toolNote = agent.note
			status("This model cannot use tools; answering from the messages found.")
		}
		agent = nil
		return s.generate(ctx, c, model, withAdminPrompt([]ai.Message{
			{Role: "system", Content: "You are the mail assistant in MailDaemon, helping " + p.User.Name + ". " +
				"Answer the question using only the emails below. Cite the emails you used as [1], [2] and so on. " +
				"If a count of matching messages is given, it is exact: use it for questions about how many; " +
				"only the emails given in full include their text, the listed ones only their date, sender and subject. " +
				"If the emails do not contain the answer, say so plainly instead of guessing. " + dataRule + " " +
				"Answer in the language of the question, concisely, in plain text without Markdown tables. " + today + tools},
			{Role: "user", Content: "Emails:\n\n" + found.text(env, req.MessageID != "", askDocChars) + "\nRequest: " + q},
		}, extra), onEvent)
	}
	return s.aiReplyWith(w, r, req.Stream, req.Model, gen, func(answer, model string) map[string]any {
		sources := cited(answer, env.Refs)
		if len(sources) == 0 {
			if agent != nil {
				sources = agent.read
			} else {
				for _, d := range found.docs {
					src, _ := env.Refs.Lookup(d.ID)
					sources = append(sources, src)
				}
			}
		}
		out := map[string]any{"answer": answer, "model": model, "sources": sources, "search": found.mode, "search_note": found.note}
		if toolNote != "" {
			out["search_note"] = strings.TrimSpace(toolNote + " " + found.note)
		}
		if agent != nil {
			out["search"], out["tool_calls"] = "tools", agent.calls
			if agent.note != "" {
				out["search_note"] = agent.note
			}
		}
		if tools != "" {
			text, proposal := s.makeProposal(r, answer, policy, scope)
			out["answer"], out["proposal"] = text, proposal
		}
		return out
	})
}
