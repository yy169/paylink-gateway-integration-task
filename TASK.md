# 任务：order-svc 对接 paylink 支付网关（接口联调）

> English summary: integrate an existing Go order service with a provided mock
> third-party payment gateway (pay-gw) against its documented API: idempotent
> payment creation that is safe to retry (no double charge), signed webhooks with
> timestamp tolerance, out-of-order/duplicate-safe status updates, a status-poll
> fallback when a webhook is missing, and strict amount/currency matching. All
> existing behaviour must keep working.

> 包结构：本仓库同时含初始代码 `workspace/`（解题者在这里改）、参考解 `solution/` 和验收器 `verifier/`。**解题者只拿到本文件和 `workspace/`**；`verifier/` 与 `solution/` 对解题者隐藏，由验收方对解题者改好的目录运行隐藏的验收器（见文末「怎样算完成」）。

## 背景

`workspace/` 是一个小型电商后端的一部分，只用 Go 标准库（Go ≥ 1.22）：

| 组件 | 默认地址 | 说明 |
|---|---|---|
| `cmd/order-svc` | `:8080` | 订单服务（**你要改的**）：下单、查询、按客户列表、事件流、取消未支付订单。数据在内存里，启动时从 `ORDERS_FILE`（默认 `data/orders.json`）加载种子订单 |
| `cmd/pay-gw` | `:8090` | paylink 支付网关的模拟实现，代表**第三方服务**。API 见 [`workspace/docs/pay-gw-api.md`](workspace/docs/pay-gw-api.md)。**不要修改**它（`internal/paygw/`、`cmd/pay-gw/`）：验收时使用验收方自带的同一份网关 |

order-svc 已经通过环境变量拿到了对接所需的配置（见 `cmd/order-svc/main.go`、`internal/order/http.go` 里的 `Config`），但还没有任何支付功能：

| 环境变量 | 含义 |
|---|---|
| `PAYLINK_URL` | pay-gw 基础地址 |
| `PAYLINK_API_KEY` | 调用 pay-gw `/v1/*` 时使用的 API Key（`Authorization: Bearer ...`） |
| `PAYLINK_WEBHOOK_SECRET` | 校验 pay-gw Webhook 签名（`Paylink-Signature`）的密钥 |

现有订单 JSON：`id`、`customer_id`、`items`、`amount_cents`（整数，分）、`currency`（大写 `CNY`/`USD`/`EUR`）、`status`、`payment_id`（没有时省略或为空字符串）、`created_at`、`updated_at`。错误统一为 `{"error":{"code":"...","message":"..."}}`。

现有状态：`pending`（待支付）、`cancelled`（已取消，只有 `pending` 能取消）。

## 你要实现的功能

订单的支付状态机：

```
pending ──POST /orders/{id}/pay──▶ paying ──网关结果──▶ paid   （终态）
                                          └────────────▶ failed （终态）
```

`paid`、`failed`、`cancelled` 都是终态：**一旦进入，任何 Webhook、同步、重试都不能再改变它**（尤其不能 `paid` → `failed`，也不能回到 `paying`）。

事件流（`GET /orders/{id}/events`）在原有 `created`（以及取消时的 `cancelled`）之外，新增三种事件，各自**最多出现一次**：

- `payment_started`：订单第一次记下网关支付意图 id（进入 `paying`）时；
- `paid`：进入 `paid` 时；
- `payment_failed`：进入 `failed` 时。

所以一笔成功支付的订单，事件流精确为 `created, payment_started, paid`；失败为 `created, payment_started, payment_failed`。重复的请求、重复或乱序的 Webhook 不得追加事件。

### 1. `POST /orders/{id}/pay` —— 发起支付

请求体忽略。判定顺序（多个条件同时成立时按此优先）：

1. 订单不存在 → `404 NOT_FOUND`
2. 订单已是 `paying` 或 `paid` → `200` 原样返回订单（**不再调用网关**，不改 `updated_at`，不新建支付意图）
3. 订单是 `failed` 或 `cancelled` → `409 ORDER_NOT_PAYABLE`
4. 订单是 `pending` → 调用网关 `POST /v1/payment_intents`：
   - `amount` = 订单 `amount_cents`，`currency` = 订单币种的**小写**形式，`reference` = 订单 `id`；
   - 必须带 `Idempotency-Key`，并且**这个 Key 只由订单决定**（同一订单的每一次尝试、每一次重试都用同一个 Key），这样网关保证一个订单最多只有一笔支付意图；
   - 网关应答成功，且应答里的 `reference`、`amount`、`currency`（不区分大小写）与订单一致 → 记下 `payment_id` = 支付意图 `id`，订单进入 `paying`，记 `payment_started`；如果应答里的支付意图已经是 `succeeded`/`failed`（例如重试时网关回放了一笔已结算的意图），同时按第 2 节规则把订单推进到 `paid`/`failed`。返回 `200` 和订单。
   - 网关不可达、超时、返回非 2xx、应答无法解析、或应答与订单不一致 → `502 GATEWAY_ERROR`，**订单保持原样**（仍是 `pending`，没有 `payment_id`，不记事件）。之后再次 `pay` 必须能成功，且网关上**仍然只有一笔**该订单的支付意图（包括「网关其实已经创建了意图，只是应答在路上丢了」的情况）。

