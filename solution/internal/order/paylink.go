package order

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// GatewayTimeout bounds every call order-svc makes to pay-gw, retries included.
const GatewayTimeout = 3 * time.Second

// ErrGateway means pay-gw could not be reached, answered with an error, or
// answered with something that does not match the order.
var ErrGateway = errors.New("payment gateway error")

// Intent is the part of a pay-gw payment intent order-svc uses.
type Intent struct {
	ID        string `json:"id"`
	Amount    int64  `json:"amount"`
	Currency  string `json:"currency"`
	Reference string `json:"reference"`
	Status    string `json:"status"`
}

// GatewayClient talks to pay-gw.
type GatewayClient struct {
	BaseURL string
	APIKey  string
	HTTP    *http.Client
}

// NewGatewayClient returns a client for the pay-gw at baseURL.
func NewGatewayClient(baseURL, apiKey string) *GatewayClient {
	return &GatewayClient{
		BaseURL: strings.TrimRight(baseURL, "/"),
		APIKey:  apiKey,
		HTTP:    &http.Client{Timeout: GatewayTimeout},
	}
}

// IdempotencyKey is the key for paying an order. It depends only on the order,
// so every retry of the same payment reaches the same gateway intent.
func IdempotencyKey(orderID string) string { return "order-svc:pay:" + orderID }

// maxAttempts bounds how often call tries one request.
const maxAttempts = 3

// call sends one request and retries transport errors and 5xx answers (at most
// maxAttempts tries, all within ctx). Any other non-2xx answer is returned as
// an error at once. Retrying is safe: creates carry the same Idempotency-Key.
func (c *GatewayClient) call(ctx context.Context, method, path, idemKey string, body []byte, out any) error {
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return fmt.Errorf("%w: %v (last error: %v)", ErrGateway, ctx.Err(), lastErr)
			case <-time.After(time.Duration(50<<attempt) * time.Millisecond):
			}
		}
		var rdr io.Reader
		if body != nil {
			rdr = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, rdr)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrGateway, err)
		}
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if idemKey != "" {
			req.Header.Set("Idempotency-Key", idemKey)
		}
		resp, err := c.HTTP.Do(req)
		if err != nil {
			lastErr = err
			if ctx.Err() != nil {
				return fmt.Errorf("%w: %v", ErrGateway, err)
			}
			continue
		}
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		switch {
		case rerr != nil:
			lastErr = rerr
			continue
		case resp.StatusCode >= 500:
			lastErr = fmt.Errorf("pay-gw answered %d", resp.StatusCode)
			continue
		case resp.StatusCode < 200 || resp.StatusCode > 299:
			return fmt.Errorf("%w: pay-gw answered %d: %s", ErrGateway, resp.StatusCode, bytes.TrimSpace(raw))
		}
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("%w: bad pay-gw answer: %v", ErrGateway, err)
		}
		return nil
	}
	return fmt.Errorf("%w: %v", ErrGateway, lastErr)
}

// CreateIntent creates (or, for a key already used, returns) a payment intent.
func (c *GatewayClient) CreateIntent(ctx context.Context, key string, amount int64, currency, reference string) (Intent, error) {
	body, _ := json.Marshal(map[string]any{"amount": amount, "currency": currency, "reference": reference})
	var in Intent
	err := c.call(ctx, http.MethodPost, "/v1/payment_intents", key, body, &in)
	return in, err
}

// GetIntent reads a payment intent.
func (c *GatewayClient) GetIntent(ctx context.Context, id string) (Intent, error) {
	var in Intent
	err := c.call(ctx, http.MethodGet, "/v1/payment_intents/"+url.PathEscape(id), "", nil, &in)
	return in, err
}

// matches reports whether a gateway intent belongs to o: same reference,
// same amount in minor units, same currency (pay-gw uses lowercase codes).
func matches(o Order, reference string, amount int64, currency string) bool {
	return reference == o.ID && amount == o.AmountCents && strings.EqualFold(currency, o.Currency)
}
