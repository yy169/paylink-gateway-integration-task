# 验证记录

**对应代码 commit：`aba1563`**（全部代码、验收器、变异体、脚本和其他文档都在这个 commit 里）。下面各节的命令全部在 `aba1563` 的工作树上、于仓库根目录真实运行，输出为原始输出（未删改），运行于 2026-12-29。紧随其后的提交只修改本文件（`VERIFICATION.md`），不改任何代码、测试或其他文档。所有路径均为相对仓库根目录的相对路径。

## 环境

```
$ go version
go version go1.23.4 linux/arm64
$ uname -srm
Linux 6.12.110+ aarch64
$ git --version
git version 2.47.3
$ go env CGO_ENABLED
0
$ command -v gcc || echo "no gcc"
no gcc
```

- 无数据库、无 Docker、不访问外网；只依赖 Go 标准库。
- **本机没有 cgo/gcc，所以本文件的所有记录都没有启用 `-race`**（`run.sh` 输出里 `step 1/2`、`step 2/2` 后面因此没有 `-race`）。`-race` 路径由 CI（`.github/workflows/ci.yml`，ubuntu 上有 gcc）覆盖；GitHub Actions run 52462269240（commit `d6c4aa6`）已通过：linux (1.22)、linux (1.23) 的 `run.sh solution` / `run.sh workspace`（预期失败）/ `selfcheck.sh` 均以 `-race` 运行并通过，windows 的 `run.sh solution` 通过。链接：https://github.com/yy169/paylink-gateway-integration-task/actions/runs/52462269240
- Windows / macOS 未实跑，只做了交叉编译（见 §5）。

## 1. 参考解通过（退出码 0）：22 项新功能 + 6 项回归全过

```
$ ./verifier/run.sh solution; echo exit=$?
== go version: go version go1.23.4 linux/arm64
== workspace: solution
== step 1/2: workspace vet + unit tests 
?   	github.com/yy169/paylink/cmd/order-svc	[no test files]
?   	github.com/yy169/paylink/cmd/pay-gw	[no test files]
?   	github.com/yy169/paylink/internal/httpx	[no test files]
ok  	github.com/yy169/paylink/internal/order	0.325s
ok  	github.com/yy169/paylink/internal/paygw	0.209s
== step 2/2: black-box verifier 
?   	paylink-verifier/paygw	[no test files]
=== RUN   TestF01_PayCreatesIntentAndWebhookMarksPaid
--- PASS: TestF01_PayCreatesIntentAndWebhookMarksPaid (0.15s)
=== RUN   TestF02_FailedPaymentIsTerminal
--- PASS: TestF02_FailedPaymentIsTerminal (0.15s)
=== RUN   TestF03_PayIsIdempotent
--- PASS: TestF03_PayIsIdempotent (0.15s)
=== RUN   TestF04_ConcurrentPayCreatesOneIntent
--- PASS: TestF04_ConcurrentPayCreatesOneIntent (0.46s)
=== RUN   TestF05_Gateway503
--- PASS: TestF05_Gateway503 (0.45s)
=== RUN   TestF06_GatewayDisconnect
--- PASS: TestF06_GatewayDisconnect (0.46s)
=== RUN   TestF07_LostCreateAnswerNoDoubleCharge
--- PASS: TestF07_LostCreateAnswerNoDoubleCharge (0.46s)
=== RUN   TestF08_LostCreateAnswerOnce
--- PASS: TestF08_LostCreateAnswerOnce (0.15s)
=== RUN   TestF09_GatewayTimeout
--- PASS: TestF09_GatewayTimeout (3.16s)
=== RUN   TestF10_ForgedWebhooksRejected
--- PASS: TestF10_ForgedWebhooksRejected (0.15s)
=== RUN   TestF11_WebhookTimestampWindow
--- PASS: TestF11_WebhookTimestampWindow (0.15s)
=== RUN   TestF12_ReplayedAndDuplicateWebhooks
--- PASS: TestF12_ReplayedAndDuplicateWebhooks (0.31s)
=== RUN   TestF13_OutOfOrderWebhooksNeverDowngrade
--- PASS: TestF13_OutOfOrderWebhooksNeverDowngrade (0.46s)
=== RUN   TestF14_UnknownPaymentRejected
--- PASS: TestF14_UnknownPaymentRejected (0.45s)
=== RUN   TestF15_WebhookAmountCurrencyReferenceMustMatch
--- PASS: TestF15_WebhookAmountCurrencyReferenceMustMatch (0.15s)
=== RUN   TestF16_WebhookBodyValidation
--- PASS: TestF16_WebhookBodyValidation (0.16s)
=== RUN   TestF17_SyncRecoversMissingWebhook
--- PASS: TestF17_SyncRecoversMissingWebhook (0.31s)
=== RUN   TestF18_SyncDuringGatewayFaults
--- PASS: TestF18_SyncDuringGatewayFaults (3.76s)
=== RUN   TestF19_GatewayAnswerMustMatchOrder
--- PASS: TestF19_GatewayAnswerMustMatchOrder (0.15s)
=== RUN   TestF20_WebhookRacesPayAnswer
--- PASS: TestF20_WebhookRacesPayAnswer (0.45s)
=== RUN   TestF21_PayCancelRulesAndPrecedence
--- PASS: TestF21_PayCancelRulesAndPrecedence (0.60s)
=== RUN   TestF22_SeededOrdersPayInTheirCurrency
--- PASS: TestF22_SeededOrdersPayInTheirCurrency (0.45s)
=== RUN   TestR01_Health
--- PASS: TestR01_Health (0.00s)
=== RUN   TestR02_CreateAndGetOrder
--- PASS: TestR02_CreateAndGetOrder (0.00s)
=== RUN   TestR03_CreateValidation
--- PASS: TestR03_CreateValidation (0.00s)
=== RUN   TestR04_ListByCustomer
--- PASS: TestR04_ListByCustomer (0.00s)
=== RUN   TestR05_CancelPendingAndNotFound
--- PASS: TestR05_CancelPendingAndNotFound (0.00s)
=== RUN   TestR06_SeedOrdersFromOrdersFile
--- PASS: TestR06_SeedOrdersFromOrdersFile (0.00s)
PASS
ok  	paylink-verifier	14.217s
exit=0
```

