package verifier

// Feature: order-svc integrates with pay-gw (the task).

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func mustIntent(t *testing.T, pid, ref string, amount int64, currency, status string) {
	t.Helper()
	in := gwIntent(t, pid)
	if str(in["reference"]) != ref || num(in["amount"]) != amount || str(in["currency"]) != currency || str(in["status"]) != status {
		t.Fatalf("pay-gw intent %s = %v, want reference=%s amount=%d currency=%s status=%s", pid, in, ref, amount, currency, status)
	}
}

func TestF01_PayCreatesIntentAndWebhookMarksPaid(t *testing.T) {
	faults(t)
	o := createOrder(t, "CNY", item{"VF-BOOK", 2, 3450}, item{"VF-PEN", 3, 199})
	id, amount := str(o["id"]), int64(2*3450+3*199)
	if num(o["amount_cents"]) != amount {
		t.Fatalf("amount_cents = %v", o["amount_cents"])
	}
	pid := mustPay(t, id)
	in := mustOneIntent(t, id)
	if str(in["id"]) != pid {
		t.Fatalf("order payment_id %s is not the intent pay-gw holds (%v)", pid, in["id"])
	}
	mustIntent(t, pid, id, amount, "cny", "processing")
	mustOrder(t, id, "paying", pid)
	mustEvents(t, id, "created,payment_started")

	if code := settle(t, pid, "succeeded"); code != 200 {
		t.Fatalf("order-svc answered pay-gw's genuine webhook with %d, want 200", code)
	}
	mustOrder(t, id, "paid", pid)
	mustEvents(t, id, "created,payment_started,paid")
	mustIntent(t, pid, id, amount, "cny", "succeeded")
}

func TestF02_FailedPaymentIsTerminal(t *testing.T) {
	faults(t)
	id, amount := newOrder(t)
	pid := mustPay(t, id)
	if code := settle(t, pid, "failed"); code != 200 {
		t.Fatalf("webhook answered %d, want 200", code)
	}
	mustOrder(t, id, "failed", pid)
	mustEvents(t, id, "created,payment_started,payment_failed")
	expect(t, pay(t, id), 409, "ORDER_NOT_PAYABLE")
	r := syncOrder(t, id)
	expect(t, r, 200, "")
	if str(r.Body["status"]) != "failed" {
		t.Fatalf("sync of a failed order: %s", r.Raw)
	}
	mustOneIntent(t, id)
	mustIntent(t, pid, id, amount, "cny", "failed")
	mustEvents(t, id, "created,payment_started,payment_failed")
}

func TestF03_PayIsIdempotent(t *testing.T) {
	faults(t)
	id, _ := newOrder(t)
	first := pay(t, id)
	expect(t, first, 200, "")
	pid := str(first.Body["payment_id"])
	again := pay(t, id)
	expect(t, again, 200, "")
	if str(again.Body["payment_id"]) != pid || str(again.Body["status"]) != "paying" || str(again.Body["updated_at"]) != str(first.Body["updated_at"]) {
		t.Fatalf("repeat pay changed the order:\nfirst %s\nagain %s", first.Raw, again.Raw)
	}
	mustOneIntent(t, id)
	settle(t, pid, "succeeded")
	paid := pay(t, id)
	expect(t, paid, 200, "")
	if str(paid.Body["status"]) != "paid" || str(paid.Body["payment_id"]) != pid {
		t.Fatalf("pay on a paid order: %s", paid.Raw)
	}
	mustOneIntent(t, id)
	mustEvents(t, id, "created,payment_started,paid")
}

func TestF04_ConcurrentPayCreatesOneIntent(t *testing.T) {
	faults(t)
	for round := 0; round < 3; round++ {
		id, amount := newOrder(t)
		const n = 20
		var wg sync.WaitGroup
		results := make([]resp, n)
		errs := make([]error, n)
		start := make(chan struct{})
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				results[i], errs[i] = doReq("POST", orderURL+"/orders/"+id+"/pay", nil, nil)
			}(i)
		}
		close(start)
		wg.Wait()
		pid := ""
		for i := range results {
			if errs[i] != nil {
				t.Fatalf("round %d call %d: %v", round, i, errs[i])
			}
			if results[i].Status != 200 {
				t.Fatalf("round %d call %d: want 200, got %d: %s", round, i, results[i].Status, results[i].Raw)
			}
			p := str(results[i].Body["payment_id"])
			if pid == "" {
				pid = p
			}
			if p == "" || p != pid {
				t.Fatalf("round %d: calls disagree on payment_id: %q vs %q", round, p, pid)
			}
		}
		in := mustOneIntent(t, id)
		if str(in["id"]) != pid {
			t.Fatalf("payment_id %s is not pay-gw's intent %v", pid, in["id"])
		}
		mustIntent(t, pid, id, amount, "cny", "processing")
		mustEvents(t, id, "created,payment_started")
	}
}

