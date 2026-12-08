package mailsync

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/mailclient"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

// Folder management. Folders are created, renamed and deleted on the IMAP
// server first, in a short session of their own, and recorded in MailDaemon
// only when the server agreed; the next sync keeps them in step.

// ErrFolder is a folder change the user must correct; its text says how.
type ErrFolder struct{ Msg string }

func (e *ErrFolder) Error() string { return e.Msg }

func folderErr(format string, a ...any) error { return &ErrFolder{fmt.Sprintf(format, a...)} }

// ErrServer is a mail server that cannot be reached or signed in to; its
// text is for the user.
type ErrServer struct{ Msg string }

func (e *ErrServer) Error() string { return e.Msg }

// session opens an authenticated IMAP session for a folder change.
func (w *Worker) session(ctx context.Context, a *store.MailAccount) (*mailclient.IMAP, error) {
	if a.InProtocol != "imap" {
		return nil, folderErr("POP3 accounts have no folders on the server. Use IMAP to manage folders.")
	}
	d, _, err := w.Policy(ctx)
	if err != nil {
		return nil, err
	}
	in, _, err := w.Endpoints(ctx, a)
	if err != nil {
		return nil, &ErrServer{"Cannot sign in to the mail server: " + err.Error()}
	}
	c, err := mailclient.DialIMAP(ctx, d, in, 0)
	if err != nil {
		return nil, &ErrServer{"Cannot reach the mail server: " + err.Error()}
	}
	if err := c.Authenticate(in); err != nil {
		c.Close()
		return nil, &ErrServer{"The mail server refused the sign-in: " + err.Error()}
	}
	return c, nil
}

func checkFolderName(name, delim string) (string, error) {
	name = strings.TrimSpace(name)
	switch {
	case name == "":
		return "", folderErr("Enter a folder name.")
	case len([]rune(name)) > 100:
		return "", folderErr("A folder name can be at most 100 characters.")
	case delim != "" && strings.Contains(name, delim):
		return "", folderErr("A folder name cannot contain %q, which this server uses between folder levels.", delim)
	case strings.ContainsAny(name, "*%\r\n\x00"):
		return "", folderErr("A folder name cannot contain * %% or line breaks.")
	case strings.EqualFold(name, "INBOX"):
		return "", folderErr("INBOX is reserved.")
	}
	return name, nil
}

// delimiter returns the account's hierarchy delimiter as the server uses it.
func delimiter(c *mailclient.IMAP) string {
	boxes, err := c.List()
	if err == nil {
		for _, b := range boxes {
			if b.Delimiter != "" {
				return b.Delimiter
			}
		}
	}
	return "/"
}

// CreateFolder creates a folder on the account's server, inside parentID
// if given, and records it.
func (w *Worker) CreateFolder(ctx context.Context, accountID, parentID, name string) (*store.Mailbox, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	var a *store.MailAccount
	var parent *store.Mailbox
	if err := w.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) (err error) {
		if a, err = tx.MailAccountByID(accountID); err != nil {
			return err
		}
		if parentID != "" {
			if parent, err = tx.MailboxFull(parentID); err == nil && parent.AccountID != accountID {
				err = store.ErrNotFound
			}
		}
		return err
	}); err != nil {
		return nil, err
	}
	if parent != nil && parent.Local {
		return nil, folderErr("Folders that exist only in MailDaemon cannot have subfolders on the server.")
	}
	c, err := w.session(ctx, a)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	delim := delimiter(c)
	if name, err = checkFolderName(name, delim); err != nil {
		return nil, err
	}
	remote, display := mailclient.EncodeMailboxName(name), name
	if parent != nil {
		remote, display = parent.RemoteName+delim+remote, parent.Name+delim+name
	}
	if err := c.Create(remote); err != nil {
		return nil, folderErr("The server did not create the folder: %v", err)
	}
	mb := &store.Mailbox{AccountID: a.ID, RemoteName: remote, Name: display, Delimiter: delim, Attributes: []string{}}
	err = w.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) error { return tx.CreateMailbox(a.TenantID, a.UserID, mb) })
	if errors.Is(err, store.ErrConflict) {
		return nil, folderErr("A folder with this name already exists.")
	}
	return mb, err
}

// folderFor loads a folder and its account for a change on the server.
func (w *Worker) folderFor(ctx context.Context, mailboxID string) (*store.Mailbox, *store.MailAccount, error) {
	var mb *store.Mailbox
	var a *store.MailAccount
	err := w.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) (err error) {
		if mb, err = tx.MailboxFull(mailboxID); err != nil {
			return err
		}
		a, err = tx.MailAccountByID(mb.AccountID)
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	switch {
	case mb.Local:
		return nil, nil, folderErr("This folder exists only in MailDaemon.")
	case mb.Role == "inbox":
		return nil, nil, folderErr("The inbox cannot be renamed or deleted.")
	}
	return mb, a, nil
}

// RenameFolder renames a folder (keeping it at its level) on the server.
func (w *Worker) RenameFolder(ctx context.Context, mailboxID, name string) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	mb, a, err := w.folderFor(ctx, mailboxID)
	if err != nil {
		return err
	}
	c, err := w.session(ctx, a)
	if err != nil {
		return err
	}
	defer c.Close()
	delim := mb.Delimiter
	if delim == "" {
		delim = delimiter(c)
	}
	if name, err = checkFolderName(name, delim); err != nil {
		return err
	}
	remote, display := mailclient.EncodeMailboxName(name), name
	if i := strings.LastIndex(mb.RemoteName, delim); i >= 0 {
		remote = mb.RemoteName[:i+len(delim)] + remote
	}
	if i := strings.LastIndex(mb.Name, delim); i >= 0 {
		display = mb.Name[:i+len(delim)] + name
	}
	if err := c.Rename(mb.RemoteName, remote); err != nil {
		return folderErr("The server did not rename the folder: %v", err)
	}
	return w.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) error {
		return tx.RenameMailbox(a.ID, mb.RemoteName, remote, mb.Name, display, delim)
	})
}

// DeleteFolder deletes a folder, its subfolders and their messages on the
// server and in MailDaemon.
func (w *Worker) DeleteFolder(ctx context.Context, mailboxID string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	mb, a, err := w.folderFor(ctx, mailboxID)
	if err != nil {
		return err
	}
	c, err := w.session(ctx, a)
	if err != nil {
		return err
	}
	defer c.Close()
	delim := mb.Delimiter
	if delim == "" {
		delim = delimiter(c)
	}
	// Subfolders first: many servers refuse to delete a folder that has them.
	if boxes, err := c.List(); err == nil {
		for i := len(boxes) - 1; i >= 0; i-- {
			if strings.HasPrefix(boxes[i].Name, mb.RemoteName+delim) {
				if err := c.Delete(boxes[i].Name); err != nil {
					return folderErr("The server did not delete the subfolder %s: %v", mailclient.DecodeMailboxName(boxes[i].Name), err)
				}
			}
		}
	}
	if err := c.Delete(mb.RemoteName); err != nil {
		return folderErr("The server did not delete the folder: %v", err)
	}
	return w.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) error {
		return tx.DeleteMailbox(a.ID, mb.RemoteName, delim)
	})
}
