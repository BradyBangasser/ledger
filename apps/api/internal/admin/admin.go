// Package admin serves the password-protected admin UI at /admin.
package admin

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/bbangasser/ledger/apps/api/internal/apikey"
	"github.com/bbangasser/ledger/apps/api/internal/files"
	ledgermail "github.com/bbangasser/ledger/apps/api/internal/mail"
	"github.com/bbangasser/ledger/apps/api/internal/store"
	"github.com/bbangasser/ledger/apps/api/internal/ui"
)

//go:embed templates/*.html
var templateFS embed.FS

type Config struct {
	// Password protects the UI. When empty the UI is disabled.
	Password string
	// SessionKey signs session cookies.
	SessionKey []byte
	// SecureCookies sets the Secure flag; enable when served over HTTPS.
	SecureCookies bool
	BusinessName  string
	BusinessEmail string
	// PublicURL is used to build pay links.
	PublicURL string
	// Files stores uploaded client files and the logo.
	Files files.Store
	// Mailer sends invoice emails from MailFrom. Nil turns sending off.
	Mailer   ledgermail.Sender
	MailFrom string
}

type Admin struct {
	store         *store.Store
	passwordHash  [32]byte
	enabled       bool
	sessions      *sessions
	pages         map[string]*template.Template
	businessName  string
	businessEmail string
	publicURL     string
	files         files.Store
	mailer        ledgermail.Sender
	mailFrom      string
	now           func() time.Time
	failDelay     time.Duration
}

func New(st *store.Store, cfg Config) (*Admin, error) {
	a := &Admin{
		store:         st,
		passwordHash:  sha256.Sum256([]byte(cfg.Password)),
		enabled:       cfg.Password != "",
		sessions:      &sessions{key: cfg.SessionKey, ttl: 12 * time.Hour, secure: cfg.SecureCookies, now: time.Now},
		pages:         map[string]*template.Template{},
		businessName:  cfg.BusinessName,
		businessEmail: cfg.BusinessEmail,
		files:         cfg.Files,
		mailer:        cfg.Mailer,
		mailFrom:      cfg.MailFrom,
		publicURL:     strings.TrimRight(cfg.PublicURL, "/"),
		now:           time.Now,
		failDelay:     time.Second,
	}
	funcs := ui.Funcs()
	funcs["ts"] = func(t time.Time) string { return t.UTC().Format("Jan 2, 2006 15:04") }
	funcs["tsp"] = func(t *time.Time) string {
		if t == nil {
			return "—"
		}
		return t.UTC().Format("Jan 2, 2006 15:04")
	}
	funcs["ago"] = func(v any) string {
		switch t := v.(type) {
		case time.Time:
			return ago(a.now(), &t)
		case *time.Time:
			return ago(a.now(), t)
		}
		return ""
	}
	funcs["has"] = func(list []string, s string) bool { return slices.Contains(list, s) }
	funcs["initials"] = initials
	funcs["contact"] = func(b store.Brand) string {
		if c := joinNonEmpty(" · ", b.Email, b.Phone, b.Website); c != "" {
			return c
		}
		return "No contact details"
	}
	funcs["inc"] = func(n int) int { return n + 1 }
	funcs["bytes"] = humanBytes
	for _, name := range []string{"login", "overview", "apps", "app", "key_created", "key_edit", "error",
		"clients", "client", "invoices", "invoice_new", "invoice", "webhooks", "webhook", "settings", "activity"} {
		t, err := template.New(name).Funcs(funcs).ParseFS(templateFS, "templates/layout.html", "templates/"+name+".html")
		if err == nil {
			t, err = t.ParseFS(ui.Templates, "templates/*.html")
		}
		if err != nil {
			return nil, fmt.Errorf("parse %s template: %w", name, err)
		}
		a.pages[name] = t
	}
	return a, nil
}