// outageThenRecover covers a pay attempt during a gateway fault that never
// reaches pay-gw: 502, order untouched, no intent; after recovery one intent.
func outageThenRecover(t *testing.T, mode int32) {
	faults(t)
	id, amount := newOrder(t)
	proxyMode.Store(mode)
	expect(t, pay(t, id), 502, "GATEWAY_ERROR")
	mustOrder(t, id, "pending", "")
	mustEvents(t, id, "created")
	mustNoIntent(t, id)
	resetFaults()
	pid := mustPay(t, id)
	in := mustOneIntent(t, id)
	if str(in["id"]) != pid {
		t.Fatalf("payment_id %s is not pay-gw's intent %v", pid, in["id"])
	}
	mustIntent(t, pid, id, amount, "cny", "processing")
	mustEvents(t, id, "created,payment_started")
}

func TestF05_Gateway503(t *testing.T)        { outageThenRecover(t, 1) }
func TestF06_GatewayDisconnect(t *testing.T) { outageThenRecover(t, 2) }

func TestF07_LostCreateAnswerNoDoubleCharge(t *testing.T) {
	faults(t)
	id, amount := newOrder(t)
	proxyMode.Store(3) // pay-gw creates the intent, order-svc never hears back
	expect(t, pay(t, id), 502, "GATEWAY_ERROR")
	mustOrder(t, id, "pending", "")
	mustEvents(t, id, "created")
	in := mustOneIntent(t, id) // created at pay-gw, and only once despite any retries
	resetFaults()
	pid := mustPay(t, id)
	if str(in["id"]) != pid {
		t.Fatalf("retry after a lost answer got payment_id %s, want the existing intent %v", pid, in["id"])
	}
	mustOneIntent(t, id)
	mustIntent(t, pid, id, amount, "cny", "processing")
	mustEvents(t, id, "created,payment_started")
	settle(t, pid, "succeeded")
	mustOrder(t, id, "paid", pid)
}

func TestF08_LostCreateAnswerOnce(t *testing.T) {
	faults(t)
	id, amount := newOrder(t)
	m := createCall
	proxyDropOnce.Store(&m)
	r := pay(t, id)
	if proxyDropOnce.Load() != nil {
		t.Fatalf("pay did not call pay-gw POST /v1/payment_intents")
	}
	switch r.Status {
	case 200: // the implementation retried by itself
	case 502:
		expect(t, r, 502, "GATEWAY_ERROR")
		mustOrder(t, id, "pending", "")
		mustEvents(t, id, "created")
		r = pay(t, id)
		expect(t, r, 200, "")
	default:
		t.Fatalf("pay with one lost answer: want 200 or 502, got %d: %s", r.Status, r.Raw)
	}
	pid := str(r.Body["payment_id"])
	in := mustOneIntent(t, id)
	if str(in["id"]) != pid {
		t.Fatalf("payment_id %s is not pay-gw's intent %v", pid, in["id"])
	}
	mustIntent(t, pid, id, amount, "cny", "processing")
	mustEvents(t, id, "created,payment_started")
	settle(t, pid, "succeeded")
	mustOrder(t, id, "paid", pid)
}

func TestF09_GatewayTimeout(t *testing.T) {
	faults(t)
	id, _ := newOrder(t)
	proxyDelayMS.Store(5000)
	start := time.Now()
	r := pay(t, id)
	el := time.Since(start)
	expect(t, r, 502, "GATEWAY_ERROR")
	if el > 4500*time.Millisecond {
		t.Fatalf("pay took %v with a silent gateway; must give up within ~3s (limit 4.5s)", el)
	}
	mustOrder(t, id, "pending", "")
	resetFaults()
	pid := mustPay(t, id)
	if in := mustOneIntent(t, id); str(in["id"]) != pid {
		t.Fatalf("payment_id %s is not pay-gw's intent %v", pid, in["id"])
	}
}

