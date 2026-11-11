package admin

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/bbangasser/ledger/apps/api/internal/files"
	"github.com/bbangasser/ledger/apps/api/internal/store"
)

func (a *Admin) registerClients(m *http.ServeMux) {
	m.Handle("GET /admin/clients", a.authed(a.listClients))
	m.Handle("POST /admin/clients", a.authed(a.createClient))
	m.Handle("GET /admin/clients/{client}", a.authed(a.showClient))
	m.Handle("POST /admin/clients/{client}", a.authed(a.updateClient))
	m.Handle("POST /admin/clients/{client}/relations", a.authed(a.addRelation))
	m.Handle("POST /admin/clients/{client}/relations/{relation}/delete", a.authed(a.deleteRelation))
	m.Handle("POST /admin/clients/{client}/files", a.authed(a.uploadFiles))
	m.Handle("GET /admin/clients/{client}/files/{file}", a.authed(a.downloadFile))
	m.Handle("POST /admin/clients/{client}/files/{file}/delete", a.authed(a.deleteFile))
}

func optional(s string) *string {
	if s = strings.TrimSpace(s); s == "" {
		return nil
	}
	return &s
}

// ---- list & create ----

type clientForm struct {
	AppID       string // "" for direct
	ExternalRef string
	Kind        string
	Name        string
	Email       string
	Phone       string
}

func parseClientForm(r *http.Request) clientForm {
	return clientForm{
		AppID:       r.PostFormValue("app"),
		ExternalRef: strings.TrimSpace(r.PostFormValue("external_ref")),
		Kind:        r.PostFormValue("kind"),
		Name:        strings.TrimSpace(r.PostFormValue("name")),
		Email:       strings.TrimSpace(r.PostFormValue("email")),
		Phone:       strings.TrimSpace(r.PostFormValue("phone")),
	}
}

type clientsView struct {
	base
	Clients    []store.Client
	HasMore    bool
	NextAfter  string
	Apps       []store.AppSummary
	FilterApp  string
	Query      string
	Form       clientForm
	OpenDialog bool
}

func (a *Admin) listClients(w http.ResponseWriter, r *http.Request) {
	a.renderClients(w, r, http.StatusOK, clientForm{Kind: "person"}, "")
}

