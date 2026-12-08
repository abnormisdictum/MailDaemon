package api

import (
	"errors"
	"net/http"

	"github.com/abnormisdictum/maildaemon/internal/mailsync"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

// Folders and preferences.

func folderProblem(err error) error {
	var fe *mailsync.ErrFolder
	if errors.As(err, &fe) {
		return badRequest("name", fe.Msg)
	}
	var se *mailsync.ErrServer
	if errors.As(err, &se) {
		return &problem{Status: http.StatusBadGateway, Title: "Mail server unavailable", Detail: se.Msg}
	}
	if isBadUUID(err) {
		return notFound()
	}
	return err
}

type createFolderRequest struct {
	AccountID string `json:"account_id"`
	ParentID  string `json:"parent_id"`
	Name      string `json:"name"`
}

func (s *Server) createFolder(w http.ResponseWriter, r *http.Request) error {
	var req createFolderRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	// The account (and parent) must be the user's: look them up in their scope.
	if err := s.withMail(r, func(tx *store.Tx) error {
		if _, err := tx.MailAccountByID(req.AccountID); err != nil {
			return err
		}
		if req.ParentID != "" {
			_, err := tx.MailboxByID(req.ParentID)
			return err
		}
		return nil
	}); err != nil {
		return folderProblem(err)
	}
	mb, err := s.sync.CreateFolder(r.Context(), req.AccountID, req.ParentID, req.Name)
	if err != nil {
		return folderProblem(err)
	}
	writeJSON(w, http.StatusCreated, mb)
	return nil
}

type renameFolderRequest struct {
	Name string `json:"name"`
}

// ownFolder checks that a folder is the user's.
func (s *Server) ownFolder(r *http.Request, id string) error {
	return s.withMail(r, func(tx *store.Tx) error {
		_, err := tx.MailboxByID(id)
		return err
	})
}

func (s *Server) renameFolder(w http.ResponseWriter, r *http.Request) error {
	var req renameFolderRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	id := r.PathValue("id")
	if err := s.ownFolder(r, id); err != nil {
		return folderProblem(err)
	}
	if err := s.sync.RenameFolder(r.Context(), id, req.Name); err != nil {
		return folderProblem(err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) deleteFolder(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	if err := s.ownFolder(r, id); err != nil {
		return folderProblem(err)
	}
	if err := s.sync.DeleteFolder(r.Context(), id); err != nil {
		return folderProblem(err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// ---- preferences ----

func (s *Server) getPrefs(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	var prefs *store.Prefs
	if err := s.withMail(r, func(tx *store.Tx) (err error) {
		prefs, err = tx.UserPrefs(p.User.ID, p.User.TenantID)
		return err
	}); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, prefs)
	return nil
}

func (s *Server) savePrefs(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	var req store.Prefs
	if err := decode(w, r, &req); err != nil {
		return err
	}
	if len(req.AIScope.Accounts)+len(req.AIScope.Mailboxes) > 500 {
		return badRequest("ai_scope", "Choose at most 500 accounts and folders.")
	}
	err := s.withMail(r, func(tx *store.Tx) error {
		// Every account and folder named must be the user's.
		for _, id := range req.AIScope.Accounts {
			if _, err := tx.MailAccountByID(id); err != nil {
				return badRequest("ai_scope", "One of the chosen accounts does not exist.")
			}
		}
		for _, id := range req.AIScope.Mailboxes {
			if _, err := tx.MailboxByID(id); err != nil {
				return badRequest("ai_scope", "One of the chosen folders does not exist.")
			}
		}
		return tx.SaveUserPrefs(p.User.ID, p.User.TenantID, &req)
	})
	if err != nil {
		return err
	}
	if req.AIAutoTag && s.tagger != nil {
		s.tagger.Kick()
	}
	writeJSON(w, http.StatusOK, req)
	return nil
}
