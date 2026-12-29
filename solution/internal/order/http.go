package order

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/yy169/paylink/internal/httpx"
)

// Config holds the paylink integration settings (see cmd/order-svc).
type Config struct {
	GatewayURL    string // PAYLINK_URL: pay-gw base URL
	APIKey        string // PAYLINK_API_KEY: bearer token for pay-gw /v1 endpoints
	WebhookSecret string // PAYLINK_WEBHOOK_SECRET: HMAC key of Paylink-Signature
}

// Server serves the order API.
type Server struct {
	store *Store
	cfg   Config
	gw    *GatewayClient
	now   func() time.Time
}

// NewServer returns a server over store.
func NewServer(store *Store, cfg Config) *Server {
	cfg.GatewayURL = strings.TrimRight(cfg.GatewayURL, "/")
	return &Server{store: store, cfg: cfg, gw: NewGatewayClient(cfg.GatewayURL, cfg.APIKey), now: time.Now}
}

// Handler returns the order service's HTTP routes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok", "service": "order"})
	})
	mux.HandleFunc("POST /orders", s.createOrder)
	mux.HandleFunc("GET /orders", func(w http.ResponseWriter, r *http.Request) {
		c := r.URL.Query().Get("customer_id")
		if strings.TrimSpace(c) == "" {
			httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "customer_id query parameter is required")
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"orders": s.store.ListByCustomer(c)})
	})
	mux.HandleFunc("GET /orders/{id}", func(w http.ResponseWriter, r *http.Request) {
		o, err := s.store.Get(r.PathValue("id"))
		if err != nil {
			writeErr(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, o)
	})
	mux.HandleFunc("GET /orders/{id}/events", func(w http.ResponseWriter, r *http.Request) {
		evs, err := s.store.Events(r.PathValue("id"))
		if err != nil {
			writeErr(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"order_id": r.PathValue("id"), "events": evs})
	})
	mux.HandleFunc("POST /orders/{id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if _, err := s.store.Get(id); err == nil {
			// Wait for a payment that is talking to the gateway right now.
			l := s.store.orderLock(id)
			l.Lock()
			defer l.Unlock()
		}
		o, err := s.store.Cancel(id)
		if err != nil {
			writeErr(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, o)
	})
	mux.HandleFunc("POST /orders/{id}/pay", s.pay)
	mux.HandleFunc("POST /orders/{id}/sync", s.sync)
	mux.HandleFunc("POST /webhooks/paylink", s.webhook)
	return mux
}

func writeErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrNotFound):
		httpx.WriteError(w, http.StatusNotFound, "NOT_FOUND", err.Error())
	case errors.Is(err, ErrNotCancellable):
		httpx.WriteError(w, http.StatusConflict, "ORDER_NOT_CANCELLABLE", err.Error())
	case errors.Is(err, ErrNotPayable):
		httpx.WriteError(w, http.StatusConflict, "ORDER_NOT_PAYABLE", err.Error())
	case errors.Is(err, ErrUnknownPayment):
		httpx.WriteError(w, http.StatusNotFound, "UNKNOWN_PAYMENT", err.Error())
	case errors.Is(err, ErrMismatch):
		httpx.WriteError(w, http.StatusConflict, "PAYMENT_MISMATCH", err.Error())
	case errors.Is(err, ErrGateway):
		httpx.WriteError(w, http.StatusBadGateway, "GATEWAY_ERROR", err.Error())
	default:
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", err.Error())
	}
}

type createReq struct {
	CustomerID string `json:"customer_id"`
	Currency   string `json:"currency"`
	Items      []Item `json:"items"`
}

// validateCreate checks a create request; it returns "" when the request is valid.
func validateCreate(req *createReq) string {
	req.CustomerID = strings.TrimSpace(req.CustomerID)
	if req.CustomerID == "" || utf8.RuneCountInString(req.CustomerID) > 64 {
		return "customer_id must be 1..64 characters"
	}
	if !Currencies[req.Currency] {
		return "currency must be one of CNY, USD, EUR"
	}
	if len(req.Items) == 0 || len(req.Items) > 20 {
		return "items must have 1..20 entries"
	}
	var total int64
	for i, it := range req.Items {
		if it.SKU == "" || len(it.SKU) > 32 {
			return fmt.Sprintf("items[%d].sku must be 1..32 characters", i)
		}
		if it.Qty < 1 || it.Qty > 99 {
			return fmt.Sprintf("items[%d].qty must be 1..99", i)
		}
		if it.UnitPriceCents < 1 || it.UnitPriceCents > 100_000_000 {
			return fmt.Sprintf("items[%d].unit_price_cents must be 1..100000000", i)
		}
		total += int64(it.Qty) * it.UnitPriceCents
	}
	if total > 10_000_000_000 {
		return "order total is too large"
	}
	return ""
}

func (s *Server) createOrder(w http.ResponseWriter, r *http.Request) {
	body, err := httpx.ReadBody(r)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error())
		return
	}
	var req createReq
	if err := httpx.DecodeStrict(body, &req); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid JSON body: "+err.Error())
		return
	}
	if msg := validateCreate(&req); msg != "" {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", msg)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, s.store.Create(req.CustomerID, req.Currency, req.Items))
}
