# paylink 支付网关（pay-gw）API 文档

> pay-gw 模拟的是**第三方支付网关**：它不归你维护，**不要修改** `internal/paygw/` 和 `cmd/pay-gw/`。验收时使用的是验收方自带的、与本仓库完全相同的一份 pay-gw，你对它的任何改动都不会生效。

## 启动

```bash
go run ./cmd/pay-gw
```

| 环境变量 | 含义 | 默认值 |
|---|---|---|
| `PAYGW_ADDR` | 监听地址 | `:8090` |
| `PAYGW_API_KEY` | 调用方必须携带的 API Key | `sk_test_local` |
| `PAYGW_WEBHOOK_SECRET` | Webhook 签名密钥 | `whsec_local` |
| `PAYGW_CALLBACK_URL` | Webhook 投递地址；空字符串 = 不投递 | `http://127.0.0.1:8080/webhooks/paylink` |
| `PAYGW_LATENCY_MS` | 创建支付意图的处理耗时（毫秒） | `0` |
| `PAYGW_AUTO_SETTLE_MS` | 大于 0 时，支付意图在该毫秒数后自动成功并投递 Webhook；0 = 只能通过测试接口结算 | `0` |

## 通用约定

- 所有 `/v1/*` 接口都要求请求头 `Authorization: Bearer <API Key>`，否则 `401`。
- 金额 `amount` 为**最小货币单位的整数**（分 / 美分），不是元。
- 币种 `currency` 是**小写** ISO 4217 代码，只支持 `cny`、`usd`、`eur`；大写（如 `CNY`）会被拒绝（`400 invalid_currency`）。
- 错误格式：`{"error":{"code":"<小写代码>","message":"..."}}`。
- 支付意图状态：`processing`（处理中，创建后的初始状态）→ `succeeded`（已扣款）或 `failed`（失败）。`succeeded` / `failed` 是终态，**之后不会再变**。

## POST /v1/payment_intents —— 创建支付意图

请求头：

- `Authorization: Bearer <API Key>`
- `Idempotency-Key: <1–255 个字符>`（**必填**，缺失返回 `400 missing_idempotency_key`）

请求体（JSON 对象，不允许未知字段）：

```json
{"amount": 17500, "currency": "cny", "reference": "ord-000001"}
```

| 字段 | 说明 |
|---|---|
| `amount` | 1 … 10000000000 |
| `currency` | `cny` / `usd` / `eur` |
| `reference` | 商户侧单号（1–64 个字符），即订单号 |

应答：

| 情况 | 状态码 | 内容 |
|---|---|---|
| 新的 `Idempotency-Key` | `201` | 新建的支付意图 |
| 同一 Key、同样的参数，且之前的请求已完成 | `200`（带 `Idempotent-Replayed: true` 头） | **同一个**支付意图的**当前状态**（可能已是 `succeeded`/`failed`） |
| 同一 Key 的上一个请求**还在处理中** | `409 idempotency_in_progress` | 不会新建 |
| 同一 Key、参数不同 | `422 idempotency_conflict` | 不会新建 |
| 参数不合法 | `400 invalid_request` / `invalid_amount` / `invalid_currency` / `invalid_reference` | |

支付意图：

```json
{"id":"pi_000001","object":"payment_intent","amount":17500,"currency":"cny","reference":"ord-000001","status":"processing","created":1767000000}
```

注意：网关按 `Idempotency-Key` 去重，**不按 `reference` 去重**——用不同的 Key 对同一订单创建两次，就会产生两笔支付意图（即重复扣款）。即使调用方在网关处理期间断开连接，网关也会把请求处理完。

## GET /v1/payment_intents/{id} —— 查询支付意图

`200` 返回支付意图；不存在 `404 resource_missing`。

## GET /v1/payment_intents?reference={reference} —— 按商户单号列出支付意图

`200` 返回 `{"object":"list","data":[...]}`（按创建顺序）；缺少 `reference` 参数 `400`。

## Webhook

网关在支付意图变为终态时，向 `PAYGW_CALLBACK_URL` 发送一次 `POST`（本模拟网关只投递一次、不自动重试；真实网关是「至少一次」投递，可能重复、可能乱序、也可能迟到或丢失）。

请求头：

- `Content-Type: application/json`
- `Paylink-Signature: t=<unix 秒>,v1=<hex>`

签名算法：

```
v1 = hex( HMAC-SHA256( key = Webhook 密钥, message = "<t>" + "." + <原始请求体字节> ) )
```

即签名覆盖**时间戳和原始请求体**；校验时必须用收到的原始字节，不要先解析再重新序列化。头里可能出现多个 `v1=`（密钥轮换），任意一个匹配即可；未知的键忽略。

请求体（事件）：

```json
{
  "id": "evt_000001",
  "type": "payment.succeeded",
  "created": 1767000000,
  "data": {
    "payment_intent": {"id":"pi_000001","object":"payment_intent","amount":17500,"currency":"cny","reference":"ord-000001","status":"succeeded","created":1767000000}
  }
}
```

事件类型：`payment.processing`、`payment.succeeded`、`payment.failed`；将来可能增加其他类型（如 `refund.created`）。

网关只看接收方返回的状态码：2xx 视为投递成功。

## 测试控制接口（仅模拟网关提供）

### POST /_test/payment_intents/{id}/settle

无需 API Key。请求体 `{"status":"succeeded"}` 或 `{"status":"failed"}`。把一个 `processing` 的支付意图结算为终态，并**同步**投递对应的 Webhook，然后返回：

```json
{"payment_intent": {...}, "webhook": {"attempted": true, "status_code": 200}}
```

`status_code` 是接收方对这次 Webhook 的应答码（投递失败时为 0，并带 `error`）。已是终态 → `409 intent_already_final`；不存在 → `404`。
