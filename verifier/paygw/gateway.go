// Package paygw is "paylink", a small mock of a third-party payment gateway.
//
// It plays the part of an external provider that order-svc integrates with:
// treat it as a service you do not own. Its HTTP API is documented in
// docs/pay-gw-api.md. In short:
//
//	POST /v1/payment_intents          create an intent (Authorization + Idempotency-Key required)
//	GET  /v1/payment_intents/{id}     read one intent
//	GET  /v1/payment_intents?reference=R   list the intents created for a merchant reference
//	POST /_test/payment_intents/{id}/settle   test control: finish an intent and send its webhook
//
// Webhooks are POSTed to the configured callback URL and signed with
// HMAC-SHA256 over "<unix-timestamp>.<raw body>" (header Paylink-Signature).
package paygw

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Intent statuses.
const (
	StatusProcessing = "processing"
	StatusSucceeded  = "succeeded"
	StatusFailed     = "failed"
)

// SignatureHeader is the header that carries the webhook signature.
const SignatureHeader = "Paylink-Signature"

// Currencies the gateway accepts (lowercase ISO 4217 only).
var Currencies = map[string]bool{"cny": true, "usd": true, "eur": true}

// Config configures a Gateway.
type Config struct {
	APIKey        string        // required bearer token for /v1 endpoints
	WebhookSecret string        // HMAC key for webhook signatures
	CallbackURL   string        // where webhooks are POSTed; empty = no webhooks
	Latency       time.Duration // processing time of POST /v1/payment_intents
	AutoSettle    time.Duration // > 0: intents succeed by themselves after this long
	Client        *http.Client  // webhook client (default: 5 s timeout)
}

// Intent is a payment intent as the gateway returns it.
type Intent struct {
	ID        string `json:"id"`
	Object    string `json:"object"`
	Amount    int64  `json:"amount"`
	Currency  string `json:"currency"`
	Reference string `json:"reference"`
	Status    string `json:"status"`
	Created   int64  `json:"created"`
}

// Event is the body of a webhook.
type Event struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Created int64  `json:"created"`
	Data    struct {
		PaymentIntent Intent `json:"payment_intent"`
	} `json:"data"`
}

// Delivery reports what happened to one webhook delivery.
type Delivery struct {
	Attempted  bool   `json:"attempted"`
	StatusCode int    `json:"status_code"`
	Error      string `json:"error,omitempty"`
}

type idemEntry struct {
	fingerprint string
	intentID    string
	done        bool
}

// Gateway is an in-memory payment gateway.
type Gateway struct {
	cfg     Config
	mu      sync.Mutex
	intents map[string]*Intent
	ids     []string
	keys    map[string]*idemEntry
	seq     int
	evSeq   int
}

// New returns a gateway with no intents.
func New(cfg Config) *Gateway {
	if cfg.Client == nil {
		cfg.Client = &http.Client{Timeout: 5 * time.Second}
	}
	return &Gateway{cfg: cfg, intents: map[string]*Intent{}, keys: map[string]*idemEntry{}}
}

// Sign returns the Paylink-Signature header value for body signed at time t.
func Sign(secret string, t int64, body []byte) string {
	return fmt.Sprintf("t=%d,v1=%s", t, hex.EncodeToString(MAC(secret, t, body)))
}

// MAC is HMAC-SHA256(secret, "<t>.<body>").
func MAC(secret string, t int64, body []byte) []byte {
	m := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(m, "%d.", t)
	m.Write(body)
	return m.Sum(nil)
}

// Handler returns the gateway's HTTP routes.
func (g *Gateway) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "service": "pay-gw"})
	})
	mux.HandleFunc("POST /v1/payment_intents", g.auth(g.create))
	mux.HandleFunc("GET /v1/payment_intents/{id}", g.auth(g.get))
	mux.HandleFunc("GET /v1/payment_intents", g.auth(g.list))
	mux.HandleFunc("POST /_test/payment_intents/{id}/settle", g.settleHandler)
	return mux
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": msg}})
}

func (g *Gateway) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if g.cfg.APIKey == "" || r.Header.Get("Authorization") != "Bearer "+g.cfg.APIKey {
			writeErr(w, http.StatusUnauthorized, "unauthorized", "missing or invalid API key")
			return
		}
		next(w, r)
	}
}

// decodeObject decodes one JSON object with no unknown fields and nothing after it.
func decodeObject(r *http.Request, v any) error {
	b, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return err
	}
	b = bytes.TrimSpace(b)
	if len(b) == 0 || b[0] != '{' {
		return errors.New("body must be a JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("unexpected content after the JSON object")
	}
	return nil
}