同一 commit 上共连续运行 4 次 `./verifier/run.sh solution`（第 1 次与 §3 的 selfcheck 同时运行，机器处于并行负载下），4 次退出码均为 0。第 2–4 次的最后两行分别为：

```
ok  	paylink-verifier	14.163s
exit=0
ok  	paylink-verifier	14.182s
exit=0
ok  	paylink-verifier	14.185s
exit=0
```

## 2. 初始 workspace 不通过（退出码 1）：22 项新功能全挂，6 项回归全过

验收器失败时会打印 order-svc 的日志尾部（见末尾）。

```
$ ./verifier/run.sh workspace; echo exit=$?
== go version: go version go1.23.4 linux/arm64
== workspace: workspace
== step 1/2: workspace vet + unit tests 
?   	github.com/yy169/paylink/cmd/order-svc	[no test files]
?   	github.com/yy169/paylink/cmd/pay-gw	[no test files]
?   	github.com/yy169/paylink/internal/httpx	[no test files]
ok  	github.com/yy169/paylink/internal/order	0.003s
ok  	github.com/yy169/paylink/internal/paygw	0.206s
== step 2/2: black-box verifier 
?   	paylink-verifier/paygw	[no test files]
=== RUN   TestF01_PayCreatesIntentAndWebhookMarksPaid
    pay_test.go:28: want HTTP 200, got 404: 404 page not found
--- FAIL: TestF01_PayCreatesIntentAndWebhookMarksPaid (0.00s)
=== RUN   TestF02_FailedPaymentIsTerminal
    pay_test.go:48: want HTTP 200, got 404: 404 page not found
--- FAIL: TestF02_FailedPaymentIsTerminal (0.00s)
=== RUN   TestF03_PayIsIdempotent
    pay_test.go:69: want HTTP 200, got 404: 404 page not found
--- FAIL: TestF03_PayIsIdempotent (0.00s)
=== RUN   TestF04_ConcurrentPayCreatesOneIntent
    pay_test.go:112: round 0 call 0: want 200, got 404: 404 page not found
--- FAIL: TestF04_ConcurrentPayCreatesOneIntent (0.00s)
=== RUN   TestF05_Gateway503
    pay_test.go:137: want HTTP 502, got 404: 404 page not found
--- FAIL: TestF05_Gateway503 (0.00s)
=== RUN   TestF06_GatewayDisconnect
    pay_test.go:137: want HTTP 502, got 404: 404 page not found
--- FAIL: TestF06_GatewayDisconnect (0.00s)
=== RUN   TestF07_LostCreateAnswerNoDoubleCharge
    pay_test.go:158: want HTTP 502, got 404: 404 page not found
--- FAIL: TestF07_LostCreateAnswerNoDoubleCharge (0.00s)
=== RUN   TestF08_LostCreateAnswerOnce
    pay_test.go:181: pay did not call pay-gw POST /v1/payment_intents
--- FAIL: TestF08_LostCreateAnswerOnce (0.00s)
=== RUN   TestF09_GatewayTimeout
    pay_test.go:212: want HTTP 502, got 404: 404 page not found
--- FAIL: TestF09_GatewayTimeout (0.00s)
=== RUN   TestF10_ForgedWebhooksRejected
    pay_test.go:233: want HTTP 200, got 404: 404 page not found
--- FAIL: TestF10_ForgedWebhooksRejected (0.00s)
=== RUN   TestF11_WebhookTimestampWindow
    pay_test.go:261: want HTTP 200, got 404: 404 page not found
--- FAIL: TestF11_WebhookTimestampWindow (0.00s)
=== RUN   TestF12_ReplayedAndDuplicateWebhooks
    pay_test.go:284: want HTTP 200, got 404: 404 page not found
--- FAIL: TestF12_ReplayedAndDuplicateWebhooks (0.00s)
=== RUN   TestF13_OutOfOrderWebhooksNeverDowngrade
    pay_test.go:331: want HTTP 200, got 404: 404 page not found
--- FAIL: TestF13_OutOfOrderWebhooksNeverDowngrade (0.00s)
=== RUN   TestF14_UnknownPaymentRejected
    pay_test.go:359: want HTTP 200, got 404: 404 page not found
--- FAIL: TestF14_UnknownPaymentRejected (0.00s)
=== RUN   TestF15_WebhookAmountCurrencyReferenceMustMatch
    pay_test.go:383: want HTTP 200, got 404: 404 page not found
--- FAIL: TestF15_WebhookAmountCurrencyReferenceMustMatch (0.00s)
=== RUN   TestF16_WebhookBodyValidation
    pay_test.go:408: want HTTP 200, got 404: 404 page not found
--- FAIL: TestF16_WebhookBodyValidation (0.00s)
=== RUN   TestF17_SyncRecoversMissingWebhook
    pay_test.go:436: want HTTP 200, got 404: 404 page not found
--- FAIL: TestF17_SyncRecoversMissingWebhook (0.00s)
=== RUN   TestF18_SyncDuringGatewayFaults
    pay_test.go:487: want HTTP 200, got 404: 404 page not found
--- FAIL: TestF18_SyncDuringGatewayFaults (0.00s)
=== RUN   TestF19_GatewayAnswerMustMatchOrder
    pay_test.go:521: want HTTP 502, got 404: 404 page not found
--- FAIL: TestF19_GatewayAnswerMustMatchOrder (0.00s)
=== RUN   TestF20_WebhookRacesPayAnswer
    pay_test.go:562: pay never reached pay-gw
--- FAIL: TestF20_WebhookRacesPayAnswer (5.00s)
=== RUN   TestF21_PayCancelRulesAndPrecedence
    pay_test.go:601: want HTTP 409, got 404: 404 page not found
--- FAIL: TestF21_PayCancelRulesAndPrecedence (0.00s)
=== RUN   TestF22_SeededOrdersPayInTheirCurrency
    pay_test.go:654: want HTTP 200, got 404: 404 page not found
--- FAIL: TestF22_SeededOrdersPayInTheirCurrency (0.00s)
=== RUN   TestR01_Health
--- PASS: TestR01_Health (0.00s)
=== RUN   TestR02_CreateAndGetOrder
--- PASS: TestR02_CreateAndGetOrder (0.00s)
=== RUN   TestR03_CreateValidation
--- PASS: TestR03_CreateValidation (0.00s)
=== RUN   TestR04_ListByCustomer
--- PASS: TestR04_ListByCustomer (0.00s)
=== RUN   TestR05_CancelPendingAndNotFound
--- PASS: TestR05_CancelPendingAndNotFound (0.00s)
=== RUN   TestR06_SeedOrdersFromOrdersFile
--- PASS: TestR06_SeedOrdersFromOrdersFile (0.00s)
FAIL
---- order-svc log (tail) ----
2026/12/29 06:05:42 order-svc listening on 127.0.0.1:42433, pay-gw at http://127.0.0.1:41137

FAIL	paylink-verifier	6.020s
FAIL
exit=1
```