可靠性要求：

- **调用网关的总超时 ≤ 3 秒**（包含你自己的重试）：网关迟迟不应答时，`pay` 应在约 3 秒内返回 `502`（验收器的容差：网关 5 秒不应答时，要求 4.5 秒内收到 502）。
- 遇到网络错误或 5xx 时你**可以**在超时预算内自动重试（同一个 Key 重试是安全的），也可以直接返回 502 让客户端重试——两种都算对；但**绝不能**换一个新的 Key 重试。
- **并发安全**：同一订单同时收到多个 `pay`，全部返回 `200`、返回同一个 `payment_id`，网关上只有一笔支付意图。注意网关对「同一 Key 的上一个请求还在处理中」会返回 `409 idempotency_in_progress`。
- 支付请求正在和网关通信时，同一订单的 `POST /orders/{id}/cancel` **不得成功**：要么等支付结果出来后按新状态处理（此时订单已是 `paying`，返回 `409 ORDER_NOT_CANCELLABLE`），要么直接返回 `409 ORDER_NOT_CANCELLABLE`。不允许出现「订单已取消、网关上却有这个订单的支付意图」。
- 取消规则不变：只有 `pending` 能取消；`paying`/`paid`/`failed` → `409 ORDER_NOT_CANCELLABLE`。

### 2. `POST /webhooks/paylink` —— 接收网关 Webhook

格式与签名算法见网关文档（`Paylink-Signature: t=<unix 秒>,v1=<hex>`，`v1 = HMAC-SHA256(secret, "<t>.<原始请求体>")`）。判定顺序：

1. 签名头缺失、格式不对、没有 `t` 或没有 `v1`、或没有任何一个 `v1` 与计算结果相等 → `401 INVALID_SIGNATURE`（比较请用常量时间比较，如 `hmac.Equal`）
2. 签名正确，但 `t` 与 order-svc 当前时间相差**超过 300 秒**（过去或未来都算）→ `401 STALE_TIMESTAMP`（防重放）
3. 请求体不是合法的 JSON 对象、字段类型与文档不符（例如 `amount` 是字符串）、或缺 `id` / `type`（非空字符串）→ `400 VALIDATION_ERROR`
4. `type` 不是 `payment.processing` / `payment.succeeded` / `payment.failed` → `200`，忽略（不改任何东西）
5. `data.payment_intent` 缺失，或缺 `id`、`amount`（整数）、`currency`、`reference`（字符串均须非空）→ `400 VALIDATION_ERROR`
6. `data.payment_intent.id` 不是 order-svc 自己通过 `pay` 创建并记录下来的支付意图（包括网关上真实存在、但不是 order-svc 创建的意图）→ `404 UNKNOWN_PAYMENT`，不改任何订单
7. 该意图对应的订单与事件里的 `reference`、`amount`（分，精确相等）、`currency`（不区分大小写）任一不一致 → `409 PAYMENT_MISMATCH`，订单不变
8. 否则 → `200`，按下表更新订单（幂等、乱序安全）：

| 订单当前状态 | `payment.processing` | `payment.succeeded` | `payment.failed` |
|---|---|---|---|
| `paying` | 不变 | → `paid`，记 `paid` | → `failed`，记 `payment_failed` |
| `paid` / `failed` | 不变 | 不变 | 不变 |

重复投递、重放（同一请求在 300 秒内再发一次）都必须返回 `200` 且没有任何副作用；修改了时间戳的旧请求会因签名不符被 `401 INVALID_SIGNATURE` 拒绝。

### 3. `POST /orders/{id}/sync` —— 对账（Webhook 丢失时的兜底）

