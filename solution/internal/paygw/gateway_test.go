package paygw

import (
	"bytes"
	"crypto/hmac"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func newGW(t *testing.T, cfg Config) (*Gateway, *httptest.Server) {
	t.Helper()
	cfg.APIKey = "sk_test_unit"
	g := New(cfg)
	srv := httptest.NewServer(g.Handler())
	t.Cleanup(srv.Close)
	return g, srv
}

func post(t *testing.T, url, key, body string) (*http.Response, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer sk_test_unit")
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var m map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&m)
	return resp, m
}

func TestCreateReplayAndConflict(t *testing.T) {
	_, srv := newGW(t, Config{})
	u := srv.URL + "/v1/payment_intents"
	body := `{"amount":1299,"currency":"cny","reference":"ord-1"}`
	r1, m1 := post(t, u, "k1", body)
	if r1.StatusCode != 201 || m1["status"] != StatusProcessing {
		t.Fatalf("create: %d %v", r1.StatusCode, m1)
	}
	r2, m2 := post(t, u, "k1", body)
	if r2.StatusCode != 200 || m2["id"] != m1["id"] || r2.Header.Get("Idempotent-Replayed") != "true" {
		t.Fatalf("replay: %d %v", r2.StatusCode, m2)
	}
	r3, _ := post(t, u, "k1", `{"amount":1300,"currency":"cny","reference":"ord-1"}`)
	if r3.StatusCode != 422 {
		t.Fatalf("conflict: %d", r3.StatusCode)
	}
	r4, m4 := post(t, u, "k2", body)
	if r4.StatusCode != 201 || m4["id"] == m1["id"] {
		t.Fatalf("new key must create a new intent: %d %v", r4.StatusCode, m4)
	}
}

func TestCreateValidation(t *testing.T) {
	_, srv := newGW(t, Config{})
	u := srv.URL + "/v1/payment_intents"
	cases := map[string]string{
		"no key":         "",
		"upper currency": `{"amount":100,"currency":"CNY","reference":"r"}`,
		"zero amount":    `{"amount":0,"currency":"cny","reference":"r"}`,
		"no reference":   `{"amount":100,"currency":"cny"}`,
		"unknown field":  `{"amount":100,"currency":"cny","reference":"r","x":1}`,
	}
	for name, body := range cases {
		key := "key-" + name
		if name == "no key" {
			key, body = "", `{"amount":100,"currency":"cny","reference":"r"}`
		}
		if r, _ := post(t, u, key, body); r.StatusCode != 400 {
			t.Errorf("%s: want 400, got %d", name, r.StatusCode)
		}
	}
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/payment_intents?reference=r", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("no API key: want 401, got %d", resp.StatusCode)
	}
}

func TestInProgressKeyIsRejected(t *testing.T) {
	_, srv := newGW(t, Config{Latency: 200 * time.Millisecond})
	u := srv.URL + "/v1/payment_intents"
	body := `{"amount":500,"currency":"usd","reference":"ord-2"}`
	var wg sync.WaitGroup
	codes := make([]int, 2)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i == 1 {
				time.Sleep(50 * time.Millisecond)
			}
			req, _ := http.NewRequest(http.MethodPost, u, strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer sk_test_unit")
			req.Header.Set("Idempotency-Key", "same")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Error(err)
				return
			}
			resp.Body.Close()
			codes[i] = resp.StatusCode
		}(i)
	}
	wg.Wait()
	if codes[0] != 201 || codes[1] != 409 {
		t.Fatalf("codes = %v, want [201 409]", codes)
	}
}

func TestSettleSendsSignedWebhook(t *testing.T) {
	var got struct {
		sig  string
		body []byte
	}
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.sig = r.Header.Get(SignatureHeader)
		got.body, _ = io.ReadAll(r.Body)
		w.WriteHeader(204)
	}))
	defer hook.Close()
	g, srv := newGW(t, Config{WebhookSecret: "whsec_unit", CallbackURL: hook.URL})
	_, m := post(t, srv.URL+"/v1/payment_intents", "k", `{"amount":4200,"currency":"eur","reference":"ord-3"}`)
	id := m["id"].(string)
	in, d, err := g.Settle(id, StatusSucceeded)
	if err != nil || in.Status != StatusSucceeded || !d.Attempted || d.StatusCode != 204 {
		t.Fatalf("settle: %v %+v %v", in, d, err)
	}
	if _, _, err := g.Settle(id, StatusFailed); err != ErrFinal {
		t.Fatalf("second settle: %v", err)
	}
	// Verify the signature the way a receiver would.
	var ts int64
	var mac []byte
	for _, part := range strings.Split(got.sig, ",") {
		k, v, _ := strings.Cut(part, "=")
		switch k {
		case "t":
			ts, _ = strconv.ParseInt(v, 10, 64)
		case "v1":
			mac, _ = hex.DecodeString(v)
		}
	}
	if !hmac.Equal(mac, MAC("whsec_unit", ts, got.body)) {
		t.Fatalf("bad signature %q", got.sig)
	}
	var ev Event
	if err := json.Unmarshal(got.body, &ev); err != nil || ev.Type != "payment.succeeded" || ev.Data.PaymentIntent.ID != id || ev.Data.PaymentIntent.Amount != 4200 {
		t.Fatalf("event: %+v %v", ev, err)
	}
	if !bytes.HasPrefix([]byte(got.sig), []byte("t=")) {
		t.Fatalf("header format: %q", got.sig)
	}
}