## 3. 验收器自检（退出码 0）

网关副本一致；初始 workspace 失败且回归全过；参考解通过；22 个错误实现各自被具名测试抓到；2 个另一正确实现通过。

```
$ JOBS=4 ./scripts/selfcheck.sh; echo exit=$?
go: go version go1.23.4 linux/arm64
ok   verifier/paygw/gateway.go is identical to workspace/internal/paygw/gateway.go
ok   verifier/paygw/gateway.go is identical to solution/internal/paygw/gateway.go
ok   initial workspace fails: TestF01_PayCreatesIntentAndWebhookMarksPaid,TestF02_FailedPaymentIsTerminal,TestF03_PayIsIdempotent,TestF04_ConcurrentPayCreatesOneIntent,TestF05_Gateway503,TestF06_GatewayDisconnect,TestF07_LostCreateAnswerNoDoubleCharge,TestF08_LostCreateAnswerOnce,TestF09_GatewayTimeout,TestF10_ForgedWebhooksRejected,TestF11_WebhookTimestampWindow,TestF12_ReplayedAndDuplicateWebhooks,TestF13_OutOfOrderWebhooksNeverDowngrade,TestF14_UnknownPaymentRejected,TestF15_WebhookAmountCurrencyReferenceMustMatch,TestF16_WebhookBodyValidation,TestF17_SyncRecoversMissingWebhook,TestF18_SyncDuringGatewayFaults,TestF19_GatewayAnswerMustMatchOrder,TestF20_WebhookRacesPayAnswer,TestF21_PayCancelRulesAndPrecedence,TestF22_SeededOrdersPayInTheirCurrency
ok   initial workspace passes all regression tests (TestR*)
ok   reference solution passes
ok   alt1-global-lock-no-retry (correct alternative) passes
ok   alt2-webhook-waits-for-inflight-pay (correct alternative) passes
ok   m01-key-per-request is caught by: TestF07_LostCreateAnswerNoDoubleCharge,TestF19_GatewayAnswerMustMatchOrder
ok   m02-no-idempotency-key-header is caught by: TestF01_PayCreatesIntentAndWebhookMarksPaid,TestF02_FailedPaymentIsTerminal,TestF03_PayIsIdempotent,TestF04_ConcurrentPayCreatesOneIntent,TestF05_Gateway503,TestF06_GatewayDisconnect,TestF07_LostCreateAnswerNoDoubleCharge,TestF08_LostCreateAnswerOnce,TestF09_GatewayTimeout,TestF10_ForgedWebhooksRejected,TestF11_WebhookTimestampWindow,TestF12_ReplayedAndDuplicateWebhooks,TestF13_OutOfOrderWebhooksNeverDowngrade,TestF14_UnknownPaymentRejected,TestF15_WebhookAmountCurrencyReferenceMustMatch,TestF16_WebhookBodyValidation,TestF17_SyncRecoversMissingWebhook,TestF18_SyncDuringGatewayFaults,TestF19_GatewayAnswerMustMatchOrder,TestF20_WebhookRacesPayAnswer,TestF21_PayCancelRulesAndPrecedence,TestF22_SeededOrdersPayInTheirCurrency
ok   m03-no-order-lock-on-pay is caught by: TestF04_ConcurrentPayCreatesOneIntent,TestF21_PayCancelRulesAndPrecedence
ok   m04-uppercase-currency-to-gateway is caught by: TestF01_PayCreatesIntentAndWebhookMarksPaid,TestF02_FailedPaymentIsTerminal,TestF03_PayIsIdempotent,TestF04_ConcurrentPayCreatesOneIntent,TestF05_Gateway503,TestF06_GatewayDisconnect,TestF07_LostCreateAnswerNoDoubleCharge,TestF08_LostCreateAnswerOnce,TestF09_GatewayTimeout,TestF10_ForgedWebhooksRejected,TestF11_WebhookTimestampWindow,TestF12_ReplayedAndDuplicateWebhooks,TestF13_OutOfOrderWebhooksNeverDowngrade,TestF14_UnknownPaymentRejected,TestF15_WebhookAmountCurrencyReferenceMustMatch,TestF16_WebhookBodyValidation,TestF17_SyncRecoversMissingWebhook,TestF18_SyncDuringGatewayFaults,TestF19_GatewayAnswerMustMatchOrder,TestF20_WebhookRacesPayAnswer,TestF21_PayCancelRulesAndPrecedence,TestF22_SeededOrdersPayInTheirCurrency
ok   m05-signature-not-verified is caught by: TestF10_ForgedWebhooksRejected,TestF11_WebhookTimestampWindow,TestF12_ReplayedAndDuplicateWebhooks
ok   m06-no-timestamp-tolerance is caught by: TestF11_WebhookTimestampWindow
ok   m07-paid-can-become-failed is caught by: TestF12_ReplayedAndDuplicateWebhooks,TestF13_OutOfOrderWebhooksNeverDowngrade,TestF17_SyncRecoversMissingWebhook
ok   m08-webhook-amount-not-checked is caught by: TestF15_WebhookAmountCurrencyReferenceMustMatch
ok   m09-webhook-currency-case-sensitive is caught by: TestF15_WebhookAmountCurrencyReferenceMustMatch
ok   m10-no-gateway-timeout is caught by: TestF09_GatewayTimeout
ok   m11-gateway-error-still-starts-payment is caught by: TestF05_Gateway503,TestF06_GatewayDisconnect,TestF07_LostCreateAnswerNoDoubleCharge,TestF09_GatewayTimeout
ok   m12-webhook-matched-by-reference is caught by: TestF14_UnknownPaymentRejected
ok   m13-sync-trusts-gateway-status-only is caught by: TestF19_GatewayAnswerMustMatchOrder
ok   m14-pay-answer-not-checked is caught by: TestF19_GatewayAnswerMustMatchOrder
ok   m15-processing-moves-order-back is caught by: TestF13_OutOfOrderWebhooksNeverDowngrade
ok   m16-sync-always-asks-gateway is caught by: TestF17_SyncRecoversMissingWebhook,TestF18_SyncDuringGatewayFaults
ok   m17-timestamp-checked-before-signature is caught by: TestF11_WebhookTimestampWindow
ok   m18-mac-over-body-only is caught by: TestF01_PayCreatesIntentAndWebhookMarksPaid,TestF02_FailedPaymentIsTerminal,TestF03_PayIsIdempotent,TestF07_LostCreateAnswerNoDoubleCharge,TestF08_LostCreateAnswerOnce,TestF10_ForgedWebhooksRejected,TestF11_WebhookTimestampWindow,TestF12_ReplayedAndDuplicateWebhooks,TestF13_OutOfOrderWebhooksNeverDowngrade,TestF14_UnknownPaymentRejected,TestF15_WebhookAmountCurrencyReferenceMustMatch,TestF16_WebhookBodyValidation,TestF17_SyncRecoversMissingWebhook,TestF20_WebhookRacesPayAnswer,TestF22_SeededOrdersPayInTheirCurrency
ok   m19-failed-order-payable-again is caught by: TestF02_FailedPaymentIsTerminal
ok   m20-cancel-ignores-inflight-payment is caught by: TestF21_PayCancelRulesAndPrecedence
ok   m21-unknown-event-type-rejected is caught by: TestF16_WebhookBodyValidation
ok   m22-retry-with-new-key-after-error is caught by: TestF07_LostCreateAnswerNoDoubleCharge
selfcheck: all checks passed
exit=0
```