// paying creates an order and pays it; it returns id, amount and payment id.
func paying(t *testing.T) (string, int64, string) {
	t.Helper()
	id, amount := newOrder(t)
	return id, amount, mustPay(t, id)
}

func TestF10_ForgedWebhooksRejected(t *testing.T) {
	faults(t)
	id, amount, pid := paying(t)
	body := event("payment.succeeded", pid, id, amount, "cny")
	now := time.Now().Unix()
	other := event("payment.failed", pid, id, amount, "cny")
	cases := map[string]string{
		"no header":         "",
		"garbage":           "not-a-signature",
		"no v1":             fmt.Sprintf("t=%d", now),
		"no t":              "v1=" + strings.Repeat("ab", 32),
		"wrong secret":      signWith("whsec_wrong", now, body),
		"signed other body": signAt(other, 0),
		"body-only hmac":    fmt.Sprintf("t=%d,v1=%s", now, bodyOnlyMAC(body)),
		"random v1":         fmt.Sprintf("t=%d,v1=%s", now, strings.Repeat("0f", 32)),
		"two wrong v1":      fmt.Sprintf("t=%d,v1=%s,v1=%s", now, strings.Repeat("0f", 32), signWithV1("whsec_wrong", now, body)),
	}
	for name, sig := range cases {
		r := webhook(t, body, sig)
		if r.Status != 401 || r.errCode() != "INVALID_SIGNATURE" {
			t.Fatalf("%s: want 401 INVALID_SIGNATURE, got %d: %s", name, r.Status, r.Raw)
		}
	}
	mustOrder(t, id, "paying", pid)
	mustEvents(t, id, "created,payment_started")
	expect(t, signed(t, body), 200, "")
	mustOrder(t, id, "paid", pid)

	// Several v1 entries (key rotation, see the pay-gw docs): the header is
	// valid when ANY of them matches; keys other than t and v1 are ignored.
	wrong := strings.Repeat("0f", 32)
	for _, c := range []struct{ name, format string }{
		{"wrong v1 then right v1, extra key", "t=%d,v1=" + wrong + ",v1=%s,extra=1"},
		{"right v1 then wrong v1", "t=%d,v1=%s,v1=" + wrong},
		{"v0 then right v1", "t=%d,v0=abc,v1=%s"},
	} {
		id, amount, pid := paying(t)
		body := event("payment.succeeded", pid, id, amount, "cny")
		sig := fmt.Sprintf(c.format, now, signWithV1(secret, now, body))
		r := webhook(t, body, sig)
		if r.Status != 200 {
			t.Fatalf("%s: want 200, got %d: %s", c.name, r.Status, r.Raw)
		}
		mustOrder(t, id, "paid", pid)
		mustEvents(t, id, "created,payment_started,paid")
	}
}

func TestF11_WebhookTimestampWindow(t *testing.T) {
	faults(t)
	id, amount, pid := paying(t)
	body := event("payment.succeeded", pid, id, amount, "cny")
	for _, off := range []time.Duration{-310 * time.Second, 310 * time.Second, -2 * time.Hour} {
		r := webhook(t, body, signAt(body, off))
		if r.Status != 401 || r.errCode() != "STALE_TIMESTAMP" {
			t.Fatalf("timestamp %v from now: want 401 STALE_TIMESTAMP, got %d: %s", off, r.Status, r.Raw)
		}
	}
	// Bad signature AND stale timestamp: the signature is checked first.
	old := time.Now().Add(-time.Hour).Unix()
	r := webhook(t, body, signWith("whsec_wrong", old, body))
	if r.Status != 401 || r.errCode() != "INVALID_SIGNATURE" {
		t.Fatalf("stale + bad signature: want 401 INVALID_SIGNATURE, got %d: %s", r.Status, r.Raw)
	}
	mustOrder(t, id, "paying", pid)
	mustEvents(t, id, "created,payment_started")
	expect(t, webhook(t, body, signAt(body, -240*time.Second)), 200, "")
	mustOrder(t, id, "paid", pid)
}

