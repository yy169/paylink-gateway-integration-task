// Package verifier is a black-box acceptance suite for the paylink task.
//
// It builds ./cmd/order-svc from $WORKSPACE and starts it on a free port with
// the verifier's own seed data. The payment gateway is the verifier's own copy
// of pay-gw (package paygw, identical to workspace/internal/paygw), run in
// process, so a solver cannot weaken the gateway. Traffic is wired like this:
//
//	order-svc --(fault-injection proxy)--> pay-gw --(webhook relay)--> order-svc
//
// Gateway state (intents, their status, how many exist per order) is always
// read from pay-gw's own query endpoints, never from order-svc's answers.
package verifier

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"paylink-verifier/paygw"
)

var (
	orderURL string // order-svc under test
	gwURL    string // pay-gw, direct (the verifier's view)
	apiKey   string // random per run
	secret   string // webhook secret, random per run

	// proxyMode controls the proxy between order-svc and pay-gw:
	// 0 = forward, 1 = answer 503, 2 = drop the connection without forwarding,
	// 3 = forward to pay-gw, then drop the connection instead of answering
	// (pay-gw did the work, but order-svc never hears about it).
	proxyMode atomic.Int32
	// proxyDropOnce applies mode 3 to ONE matching request only, then clears
	// itself, so a retry by order-svc goes through normally.
	proxyDropOnce atomic.Pointer[match]
	// proxyDelayMS delays every request before it is forwarded. If order-svc
	// gives up during the delay, nothing is forwarded.
	proxyDelayMS atomic.Int32
	// proxyTamper rewrites one top-level field of pay-gw's JSON answers.
	proxyTamper atomic.Pointer[tamper]
	// proxyHold forwards the first matching request, then holds its answer
	// until release is closed (arrived is closed once pay-gw has answered).
	proxyHold atomic.Pointer[hold]

	// relayMode controls the webhook relay between pay-gw and order-svc:
	// 0 = forward, 1 = answer 503 without forwarding (webhook lost).
	relayMode atomic.Int32
	relayMu   sync.Mutex
	relayLog  []delivery // every webhook pay-gw sent, forwarded or not

	client = &http.Client{Timeout: 10 * time.Second}
)

type match struct{ method, prefix string }

func (m *match) hit(r *http.Request) bool {
	return r.Method == m.method && strings.HasPrefix(r.URL.Path, m.prefix)
}

var (
	createCall = match{http.MethodPost, "/v1/payment_intents"}
	getCall    = match{http.MethodGet, "/v1/payment_intents/"}
)

type tamper struct {
	on    match
	field string
	value any
}

type hold struct {
	on      match
	arrived chan struct{}
	release chan struct{}
	used    atomic.Bool
}

func newHold(m match) *hold {
	return &hold{on: m, arrived: make(chan struct{}), release: make(chan struct{})}
}

type delivery struct {
	Sig       string
	Body      []byte
	PaymentID string
	Type      string
}

func exeSuffix() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func dumpLogs(dir string) {
	b, err := os.ReadFile(filepath.Join(dir, "order-svc.log"))
	if err != nil {
		return
	}
	if len(b) > 8192 {
		b = b[len(b)-8192:]
	}
	fmt.Fprintf(os.Stderr, "---- order-svc log (tail) ----\n%s\n", b)
}

func freePort() (string, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	defer l.Close()
	return l.Addr().String(), nil
}

// waitHealthy waits until base answers /healthz with 200 while the service
// process is still running (another process may have taken the port).
func waitHealthy(base string, exited <-chan struct{}) error {
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-exited:
			return fmt.Errorf("%s: service exited before it became healthy (port taken?)", base)
		default:
		}
		resp, err := client.Get(base + "/healthz")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				select {
				case <-exited:
					return fmt.Errorf("%s: service exited; /healthz was answered by another process", base)
				case <-time.After(500 * time.Millisecond):
					return nil
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("%s did not become healthy", base)
}