同一 commit 上又运行了第 2 次 `JOBS=4 ./scripts/selfcheck.sh`，结果相同：29 行 `ok`（2 项网关一致性 + 初始失败 + 回归通过 + 参考解通过 + 24 个变异体/另一实现），0 行 `FAIL`，最后两行为：

```
selfcheck: all checks passed
exit=0
```

## 4. 参考解补丁可复现 `solution/`

```
$ cp -r workspace ws-copy && (cd ws-copy && git apply -p1 ../solution.patch) && diff -r ws-copy solution && echo "patch reproduces solution/"; rm -rf ws-copy
patch reproduces solution/
```

## 5. 交叉编译（Windows / macOS，未实跑）

```
$ (cd verifier && GOOS=windows GOARCH=amd64 go test -c -o /dev/null .) && (cd solution && GOOS=windows GOARCH=amd64 go build -o /dev/null ./cmd/order-svc && GOOS=windows GOARCH=amd64 go build -o /dev/null ./cmd/pay-gw) && echo windows ok
windows ok
$ (cd verifier && GOOS=darwin GOARCH=amd64 go test -c -o /dev/null .) && (cd solution && GOOS=darwin GOARCH=amd64 go build -o /dev/null ./cmd/order-svc && GOOS=darwin GOARCH=amd64 go build -o /dev/null ./cmd/pay-gw) && echo darwin ok
darwin ok
```

