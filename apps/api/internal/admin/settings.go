package admin

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/bbangasser/ledger/apps/api/internal/files"
	"github.com/bbangasser/ledger/apps/api/internal/store"
)

func (a *Admin) registerSettings(m *http.ServeMux) {
	m.Handle("GET /admin/settings", a.authed(a.settingsPage))
	m.Handle("POST /admin/settings/logo", a.authed(a.uploadLogo))
	m.Handle("POST /admin/settings/logo/delete", a.authed(a.removeLogo))
}

// LogoURL is the public URL of the current logo, or "" when there isn't one.
func LogoURL(l *store.Logo) string {
	if l == nil {
		return ""
	}
	return "/branding/logo?v=" + l.Version
}

type settingsView struct {
	base
	BusinessEmail string
	PublicURL     string
	LogoURL       string
}

func (a *Admin) settingsPage(w http.ResponseWriter, r *http.Request) {
	a.renderSettings(w, r, http.StatusOK, "")
}

func (a *Admin) renderSettings(w http.ResponseWriter, r *http.Request, status int, errMsg string) {
	logo, err := a.store.GetLogo(r.Context())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	v := settingsView{base: a.base(r, "Settings"), BusinessEmail: a.businessEmail, PublicURL: a.publicURL, LogoURL: LogoURL(logo)}
	v.Error = errMsg
	a.render(w, status, "settings", v)
}

const maxLogo = 2 << 20

var logoTypes = map[string]bool{"image/png": true, "image/jpeg": true, "image/webp": true, "image/svg+xml": true}

func (a *Admin) uploadLogo(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxLogo+(1<<20))
	if err := r.ParseMultipartForm(maxLogo); err != nil {
		a.renderSettings(w, r, http.StatusUnprocessableEntity, "The logo must be 2 MB or smaller.")
		return
	}
	defer r.MultipartForm.RemoveAll()
	src, fh, err := r.FormFile("logo")
	if err != nil {
		a.renderSettings(w, r, http.StatusUnprocessableEntity, "Choose an image file.")
		return
	}
	defer src.Close()
	data, err := io.ReadAll(io.LimitReader(src, maxLogo+1))
	if err != nil || len(data) > maxLogo {
		a.renderSettings(w, r, http.StatusUnprocessableEntity, "The logo must be 2 MB or smaller.")
		return
	}
	ctype := sniff(fh.Filename, data)
	if !logoTypes[ctype] {
		a.renderSettings(w, r, http.StatusUnprocessableEntity, fmt.Sprintf("Use a PNG, JPEG, WebP or SVG image (that file looks like %s).", ctype))
		return
	}

	key := files.NewKey("branding")
	if err := a.files.Put(r.Context(), key, bytes.NewReader(data)); err != nil {
		a.fail(w, r, err)
		return
	}
	prev, err := a.store.SetLogo(r.Context(), &store.Logo{
		StorageKey: key, ContentType: ctype, Version: strconv.FormatInt(time.Now().UnixNano(), 36),
	})
	if err != nil {
		_ = a.files.Delete(r.Context(), key)
		a.fail(w, r, err)
		return
	}
	if prev != nil {
		if err := a.files.Delete(r.Context(), prev.StorageKey); err != nil {
			slog.Warn("delete old logo", "key", prev.StorageKey, "err", err)
		}
	}
	redirect(w, r, "/admin/settings", "logo-saved")
}

func (a *Admin) removeLogo(w http.ResponseWriter, r *http.Request) {
	prev, err := a.store.SetLogo(r.Context(), nil)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if prev != nil {
		_ = a.files.Delete(r.Context(), prev.StorageKey)
	}
	redirect(w, r, "/admin/settings", "logo-removed")
}