func serve(h http.Handler) (string, func()) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(l)
	return "http://" + l.Addr().String(), func() { _ = srv.Shutdown(context.Background()) }
}

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	ws := os.Getenv("WORKSPACE")
	if ws == "" {
		fmt.Fprintln(os.Stderr, "WORKSPACE must point at the workspace to verify")
		return 2
	}
	ws, _ = filepath.Abs(ws)
	fixtures, _ := filepath.Abs("fixtures")
	bin, err := os.MkdirTemp("", "paylink-bin-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	defer os.RemoveAll(bin)
	buildArgs := []string{"build"}
	if os.Getenv("VERIFIER_BUILD_RACE") == "1" {
		buildArgs = append(buildArgs, "-race")
	}
	exe := filepath.Join(bin, "order-svc"+exeSuffix())
	cmd := exec.Command("go", append(buildArgs, "-o", exe, "./cmd/order-svc")...)
	cmd.Dir = ws
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "build order-svc failed: %v\n", err)
		return 2
	}
	logDir := os.Getenv("SERVICE_LOG_DIR")
	if logDir == "" {
		logDir = bin
	}
	apiKey = "sk_test_" + randHex(8)
	secret = "whsec_" + randHex(16)

	// Webhook relay: pay-gw -> relay -> order-svc.
	relayURL, stopRelay := serve(http.HandlerFunc(relayHandler))
	defer stopRelay()

	// pay-gw (the verifier's own copy).
	gw := paygw.New(paygw.Config{
		APIKey: apiKey, WebhookSecret: secret,
		CallbackURL: relayURL + "/webhooks/paylink",
		Latency:     150 * time.Millisecond,
	})
	var stopGW func()
	gwURL, stopGW = serve(gw.Handler())
	defer stopGW()

	// Fault-injection proxy: order-svc -> proxy -> pay-gw.
	target, _ := url.Parse(gwURL)
	rp := httputil.NewSingleHostReverseProxy(target)
	rp.ErrorLog = log.New(io.Discard, "", 0) // injected faults make the proxy log noise
	proxyURL, stopProxy := serve(proxyHandler(rp))
	defer stopProxy()

	var lastErr error
	var stopOrd func()
	for attempt := 0; attempt < 5 && stopOrd == nil; attempt++ {
		addr, err := freePort()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		c := exec.Command(exe)
		c.Dir = ws
		c.Env = append(os.Environ(),
			"ORDER_ADDR="+addr,
			"ORDERS_FILE="+filepath.Join(fixtures, "orders.json"),
			"PAYLINK_URL="+proxyURL,
			"PAYLINK_API_KEY="+apiKey,
			"PAYLINK_WEBHOOK_SECRET="+secret,
		)
		f, err := os.Create(filepath.Join(logDir, "order-svc.log"))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		c.Stdout, c.Stderr = f, f
		err = c.Start()
		f.Close()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		exited := make(chan struct{})
		go func() { _ = c.Wait(); close(exited) }()
		var once sync.Once
		stop := func() { once.Do(func() { _ = c.Process.Kill(); <-exited }) }
		base := "http://" + addr
		if lastErr = waitHealthy(base, exited); lastErr != nil {
			stop()
			continue
		}
		orderURL, stopOrd = base, stop
	}
	if stopOrd == nil {
		fmt.Fprintf(os.Stderr, "order-svc: %v\n", lastErr)
		dumpLogs(logDir)
		return 2
	}
	defer stopOrd()
	code := m.Run()
	stopOrd() // stop (and wait for) the service before its log is read
	if raceReported(logDir) {
		fmt.Fprintln(os.Stderr, "FAIL: the service under test reported WARNING: DATA RACE")
		code = 1
	}
	if code != 0 {
		dumpLogs(logDir)
	}
	return code
}

