package verifier

// Existing behaviour that must keep working (passes on the initial workspace).

import (
	"strings"
	"testing"
)

func TestR01_Health(t *testing.T) {
	r := call(t, "GET", orderURL+"/healthz", nil)
	expect(t, r, 200, "")
}

func TestR02_CreateAndGetOrder(t *testing.T) {
	cust := newCustomer()
	r := call(t, "POST", orderURL+"/orders", map[string]any{"customer_id": "  " + cust + " ", "currency": "USD",
		"items": []item{{"R-A", 3, 1250}, {"R-B", 1, 99}}})
	expect(t, r, 201, "")
	id := str(r.Body["id"])
	if !strings.HasPrefix(id, "ord-") || num(r.Body["amount_cents"]) != 3849 || str(r.Body["status"]) != "pending" ||
		str(r.Body["currency"]) != "USD" || str(r.Body["customer_id"]) != cust || str(r.Body["payment_id"]) != "" {
		t.Fatalf("create: %s", r.Raw)
	}
	if id <= "ord-000105" {
		t.Fatalf("new order id %s must come after the seeded ids", id)
	}
	g := getOrder(t, id)
	if num(g["amount_cents"]) != 3849 || str(g["status"]) != "pending" {
		t.Fatalf("get: %v", g)
	}
	mustEvents(t, id, "created")
}

func TestR03_CreateValidation(t *testing.T) {
	ok := `"items":[{"sku":"A","qty":1,"unit_price_cents":100}]`
	for _, body := range []string{
		``, `null`, `[]`, `not json`,
		`{"customer_id":"c","currency":"CNY",` + ok + `} {}`,
		`{"customer_id":"","currency":"CNY",` + ok + `}`,
		`{"customer_id":"   ","currency":"CNY",` + ok + `}`,
		`{"customer_id":"c","currency":"cny",` + ok + `}`,
		`{"customer_id":"c","currency":"JPY",` + ok + `}`,
		`{"customer_id":"c","currency":"CNY","items":[]}`,
		`{"customer_id":"c","currency":"CNY","items":[{"sku":"","qty":1,"unit_price_cents":100}]}`,
		`{"customer_id":"c","currency":"CNY","items":[{"sku":"A","qty":0,"unit_price_cents":100}]}`,
		`{"customer_id":"c","currency":"CNY","items":[{"sku":"A","qty":100,"unit_price_cents":100}]}`,
		`{"customer_id":"c","currency":"CNY","items":[{"sku":"A","qty":1,"unit_price_cents":0}]}`,
		`{"customer_id":"c","currency":"CNY",` + ok + `,"payment_id":"pi_000001"}`,
		`{"customer_id":"c","currency":"CNY",` + ok + `,"status":"paid"}`,
	} {
		expect(t, call(t, "POST", orderURL+"/orders", body), 400, "VALIDATION_ERROR")
	}
}

func TestR04_ListByCustomer(t *testing.T) {
	r := call(t, "GET", orderURL+"/orders?customer_id=cust-fx-1", nil)
	expect(t, r, 200, "")
	orders, _ := r.Body["orders"].([]any)
	if len(orders) != 2 {
		t.Fatalf("cust-fx-1 has 2 seeded orders, got %s", r.Raw)
	}
	r = call(t, "GET", orderURL+"/orders?customer_id=nobody-here", nil)
	expect(t, r, 200, "")
	if orders, _ := r.Body["orders"].([]any); orders == nil || len(orders) != 0 {
		t.Fatalf("unknown customer must get an empty list: %s", r.Raw)
	}
	expect(t, call(t, "GET", orderURL+"/orders", nil), 400, "VALIDATION_ERROR")
}

func TestR05_CancelPendingAndNotFound(t *testing.T) {
	o := createOrder(t, "EUR", item{"R-C", 1, 500})
	id := str(o["id"])
	r := call(t, "POST", orderURL+"/orders/"+id+"/cancel", nil)
	expect(t, r, 200, "")
	if str(r.Body["status"]) != "cancelled" {
		t.Fatalf("cancel: %s", r.Raw)
	}
	expect(t, call(t, "POST", orderURL+"/orders/"+id+"/cancel", nil), 200, "")
	mustEvents(t, id, "created,cancelled")
	expect(t, call(t, "GET", orderURL+"/orders/ord-missing", nil), 404, "NOT_FOUND")
	expect(t, call(t, "GET", orderURL+"/orders/ord-missing/events", nil), 404, "NOT_FOUND")
	expect(t, call(t, "POST", orderURL+"/orders/ord-missing/cancel", nil), 404, "NOT_FOUND")
}

func TestR06_SeedOrdersFromOrdersFile(t *testing.T) {
	o := getOrder(t, "ord-000105")
	if num(o["amount_cents"]) != 50000 || str(o["currency"]) != "CNY" || str(o["status"]) != "pending" || str(o["customer_id"]) != "cust-fx-3" {
		t.Fatalf("seed ord-000105: %v", o)
	}
	c := getOrder(t, "ord-000103")
	if str(c["status"]) != "cancelled" {
		t.Fatalf("seed ord-000103: %v", c)
	}
	mustEvents(t, "ord-000103", "created,cancelled")
	expect(t, call(t, "POST", orderURL+"/orders/ord-000105/cancel", nil), 200, "")
}