func TestF12_ReplayedAndDuplicateWebhooks(t *testing.T) {
	faults(t)
	// Duplicates racing on a paying order: one transition, one event.
	id, amount, pid := paying(t)
	body := event("payment.succeeded", pid, id, amount, "cny")
	sig := signAt(body, 0)
	var wg sync.WaitGroup
	codes := make([]int, 20)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if r, err := postWebhook(body, sig); err == nil {
				codes[i] = r.Status
			}
		}(i)
	}
	wg.Wait()
	for i, c := range codes {
		if c != 200 {
			t.Fatalf("duplicate %d: want 200, got %d", i, c)
		}
	}
	mustOrder(t, id, "paid", pid)
	mustEvents(t, id, "created,payment_started,paid")

	// Re-sending pay-gw's genuine delivery: accepted, no effect.
	id2, _, pid2 := paying(t)
	if code := settle(t, pid2, "succeeded"); code != 200 {
		t.Fatalf("genuine webhook answered %d", code)
	}
	d := lastDelivery(t, pid2)
	for i := 0; i < 5; i++ {
		expect(t, webhook(t, d.Body, d.Sig), 200, "")
	}
	mustOrder(t, id2, "paid", pid2)
	mustEvents(t, id2, "created,payment_started,paid")
	// A captured delivery with a refreshed timestamp no longer matches its MAC.
	_, v1, _ := strings.Cut(d.Sig, "v1=")
	refreshed := fmt.Sprintf("t=%d,v1=%s", time.Now().Unix()+1, v1)
	r := webhook(t, d.Body, refreshed)
	if r.Status != 401 || r.errCode() != "INVALID_SIGNATURE" {
		t.Fatalf("replay with refreshed timestamp: want 401 INVALID_SIGNATURE, got %d: %s", r.Status, r.Raw)
	}
	mustEvents(t, id2, "created,payment_started,paid")
}

func TestF13_OutOfOrderWebhooksNeverDowngrade(t *testing.T) {
	faults(t)
	// paid stays paid
	id, amount, pid := paying(t)
	settle(t, pid, "succeeded")
	for _, typ := range []string{"payment.processing", "payment.failed", "payment.processing"} {
		expect(t, signed(t, event(typ, pid, id, amount, "cny")), 200, "")
	}
	mustOrder(t, id, "paid", pid)
	mustEvents(t, id, "created,payment_started,paid")
	r := syncOrder(t, id)
	expect(t, r, 200, "")
	if str(r.Body["status"]) != "paid" {
		t.Fatalf("sync of a paid order: %s", r.Raw)
	}
	// failed stays failed
	id2, amount2, pid2 := paying(t)
	settle(t, pid2, "failed")
	expect(t, signed(t, event("payment.succeeded", pid2, id2, amount2, "cny")), 200, "")
	expect(t, signed(t, event("payment.processing", pid2, id2, amount2, "cny")), 200, "")
	mustOrder(t, id2, "failed", pid2)
	mustEvents(t, id2, "created,payment_started,payment_failed")
	// processing on a paying order changes nothing
	id3, amount3, pid3 := paying(t)
	expect(t, signed(t, event("payment.processing", pid3, id3, amount3, "cny")), 200, "")
	mustOrder(t, id3, "paying", pid3)
	mustEvents(t, id3, "created,payment_started")
}

func TestF14_UnknownPaymentRejected(t *testing.T) {
	faults(t)
	id, amount, pid := paying(t)
	r := signed(t, event("payment.succeeded", "pi_999999", id, amount, "cny"))
	expect(t, r, 404, "UNKNOWN_PAYMENT")
	// A real pay-gw intent for the same order that order-svc did not create.
	foreign := gwCall(t, "POST", "/v1/payment_intents", map[string]any{"amount": amount, "currency": "cny", "reference": id},
		map[string]string{"Idempotency-Key": "verifier-foreign-" + id})
	expect(t, foreign, 201, "")
	fid := str(foreign.Body["id"])
	settle(t, fid, "succeeded") // pay-gw's own webhook for it must not count either
	expect(t, signed(t, event("payment.succeeded", fid, id, amount, "cny")), 404, "UNKNOWN_PAYMENT")
	mustOrder(t, id, "paying", pid)
	mustEvents(t, id, "created,payment_started")
	// Same for an order that has not started paying.
	id2, amount2 := newOrder(t)
	f2 := gwCall(t, "POST", "/v1/payment_intents", map[string]any{"amount": amount2, "currency": "cny", "reference": id2},
		map[string]string{"Idempotency-Key": "verifier-foreign-" + id2})
	expect(t, f2, 201, "")
	expect(t, signed(t, event("payment.succeeded", str(f2.Body["id"]), id2, amount2, "cny")), 404, "UNKNOWN_PAYMENT")
	mustOrder(t, id2, "pending", "")
	mustEvents(t, id2, "created")
}

