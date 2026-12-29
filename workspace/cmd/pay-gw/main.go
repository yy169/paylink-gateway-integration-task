// Command pay-gw runs the paylink mock payment gateway (a third-party service;
// see docs/pay-gw-api.md).
//
//	PAYGW_ADDR            listen address                         (default :8090)
//	PAYGW_API_KEY         bearer token callers must send         (default sk_test_local)
//	PAYGW_WEBHOOK_SECRET  HMAC key for Paylink-Signature         (default whsec_local)
//	PAYGW_CALLBACK_URL    webhook target, empty = no webhooks    (default http://127.0.0.1:8080/webhooks/paylink)
//	PAYGW_LATENCY_MS      processing time of an intent create    (default 0)
//	PAYGW_AUTO_SETTLE_MS  > 0: intents succeed after this long   (default 0 = settle via /_test only)
package main

import (
	"log"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/yy169/paylink/internal/paygw"
)

func env(k, def string) string {
	if v, ok := os.LookupEnv(k); ok {
		return v
	}
	return def
}

func ms(k string) time.Duration {
	n, err := strconv.Atoi(env(k, "0"))
	if err != nil || n < 0 {
		log.Fatalf("%s must be a non-negative integer", k)
	}
	return time.Duration(n) * time.Millisecond
}

func main() {
	addr := env("PAYGW_ADDR", ":8090")
	g := paygw.New(paygw.Config{
		APIKey:        env("PAYGW_API_KEY", "sk_test_local"),
		WebhookSecret: env("PAYGW_WEBHOOK_SECRET", "whsec_local"),
		CallbackURL:   env("PAYGW_CALLBACK_URL", "http://127.0.0.1:8080/webhooks/paylink"),
		Latency:       ms("PAYGW_LATENCY_MS"),
		AutoSettle:    ms("PAYGW_AUTO_SETTLE_MS"),
	})
	srv := &http.Server{Addr: addr, Handler: g.Handler(), ReadHeaderTimeout: 5 * time.Second}
	log.Printf("pay-gw listening on %s", addr)
	log.Fatal(srv.ListenAndServe())
}