func (a *Admin) renderClients(w http.ResponseWriter, r *http.Request, status int, form clientForm, errMsg string) {
	q := r.URL.Query()
	v := clientsView{base: a.base(r, "Clients"), FilterApp: q.Get("app"), Query: q.Get("q"), Form: form, OpenDialog: errMsg != ""}
	var err error
	v.Clients, v.HasMore, err = a.store.ListClients(r.Context(), store.ClientFilter{
		AppID: v.FilterApp, Query: v.Query, StartingAfter: q.Get("after"), Limit: 50,
	})
	if err == nil {
		v.Apps, err = a.store.ListApps(r.Context())
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if v.HasMore {
		v.NextAfter = v.Clients[len(v.Clients)-1].ID
	}
	v.Error = errMsg
	a.render(w, status, "clients", v)
}

func (a *Admin) createClient(w http.ResponseWriter, r *http.Request) {
	form := parseClientForm(r)
	in := store.ClientInput{Name: form.Name, Email: optional(form.Email), Kind: form.Kind, Phone: optional(form.Phone)}
	var (
		c   store.Client
		err error
	)
	if form.AppID == "" {
		c, err = a.store.FindOrCreateDirectClient(r.Context(), in)
	} else {
		if _, err := a.store.GetApp(r.Context(), form.AppID); err != nil {
			a.renderClients(w, r, http.StatusUnprocessableEntity, form, "Pick where this client belongs.")
			return
		}
		ref := form.ExternalRef
		if ref == "" {
			b := make([]byte, 5)
			_, _ = rand.Read(b)
			ref = "admin-" + hex.EncodeToString(b)
		}
		if _, err := a.store.GetClientByRef(r.Context(), form.AppID, ref); err == nil {
			a.renderClients(w, r, http.StatusUnprocessableEntity, form, fmt.Sprintf("That app already has a client with ref %q.", ref))
			return
		}
		c, _, err = a.store.UpsertClient(r.Context(), form.AppID, ref, in)
		if err == nil && (in.Kind == "business" || in.Phone != nil) {
			err = a.store.UpdateClient(r.Context(), c.ID, store.ClientProfile{Kind: in.Kind, Name: c.Name, Email: c.Email, Phone: in.Phone})
		}
	}
	if msg, ok := inputMessage(err); ok {
		a.renderClients(w, r, http.StatusUnprocessableEntity, form, msg)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	redirect(w, r, "/admin/clients/"+c.ID, "client-created")
}

// ---- profile ----

type profileForm struct {
	Kind, Name, Email, Phone, Birthday, Address, Website, Notes string
}

func profileFormFrom(c store.Client) profileForm {
	d := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	return profileForm{c.Kind, c.Name, d(c.Email), d(c.Phone), d(c.Birthday), d(c.Address), d(c.Website), d(c.Notes)}
}

type relationForm struct{ Related, Label, Reverse string }

type clientView struct {
	base
	Events      []store.Event
	MoreEvents  bool
	Client      store.Client
	Invoices    []store.Invoice
	HasMore     bool
	Relations   []store.Relation
	Files       []store.File
	Others      []store.Client // candidates for a new relation
	Form        profileForm
	EditDialog  bool
	RelForm     relationForm
	RelDialog   bool
	FilesError  string
	MaxUploadMB int64
}

func (a *Admin) loadClientView(r *http.Request) (clientView, error) {
	c, err := a.store.GetClient(r.Context(), "", r.PathValue("client"))
	if err != nil {
		return clientView{}, err
	}
	v := clientView{base: a.base(r, c.Name), Client: c, Form: profileFormFrom(c), MaxUploadMB: maxUpload >> 20}
	if v.Invoices, v.HasMore, err = a.store.ListInvoices(r.Context(), store.InvoiceFilter{ClientID: c.ID, Limit: 100}); err != nil {
		return v, err
	}
	if v.Relations, err = a.store.ListRelations(r.Context(), c.ID); err != nil {
		return v, err
	}
	if v.Files, err = a.store.ListFiles(r.Context(), c.ID); err != nil {
		return v, err
	}
	if v.Events, v.MoreEvents, err = a.store.ListEvents(r.Context(), store.EventFilter{ClientID: c.ID, Limit: 12}); err != nil {
		return v, err
	}
	all, err := a.store.AllClients(r.Context())
	for _, o := range all {
		if o.ID != c.ID {
			v.Others = append(v.Others, o)
		}
	}
	return v, err
}

func (a *Admin) showClient(w http.ResponseWriter, r *http.Request) {
	v, err := a.loadClientView(r)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.render(w, http.StatusOK, "client", v)
}

func (a *Admin) updateClient(w http.ResponseWriter, r *http.Request) {
	v, err := a.loadClientView(r)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	f := profileForm{
		Kind: r.PostFormValue("kind"), Name: r.PostFormValue("name"), Email: r.PostFormValue("email"),
		Phone: r.PostFormValue("phone"), Birthday: r.PostFormValue("birthday"), Address: r.PostFormValue("address"),
		Website: r.PostFormValue("website"), Notes: r.PostFormValue("notes"),
	}
	err = a.store.UpdateClient(r.Context(), v.Client.ID, store.ClientProfile{
		Kind: f.Kind, Name: f.Name, Email: optional(f.Email), Phone: optional(f.Phone), Birthday: optional(f.Birthday),
		Address: optional(f.Address), Website: optional(f.Website), Notes: optional(f.Notes),
	})
	if errors.Is(err, store.ErrConflict) {
		err = &store.InputError{Field: "email", Message: "another direct client already uses that email"}
	}
	if msg, ok := inputMessage(err); ok {
		v.Form, v.Error, v.EditDialog = f, msg, true
		a.render(w, http.StatusUnprocessableEntity, "client", v)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	redirect(w, r, "/admin/clients/"+v.Client.ID, "client-saved")
}

// ---- relations ----

func (a *Admin) addRelation(w http.ResponseWriter, r *http.Request) {
	v, err := a.loadClientView(r)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	f := relationForm{r.PostFormValue("related"), r.PostFormValue("label"), r.PostFormValue("reverse")}
	err = a.store.AddRelation(r.Context(), v.Client.ID, f.Related, f.Label, f.Reverse)
	if msg, ok := inputMessage(err); ok {
		v.RelForm, v.Error, v.RelDialog = f, msg, true
		a.render(w, http.StatusUnprocessableEntity, "client", v)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	redirect(w, r, "/admin/clients/"+v.Client.ID, "relation-added")
}

func (a *Admin) deleteRelation(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("client")
	if err := a.store.DeleteRelation(r.Context(), id, r.PathValue("relation")); err != nil {
		a.fail(w, r, err)
		return
	}
	redirect(w, r, "/admin/clients/"+id, "relation-removed")
}

// ---- files ----

const maxUpload = 25 << 20 // per file

func (a *Admin) uploadFiles(w http.ResponseWriter, r *http.Request) {
	clientID := r.PathValue("client")
	if _, err := a.store.GetClient(r.Context(), "", clientID); err != nil {
		a.fail(w, r, err)
		return
	}
	fail := func(msg string) {
		v, err := a.loadClientView(r)
		if err != nil {
			a.fail(w, r, err)
			return
		}
		v.FilesError = msg
		a.render(w, http.StatusUnprocessableEntity, "client", v)
	}

	r.Body = http.MaxBytesReader(w, r.Body, 4*maxUpload)
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		fail(fmt.Sprintf("Upload failed. Files can be up to %d MB each, %d MB in total.", maxUpload>>20, 4*maxUpload>>20))
		return
	}
	defer r.MultipartForm.RemoveAll()
	uploads := r.MultipartForm.File["files"]
	if len(uploads) == 0 {
		fail("Choose at least one file.")
		return
	}
	for _, fh := range uploads {
		if fh.Size > maxUpload {
			fail(fmt.Sprintf("%s is larger than %d MB.", fh.Filename, maxUpload>>20))
			return
		}
	}
	for _, fh := range uploads {
		if err := a.saveUpload(r, clientID, fh); err != nil {
			slog.Error("save upload", "client", clientID, "file", fh.Filename, "err", err)
			fail(fmt.Sprintf("Couldn't save %s. Check the server logs.", fh.Filename))
			return
		}
	}
	redirect(w, r, "/admin/clients/"+clientID, "files-uploaded")
}

func (a *Admin) saveUpload(r *http.Request, clientID string, fh *multipart.FileHeader) error {
	name, size := fh.Filename, fh.Size
	src, err := fh.Open()
	if err != nil {
		return err
	}
	defer src.Close()
	head := make([]byte, 512)
	n, _ := io.ReadFull(src, head)
	head = head[:n]
	ctype := sniff(name, head)

	key := files.NewKey("clients/" + clientID)
	if err := a.files.Put(r.Context(), key, io.MultiReader(bytes.NewReader(head), src)); err != nil {
		return err
	}
	if _, err := a.store.AddFile(r.Context(), store.File{
		ClientID: clientID, Filename: cleanFilename(name), ContentType: ctype, SizeBytes: size, StorageKey: key,
	}); err != nil {
		_ = a.files.Delete(r.Context(), key)
		return err
	}
	return nil
}

// sniff picks a content type from the file's bytes, not the browser's claim.
func sniff(name string, head []byte) string {
	ct := http.DetectContentType(head)
	if strings.EqualFold(filepath.Ext(name), ".svg") && bytes.Contains(head, []byte("<svg")) {
		return "image/svg+xml"
	}
	return ct
}

func cleanFilename(name string) string {
	name = filepath.Base(strings.ReplaceAll(name, `\`, "/"))
	name = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, name)
	if name == "" || name == "." || name == "/" {
		name = "file"
	}
	if len(name) > 200 {
		ext := filepath.Ext(name)
		name = name[:200-len(ext)] + ext
	}
	return name
}

// inlineTypes are shown in the browser; everything else downloads.
var inlineTypes = map[string]bool{
	"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true, "application/pdf": true,
}

func (a *Admin) downloadFile(w http.ResponseWriter, r *http.Request) {
	f, err := a.store.GetFile(r.Context(), r.PathValue("client"), r.PathValue("file"))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.serveStored(w, r, f.StorageKey, f.ContentType, f.Filename, inlineTypes[f.ContentType] && r.URL.Query().Get("download") == "")
}

// serveStored streams a stored file with headers that stop it from running as a page.
func (a *Admin) serveStored(w http.ResponseWriter, r *http.Request, key, ctype, filename string, inline bool) {
	src, err := a.files.Open(r.Context(), key)
	if err != nil {
		slog.Error("open stored file", "key", key, "err", err)
		http.Error(w, "File is missing from storage.", http.StatusNotFound)
		return
	}
	defer src.Close()
	disposition := "attachment"
	if inline {
		disposition = "inline"
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": filename}))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src 'self'; style-src 'unsafe-inline'; sandbox")
	_, _ = io.Copy(w, src)
}

func (a *Admin) deleteFile(w http.ResponseWriter, r *http.Request) {
	clientID := r.PathValue("client")
	f, err := a.store.DeleteFile(r.Context(), clientID, r.PathValue("file"))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if err := a.files.Delete(r.Context(), f.StorageKey); err != nil {
		slog.Warn("delete stored file", "key", f.StorageKey, "err", err)
	}
	redirect(w, r, "/admin/clients/"+clientID, "file-deleted")
}