## 6. 手动联调（`scripts/run-local.sh solution`，pay-gw 1 秒后自动结算并回调）

另开终端运行 `./scripts/run-local.sh solution` 后：

```
$ curl -s -X POST localhost:8080/orders/ord-000002/pay
{"id":"ord-000002","customer_id":"cust-demo-2","items":[{"sku":"KETTLE-1L","qty":1,"unit_price_cents":4599}],"amount_cents":4599,"currency":"USD","status":"paying","payment_id":"pi_000001","created_at":"2026-12-01T09:30:00Z","updated_at":"2026-12-29T06:06:17.093729454Z"}

$ curl -s 'localhost:8090/v1/payment_intents?reference=ord-000002' -H 'Authorization: Bearer sk_test_local'
{"data":[{"id":"pi_000001","object":"payment_intent","amount":4599,"currency":"usd","reference":"ord-000002","status":"processing","created":1798524377}],"object":"list"}

$ sleep 2; curl -s localhost:8080/orders/ord-000002
{"id":"ord-000002","customer_id":"cust-demo-2","items":[{"sku":"KETTLE-1L","qty":1,"unit_price_cents":4599}],"amount_cents":4599,"currency":"USD","status":"paid","payment_id":"pi_000001","created_at":"2026-12-01T09:30:00Z","updated_at":"2026-12-29T06:06:18.095210839Z"}

$ curl -s localhost:8080/orders/ord-000002/events
{"events":[{"type":"created","at":"2026-12-01T09:30:00Z"},{"type":"payment_started","at":"2026-12-29T06:06:17.093729454Z","payment_id":"pi_000001"},{"type":"paid","at":"2026-12-29T06:06:18.095210839Z","payment_id":"pi_000001"}],"order_id":"ord-000002"}

$ curl -s -X POST localhost:8080/orders/ord-000002/pay
{"id":"ord-000002","customer_id":"cust-demo-2","items":[{"sku":"KETTLE-1L","qty":1,"unit_price_cents":4599}],"amount_cents":4599,"currency":"USD","status":"paid","payment_id":"pi_000001","created_at":"2026-12-01T09:30:00Z","updated_at":"2026-12-29T06:06:18.095210839Z"}

$ curl -s -X POST localhost:8080/orders/ord-000003/pay
{"error":{"code":"ORDER_NOT_PAYABLE","message":"order cannot be paid in its current status"}}

$ curl -s -X POST localhost:8080/webhooks/paylink -H 'Paylink-Signature: t=1,v1=00' -d '{}'
{"error":{"code":"INVALID_SIGNATURE","message":"webhook signature rejected"}}
```

（`ord-000003` 是种子数据里已取消的订单；最后一条是伪造签名的 Webhook。）
