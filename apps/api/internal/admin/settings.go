package admin

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/bbangasser/ledger/apps/api/internal/files"
	"github.com/bbangasser/ledger/apps/api/internal/store"
)

func (a *Admin) registerSettings(m *http.ServeMux) {
	m.Handle("GET /admin/settings", a.authed(a.settingsPage))
	m.Handle("POST /admin/settings/brands", a.authed(a.saveBrand))
	m.Handle("POST /admin/settings/brands/{brand}", a.authed(a.saveBrand))
	m.Handle("POST /admin/settings/brands/{brand}/default", a.authed(a.makeDefaultBrand))
	m.Handle("POST /admin/settings/brands/{brand}/delete", a.authed(a.deleteBrand))
}

type brandForm struct {
	ID, Name, Email, Phone, Website, Address string
}

func brandFormFrom(b store.Brand) brandForm {
	d := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	return brandForm{b.ID, b.Name, d(b.Email), d(b.Phone), d(b.Website), d(b.Address)}
}

type settingsView struct {
	base
	Brands     []store.Brand
	Forms      map[string]brandForm // edit forms keyed by brand id; "" is the new-profile form
	OpenDialog string               // dialog to reopen after a validation error
	PublicURL  string
}

func (a *Admin) settingsPage(w http.ResponseWriter, r *http.Request) {
	a.renderSettings(w, r, http.StatusOK, brandForm{}, "")
}

func (a *Admin) renderSettings(w http.ResponseWriter, r *http.Request, status int, failed brandForm, errMsg string) {
	brands, err := a.store.ListBrands(r.Context())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	v := settingsView{base: a.base(r, "Settings"), Brands: brands, Forms: map[string]brandForm{"": {}}, PublicURL: a.publicURL}
	for _, b := range brands {
		v.Forms[b.ID] = brandFormFrom(b)
	}
	if errMsg != "" {
		v.Error = errMsg
		v.Forms[failed.ID] = failed
		v.OpenDialog = "brand-dialog-" + failed.ID
		if failed.ID == "" {
			v.OpenDialog = "brand-dialog-new"
		}
	}
	a.render(w, status, "settings", v)
}

const maxLogo = 2 << 20

var logoTypes = map[string]bool{"image/png": true, "image/jpeg": true, "image/webp": true, "image/svg+xml": true}

// saveBrand creates (no {brand} in the path) or updates a profile, including its logo.
func (a *Admin) saveBrand(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxLogo+(1<<20))
	form := brandForm{ID: r.PathValue("brand")}
	fail := func(msg string) { a.renderSettings(w, r, http.StatusUnprocessableEntity, form, msg) }
	if err := r.ParseMultipartForm(maxLogo); err != nil {
		fail("The logo must be 2 MB or smaller.")
		return
	}
	defer r.MultipartForm.RemoveAll()
	form.Name, form.Email, form.Phone = r.FormValue("name"), r.FormValue("email"), r.FormValue("phone")
	form.Website, form.Address = r.FormValue("website"), r.FormValue("address")
	in := store.BrandInput{Name: form.Name, Email: optional(form.Email), Phone: optional(form.Phone),
		Website: optional(form.Website), Address: optional(form.Address)}

	// Read and check the logos before saving anything.
	readLogo := func(field string) ([]byte, string, bool) {
		src, fh, err := r.FormFile(field)
		if err != nil {
			return nil, "", true // none uploaded
		}
		defer src.Close()
		data, err := io.ReadAll(io.LimitReader(src, maxLogo+1))
		if err != nil || len(data) > maxLogo {
			fail("Logos must be 2 MB or smaller.")
			return nil, "", false
		}
		ctype := sniff(fh.Filename, data)
		if !logoTypes[ctype] {
			fail(fmt.Sprintf("Use a PNG, JPEG, WebP or SVG logo (that file looks like %s).", ctype))
			return nil, "", false
		}
		return data, ctype, true
	}
	logo, logoType, ok := readLogo("logo")
	if !ok {
		return
	}
	darkLogo, darkType, ok := readLogo("logo_dark")
	if !ok {
		return
	}

	var err error
	if form.ID == "" {
		var b store.Brand
		b, err = a.store.CreateBrand(r.Context(), in)
		form.ID = b.ID
	} else {
		err = a.store.UpdateBrand(r.Context(), form.ID, in)
	}
	if msg, ok := inputMessage(err); ok {
		if r.PathValue("brand") == "" {
			form.ID = ""
		}
		fail(msg)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}

	switch {
	case logo != nil:
		key := files.NewKey("branding/" + form.ID)
		if err := a.files.Put(r.Context(), key, bytes.NewReader(logo)); err != nil {
			a.fail(w, r, err)
			return
		}
		// Old logo files are kept: invoices issued with them still show them.
		if _, err := a.store.SetBrandLogo(r.Context(), form.ID, key, logoType, strconv.FormatInt(time.Now().UnixNano(), 36)); err != nil {
			_ = a.files.Delete(r.Context(), key)
			a.fail(w, r, err)
			return
		}
	case r.FormValue("remove_logo") != "":
		if _, err := a.store.SetBrandLogo(r.Context(), form.ID, "", "", ""); err != nil {
			a.fail(w, r, err)
			return
		}
	}
	switch {
	case darkLogo != nil:
		key := files.NewKey("branding/" + form.ID)
		if err := a.files.Put(r.Context(), key, bytes.NewReader(darkLogo)); err != nil {
			a.fail(w, r, err)
			return
		}
		if err := a.store.SetBrandDarkLogo(r.Context(), form.ID, key, darkType); err != nil {
			a.fail(w, r, err)
			return
		}
	case r.FormValue("remove_logo_dark") != "":
		if err := a.store.SetBrandDarkLogo(r.Context(), form.ID, "", ""); err != nil {
			a.fail(w, r, err)
			return
		}
	}
	redirect(w, r, "/admin/settings", "brand-saved")
}

func (a *Admin) makeDefaultBrand(w http.ResponseWriter, r *http.Request) {
	if err := a.store.SetDefaultBrand(r.Context(), r.PathValue("brand")); err != nil {
		a.fail(w, r, err)
		return
	}
	redirect(w, r, "/admin/settings", "brand-default")
}

func (a *Admin) deleteBrand(w http.ResponseWriter, r *http.Request) {
	_, err := a.store.DeleteBrand(r.Context(), r.PathValue("brand"))
	if msg, ok := inputMessage(err); ok {
		brands, lerr := a.store.ListBrands(r.Context())
		if lerr != nil {
			a.fail(w, r, lerr)
			return
		}
		v := settingsView{base: a.base(r, "Settings"), Brands: brands, Forms: map[string]brandForm{"": {}}, PublicURL: a.publicURL}
		for _, b := range brands {
			v.Forms[b.ID] = brandFormFrom(b)
		}
		v.Error = msg
		a.render(w, http.StatusConflict, "settings", v)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	redirect(w, r, "/admin/settings", "brand-deleted")
}

// brandOptions lists profiles for "From" pickers.
func (a *Admin) brandOptions(r *http.Request) []store.Brand {
	brands, err := a.store.ListBrands(r.Context())
	if err != nil {
		slog.Error("list brands", "err", err)
	}
	return brands
}

func joinNonEmpty(sep string, parts ...*string) string {
	var out []string
	for _, p := range parts {
		if p != nil && *p != "" {
			out = append(out, *p)
		}
	}
	return strings.Join(out, sep)
}
