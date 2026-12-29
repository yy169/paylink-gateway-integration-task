package order

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Order statuses. pending -> cancelled exists today; the payment states
// (paying, paid, failed) are part of the paylink integration.
const (
	StatusPending   = "pending"
	StatusPaying    = "paying"
	StatusPaid      = "paid"
	StatusFailed    = "failed"
	StatusCancelled = "cancelled"
)

// Currencies order-svc accepts (uppercase ISO 4217).
var Currencies = map[string]bool{"CNY": true, "USD": true, "EUR": true}

// Errors returned by the store.
var (
	ErrNotFound       = errors.New("order not found")
	ErrNotCancellable = errors.New("order cannot be cancelled in its current status")
	ErrNotPayable     = errors.New("order cannot be paid in its current status")
	ErrUnknownPayment = errors.New("payment is not one order-svc created")
	ErrMismatch       = errors.New("payment does not match the order (reference, amount or currency)")
)

// Item is one order line.
type Item struct {
	SKU            string `json:"sku"`
	Qty            int    `json:"qty"`
	UnitPriceCents int64  `json:"unit_price_cents"`
}

// Order is the order resource.
type Order struct {
	ID          string    `json:"id"`
	CustomerID  string    `json:"customer_id"`
	Items       []Item    `json:"items"`
	AmountCents int64     `json:"amount_cents"`
	Currency    string    `json:"currency"`
	Status      string    `json:"status"`
	PaymentID   string    `json:"payment_id,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// Event is one entry of an order's event stream.
type Event struct {
	Type      string    `json:"type"`
	At        time.Time `json:"at"`
	PaymentID string    `json:"payment_id,omitempty"`
}

func (o *Order) clone() Order {
	c := *o
	c.Items = append([]Item(nil), o.Items...)
	return c
}

// Store keeps orders in memory.
type Store struct {
	mu     sync.Mutex
	orders map[string]*Order
	events map[string][]Event
	seq    int
	now    func() time.Time
	// byPayment maps a gateway payment intent id to the order that created it.
	byPayment map[string]string
	// locks serialises pay/cancel per order (held across the gateway call).
	locks map[string]*sync.Mutex
}

// NewStore returns an empty store.
func NewStore() *Store {
	return &Store{
		orders: map[string]*Order{}, events: map[string][]Event{},
		now:       func() time.Time { return time.Now().UTC() },
		byPayment: map[string]string{}, locks: map[string]*sync.Mutex{},
	}
}

// Load adds the seed orders from a JSON file {"orders":[...]}. Seed orders may
// only be pending or cancelled. New order ids continue after the highest seed id.
func (s *Store) Load(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var f struct {
		Orders []Order `json:"orders"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, o := range f.Orders {
		o := o
		if o.ID == "" || (o.Status != StatusPending && o.Status != StatusCancelled) || !Currencies[o.Currency] || o.AmountCents <= 0 {
			return fmt.Errorf("%s: bad seed order %q", path, o.ID)
		}
		if _, dup := s.orders[o.ID]; dup {
			return fmt.Errorf("%s: duplicate seed order %q", path, o.ID)
		}
		if o.CreatedAt.IsZero() {
			o.CreatedAt = s.now()
		}
		if o.UpdatedAt.IsZero() {
			o.UpdatedAt = o.CreatedAt
		}
		o.PaymentID = ""
		s.orders[o.ID] = &o
		s.events[o.ID] = []Event{{Type: "created", At: o.CreatedAt}}
		if o.Status == StatusCancelled {
			s.events[o.ID] = append(s.events[o.ID], Event{Type: "cancelled", At: o.UpdatedAt})
		}
		if n, err := strconv.Atoi(strings.TrimPrefix(o.ID, "ord-")); err == nil && n > s.seq {
			s.seq = n
		}
	}
	return nil
}

// Create stores a new pending order.
func (s *Store) Create(customerID, currency string, items []Item) Order {
	var total int64
	for _, it := range items {
		total += int64(it.Qty) * it.UnitPriceCents
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	now := s.now()
	o := &Order{
		ID: fmt.Sprintf("ord-%06d", s.seq), CustomerID: customerID,
		Items: append([]Item(nil), items...), AmountCents: total, Currency: currency,
		Status: StatusPending, CreatedAt: now, UpdatedAt: now,
	}
	s.orders[o.ID] = o
	s.events[o.ID] = []Event{{Type: "created", At: now}}
	return o.clone()
}

// Get returns a copy of an order.
func (s *Store) Get(id string) (Order, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.orders[id]
	if !ok {
		return Order{}, ErrNotFound
	}
	return o.clone(), nil
}

// ListByCustomer returns a customer's orders, oldest first.
func (s *Store) ListByCustomer(customerID string) []Order {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Order{}
	for _, o := range s.orders {
		if o.CustomerID == customerID {
			out = append(out, o.clone())
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Events returns a copy of an order's event stream.
func (s *Store) Events(id string) ([]Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.orders[id]; !ok {
		return nil, ErrNotFound
	}
	return append([]Event(nil), s.events[id]...), nil
}

// Cancel cancels a pending order. Cancelling a cancelled order returns it
// unchanged; any other status is ErrNotCancellable.
func (s *Store) Cancel(id string) (Order, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.orders[id]
	if !ok {
		return Order{}, ErrNotFound
	}
	switch o.Status {
	case StatusCancelled:
		return o.clone(), nil
	case StatusPending:
		o.Status = StatusCancelled
		o.UpdatedAt = s.now()
		s.events[id] = append(s.events[id], Event{Type: "cancelled", At: o.UpdatedAt})
		return o.clone(), nil
	default:
		return Order{}, ErrNotCancellable
	}
}
