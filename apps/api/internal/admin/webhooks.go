package admin

import (
	"bytes"
	"encoding/json"
	"net/http"

	"github.com/bbangasser/ledger/apps/api/internal/store"
	"github.com/bbangasser/ledger/apps/api/internal/webhook"
)

func (a *Admin) registerWebhooks(m *http.ServeMux) {
	m.Handle("GET /admin/webhooks", a.authed(a.listDeliveries))
	m.Handle("GET /admin/webhooks/{delivery}", a.authed(a.showDelivery))
	m.Handle("POST /admin/webhooks/{delivery}/retry", a.authed(a.retryDelivery))
	m.Handle("POST /admin/apps/{app}/webhook-test", a.authed(a.sendTestWebhook))
}

type deliveriesView struct {
	base
	Deliveries   []store.Delivery
	HasMore      bool
	NextAfter    string
	Apps         []store.AppSummary
	FilterApp    string
	FilterStatus string
}

func (a *Admin) listDeliveries(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	v := deliveriesView{base: a.base(r, "Webhooks"), FilterApp: q.Get("app"), FilterStatus: q.Get("status")}
	var err error
	v.Deliveries, v.HasMore, err = a.store.ListDeliveries(r.Context(), store.DeliveryFilter{
		AppID: v.FilterApp, Status: v.FilterStatus, StartingAfter: q.Get("after"), Limit: 50,
	})
	if msg, ok := inputMessage(err); ok {
		v.Error, err = msg, nil
	}
	if err == nil {
		v.Apps, err = a.store.ListApps(r.Context())
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if v.HasMore {
		v.NextAfter = v.Deliveries[len(v.Deliveries)-1].ID
	}
	a.render(w, http.StatusOK, "webhooks", v)
}

type deliveryView struct {
	base
	Delivery store.Delivery
	Body     string
}

func (a *Admin) showDelivery(w http.ResponseWriter, r *http.Request) {
	d, err := a.store.GetDelivery(r.Context(), r.PathValue("delivery"))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	v := deliveryView{base: a.base(r, d.Type), Delivery: d}
	if body, err := webhook.Body(d); err == nil {
		var buf bytes.Buffer
		if json.Indent(&buf, body, "", "  ") == nil {
			v.Body = buf.String()
		}
	}
	a.render(w, http.StatusOK, "webhook", v)
}

func (a *Admin) retryDelivery(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("delivery")
	if err := a.store.RetryDelivery(r.Context(), id); err != nil {
		a.fail(w, r, err)
		return
	}
	redirect(w, r, "/admin/webhooks/"+id, "webhook-retry")
}

func (a *Admin) sendTestWebhook(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("app")
	err := a.store.EnqueueTest(r.Context(), id)
	if msg, ok := inputMessage(err); ok {
		v, err := a.loadAppView(r)
		if err != nil {
			a.fail(w, r, err)
			return
		}
		v.Tab, v.Error = "webhooks", msg
		a.render(w, http.StatusConflict, "app", v)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	http.Redirect(w, r, "/admin/webhooks?app="+id+"&ok=webhook-test", http.StatusSeeOther)
}