func (a *Admin) Register(mux *http.ServeMux) {
	mux.Handle("GET /admin", http.RedirectHandler("/admin/", http.StatusMovedPermanently))
	if !a.enabled {
		mux.HandleFunc("/admin/", func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "Admin UI is disabled. Set ADMIN_PASSWORD to enable it.", http.StatusServiceUnavailable)
		})
		return
	}

	m := http.NewServeMux()
	m.HandleFunc("GET /admin/login", a.loginPage)
	m.HandleFunc("POST /admin/login", a.login)
	m.HandleFunc("POST /admin/logout", a.logout)
	m.Handle("GET /admin/{$}", a.authed(a.overview))
	m.Handle("GET /admin/apps", a.authed(a.listApps))
	m.Handle("POST /admin/apps", a.authed(a.createApp))
	m.Handle("GET /admin/apps/{app}", a.authed(a.showApp))
	m.Handle("POST /admin/apps/{app}", a.authed(a.updateApp))
	m.Handle("POST /admin/apps/{app}/disable", a.authed(a.setDisabled(true)))
	m.Handle("POST /admin/apps/{app}/enable", a.authed(a.setDisabled(false)))
	m.Handle("POST /admin/apps/{app}/webhook-secret", a.authed(a.rotateSecret))
	m.Handle("POST /admin/apps/{app}/keys", a.authed(a.createKey))
	m.Handle("GET /admin/apps/{app}/keys/{key}", a.authed(a.editKeyPage))
	m.Handle("POST /admin/apps/{app}/keys/{key}", a.authed(a.updateKey))
	m.Handle("POST /admin/apps/{app}/keys/{key}/revoke", a.authed(a.revokeKey))
	a.registerBilling(m)
	a.registerWebhooks(m)
	a.registerSettings(m)
	a.registerActivity(m)

	// Reject cross-site form posts (CSRF) and keep secrets out of caches.
	protected := http.NewCrossOriginProtection().Handler(m)
	mux.Handle("/admin/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "same-origin")
		protected.ServeHTTP(w, r)
	}))
}

func (a *Admin) authed(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !a.sessions.valid(r) {
			if r.Method == http.MethodGet {
				http.Redirect(w, r, "/admin/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
			} else {
				http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
			}
			return
		}
		h(w, r.WithContext(store.WithActor(r.Context(), store.ActorAdmin)))
	})
}

// ---- views ----

type base struct {
	Title          string
	BusinessName   string
	LoggedIn       bool
	Path           string // for highlighting the current section
	FailedWebhooks int    // shown as a badge in the sidebar
	Flash          string
	Error          string
	Now            time.Time
	Scopes         []apikey.Scope
}

func (a *Admin) base(r *http.Request, title string) base {
	b := base{
		Title:        title,
		BusinessName: a.businessName,
		LoggedIn:     a.sessions.valid(r),
		Path:         r.URL.Path,
		Flash:        flashes[r.URL.Query().Get("ok")],
		Now:          a.now(),
		Scopes:       apikey.Scopes,
	}
	if b.LoggedIn {
		b.FailedWebhooks, _ = a.store.FailedDeliveryTotal(r.Context())
	}
	return b
}

// ago describes how long before now t was, e.g. "3 days ago".
func ago(now time.Time, t *time.Time) string {
	if t == nil {
		return "never"
	}
	d := now.Sub(*t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return plural(int(d.Minutes()), "minute") + " ago"
	case d < 24*time.Hour:
		return plural(int(d.Hours()), "hour") + " ago"
	case d < 60*24*time.Hour:
		return plural(int(d.Hours()/24), "day") + " ago"
	}
	return t.UTC().Format("Jan 2, 2006")
}

func plural(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", n, unit)
}