func relayHandler(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	d := delivery{Sig: r.Header.Get(paygw.SignatureHeader), Body: body}
	var ev paygw.Event
	if json.Unmarshal(body, &ev) == nil {
		d.PaymentID, d.Type = ev.Data.PaymentIntent.ID, ev.Type
	}
	relayMu.Lock()
	relayLog = append(relayLog, d)
	relayMu.Unlock()
	if relayMode.Load() == 1 {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	resp, err := postWebhook(body, d.Sig)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	w.WriteHeader(resp.Status)
	io.WriteString(w, resp.Raw)
}

func proxyHandler(rp *httputil.ReverseProxy) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if d := proxyDelayMS.Load(); d > 0 {
			select {
			case <-time.After(time.Duration(d) * time.Millisecond):
			case <-r.Context().Done():
				return // order-svc gave up: forward nothing
			}
		}
		drop := func() {
			if hj, ok := w.(http.Hijacker); ok {
				if c, _, err := hj.Hijack(); err == nil {
					c.Close()
				}
			}
		}
		if p := proxyDropOnce.Load(); p != nil && p.hit(r) && proxyDropOnce.CompareAndSwap(p, nil) {
			rp.ServeHTTP(httptest.NewRecorder(), r)
			drop()
			return
		}
		switch proxyMode.Load() {
		case 1:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			io.WriteString(w, `{"error":{"code":"service_unavailable","message":"injected outage"}}`)
			return
		case 2:
			drop()
			return
		case 3:
			rp.ServeHTTP(httptest.NewRecorder(), r)
			drop()
			return
		}
		rec := httptest.NewRecorder()
		rp.ServeHTTP(rec, r)
		if h := proxyHold.Load(); h != nil && h.on.hit(r) && h.used.CompareAndSwap(false, true) {
			close(h.arrived)
			select {
			case <-h.release:
			case <-time.After(8 * time.Second):
			}
		}
		body := rec.Body.Bytes()
		if tp := proxyTamper.Load(); tp != nil && tp.on.hit(r) {
			var m map[string]any
			if json.Unmarshal(body, &m) == nil {
				if _, ok := m[tp.field]; ok {
					m[tp.field] = tp.value
					body, _ = json.Marshal(m)
				}
			}
		}
		for k, v := range rec.Header() {
			w.Header()[k] = v
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(rec.Code)
		w.Write(body)
	})
}

// resetFaults puts proxy and relay back to normal forwarding.
func resetFaults() {
	proxyMode.Store(0)
	proxyDropOnce.Store(nil)
	proxyDelayMS.Store(0)
	proxyTamper.Store(nil)
	if h := proxyHold.Swap(nil); h != nil && h.used.Load() {
		select {
		case <-h.release:
		default:
			close(h.release)
		}
	}
	relayMode.Store(0)
}

// faults registers resetFaults for the end of the test (and resets now).
func faults(t *testing.T) {
	t.Helper()
	resetFaults()
	t.Cleanup(resetFaults)
}

// ---- HTTP helpers ----

type resp struct {
	Status int
	Body   map[string]any
	Raw    string
}

func (r resp) errCode() string {
	if e, ok := r.Body["error"].(map[string]any); ok {
		s, _ := e["code"].(string)
		return s
	}
	return ""
}

// doReq performs one request; it never calls t.Fatal, so it is safe in goroutines.
func doReq(method, u string, body any, hdr map[string]string) (resp, error) {
	var rdr io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rdr = strings.NewReader(b)
	case []byte:
		rdr = bytes.NewReader(b)
	default:
		j, _ := json.Marshal(b)
		rdr = bytes.NewReader(j)
	}
	req, err := http.NewRequest(method, u, rdr)
	if err != nil {
		return resp{}, err
	}
	if rdr != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	hr, err := client.Do(req)
	if err != nil {
		return resp{}, fmt.Errorf("%s %s: %v", method, u, err)
	}
	defer hr.Body.Close()
	raw, _ := io.ReadAll(hr.Body)
	out := resp{Status: hr.StatusCode, Raw: string(raw)}
	_ = json.Unmarshal(raw, &out.Body)
	return out, nil
}

