package admin

import (
	"net/http"
	"net/url"
	"strconv"

	"github.com/bbangasser/ledger/apps/api/internal/store"
)

func (a *Admin) registerActivity(m *http.ServeMux) {
	m.Handle("GET /admin/activity", a.authed(a.activityPage))
}

type activityView struct {
	base
	Events     []store.Event
	HasMore    bool
	NextBefore int64
	Category   string
	ClientID   string
	AppID      string
	InvoiceID  string
}

// FilterURL links to the log with a different category, keeping the other filters.
func (v activityView) FilterURL(category string) string {
	q := url.Values{}
	for k, val := range map[string]string{"category": category, "client": v.ClientID, "app": v.AppID, "invoice": v.InvoiceID} {
		if val != "" {
			q.Set(k, val)
		}
	}
	if len(q) == 0 {
		return "/admin/activity"
	}
	return "/admin/activity?" + q.Encode()
}

func (v activityView) NextURL() string {
	u := v.FilterURL(v.Category)
	sep := "?"
	if len(u) > len("/admin/activity") {
		sep = "&"
	}
	return u + sep + "before=" + strconv.FormatInt(v.NextBefore, 10)
}

func (a *Admin) activityPage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	v := activityView{base: a.base(r, "Activity"), Category: q.Get("category"),
		ClientID: q.Get("client"), AppID: q.Get("app"), InvoiceID: q.Get("invoice")}
	before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
	var err error
	v.Events, v.HasMore, err = a.store.ListEvents(r.Context(), store.EventFilter{
		Category: v.Category, ClientID: v.ClientID, AppID: v.AppID, InvoiceID: v.InvoiceID, Before: before, Limit: 100,
	})
	if msg, ok := inputMessage(err); ok {
		v.Error, err = msg, nil
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if v.HasMore {
		v.NextBefore = v.Events[len(v.Events)-1].ID
	}
	a.render(w, http.StatusOK, "activity", v)
}