var flashes = map[string]string{
	"app-created": "App created. Create an API key to connect it.",
	"saved":       "Settings saved.",
	"rotated":     "Webhook secret rotated. Give the app its new secret.",
	"disabled":    "App disabled. All of its keys are rejected until you re-enable it.",
	"enabled":     "App enabled.",
	"key-saved":   "Key updated.",
	"key-revoked": "Key revoked.",

	"client-created":   "Client created.",
	"invoice-created":  "Invoice created. Copy the link or email it to the client.",
	"payment-recorded": "Payment recorded.",
	"invoice-voided":   "Invoice voided.",
	"webhook-retry":    "Queued. The worker will send it within a few seconds.",
	"webhook-test":     "Test event queued. It will appear below once sent.",
	"client-saved":     "Client updated.",
	"relation-added":   "Relationship added.",
	"relation-removed": "Relationship removed.",
	"files-uploaded":   "Uploaded.",
	"file-deleted":     "File deleted.",
	"invoice-saved":    "Invoice updated.",
	"credit-applied":   "Credit applied.",
	"email-sent":       "Email sent.",
	"brand-saved":      "Profile saved.",
	"brand-default":    "Default profile updated.",
	"brand-deleted":    "Profile deleted.",
}

func (a *Admin) render(w http.ResponseWriter, status int, name string, data any) {
	var buf bytes.Buffer
	if err := a.pages[name].ExecuteTemplate(&buf, "layout", data); err != nil {
		slog.Error("render admin page", "page", name, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}

func (a *Admin) fail(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, store.ErrNotFound) {
		b := a.base(r, "Not found")
		b.Error = "That page doesn't exist, or the app or key was deleted."
		a.render(w, http.StatusNotFound, "error", b)
		return
	}
	slog.Error("admin request", "path", r.URL.Path, "err", err)
	b := a.base(r, "Error")
	b.Error = "Something went wrong. Check the server logs."
	a.render(w, http.StatusInternalServerError, "error", b)
}

func redirect(w http.ResponseWriter, r *http.Request, path, flash string) {
	if flash != "" {
		if strings.Contains(path, "?") {
			path += "&ok=" + flash
		} else {
			path += "?ok=" + flash
		}
	}
	http.Redirect(w, r, path, http.StatusSeeOther)
}

// ---- login ----

type loginView struct {
	base
	Next string
}

func (a *Admin) loginPage(w http.ResponseWriter, r *http.Request) {
	next := safeNext(r.URL.Query().Get("next"))
	if a.sessions.valid(r) {
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	a.render(w, http.StatusOK, "login", loginView{a.base(r, "Sign in"), next})
}

func (a *Admin) login(w http.ResponseWriter, r *http.Request) {
	next := safeNext(r.PostFormValue("next"))
	got := sha256.Sum256([]byte(r.PostFormValue("password")))
	if subtle.ConstantTimeCompare(got[:], a.passwordHash[:]) != 1 {
		_ = a.store.Log(store.WithActor(r.Context(), store.Actor{Kind: "system", Name: clientIP(r)}), "admin.login_failed", "Failed admin sign-in from "+clientIP(r))
		time.Sleep(a.failDelay) // slow down guessing
		v := loginView{a.base(r, "Sign in"), next}
		v.Error = "Wrong password."
		a.render(w, http.StatusUnauthorized, "login", v)
		return
	}
	a.sessions.issue(w)
	_ = a.store.Log(store.WithActor(r.Context(), store.ActorAdmin), "admin.login", "Signed in from "+clientIP(r))
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (a *Admin) logout(w http.ResponseWriter, r *http.Request) {
	a.sessions.clear(w)
	http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
}

// safeNext only allows redirects back into the admin UI.
func safeNext(next string) string {
	if strings.HasPrefix(next, "/admin/") && !strings.HasPrefix(next, "//") && !strings.Contains(next, `\`) {
		return next
	}
	return "/admin/"
}

// ---- apps ----

type appForm struct {
	Name       string
	WebhookURL string
	BrandID    string
}

func parseAppForm(r *http.Request) (appForm, store.AppInput, error) {
	f := appForm{
		Name:       strings.TrimSpace(r.PostFormValue("name")),
		WebhookURL: strings.TrimSpace(r.PostFormValue("webhook_url")),
		BrandID:    r.PostFormValue("brand"),
	}
	in := store.AppInput{Name: f.Name, BrandID: f.BrandID}
	if f.Name == "" {
		return f, in, errors.New("Name is required.")
	}
	if len(f.Name) > 100 {
		return f, in, errors.New("Name must be 100 characters or fewer.")
	}
	if f.WebhookURL != "" {
		u, err := url.Parse(f.WebhookURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return f, in, errors.New("Webhook URL must be a full http(s):// URL.")
		}
		in.WebhookURL = &f.WebhookURL
	}
	return f, in, nil
}

type appsView struct {
	base
	Brands     []store.Brand
	Apps       []store.AppSummary
	Failed     map[string]int // failed webhook deliveries per app
	Form       appForm
	OpenDialog bool
}

func (a *Admin) listApps(w http.ResponseWriter, r *http.Request) {
	a.renderApps(w, r, http.StatusOK, appForm{}, "")
}

func (a *Admin) renderApps(w http.ResponseWriter, r *http.Request, status int, form appForm, errMsg string) {
	apps, err := a.store.ListApps(r.Context())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	failed, err := a.store.FailedDeliveryCounts(r.Context())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	v := appsView{base: a.base(r, "Apps"), Apps: apps, Failed: failed, Form: form, OpenDialog: errMsg != "", Brands: a.brandOptions(r)}
	v.Error = errMsg
	a.render(w, status, "apps", v)
}

func (a *Admin) createApp(w http.ResponseWriter, r *http.Request) {
	form, in, err := parseAppForm(r)
	if err != nil {
		a.renderApps(w, r, http.StatusUnprocessableEntity, form, err.Error())
		return
	}
	app, err := a.store.CreateApp(r.Context(), in)
	if msg, ok := inputMessage(err); ok {
		a.renderApps(w, r, http.StatusUnprocessableEntity, form, msg)
		return
	}
	if errors.Is(err, store.ErrConflict) {
		a.renderApps(w, r, http.StatusUnprocessableEntity, form, fmt.Sprintf("An app named %q already exists.", in.Name))
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	redirect(w, r, "/admin/apps/"+app.ID, "app-created")
}

type appView struct {
	base
	Tab           string // keys | webhooks | activity | settings
	Events        []store.Event
	MoreEvents    bool
	App           store.App
	Keys          []store.APIKey
	Deliveries    []store.Delivery
	Settings      appForm
	SettingsError string
	KeyForm       keyForm
	KeyError      string
	KeyDialog     bool // reopen the new-key dialog after a validation error
	Brands        []store.Brand
}

func (a *Admin) loadAppView(r *http.Request) (appView, error) {
	id := r.PathValue("app")
	app, err := a.store.GetApp(r.Context(), id)
	if err != nil {
		return appView{}, err
	}
	keys, err := a.store.ListKeys(r.Context(), id)
	if err != nil {
		return appView{}, err
	}
	v := appView{base: a.base(r, app.Name), App: app, Keys: keys, KeyForm: defaultKeyForm()}
	v.Settings = appForm{Name: app.Name, BrandID: app.BrandID}
	v.Brands = a.brandOptions(r)
	if app.WebhookURL != nil {
		v.Settings.WebhookURL = *app.WebhookURL
	}
	switch v.Tab = r.URL.Query().Get("tab"); v.Tab {
	case "webhooks", "settings", "activity":
	default:
		v.Tab = "keys"
	}
	if v.Deliveries, _, err = a.store.ListDeliveries(r.Context(), store.DeliveryFilter{AppID: id, Limit: 8}); err != nil {
		return v, err
	}
	if v.Tab == "activity" {
		v.Events, v.MoreEvents, err = a.store.ListEvents(r.Context(), store.EventFilter{AppID: id, Limit: 50})
	}
	return v, err
}

// AppBrandName is the profile this app's invoices come from.
func (v appView) AppBrandName() string {
	for _, b := range v.Brands {
		if (v.App.BrandID == "" && b.IsDefault) || b.ID == v.App.BrandID {
			if v.App.BrandID == "" {
				return b.Name + " (default)"
			}
			return b.Name
		}
	}
	return "the default profile"
}

func (a *Admin) showApp(w http.ResponseWriter, r *http.Request) {
	v, err := a.loadAppView(r)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.render(w, http.StatusOK, "app", v)
}

func (a *Admin) updateApp(w http.ResponseWriter, r *http.Request) {
	v, err := a.loadAppView(r)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	form, in, err := parseAppForm(r)
	if err == nil {
		err = a.store.UpdateApp(r.Context(), v.App.ID, in)
		if errors.Is(err, store.ErrConflict) {
			err = fmt.Errorf("An app named %q already exists.", in.Name)
		} else if err != nil {
			a.fail(w, r, err)
			return
		}
	}
	if err != nil {
		v.Tab, v.Settings, v.SettingsError = "settings", form, err.Error()
		a.render(w, http.StatusUnprocessableEntity, "app", v)
		return
	}
	redirect(w, r, "/admin/apps/"+v.App.ID+"?tab=settings", "saved")
}

func (a *Admin) setDisabled(disabled bool) http.HandlerFunc {
	flash := map[bool]string{true: "disabled", false: "enabled"}[disabled]
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("app")
		if err := a.store.SetAppDisabled(r.Context(), id, disabled); err != nil {
			a.fail(w, r, err)
			return
		}
		redirect(w, r, "/admin/apps/"+id+"?tab=settings", flash)
	}
}

func (a *Admin) rotateSecret(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("app")
	if err := a.store.RotateWebhookSecret(r.Context(), id); err != nil {
		a.fail(w, r, err)
		return
	}
	redirect(w, r, "/admin/apps/"+id+"?tab=webhooks", "rotated")
}

// ---- keys ----

type keyForm struct {
	Name      string
	Scopes    []string
	Expires   string // never | 7d | 30d | 90d | 365d | date | keep | now
	ExpiresOn string // YYYY-MM-DD, used when Expires == "date"
}

func defaultKeyForm() keyForm { return keyForm{Expires: "90d"} }

func parseKeyForm(r *http.Request) keyForm {
	_ = r.ParseForm()
	return keyForm{
		Name:      strings.TrimSpace(r.PostForm.Get("name")),
		Scopes:    r.PostForm["scopes"],
		Expires:   r.PostForm.Get("expires"),
		ExpiresOn: strings.TrimSpace(r.PostForm.Get("expires_on")),
	}
}

var presetDays = map[string]int{"7d": 7, "30d": 30, "90d": 90, "365d": 365}

// resolve validates the form. current is the key's existing expiry, used by "keep".
func (f keyForm) resolve(now time.Time, current *time.Time) (store.KeyInput, error) {
	in := store.KeyInput{Name: f.Name}
	if f.Name == "" {
		return in, errors.New("Give the key a name, e.g. “boozasser production”.")
	}
	if len(f.Name) > 100 {
		return in, errors.New("Name must be 100 characters or fewer.")
	}
	scopes, err := apikey.Normalize(f.Scopes)
	if err != nil {
		return in, errors.New("Pick at least one scope.")
	}
	in.Scopes = scopes

	switch f.Expires {
	case "never":
	case "keep":
		in.ExpiresAt = current
	case "now":
		in.ExpiresAt = &now
	case "date":
		d, err := time.Parse("2006-01-02", f.ExpiresOn)
		if err != nil {
			return in, errors.New("Pick an expiry date.")
		}
		end := d.Add(24*time.Hour - time.Second) // end of that day, UTC
		if !end.After(now) {
			return in, errors.New("Expiry date must be in the future.")
		}
		in.ExpiresAt = &end
	default:
		days, ok := presetDays[f.Expires]
		if !ok {
			return in, errors.New("Pick when the key expires.")
		}
		t := now.Add(time.Duration(days) * 24 * time.Hour)
		in.ExpiresAt = &t
	}
	return in, nil
}

type keyCreatedView struct {
	base
	App       store.App
	Key       store.APIKey
	Plaintext string
}

func (a *Admin) createKey(w http.ResponseWriter, r *http.Request) {
	v, err := a.loadAppView(r)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	form := parseKeyForm(r)
	in, err := form.resolve(a.now(), nil)
	if err != nil {
		v.Tab, v.KeyForm, v.KeyError, v.KeyDialog = "keys", form, err.Error(), true
		a.render(w, http.StatusUnprocessableEntity, "app", v)
		return
	}
	key, plaintext, err := a.store.CreateKey(r.Context(), v.App.ID, in)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	// Rendered directly (not redirected) so the plaintext never lands in a URL or history.
	a.render(w, http.StatusCreated, "key_created", keyCreatedView{a.base(r, "Key created"), v.App, key, plaintext})
}

type keyEditView struct {
	base
	App  store.App
	Key  store.APIKey
	Form keyForm
}

func (a *Admin) loadKey(r *http.Request) (store.App, store.APIKey, error) {
	app, err := a.store.GetApp(r.Context(), r.PathValue("app"))
	if err != nil {
		return app, store.APIKey{}, err
	}
	key, err := a.store.GetKey(r.Context(), app.ID, r.PathValue("key"))
	return app, key, err
}

func (a *Admin) editKeyPage(w http.ResponseWriter, r *http.Request) {
	app, key, err := a.loadKey(r)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	form := keyForm{Name: key.Name, Scopes: key.Scopes, Expires: "keep"}
	if key.ExpiresAt != nil {
		form.ExpiresOn = key.ExpiresAt.UTC().Format("2006-01-02")
	}
	a.render(w, http.StatusOK, "key_edit", keyEditView{a.base(r, "Edit "+key.Name), app, key, form})
}

func (a *Admin) updateKey(w http.ResponseWriter, r *http.Request) {
	app, key, err := a.loadKey(r)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	form := parseKeyForm(r)
	in, err := form.resolve(a.now(), key.ExpiresAt)
	if err == nil && key.RevokedAt != nil {
		err = errors.New("Revoked keys can't be changed. Create a new key instead.")
	}
	if err != nil {
		v := keyEditView{a.base(r, "Edit "+key.Name), app, key, form}
		v.Error = err.Error()
		a.render(w, http.StatusUnprocessableEntity, "key_edit", v)
		return
	}
	if err := a.store.UpdateKey(r.Context(), app.ID, key.ID, in); err != nil {
		a.fail(w, r, err)
		return
	}
	redirect(w, r, "/admin/apps/"+app.ID, "key-saved")
}

func (a *Admin) revokeKey(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("app")
	if err := a.store.RevokeKey(r.Context(), id, r.PathValue("key")); err != nil {
		a.fail(w, r, err)
		return
	}
	redirect(w, r, "/admin/apps/"+id, "key-revoked")
}

// initials returns up to two letters for an avatar, e.g. "Jordan Alvarez" -> "JA".
func initials(name string) string {
	var out []rune
	for _, w := range strings.Fields(name) {
		for _, r := range w {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				out = append(out, unicode.ToUpper(r))
				break
			}
		}
		if len(out) == 2 {
			break
		}
	}
	if len(out) == 0 {
		return "?"
	}
	return string(out)
}

func humanBytes(n int64) string {
	switch {
	case n < 1<<10:
		return fmt.Sprintf("%d B", n)
	case n < 1<<20:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	}
}

// clientIP is the address the request came from, preferring a proxy's X-Forwarded-For.
func clientIP(r *http.Request) string {
	if f := r.Header.Get("X-Forwarded-For"); f != "" {
		ip, _, _ := strings.Cut(f, ",")
		return strings.TrimSpace(ip)
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