func TestF15_WebhookAmountCurrencyReferenceMustMatch(t *testing.T) {
	faults(t)
	id, amount, pid := paying(t)
	other, _ := newOrder(t)
	cases := map[string][]byte{
		"amount+1":        event("payment.succeeded", pid, id, amount+1, "cny"),
		"amount-1":        event("payment.succeeded", pid, id, amount-1, "cny"),
		"amount in yuan":  event("payment.succeeded", pid, id, amount/100, "cny"),
		"other currency":  event("payment.succeeded", pid, id, amount, "usd"),
		"other reference": event("payment.succeeded", pid, other, amount, "cny"),
		"failed, amount":  event("payment.failed", pid, id, amount+1, "cny"),
	}
	for name, body := range cases {
		r := signed(t, body)
		if r.Status != 409 || r.errCode() != "PAYMENT_MISMATCH" {
			t.Fatalf("%s: want 409 PAYMENT_MISMATCH, got %d: %s", name, r.Status, r.Raw)
		}
	}
	mustOrder(t, id, "paying", pid)
	mustEvents(t, id, "created,payment_started")
	// Currency codes compare case-insensitively.
	expect(t, signed(t, event("payment.succeeded", pid, id, amount, "CNY")), 200, "")
	mustOrder(t, id, "paid", pid)
}

func TestF16_WebhookBodyValidation(t *testing.T) {
	faults(t)
	id, amount, pid := paying(t)
	pi := fmt.Sprintf(`"id":%q,"amount":%d,"currency":"cny","reference":%q`, pid, amount, id)
	bad := []string{
		`not json`, `[]`, `null`, `"payment.succeeded"`, `{"id":"e1","type":"payment.succeeded"`,
		`{"type":"payment.succeeded","data":{"payment_intent":{` + pi + `}}}`,
		`{"id":"e2","data":{"payment_intent":{` + pi + `}}}`,
		`{"id":"e3","type":"payment.succeeded"}`,
		`{"id":"e4","type":"payment.succeeded","data":{}}`,
		fmt.Sprintf(`{"id":"e5","type":"payment.succeeded","data":{"payment_intent":{"id":%q,"amount":"%d","currency":"cny","reference":%q}}}`, pid, amount, id),
		fmt.Sprintf(`{"id":"e6","type":"payment.succeeded","data":{"payment_intent":{"id":%q,"currency":"cny","reference":%q}}}`, pid, id),
		fmt.Sprintf(`{"id":"e7","type":"payment.succeeded","data":{"payment_intent":{"amount":%d,"currency":"cny","reference":%q}}}`, amount, id),
		fmt.Sprintf(`{"id":"e8","type":"payment.succeeded","data":{"payment_intent":{"id":%q,"amount":%d,"reference":%q}}}`, pid, amount, id),
		fmt.Sprintf(`{"id":"e9","type":"payment.succeeded","data":{"payment_intent":{"id":%q,"amount":%d,"currency":"cny"}}}`, pid, amount),
	}
	for _, b := range bad {
		r := signed(t, []byte(b))
		if r.Status != 400 || r.errCode() != "VALIDATION_ERROR" {
			t.Fatalf("%s: want 400 VALIDATION_ERROR, got %d: %s", b, r.Status, r.Raw)
		}
	}
	// Unknown event types are acknowledged and ignored.
	expect(t, signed(t, event("refund.created", pid, id, amount, "cny")), 200, "")
	expect(t, signed(t, event("payment.disputed", pid, id, amount, "cny")), 200, "")
	// The type is looked at before data.payment_intent (TASK.md step 4 before step 5).
	expect(t, signed(t, []byte(`{"id":"e10","type":"customer.updated"}`)), 200, "")
	mustOrder(t, id, "paying", pid)
	mustEvents(t, id, "created,payment_started")
}

