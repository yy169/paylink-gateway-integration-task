package order

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/yy169/paylink/internal/httpx"
)

// WebhookTolerance is how far a webhook timestamp may be from order-svc's clock.
const WebhookTolerance = 300 * time.Second

// ---- store: payment state ----

// orderLock returns the mutex that serialises pay and cancel for one order.
func (s *Store) orderLock(id string) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.locks[id]
	if !ok {
		l = &sync.Mutex{}
		s.locks[id] = l
	}
	return l
}

// applyLocked moves a paying order to paid/failed. Terminal states (paid,
// failed) never change, and "processing" never moves an order backwards, so
// duplicate and out-of-order updates are harmless. s.mu must be held.
func (s *Store) applyLocked(o *Order, gwStatus string) {
	if o.Status != StatusPaying {
		return
	}
	var ev string
	switch gwStatus {
	case "succeeded":
		o.Status, ev = StatusPaid, "paid"
	case "failed":
		o.Status, ev = StatusFailed, "payment_failed"
	default:
		return
	}
	o.UpdatedAt = s.now()
	s.events[o.ID] = append(s.events[o.ID], Event{Type: ev, At: o.UpdatedAt, PaymentID: o.PaymentID})
}

// StartPayment records the gateway intent on a pending order (pending ->
// paying) and applies the intent's current status.
func (s *Store) StartPayment(id string, in Intent) (Order, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.orders[id]
	if !ok {
		return Order{}, ErrNotFound
	}
	if o.Status == StatusPending {
		o.Status, o.PaymentID, o.UpdatedAt = StatusPaying, in.ID, s.now()
		s.byPayment[in.ID] = id
		s.events[id] = append(s.events[id], Event{Type: "payment_started", At: o.UpdatedAt, PaymentID: in.ID})
	}
	if o.PaymentID == in.ID {
		s.applyLocked(o, in.Status)
	}
	return o.clone(), nil
}

// ApplyIntent applies a gateway intent (from a webhook or a status poll) to
// the order that created it.
func (s *Store) ApplyIntent(in Intent) (Order, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.byPayment[in.ID]
	if !ok {
		return Order{}, ErrUnknownPayment
	}
	o := s.orders[id]
	if !matches(*o, in.Reference, in.Amount, in.Currency) {
		return Order{}, ErrMismatch
	}
	s.applyLocked(o, in.Status)
	return o.clone(), nil
}

// ---- HTTP ----

func (s *Server) pay(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.store.Get(id); err != nil {
		writeErr(w, err)
		return
	}
	l := s.store.orderLock(id)
	l.Lock()
	defer l.Unlock()
	o, err := s.store.Get(id)
	if err != nil {
		writeErr(w, err)
		return
	}
	switch o.Status {
	case StatusPaying, StatusPaid:
		httpx.WriteJSON(w, http.StatusOK, o)
		return
	case StatusPending:
	default:
		writeErr(w, ErrNotPayable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), GatewayTimeout)
	defer cancel()
	in, err := s.gw.CreateIntent(ctx, IdempotencyKey(o.ID), o.AmountCents, strings.ToLower(o.Currency), o.ID)
	if err != nil {
		writeErr(w, err)
		return
	}
	if in.ID == "" || !matches(o, in.Reference, in.Amount, in.Currency) {
		writeErr(w, fmt.Errorf("%w: intent %q does not match the order", ErrGateway, in.ID))
		return
	}
	o, err = s.store.StartPayment(id, in)
	if err != nil {
		writeErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, o)
}

func (s *Server) sync(w http.ResponseWriter, r *http.Request) {
	o, err := s.store.Get(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	if o.Status != StatusPaying {
		httpx.WriteJSON(w, http.StatusOK, o)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), GatewayTimeout)
	defer cancel()
	in, err := s.gw.GetIntent(ctx, o.PaymentID)
	if err != nil {
		writeErr(w, err)
		return
	}
	if in.ID != o.PaymentID || !matches(o, in.Reference, in.Amount, in.Currency) {
		writeErr(w, fmt.Errorf("%w: intent %q does not match the order", ErrGateway, in.ID))
		return
	}
	o, err = s.store.ApplyIntent(in)
	if err != nil {
		writeErr(w, fmt.Errorf("%w: %v", ErrGateway, err))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, o)
}

// parseSignature parses "t=<unix>,v1=<hex>[,v1=<hex>...]".
func parseSignature(h string) (int64, [][]byte, bool) {
	var t int64
	var haveT bool
	var macs [][]byte
	for _, part := range strings.Split(h, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		switch k {
		case "t":
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return 0, nil, false
			}
			t, haveT = n, true
		case "v1":
			if m, err := hex.DecodeString(v); err == nil && len(m) == sha256.Size {
				macs = append(macs, m)
			}
		}
	}
	return t, macs, haveT && len(macs) > 0
}

// VerifySignature checks a Paylink-Signature header against body.
// It returns "" when valid, otherwise the error code to answer with.
func VerifySignature(secret, header string, body []byte, now time.Time) string {
	t, macs, ok := parseSignature(header)
	if !ok {
		return "INVALID_SIGNATURE"
	}
	m := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(m, "%d.", t)
	m.Write(body)
	want := m.Sum(nil)
	valid := false
	for _, got := range macs {
		if hmac.Equal(got, want) {
			valid = true
		}
	}
	if !valid {
		return "INVALID_SIGNATURE"
	}
	if d := now.Sub(time.Unix(t, 0)); d > WebhookTolerance || d < -WebhookTolerance {
		return "STALE_TIMESTAMP"
	}
	return ""
}

var webhookStatus = map[string]string{
	"payment.processing": "processing",
	"payment.succeeded":  "succeeded",
	"payment.failed":     "failed",
}

func (s *Server) webhook(w http.ResponseWriter, r *http.Request) {
	body, err := httpx.ReadBody(r)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error())
		return
	}
	if code := VerifySignature(s.cfg.WebhookSecret, r.Header.Get("Paylink-Signature"), body, s.now()); code != "" {
		httpx.WriteError(w, http.StatusUnauthorized, code, "webhook signature rejected")
		return
	}
	var ev struct {
		ID   string `json:"id"`
		Type string `json:"type"`
		Data struct {
			PaymentIntent *struct {
				ID        string `json:"id"`
				Amount    *int64 `json:"amount"`
				Currency  string `json:"currency"`
				Reference string `json:"reference"`
			} `json:"payment_intent"`
		} `json:"data"`
	}
	trimmed := strings.TrimSpace(string(body))
	if !strings.HasPrefix(trimmed, "{") || json.Unmarshal(body, &ev) != nil || ev.ID == "" || ev.Type == "" {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "webhook body must be an event object with id and type")
		return
	}
	status, known := webhookStatus[ev.Type]
	if !known {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"received": true, "ignored": true})
		return
	}
	pi := ev.Data.PaymentIntent
	if pi == nil || pi.ID == "" || pi.Amount == nil || pi.Currency == "" || pi.Reference == "" {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "data.payment_intent needs id, amount, currency, reference")
		return
	}
	if _, err := s.store.ApplyIntent(Intent{ID: pi.ID, Amount: *pi.Amount, Currency: pi.Currency, Reference: pi.Reference, Status: status}); err != nil {
		writeErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"received": true})
}
