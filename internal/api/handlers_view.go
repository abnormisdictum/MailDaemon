package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/safehtml"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

// Showing HTML mail safely. The reader shows the HTML version of a message
// in a sandboxed iframe that loads GET /mail/messages/{id}/html. That
// document is sanitized (see package safehtml) and served with a policy
// that allows no scripts and no request to any other host. Remote images
// and style sheets are shown only when the user allows it, and then come
// through MailDaemon's proxy (GET /mail/proxy), so the sender learns
// nothing about the reader's device or network.

// docCSP is the policy of the HTML document and of everything the proxy
// serves: no scripts, no forms, no plugins, nothing from other hosts; the
// sandbox keeps it from running scripts even if opened on its own.
const docCSP = "default-src 'none'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; font-src data:; " +
	"script-src 'none'; connect-src 'none'; form-action 'none'; base-uri 'none'; frame-ancestors 'self'; " +
	"sandbox allow-same-origin allow-popups allow-popups-to-escape-sandbox"

// viewInfo tells the reader how to show a message.
type viewInfo struct {
	Format   string `json:"format"`   // "html", "markdown" or "text"
	Remote   int    `json:"remote"`   // remote images and style sheets in the HTML
	Trackers int    `json:"trackers"` // tracking pixels removed from the HTML
}

type messageView struct {
	*store.MessageDetail
	View viewInfo `json:"view"`
	// Viewable maps part ids to how the reader can show them without a
	// download: "image", "pdf" or "text".
	Viewable map[string]string `json:"viewable"`
}

// viewKind says how a part can be shown in the browser, judged by its type
// and file name; viewPart checks the bytes before serving them.
func viewKind(p store.PartRow) string {
	ct := strings.ToLower(p.ContentType)
	ext := strings.ToLower(p.Filename)
	if i := strings.LastIndexByte(ext, '.'); i >= 0 {
		ext = ext[i:]
	} else {
		ext = ""
	}
	switch {
	case p.Multipart:
		return ""
	case inlineTypes[normalizeImageType(ct)]:
		return "image"
	case ct == "application/pdf" || ct == "application/x-pdf":
		return "pdf"
	case ct == "text/plain" || ct == "text/csv" || ct == "text/markdown" || ct == "text/x-markdown" ||
		ct == "text/x-log" || ct == "text/tab-separated-values":
		return "text"
	case ct == "application/octet-stream" || ct == "":
		switch ext {
		case ".pdf":
			return "pdf"
		case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".avif", ".bmp":
			return "image"
		case ".txt", ".csv", ".log", ".md":
			return "text"
		}
	}
	return ""
}

func normalizeImageType(ct string) string {
	if ct == "image/jpg" || ct == "image/pjpeg" {
		return "image/jpeg"
	}
	return ct
}

// bodyParts finds the displayed HTML part and the text part's type.
func bodyParts(d *store.MessageDetail) (htmlID, textType string) {
	attachment := func(p store.PartRow) bool {
		return p.Disposition == "attachment" || (p.Filename != "" && p.Disposition != "inline")
	}
	for _, p := range d.Parts {
		if p.Multipart || attachment(p) {
			continue
		}
		switch p.ContentType {
		case "text/html":
			if htmlID == "" {
				htmlID = p.ID
			}
		case "text/plain", "text/markdown", "text/x-markdown":
			if textType == "" {
				textType = p.ContentType
			}
		}
	}
	return htmlID, textType
}

func (s *Server) getMessage(w http.ResponseWriter, r *http.Request) error {
	var d *store.MessageDetail
	var src string
	if err := s.withMail(r, func(tx *store.Tx) (err error) {
		if d, err = tx.MessageByID(r.PathValue("id")); err != nil {
			return err
		}
		if id, _ := bodyParts(d); id != "" {
			src, err = tx.PartText(id)
		}
		return err
	}); err != nil {
		return err
	}
	v := messageView{MessageDetail: d, View: viewInfo{Format: "text"}, Viewable: map[string]string{}}
	for _, p := range d.Parts {
		if k := viewKind(p); k != "" {
			v.Viewable[p.ID] = k
		}
	}
	htmlID, textType := bodyParts(d)
	switch {
	case htmlID != "":
		res := safehtml.Sanitize(src, safehtml.Options{})
		v.View = viewInfo{Format: "html", Remote: res.Remote, Trackers: res.Trackers}
	case textType == "text/markdown" || textType == "text/x-markdown":
		v.View.Format = "markdown"
	}
	writeJSON(w, http.StatusOK, v)
	return nil
}