func TestF17_SyncRecoversMissingWebhook(t *testing.T) {
	faults(t)
	relayMode.Store(1) // webhooks are lost on the way
	id, amount, pid := paying(t)
	if code := settle(t, pid, "succeeded"); code == 200 {
		t.Fatalf("relay should have dropped the webhook")
	}
	mustOrder(t, id, "paying", pid)
	r := syncOrder(t, id)
	expect(t, r, 200, "")
	if str(r.Body["status"]) != "paid" || str(r.Body["payment_id"]) != pid {
		t.Fatalf("sync: %s", r.Raw)
	}
	mustOrder(t, id, "paid", pid)
	mustIntent(t, pid, id, amount, "cny", "succeeded")
	mustEvents(t, id, "created,payment_started,paid")
	expect(t, syncOrder(t, id), 200, "")
	mustEvents(t, id, "created,payment_started,paid")

	id2, _, pid2 := paying(t)
	settle(t, pid2, "failed")
	r = syncOrder(t, id2)
	expect(t, r, 200, "")
	if str(r.Body["status"]) != "failed" {
		t.Fatalf("sync after failure: %s", r.Raw)
	}
	mustEvents(t, id2, "created,payment_started,payment_failed")

	// The lost delivery shows up late: accepted, no effect.
	relayMode.Store(0)
	d := lastDelivery(t, pid)
	expect(t, webhook(t, d.Body, d.Sig), 200, "")
	mustEvents(t, id, "created,payment_started,paid")

	// sync on orders with no payment in flight: unchanged, pay-gw not asked.
	id3, _ := newOrder(t)
	r = syncOrder(t, id3)
	expect(t, r, 200, "")
	if str(r.Body["status"]) != "pending" {
		t.Fatalf("sync pending: %s", r.Raw)
	}
	mustNoIntent(t, id3)
	mustEvents(t, id3, "created")
	r = syncOrder(t, "ord-000103")
	expect(t, r, 200, "")
	if str(r.Body["status"]) != "cancelled" {
		t.Fatalf("sync cancelled: %s", r.Raw)
	}
	expect(t, syncOrder(t, "ord-does-not-exist"), 404, "NOT_FOUND")
}

func TestF18_SyncDuringGatewayFaults(t *testing.T) {
	faults(t)
	relayMode.Store(1)
	id, _, pid := paying(t)
	settle(t, pid, "succeeded")
	for _, mode := range []int32{1, 2} {
		proxyMode.Store(mode)
		expect(t, syncOrder(t, id), 502, "GATEWAY_ERROR")
		mustOrder(t, id, "paying", pid)
	}
	proxyMode.Store(0)
	proxyDelayMS.Store(5000)
	start := time.Now()
	r := syncOrder(t, id)
	if el := time.Since(start); el > 4500*time.Millisecond {
		t.Fatalf("sync took %v with a silent gateway; limit 4.5s", el)
	}
	expect(t, r, 502, "GATEWAY_ERROR")
	mustOrder(t, id, "paying", pid)
	mustEvents(t, id, "created,payment_started")
	proxyDelayMS.Store(0)
	r = syncOrder(t, id)
	expect(t, r, 200, "")
	mustOrder(t, id, "paid", pid)
	mustEvents(t, id, "created,payment_started,paid")
	// No gateway call is needed for a paid or pending order: still 200 in an outage.
	proxyMode.Store(1)
	expect(t, syncOrder(t, id), 200, "")
	id2, _ := newOrder(t)
	expect(t, syncOrder(t, id2), 200, "")
	expect(t, pay(t, id), 200, "")
}

