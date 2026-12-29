package order

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newTestServer(t *testing.T) (*Store, http.Handler) {
	t.Helper()
	st := NewStore()
	seed := filepath.Join(t.TempDir(), "orders.json")
	os.WriteFile(seed, []byte(`{"orders":[
	 {"id":"ord-000007","customer_id":"c-seed","items":[{"sku":"A","qty":1,"unit_price_cents":100}],"amount_cents":100,"currency":"CNY","status":"pending"},
	 {"id":"ord-000008","customer_id":"c-seed","items":[{"sku":"B","qty":1,"unit_price_cents":200}],"amount_cents":200,"currency":"USD","status":"cancelled"}]}`), 0o644)
	if err := st.Load(seed); err != nil {
		t.Fatal(err)
	}
	return st, NewServer(st, Config{}).Handler()
}

func doReq(h http.Handler, method, path, body string) (int, map[string]any) {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var m map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &m)
	return rec.Code, m
}

func TestCreateComputesTotalAndContinuesIDs(t *testing.T) {
	_, h := newTestServer(t)
	code, m := doReq(h, "POST", "/orders", `{"customer_id":" c1 ","currency":"CNY","items":[{"sku":"A","qty":2,"unit_price_cents":150},{"sku":"B","qty":1,"unit_price_cents":99}]}`)
	if code != 201 || m["amount_cents"].(float64) != 399 || m["status"] != StatusPending || m["customer_id"] != "c1" {
		t.Fatalf("create: %d %v", code, m)
	}
	if m["id"] != "ord-000009" {
		t.Fatalf("id = %v, want ord-000009 (after the highest seed id)", m["id"])
	}
	if _, has := m["payment_id"]; has {
		t.Fatalf("new order must not carry payment_id: %v", m)
	}
}

func TestCreateValidation(t *testing.T) {
	_, h := newTestServer(t)
	for _, body := range []string{
		``, `[]`, `{"customer_id":"c","currency":"CNY","items":[{"sku":"A","qty":1,"unit_price_cents":1}]} {}`,
		`{"customer_id":"","currency":"CNY","items":[{"sku":"A","qty":1,"unit_price_cents":1}]}`,
		`{"customer_id":"c","currency":"cny","items":[{"sku":"A","qty":1,"unit_price_cents":1}]}`,
		`{"customer_id":"c","currency":"CNY","items":[]}`,
		`{"customer_id":"c","currency":"CNY","items":[{"sku":"A","qty":0,"unit_price_cents":1}]}`,
		`{"customer_id":"c","currency":"CNY","items":[{"sku":"A","qty":1,"unit_price_cents":0}]}`,
		`{"customer_id":"c","currency":"CNY","items":[{"sku":"A","qty":1,"unit_price_cents":1}],"coupon":"X"}`,
	} {
		if code, m := doReq(h, "POST", "/orders", body); code != 400 || m["error"].(map[string]any)["code"] != "VALIDATION_ERROR" {
			t.Errorf("%s: %d %v", body, code, m)
		}
	}
}

func TestCancelRules(t *testing.T) {
	st, h := newTestServer(t)
	if code, m := doReq(h, "POST", "/orders/ord-000007/cancel", ""); code != 200 || m["status"] != StatusCancelled {
		t.Fatalf("cancel pending: %d %v", code, m)
	}
	if code, _ := doReq(h, "POST", "/orders/ord-000007/cancel", ""); code != 200 {
		t.Fatalf("repeat cancel: %d", code)
	}
	evs, _ := st.Events("ord-000007")
	if len(evs) != 2 || evs[1].Type != "cancelled" {
		t.Fatalf("events = %v", evs)
	}
	if code, _ := doReq(h, "POST", "/orders/nope/cancel", ""); code != 404 {
		t.Fatalf("missing: %d", code)
	}
	// An order that is no longer pending cannot be cancelled.
	o := st.Create("c2", "EUR", []Item{{SKU: "Z", Qty: 1, UnitPriceCents: 10}})
	st.mu.Lock()
	st.orders[o.ID].Status = StatusPaid
	st.mu.Unlock()
	if code, m := doReq(h, "POST", "/orders/"+o.ID+"/cancel", ""); code != 409 || m["error"].(map[string]any)["code"] != "ORDER_NOT_CANCELLABLE" {
		t.Fatalf("cancel paid: %d %v", code, m)
	}
}

func TestListAndEvents(t *testing.T) {
	_, h := newTestServer(t)
	code, m := doReq(h, "GET", "/orders?customer_id=c-seed", "")
	if code != 200 || len(m["orders"].([]any)) != 2 {
		t.Fatalf("list: %d %v", code, m)
	}
	if code, _ := doReq(h, "GET", "/orders", ""); code != 400 {
		t.Fatalf("list without customer: %d", code)
	}
	code, m = doReq(h, "GET", "/orders/ord-000008/events", "")
	if code != 200 || len(m["events"].([]any)) != 2 {
		t.Fatalf("events: %d %v", code, m)
	}
}