1. 订单不存在 → `404 NOT_FOUND`
2. 订单不是 `paying` → `200` 原样返回（不调用网关）
3. 订单是 `paying` → 调用网关 `GET /v1/payment_intents/{payment_id}`（总超时 ≤ 3 秒）：
   - 失败（不可达、超时、非 2xx、无法解析），或应答的 `id`、`reference`、`amount`、`currency`（不区分大小写）与订单不一致 → `502 GATEWAY_ERROR`，订单不变；
   - 否则按第 2 节的表格应用意图的 `status`（`processing` / `succeeded` / `failed`），返回 `200` 和订单。

`GET /orders/{id}` 只读，不触发对账。

### 4. 错误码汇总

| 状态码 | `error.code` | 场景 |
|---|---|---|
| 400 | `VALIDATION_ERROR` | Webhook 请求体不合法；下单参数不合法（既有） |
| 401 | `INVALID_SIGNATURE` / `STALE_TIMESTAMP` | Webhook 签名不对 / 时间戳超出 ±300 秒 |
| 404 | `NOT_FOUND` / `UNKNOWN_PAYMENT` | 订单不存在 / Webhook 的支付意图不是 order-svc 创建的 |
| 409 | `ORDER_NOT_PAYABLE` / `ORDER_NOT_CANCELLABLE` / `PAYMENT_MISMATCH` | 终态订单发起支付 / 非 pending 订单取消 / Webhook 与订单金额、币种、单号不符 |
| 502 | `GATEWAY_ERROR` | 调用网关失败或网关应答与订单不符 |

验收只比对状态码、`error.code` 和业务字段，**不比对错误文案**。

### 5. 不能破坏的既有行为

健康检查；`POST /orders`（金额 = Σ qty × unit_price_cents，各类校验 400、拒绝未知字段与多余内容、`currency` 必须是大写 `CNY`/`USD`/`EUR`）；`GET /orders/{id}`；`GET /orders?customer_id=`（缺参数 400、未知客户返回空数组）；`GET /orders/{id}/events`；取消 `pending` 订单及重复取消幂等；从 `ORDERS_FILE` 加载种子订单、新订单号接在种子订单号之后——全部保持不变。`workspace` 自带的单元测试必须继续通过，且 `go vet ./...` 无报错。

## 约束

- 只用 Go 标准库，不要引入第三方依赖，不要改 `go.mod` 的 module 路径。
- 不要修改 pay-gw（`internal/paygw/`、`cmd/pay-gw/`）及其文档。
- order-svc 的启动方式和环境变量（`ORDER_ADDR`、`ORDERS_FILE`、`PAYLINK_URL`、`PAYLINK_API_KEY`、`PAYLINK_WEBHOOK_SECRET`）保持不变；不要写死 API Key 或 Webhook 密钥（验收时每次运行都是随机值）。
- 数据保存在内存中即可。

## 本地联调

```bash
cd workspace
PAYGW_AUTO_SETTLE_MS=500 go run ./cmd/pay-gw &          # :8090，意图 0.5 秒后自动成功并回调 :8080
go run ./cmd/order-svc &                                  # :8080
curl -s -X POST localhost:8080/orders/ord-000001/pay
sleep 1; curl -s localhost:8080/orders/ord-000001         # 期望 "status":"paid"
curl -s 'localhost:8090/v1/payment_intents?reference=ord-000001' -H 'Authorization: Bearer sk_test_local'
```

不开 `PAYGW_AUTO_SETTLE_MS` 时，可用 `POST localhost:8090/_test/payment_intents/<id>/settle -d '{"status":"failed"}'` 手动结算。

## 怎样算完成

验收方会对你改好的目录运行隐藏的验收器（你拿不到它，下面是验收方执行的命令）：

```bash
./verifier/run.sh <解题者改好的 workspace 目录>      # 退出码 0 即通过
```

它依次做两件事：

1. 在你的目录里运行 `go vet ./...` 和 `go test ./...`（你自带的单元测试，有 gcc 时加 `-race`）——都必须通过；
2. 从你的目录编译 order-svc，用验收方自己的种子数据、随机的 API Key 和 Webhook 密钥在随机端口启动，并启动验收方自带的 pay-gw；只通过 HTTP 黑盒检查本文件写明的全部行为（新功能 + 既有行为回归）。网关侧的状态（某订单有几笔支付意图、意图的金额/币种/状态）一律直接向 pay-gw 查询；验收器在 order-svc 与 pay-gw 之间插入代理来模拟网关故障、超时、应答丢失和应答被篡改，在 pay-gw 与 order-svc 之间插入中继来模拟 Webhook 丢失，并自行构造伪造、过期、重放、乱序和金额不符的 Webhook。

所以只改单元测试、写死返回值、绕过签名校验或修改网关都过不了。