func TestF19_GatewayAnswerMustMatchOrder(t *testing.T) {
	faults(t)
	id, amount := newOrder(t)
	proxyTamper.Store(&tamper{on: createCall, field: "amount", value: amount + 100})
	expect(t, pay(t, id), 502, "GATEWAY_ERROR")
	mustOrder(t, id, "pending", "")
	mustEvents(t, id, "created")
	proxyTamper.Store(&tamper{on: createCall, field: "currency", value: "usd"})
	expect(t, pay(t, id), 502, "GATEWAY_ERROR")
	mustOrder(t, id, "pending", "")
	proxyTamper.Store(&tamper{on: createCall, field: "reference", value: "ord-999999"})
	expect(t, pay(t, id), 502, "GATEWAY_ERROR")
	mustOrder(t, id, "pending", "")
	mustEvents(t, id, "created")
	proxyTamper.Store(nil)
	pid := mustPay(t, id)
	if in := mustOneIntent(t, id); str(in["id"]) != pid {
		t.Fatalf("payment_id %s is not pay-gw's intent %v", pid, in["id"])
	}
	// sync: the status answer must match too.
	relayMode.Store(1)
	settle(t, pid, "succeeded")
	for _, tp := range []*tamper{
		{on: getCall, field: "amount", value: amount - 1},
		{on: getCall, field: "currency", value: "eur"},
		{on: getCall, field: "reference", value: "ord-999999"},
	} {
		proxyTamper.Store(tp)
		expect(t, syncOrder(t, id), 502, "GATEWAY_ERROR")
		mustOrder(t, id, "paying", pid)
	}
	proxyTamper.Store(nil)
	expect(t, syncOrder(t, id), 200, "")
	mustOrder(t, id, "paid", pid)
	mustEvents(t, id, "created,payment_started,paid")
}

func TestF20_WebhookRacesPayAnswer(t *testing.T) {
	faults(t)
	id, amount := newOrder(t)
	h := newHold(createCall)
	proxyHold.Store(h)
	var payR resp
	var payErr error
	done := make(chan struct{})
	go func() { defer close(done); payR, payErr = doReq("POST", orderURL+"/orders/"+id+"/pay", nil, nil) }()
	select {
	case <-h.arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("pay never reached pay-gw")
	}
	in := mustOneIntent(t, id)
	pid := str(in["id"])
	var hookCode int
	settled := make(chan struct{})
	go func() {
		defer close(settled)
		r, err := doReq("POST", gwURL+"/_test/payment_intents/"+pid+"/settle", map[string]string{"status": "succeeded"}, nil)
		if err == nil {
			wh, _ := r.Body["webhook"].(map[string]any)
			hookCode = int(num(wh["status_code"]))
		}
	}()
	time.Sleep(300 * time.Millisecond)
	close(h.release)
	<-done
	<-settled
	if payErr != nil {
		t.Fatal(payErr)
	}
	expect(t, payR, 200, "")
	if s := str(payR.Body["status"]); (s != "paying" && s != "paid") || str(payR.Body["payment_id"]) != pid {
		t.Fatalf("pay answer: %s", payR.Raw)
	}
	if hookCode != 200 && hookCode != 404 {
		t.Fatalf("webhook that raced the pay answer got %d, want 200 (applied) or 404 (payment not yet known)", hookCode)
	}
	if str(getOrder(t, id)["status"]) == "paying" {
		expect(t, syncOrder(t, id), 200, "")
	}
	mustOrder(t, id, "paid", pid)
	mustEvents(t, id, "created,payment_started,paid")
	mustOneIntent(t, id)
	mustIntent(t, pid, id, amount, "cny", "succeeded")
}