// messageHTML serves the sanitized HTML version of a message. With
// ?external=1 remote images and style sheets load through the proxy.
func (s *Server) messageHTML(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	var d *store.MessageDetail
	var src string
	if err := s.withMail(r, func(tx *store.Tx) (err error) {
		if d, err = tx.MessageByID(r.PathValue("id")); err != nil {
			return err
		}
		id, _ := bodyParts(d)
		if id == "" {
			return store.ErrNotFound
		}
		src, err = tx.PartText(id)
		return err
	}); err != nil {
		return err
	}
	cids := map[string]string{}
	for _, part := range d.Parts {
		if id := strings.Trim(part.ContentID, "<> "); id != "" && !part.Multipart {
			cids[strings.ToLower(id)] = part.ID
		}
	}
	res := safehtml.Sanitize(src, safehtml.Options{
		External: r.URL.Query().Get("external") == "1",
		Proxy:    func(u, kind string) string { return s.proxyURL(p.User.ID, u, kind) },
		CID: func(id string) string {
			if pid, ok := cids[strings.ToLower(strings.Trim(id, "<> "))]; ok {
				return "/api/v1/mail/parts/" + pid + "/inline"
			}
			return ""
		},
	})
	sandboxHeaders(w)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	doc := res.Document()
	if r.URL.Query().Get("scroll") == "1" { // a view of fixed height (the phone app)
		doc = res.ScrollingDocument()
	}
	_, err := io.WriteString(w, doc)
	return err
}

func sandboxHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Security-Policy", docCSP)
	h.Set("X-Frame-Options", "SAMEORIGIN")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
}

// inlineTypes are the image types shown inside mail. SVG is not one of
// them: opened on its own, an SVG file can run scripts.
var inlineTypes = map[string]bool{"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true,
	"image/avif": true, "image/bmp": true, "image/x-icon": true, "image/vnd.microsoft.icon": true}

// partInline serves an image part for the HTML view (cid: references).
func (s *Server) partInline(w http.ResponseWriter, r *http.Request) error {
	var data []byte
	var ctype string
	if err := s.withMail(r, func(tx *store.Tx) (err error) {
		data, _, ctype, err = tx.PartContent(r.PathValue("id"))
		return err
	}); err != nil {
		return err
	}
	ctype = normalizeImageType(ctype)
	if !inlineTypes[ctype] {
		return notFound()
	}
	sandboxHeaders(w)
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	_, err := w.Write(data) // Cache-Control: no-store (set for all API responses)
	return err
}

// ---- proxy for remote images and style sheets ----

// proxyURL signs a remote URL for one user, so the proxy only fetches what
// a sanitized message of theirs refers to and cannot be used as an open
// proxy. Signatures last until the server restarts.
func (s *Server) proxyURL(userID, raw, kind string) string {
	q := url.Values{"k": {kind}, "u": {raw}, "s": {s.proxySig(userID, raw, kind)}}
	return "/api/v1/mail/proxy?" + q.Encode()
}

func (s *Server) proxySig(userID, raw, kind string) string {
	m := hmac.New(sha256.New, s.proxyKey)
	m.Write([]byte(userID + "\n" + kind + "\n" + raw))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil)[:18])
}

const (
	proxyMaxImage = 10 << 20
	proxyMaxCSS   = 1 << 20
	proxyUA       = "Mozilla/5.0 (compatible; MailDaemon image proxy)"
)

// proxyClient fetches remote content for mail. It connects only to public
// addresses (checked after DNS, on every redirect), ignores any proxy
// environment variables, sends no cookies or referrer, and gives up after
// 15 seconds.
func (s *Server) proxyClient() *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return err
		}
		ip := net.ParseIP(host)
		if ip == nil || !publicIP(ip) && !(s.proxyAllowLoopback && ip.IsLoopback()) {
			return fmt.Errorf("address %s is not public", host)
		}
		return nil
	}}
	return &http.Client{
		Timeout: 15 * time.Second,
		Transport: &http.Transport{Proxy: nil, DialContext: dialer.DialContext, ForceAttemptHTTP2: true,
			TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 10 * time.Second, MaxIdleConns: 20},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("too many redirects")
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return errors.New("redirect to a non-web address")
			}
			return nil
		},
	}
}

func publicIP(ip net.IP) bool {
	return !(ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsInterfaceLocalMulticast() || cgnatNet.Contains(ip))
}

var _, cgnatNet, _ = net.ParseCIDR("100.64.0.0/10")

