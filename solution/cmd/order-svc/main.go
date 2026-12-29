// Command order-svc serves the order API.
//
//	ORDER_ADDR              listen address                      (default :8080)
//	ORDERS_FILE             seed orders                         (default data/orders.json)
//	PAYLINK_URL             pay-gw base URL                     (default http://127.0.0.1:8090)
//	PAYLINK_API_KEY         bearer token for pay-gw /v1 calls   (default sk_test_local)
//	PAYLINK_WEBHOOK_SECRET  HMAC key of pay-gw webhooks         (default whsec_local)
package main

import (
	"log"
	"net/http"
	"os"
	"time"

	"github.com/yy169/paylink/internal/order"
)

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func main() {
	addr := env("ORDER_ADDR", ":8080")
	store := order.NewStore()
	if err := store.Load(env("ORDERS_FILE", "data/orders.json")); err != nil {
		log.Fatalf("load orders: %v", err)
	}
	cfg := order.Config{
		GatewayURL:    env("PAYLINK_URL", "http://127.0.0.1:8090"),
		APIKey:        env("PAYLINK_API_KEY", "sk_test_local"),
		WebhookSecret: env("PAYLINK_WEBHOOK_SECRET", "whsec_local"),
	}
	srv := &http.Server{
		Addr:              addr,
		Handler:           order.NewServer(store, cfg).Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	log.Printf("order-svc listening on %s, pay-gw at %s", addr, cfg.GatewayURL)
	log.Fatal(srv.ListenAndServe())
}
