package order

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/yy169/paylink/internal/paygw"
)

const testSecret = "whsec_unit"

// payEnv wires an order server to an in-process pay-gw whose webhooks go back
// to the order server.
func payEnv(t *testing.T) (*Store, http.Handler, *paygw.Gateway) {
	t.Helper()
	st, _ := newTestServer(t)
	var orderH http.Handler
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { orderH.ServeHTTP(w, r) }))
	t.Cleanup(hook.Close)
	g := paygw.New(paygw.Config{APIKey: "sk_unit", WebhookSecret: testSecret, CallbackURL: hook.URL + "/webhooks/paylink"})
	gw := httptest.NewServer(g.Handler())
	t.Cleanup(gw.Close)
	orderH = NewServer(st, Config{GatewayURL: gw.URL, APIKey: "sk_unit", WebhookSecret: testSecret}).Handler()
	return st, orderH, g
}

func eventTypes(st *Store, id string) string {
	evs, _ := st.Events(id)
	var out []string
	for _, e := range evs {
		out = append(out, e.Type)
	}
	return strings.Join(out, ",")
}

func TestPayThenWebhookMarksPaid(t *testing.T) {
	st, h, g := payEnv(t)
	code, m := doReq(h, "POST", "/orders/ord-000007/pay", "")
	if code != 200 || m["status"] != StatusPaying || m["payment_id"] == "" {
		t.Fatalf("pay: %d %v", code, m)
	}
	pid := m["payment_id"].(string)
	if code, m2 := doReq(h, "POST", "/orders/ord-000007/pay", ""); code != 200 || m2["payment_id"] != pid {
		t.Fatalf("repeat pay: %d %v", code, m2)
	}
	_, d, err := g.Settle(pid, paygw.StatusSucceeded)
	if err != nil || d.StatusCode != 200 {
		t.Fatalf("settle: %+v %v", d, err)
	}
	o, _ := st.Get("ord-000007")
	if o.Status != StatusPaid {
		t.Fatalf("status = %s", o.Status)
	}
	if got := eventTypes(st, "ord-000007"); got != "created,payment_started,paid" {
		t.Fatalf("events = %s", got)
	}
}

func TestPayRules(t *testing.T) {
	_, h, _ := payEnv(t)
	if code, _ := doReq(h, "POST", "/orders/nope/pay", ""); code != 404 {
		t.Fatalf("missing: %d", code)
	}
	if code, m := doReq(h, "POST", "/orders/ord-000008/pay", ""); code != 409 || m["error"].(map[string]any)["code"] != "ORDER_NOT_PAYABLE" {
		t.Fatalf("cancelled: %d %v", code, m)
	}
	doReq(h, "POST", "/orders/ord-000007/pay", "")
	if code, _ := doReq(h, "POST", "/orders/ord-000007/cancel", ""); code != 409 {
		t.Fatalf("cancel paying: %d", code)
	}
}

func TestGatewayDownIs502AndOrderUntouched(t *testing.T) {
	st, _ := newTestServer(t)
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer dead.Close()
	h := NewServer(st, Config{GatewayURL: dead.URL, APIKey: "k", WebhookSecret: testSecret}).Handler()
	if code, m := doReq(h, "POST", "/orders/ord-000007/pay", ""); code != 502 || m["error"].(map[string]any)["code"] != "GATEWAY_ERROR" {
		t.Fatalf("pay: %d %v", code, m)
	}
	if o, _ := st.Get("ord-000007"); o.Status != StatusPending || o.PaymentID != "" {
		t.Fatalf("order changed: %+v", o)
	}
}

func signedWebhook(t *testing.T, h http.Handler, body string, ts int64) (int, string) {
	t.Helper()
	req := httptest.NewRequest("POST", "/webhooks/paylink", strings.NewReader(body))
	req.Header.Set("Paylink-Signature", paygw.Sign(testSecret, ts, []byte(body)))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var m map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &m)
	code, _ := m["error"].(map[string]any)
	c, _ := code["code"].(string)
	return rec.Code, c
}

func TestWebhookRules(t *testing.T) {
	st, h, _ := payEnv(t)
	_, m := doReq(h, "POST", "/orders/ord-000007/pay", "")
	pid := m["payment_id"].(string)
	ev := func(typ string, amount int64, cur string) string {
		return fmt.Sprintf(`{"id":"evt_x","type":%q,"data":{"payment_intent":{"id":%q,"amount":%d,"currency":%q,"reference":"ord-000007"}}}`, typ, pid, amount, cur)
	}
	now := time.Now().Unix()
	if code, c := signedWebhook(t, h, ev("payment.succeeded", 100, "cny"), now-301); code != 401 || c != "STALE_TIMESTAMP" {
		t.Fatalf("stale: %d %s", code, c)
	}
	if code, c := signedWebhook(t, h, ev("payment.succeeded", 101, "cny"), now); code != 409 || c != "PAYMENT_MISMATCH" {
		t.Fatalf("mismatch: %d %s", code, c)
	}
	if code, _ := signedWebhook(t, h, ev("payment.succeeded", 100, "CNY"), now); code != 200 {
		t.Fatalf("ok: %d", code)
	}
	if code, _ := signedWebhook(t, h, ev("payment.failed", 100, "cny"), now); code != 200 {
		t.Fatalf("late failed: %d", code)
	}
	if o, _ := st.Get("ord-000007"); o.Status != StatusPaid {
		t.Fatalf("paid order was downgraded to %s", o.Status)
	}
	if got := eventTypes(st, "ord-000007"); got != "created,payment_started,paid" {
		t.Fatalf("events = %s", got)
	}
	req := httptest.NewRequest("POST", "/webhooks/paylink", strings.NewReader(ev("payment.succeeded", 100, "cny")))
	req.Header.Set("Paylink-Signature", fmt.Sprintf("t=%d,v1=%s", now, strings.Repeat("ab", 32)))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Fatalf("forged: %d", rec.Code)
	}
}

func TestVerifySignaturePrecedence(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	body := []byte(`{"id":"e"}`)
	if c := VerifySignature("s", paygw.Sign("s", now.Unix()-1000, body), body, now); c != "STALE_TIMESTAMP" {
		t.Fatalf("stale: %q", c)
	}
	if c := VerifySignature("s", paygw.Sign("other", now.Unix()-1000, body), body, now); c != "INVALID_SIGNATURE" {
		t.Fatalf("bad+stale: %q", c)
	}
	for _, h := range []string{"", "t=abc,v1=00", "v1=" + strings.Repeat("0", 64), fmt.Sprintf("t=%d", now.Unix())} {
		if c := VerifySignature("s", h, body, now); c != "INVALID_SIGNATURE" {
			t.Fatalf("%q: %q", h, c)
		}
	}
}