// mailProxy fetches a remote image or style sheet for the HTML view.
func (s *Server) mailProxy(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	q := r.URL.Query()
	raw, kind, sig := q.Get("u"), q.Get("k"), q.Get("s")
	if (kind != "image" && kind != "css") || !hmac.Equal([]byte(sig), []byte(s.proxySig(p.User.ID, raw, kind))) {
		return notFound()
	}
	target, err := url.Parse(raw)
	if err != nil || (target.Scheme != "http" && target.Scheme != "https") || target.Host == "" {
		return notFound()
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return notFound()
	}
	// The same plain headers for every reader: nothing about their browser,
	// language or screen.
	req.Header.Set("User-Agent", proxyUA)
	if kind == "image" {
		req.Header.Set("Accept", "image/avif,image/webp,image/png,image/jpeg,image/gif,image/*;q=0.8")
	} else {
		req.Header.Set("Accept", "text/css,*/*;q=0.1")
	}
	s.proxyOnce.Do(func() { s.proxyHTTP = s.proxyClient() })
	resp, err := s.proxyHTTP.Do(req)
	if err != nil {
		s.log.Info("mail proxy fetch failed", "host", target.Host, "err", err)
		return &problem{Status: http.StatusBadGateway, Title: "Cannot load", Detail: "The remote content could not be loaded."}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return &problem{Status: http.StatusBadGateway, Title: "Cannot load", Detail: fmt.Sprintf("The remote server answered %d.", resp.StatusCode)}
	}
	ctype, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	limit := int64(proxyMaxImage)
	if kind == "css" {
		limit = proxyMaxCSS
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || int64(len(body)) > limit {
		return &problem{Status: http.StatusBadGateway, Title: "Cannot load", Detail: "The remote content is too large."}
	}

	sandboxHeaders(w)
	if kind == "css" {
		if ctype != "text/css" && ctype != "text/plain" && ctype != "" {
			return notFound()
		}
		css := safehtml.SanitizeCSS(string(body), safehtml.Options{External: true, Base: resp.Request.URL,
			Proxy: func(u, k string) string { return s.proxyURL(p.User.ID, u, k) }})
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		_, err = io.WriteString(w, css)
		return err
	}
	if ctype == "image/jpg" || ctype == "image/pjpeg" {
		ctype = "image/jpeg"
	}
	if !inlineTypes[ctype] {
		if sniff := http.DetectContentType(body); inlineTypes[sniff] {
			ctype = sniff
		} else {
			return notFound()
		}
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	_, err = w.Write(body)
	return err
}

// viewPart shows an attachment in the browser instead of downloading it:
// images and text in a sandbox, PDFs in the browser's own PDF viewer. The
// response is marked inline (never "save as") and no-store, so the browser
// keeps it in memory only and writes nothing to disk or to Downloads.
func (s *Server) viewPart(w http.ResponseWriter, r *http.Request) error {
	var d *store.MessageDetail
	var part store.PartRow
	var data []byte
	var text string
	err := s.withMail(r, func(tx *store.Tx) error {
		var err error
		if data, _, _, err = tx.PartContent(r.PathValue("id")); err != nil {
			return err
		}
		if d, err = tx.MessageByPart(r.PathValue("id")); err != nil {
			return err
		}
		for _, p := range d.Parts {
			if p.ID == r.PathValue("id") {
				part = p
			}
		}
		if viewKind(part) == "text" {
			text, err = tx.PartText(part.ID)
		}
		return err
	})
	if err != nil {
		return err
	}
	h := w.Header()
	name := safeFilename(part.Filename, "attachment")
	h.Set("Content-Disposition", mime.FormatMediaType("inline", map[string]string{"filename": name}))
	h.Set("X-Frame-Options", "SAMEORIGIN")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")

	switch viewKind(part) {
	case "image":
		ctype := normalizeImageType(strings.ToLower(part.ContentType))
		// Trust the bytes, not the label: what is not recognizably an image
		// (AVIF, which Go cannot detect, aside) is not shown.
		sniff := http.DetectContentType(data)
		switch {
		case inlineTypes[sniff]:
			ctype = sniff
		case ctype == "image/avif" && sniff == "application/octet-stream":
		default:
			return notFound()
		}
		h.Set("Content-Security-Policy", "default-src 'none'; img-src 'self'; style-src 'unsafe-inline'; frame-ancestors 'self'; sandbox")
		h.Set("Content-Type", ctype)
	case "pdf":
		if !strings.Contains(string(data[:min(len(data), 1024)]), "%PDF-") { // the header may follow some junk
			return notFound()
		}
		// The browser's PDF viewer needs plugins and its own scripts, so no
		// sandbox here: a PDF cannot reach this page's scripts or cookies.
		h.Set("Content-Security-Policy", "frame-ancestors 'self'")
		h.Set("Content-Type", "application/pdf")
	case "text":
		if text == "" {
			text = string(data)
		}
		data = []byte(text)
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'self'; sandbox")
		h.Set("Content-Type", "text/plain; charset=utf-8")
	default:
		return notFound()
	}
	h.Set("Content-Length", strconv.Itoa(len(data)))
	_, err = w.Write(data)
	return err
}