func (g *Gateway) create(w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get("Idempotency-Key")
	if key == "" || len(key) > 255 {
		writeErr(w, http.StatusBadRequest, "missing_idempotency_key", "Idempotency-Key header (1-255 chars) is required")
		return
	}
	var req struct {
		Amount    int64  `json:"amount"`
		Currency  string `json:"currency"`
		Reference string `json:"reference"`
	}
	if err := decodeObject(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	switch {
	case req.Amount <= 0 || req.Amount > 10_000_000_000:
		writeErr(w, http.StatusBadRequest, "invalid_amount", "amount must be 1..10000000000 (minor units)")
		return
	case !Currencies[req.Currency]:
		writeErr(w, http.StatusBadRequest, "invalid_currency", "currency must be one of cny, usd, eur (lowercase)")
		return
	case req.Reference == "" || len(req.Reference) > 64:
		writeErr(w, http.StatusBadRequest, "invalid_reference", "reference must be 1..64 chars")
		return
	}
	fp := fmt.Sprintf("%d|%s|%s", req.Amount, req.Currency, req.Reference)

	g.mu.Lock()
	if e, ok := g.keys[key]; ok {
		switch {
		case !e.done:
			g.mu.Unlock()
			writeErr(w, http.StatusConflict, "idempotency_in_progress", "a request with this Idempotency-Key is still being processed")
		case e.fingerprint != fp:
			g.mu.Unlock()
			writeErr(w, http.StatusUnprocessableEntity, "idempotency_conflict", "Idempotency-Key was used with different parameters")
		default:
			in := *g.intents[e.intentID]
			g.mu.Unlock()
			w.Header().Set("Idempotent-Replayed", "true")
			writeJSON(w, http.StatusOK, in)
		}
		return
	}
	entry := &idemEntry{fingerprint: fp}
	g.keys[key] = entry
	g.mu.Unlock()

	// The gateway finishes the work even if the caller has gone away.
	if g.cfg.Latency > 0 {
		time.Sleep(g.cfg.Latency)
	}

	g.mu.Lock()
	g.seq++
	in := &Intent{
		ID: fmt.Sprintf("pi_%06d", g.seq), Object: "payment_intent",
		Amount: req.Amount, Currency: req.Currency, Reference: req.Reference,
		Status: StatusProcessing, Created: time.Now().Unix(),
	}
	g.intents[in.ID] = in
	g.ids = append(g.ids, in.ID)
	entry.intentID = in.ID
	entry.done = true
	out := *in
	g.mu.Unlock()

	if g.cfg.AutoSettle > 0 {
		go func(id string) {
			time.Sleep(g.cfg.AutoSettle)
			_, _, _ = g.Settle(id, StatusSucceeded)
		}(in.ID)
	}
	writeJSON(w, http.StatusCreated, out)
}

func (g *Gateway) get(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	in, ok := g.intents[r.PathValue("id")]
	var out Intent
	if ok {
		out = *in
	}
	g.mu.Unlock()
	if !ok {
		writeErr(w, http.StatusNotFound, "resource_missing", "no such payment intent")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (g *Gateway) list(w http.ResponseWriter, r *http.Request) {
	ref := r.URL.Query().Get("reference")
	if ref == "" {
		writeErr(w, http.StatusBadRequest, "invalid_request", "query parameter reference is required")
		return
	}
	out := []Intent{}
	g.mu.Lock()
	for _, id := range g.ids {
		if in := g.intents[id]; in.Reference == ref {
			out = append(out, *in)
		}
	}
	g.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": out})
}

// ErrNotFound / ErrFinal are returned by Settle.
var (
	ErrNotFound = errors.New("no such payment intent")
	ErrFinal    = errors.New("payment intent is already final")
)

// Settle moves a processing intent to succeeded or failed and delivers the
// matching webhook (payment.succeeded / payment.failed) once, synchronously.
func (g *Gateway) Settle(id, status string) (Intent, Delivery, error) {
	if status != StatusSucceeded && status != StatusFailed {
		return Intent{}, Delivery{}, fmt.Errorf("status must be %q or %q", StatusSucceeded, StatusFailed)
	}
	g.mu.Lock()
	in, ok := g.intents[id]
	if !ok {
		g.mu.Unlock()
		return Intent{}, Delivery{}, ErrNotFound
	}
	if in.Status != StatusProcessing {
		out := *in
		g.mu.Unlock()
		return out, Delivery{}, ErrFinal
	}
	in.Status = status
	g.evSeq++
	ev := Event{ID: fmt.Sprintf("evt_%06d", g.evSeq), Type: "payment." + status, Created: time.Now().Unix()}
	ev.Data.PaymentIntent = *in
	out := *in
	g.mu.Unlock()
	return out, g.deliver(ev), nil
}

func (g *Gateway) deliver(ev Event) Delivery {
	if g.cfg.CallbackURL == "" {
		return Delivery{}
	}
	body, _ := json.Marshal(ev)
	req, err := http.NewRequest(http.MethodPost, g.cfg.CallbackURL, bytes.NewReader(body))
	if err != nil {
		return Delivery{Attempted: true, Error: err.Error()}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "paylink-webhooks/1.0")
	req.Header.Set(SignatureHeader, Sign(g.cfg.WebhookSecret, time.Now().Unix(), body))
	resp, err := g.cfg.Client.Do(req)
	if err != nil {
		return Delivery{Attempted: true, Error: err.Error()}
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return Delivery{Attempted: true, StatusCode: resp.StatusCode}
}

func (g *Gateway) settleHandler(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Status string `json:"status"`
	}
	if err := decodeObject(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	req.Status = strings.TrimSpace(req.Status)
	in, d, err := g.Settle(r.PathValue("id"), req.Status)
	switch {
	case errors.Is(err, ErrNotFound):
		writeErr(w, http.StatusNotFound, "resource_missing", err.Error())
	case errors.Is(err, ErrFinal):
		writeErr(w, http.StatusConflict, "intent_already_final", err.Error())
	case err != nil:
		writeErr(w, http.StatusBadRequest, "invalid_request", err.Error())
	default:
		writeJSON(w, http.StatusOK, map[string]any{"payment_intent": in, "webhook": d})
	}
}