func call(t *testing.T, method, u string, body any) resp {
	t.Helper()
	r, err := doReq(method, u, body, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func expect(t *testing.T, r resp, status int, code string) {
	t.Helper()
	if r.Status != status {
		t.Fatalf("want HTTP %d, got %d: %s", status, r.Status, r.Raw)
	}
	if code != "" && r.errCode() != code {
		t.Fatalf("want error code %q, got %q: %s", code, r.errCode(), r.Raw)
	}
}

func num(v any) int64 {
	f, _ := v.(float64)
	return int64(f)
}

func str(v any) string { s, _ := v.(string); return s }

func raceReported(dir string) bool {
	logs, _ := filepath.Glob(filepath.Join(dir, "*.log"))
	for _, l := range logs {
		if b, err := os.ReadFile(l); err == nil && strings.Contains(string(b), "WARNING: DATA RACE") {
			return true
		}
	}
	return false
}

// ---- order-svc helpers ----

var custSeq atomic.Int32

func newCustomer() string { return fmt.Sprintf("cust-%d-%d", time.Now().UnixNano(), custSeq.Add(1)) }

type item struct {
	SKU   string `json:"sku"`
	Qty   int    `json:"qty"`
	Price int64  `json:"unit_price_cents"`
}

func createOrder(t *testing.T, currency string, items ...item) map[string]any {
	t.Helper()
	r := call(t, "POST", orderURL+"/orders", map[string]any{"customer_id": newCustomer(), "currency": currency, "items": items})
	expect(t, r, 201, "")
	return r.Body
}

// newOrder creates a CNY order with a distinct amount.
var amountSeq atomic.Int64

func newOrder(t *testing.T) (string, int64) {
	t.Helper()
	price := 1000 + amountSeq.Add(7)
	o := createOrder(t, "CNY", item{"VF-ITEM", 2, price})
	return str(o["id"]), 2 * price
}

func getOrder(t *testing.T, id string) map[string]any {
	t.Helper()
	r := call(t, "GET", orderURL+"/orders/"+id, nil)
	expect(t, r, 200, "")
	return r.Body
}

func pay(t *testing.T, id string) resp {
	t.Helper()
	return call(t, "POST", orderURL+"/orders/"+id+"/pay", nil)
}

func syncOrder(t *testing.T, id string) resp {
	t.Helper()
	return call(t, "POST", orderURL+"/orders/"+id+"/sync", nil)
}

// mustPay pays a pending order and returns its payment id (status paying).
func mustPay(t *testing.T, id string) string {
	t.Helper()
	r := pay(t, id)
	expect(t, r, 200, "")
	if str(r.Body["status"]) != "paying" || str(r.Body["payment_id"]) == "" {
		t.Fatalf("pay: want status paying with a payment_id: %s", r.Raw)
	}
	return str(r.Body["payment_id"])
}

func eventTypes(t *testing.T, id string) string {
	t.Helper()
	r := call(t, "GET", orderURL+"/orders/"+id+"/events", nil)
	expect(t, r, 200, "")
	var out []string
	evs, _ := r.Body["events"].([]any)
	for _, e := range evs {
		m, _ := e.(map[string]any)
		out = append(out, str(m["type"]))
	}
	return strings.Join(out, ",")
}

func mustEvents(t *testing.T, id, want string) {
	t.Helper()
	if got := eventTypes(t, id); got != want {
		t.Fatalf("events of %s = %q, want %q", id, got, want)
	}
}

// mustOrder checks an order's status and payment_id ("" = must be absent/empty).
func mustOrder(t *testing.T, id, status, pid string) map[string]any {
	t.Helper()
	o := getOrder(t, id)
	if str(o["status"]) != status || str(o["payment_id"]) != pid {
		t.Fatalf("order %s: want status=%s payment_id=%q, got status=%v payment_id=%v", id, status, pid, o["status"], o["payment_id"])
	}
	return o
}

// ---- pay-gw helpers (the gateway's own view) ----

func gwCall(t *testing.T, method, path string, body any, hdr map[string]string) resp {
	t.Helper()
	h := map[string]string{"Authorization": "Bearer " + apiKey}
	for k, v := range hdr {
		h[k] = v
	}
	r, err := doReq(method, gwURL+path, body, h)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// gwIntents lists the intents pay-gw holds for a reference (order id).
func gwIntents(t *testing.T, ref string) []map[string]any {
	t.Helper()
	r := gwCall(t, "GET", "/v1/payment_intents?reference="+url.QueryEscape(ref), nil, nil)
	expect(t, r, 200, "")
	var out []map[string]any
	data, _ := r.Body["data"].([]any)
	for _, d := range data {
		m, _ := d.(map[string]any)
		out = append(out, m)
	}
	return out
}

// mustOneIntent checks pay-gw holds exactly one intent for ref and returns it.
func mustOneIntent(t *testing.T, ref string) map[string]any {
	t.Helper()
	ins := gwIntents(t, ref)
	if len(ins) != 1 {
		t.Fatalf("pay-gw holds %d payment intents for %s, want exactly 1: %v", len(ins), ref, ins)
	}
	return ins[0]
}

func mustNoIntent(t *testing.T, ref string) {
	t.Helper()
	if ins := gwIntents(t, ref); len(ins) != 0 {
		t.Fatalf("pay-gw holds %d payment intents for %s, want none: %v", len(ins), ref, ins)
	}
}

func gwIntent(t *testing.T, pid string) map[string]any {
	t.Helper()
	r := gwCall(t, "GET", "/v1/payment_intents/"+pid, nil, nil)
	expect(t, r, 200, "")
	return r.Body
}

// settle finishes an intent at pay-gw; it returns the status code order-svc
// answered pay-gw's webhook with (0 when not delivered).
func settle(t *testing.T, pid, status string) int {
	t.Helper()
	r := gwCall(t, "POST", "/_test/payment_intents/"+pid+"/settle", map[string]string{"status": status}, nil)
	expect(t, r, 200, "")
	wh, _ := r.Body["webhook"].(map[string]any)
	return int(num(wh["status_code"]))
}

// ---- webhooks ----

func postWebhook(body []byte, sig string) (resp, error) {
	hdr := map[string]string{}
	if sig != "" {
		hdr[paygw.SignatureHeader] = sig
	}
	return doReq("POST", orderURL+"/webhooks/paylink", body, hdr)
}

func webhook(t *testing.T, body []byte, sig string) resp {
	t.Helper()
	r, err := postWebhook(body, sig)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

var evSeq atomic.Int32

// event builds a webhook body like pay-gw sends.
func event(typ, pid, ref string, amount int64, currency string) []byte {
	b, _ := json.Marshal(map[string]any{
		"id": fmt.Sprintf("evt_vf_%d", evSeq.Add(1)), "type": typ, "created": time.Now().Unix(),
		"data": map[string]any{"payment_intent": map[string]any{
			"id": pid, "object": "payment_intent", "amount": amount, "currency": currency,
			"reference": ref, "status": strings.TrimPrefix(typ, "payment."), "created": time.Now().Unix(),
		}},
	})
	return b
}

// signAt signs body with the shared secret at unix time t (offset from now).
func signAt(body []byte, offset time.Duration) string {
	return paygw.Sign(secret, time.Now().Add(offset).Unix(), body)
}

func signed(t *testing.T, body []byte) resp {
	t.Helper()
	return webhook(t, body, signAt(body, 0))
}

// lastDelivery returns the newest webhook pay-gw sent for pid.
func lastDelivery(t *testing.T, pid string) delivery {
	t.Helper()
	relayMu.Lock()
	defer relayMu.Unlock()
	for i := len(relayLog) - 1; i >= 0; i-- {
		if relayLog[i].PaymentID == pid {
			return relayLog[i]
		}
	}
	t.Fatalf("pay-gw sent no webhook for %s", pid)
	return delivery{}
}

// signWith signs body with an arbitrary secret at unix time ts.
func signWith(key string, ts int64, body []byte) string { return paygw.Sign(key, ts, body) }

// signWithV1 is the bare v1 value (hex HMAC-SHA256 of "<ts>.<body>").
func signWithV1(key string, ts int64, body []byte) string {
	return hex.EncodeToString(paygw.MAC(key, ts, body))
}

// bodyOnlyMAC is HMAC-SHA256(secret, body): the timestamp is left out.
func bodyOnlyMAC(body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}