func TestF21_PayCancelRulesAndPrecedence(t *testing.T) {
	faults(t)
	expect(t, pay(t, "ord-000103"), 409, "ORDER_NOT_PAYABLE") // seeded cancelled order
	mustNoIntent(t, "ord-000103")
	expect(t, pay(t, "ord-does-not-exist"), 404, "NOT_FOUND")

	id, _, pid := paying(t)
	expect(t, call(t, "POST", orderURL+"/orders/"+id+"/cancel", nil), 409, "ORDER_NOT_CANCELLABLE")
	cancelled, _ := newOrder(t)
	expect(t, call(t, "POST", orderURL+"/orders/"+cancelled+"/cancel", nil), 200, "")

	// During an outage: 404 and 409 win over 502; a paying order needs no gateway call.
	proxyMode.Store(1)
	expect(t, pay(t, "ord-does-not-exist"), 404, "NOT_FOUND")
	expect(t, pay(t, cancelled), 409, "ORDER_NOT_PAYABLE")
	r := pay(t, id)
	expect(t, r, 200, "")
	if str(r.Body["payment_id"]) != pid {
		t.Fatalf("pay on a paying order during an outage: %s", r.Raw)
	}
	resetFaults()
	mustNoIntent(t, cancelled)
	settle(t, pid, "succeeded")
	expect(t, call(t, "POST", orderURL+"/orders/"+id+"/cancel", nil), 409, "ORDER_NOT_CANCELLABLE")

	// Cancel while the order's payment is talking to pay-gw: must not succeed.
	id2, _ := newOrder(t)
	h := newHold(createCall)
	proxyHold.Store(h)
	payDone := make(chan resp, 1)
	go func() { r, _ := doReq("POST", orderURL+"/orders/"+id2+"/pay", nil, nil); payDone <- r }()
	select {
	case <-h.arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("pay never reached pay-gw")
	}
	cancelDone := make(chan resp, 1)
	go func() { r, _ := doReq("POST", orderURL+"/orders/"+id2+"/cancel", nil, nil); cancelDone <- r }()
	time.Sleep(300 * time.Millisecond)
	close(h.release)
	pr, cr := <-payDone, <-cancelDone
	expect(t, pr, 200, "")
	if cr.Status != 409 || cr.errCode() != "ORDER_NOT_CANCELLABLE" {
		t.Fatalf("cancel during an in-flight payment: want 409 ORDER_NOT_CANCELLABLE, got %d: %s", cr.Status, cr.Raw)
	}
	mustOrder(t, id2, "paying", str(pr.Body["payment_id"]))
	mustEvents(t, id2, "created,payment_started")
}

func TestF22_SeededOrdersPayInTheirCurrency(t *testing.T) {
	faults(t)
	for _, c := range []struct {
		id, cur string
		amount  int64
	}{{"ord-000102", "usd", 2599}, {"ord-000104", "eur", 12050}, {"ord-000101", "cny", 31800}} {
		pid := mustPay(t, c.id)
		mustOneIntent(t, c.id)
		mustIntent(t, pid, c.id, c.amount, c.cur, "processing")
		if code := settle(t, pid, "succeeded"); code != 200 {
			t.Fatalf("%s: genuine webhook answered %d", c.id, code)
		}
		mustOrder(t, c.id, "paid", pid)
		mustEvents(t, c.id, "created,payment_started,paid")
	}
}

// The create answer is lost, the intent settles meanwhile (its webhook lost as
// well), and the retried pay gets the settled intent replayed by pay-gw: the
// order moves straight to paid / failed (TASK.md §1, pending case).
func TestF23_RetryGetsAlreadySettledIntent(t *testing.T) {
	faults(t)
	for _, c := range []struct{ settle, status, events string }{
		{"succeeded", "paid", "created,payment_started,paid"},
		{"failed", "failed", "created,payment_started,payment_failed"},
	} {
		resetFaults()
		id, amount := newOrder(t)
		proxyMode.Store(3) // pay-gw creates the intent, order-svc never hears back
		expect(t, pay(t, id), 502, "GATEWAY_ERROR")
		mustOrder(t, id, "pending", "")
		mustEvents(t, id, "created")
		in := mustOneIntent(t, id)
		pid := str(in["id"])
		relayMode.Store(1) // the settlement webhook is lost too
		settle(t, pid, c.settle)
		mustOrder(t, id, "pending", "")
		proxyMode.Store(0)
		r := pay(t, id)
		expect(t, r, 200, "")
		if str(r.Body["status"]) != c.status || str(r.Body["payment_id"]) != pid {
			t.Fatalf("retried pay after the intent %s: want status=%s payment_id=%s, got %s", c.settle, c.status, pid, r.Raw)
		}
		mustOrder(t, id, c.status, pid)
		mustEvents(t, id, c.events)
		mustOneIntent(t, id)
		mustIntent(t, pid, id, amount, "cny", c.settle)
		// The lost webhook arriving late changes nothing.
		d := lastDelivery(t, pid)
		expect(t, webhook(t, d.Body, d.Sig), 200, "")
		mustOrder(t, id, c.status, pid)
		mustEvents(t, id, c.events)
	}
}
