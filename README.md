# paylink · Go 微服务接口联调题：订单服务对接第三方支付网关

一道完整的「Go 微服务 · 接口联调 · 中等」评测题：order-svc 要按文档对接一个已存在的模拟第三方支付网关 pay-gw——幂等创建支付（重试不重复扣款）、校验签名 Webhook（时间戳容差、防重放、拒绝未知支付）、乱序/重复安全的状态推进（`paid` 永不降级）、Webhook 丢失时对账、金额与币种严格匹配。

| 目录 / 文件 | 内容 |
|---|---|
| [`TASK.md`](TASK.md) | 交给解题者的任务说明（需求、状态机、判定顺序、错误码、验收方式）。**解题者只拿到 `TASK.md` + `workspace/`**，其余目录由验收方保留 |
| [`workspace/`](workspace) | 初始 workspace：可运行的 order-svc（下单 / 查询 / 列表 / 事件 / 取消，种子订单数据，既有单元测试）+ pay-gw 模拟网关（含 [API 文档](workspace/docs/pay-gw-api.md) 与单元测试）；**不含**支付对接 |
| [`solution/`](solution) · [`solution.patch`](solution.patch) | 参考解（完整代码树，以及相对 `workspace/` 的补丁；只改 `internal/order/`，不动网关） |
| [`verifier/`](verifier) | 验收器（对解题者隐藏）：黑盒 HTTP 测试（23 项新功能 + 6 项回归，共 29 项），自带种子数据、自带一份 pay-gw（与 workspace 中的逐字节相同）、故障注入代理、Webhook 中继 |
| [`verifier/mutants/`](verifier/mutants) | 验收器自检用：25 个「错误实现」补丁 + 2 个「另一种正确实现」补丁（相对 `solution/`，不改动任何 `_test.go`） |
| [`scripts/selfcheck.sh`](scripts/selfcheck.sh) | 一键检查验收器本身：网关副本一致、初始失败（且回归全过）、参考解通过、错误实现全被具名测试抓到、另一正确实现通过 |
| [`scripts/run-local.sh`](scripts/run-local.sh) | 本地启动 pay-gw + order-svc 手动联调 |
| [`VERIFICATION.md`](VERIFICATION.md) | 真实运行的命令与原始输出、环境版本、对应 commit |
| [`.github/workflows/ci.yml`](.github/workflows/ci.yml) | GitHub Actions：Linux（Go 1.22 / 1.23）跑三条命令，Windows 跑参考解验收 |
| [`SOURCES_AND_LICENSE.md`](SOURCES_AND_LICENSE.md) · [`LICENSE`](LICENSE) | 来源与授权说明（原创，MIT，授权覆盖 AI 训练与评测） |

## 环境

- `verifier/run.sh`：需要 **bash + Go ≥ 1.22**。无数据库、无 Docker、无第三方依赖、不访问外网，离线可跑。
- `scripts/selfcheck.sh`：另需 **git**（`git apply` 打变异补丁）、**grep**、**awk**、**cmp**（还用到 coreutils 的 `cp`/`mktemp`/`sed`）。`JOBS=N` 可并行跑 N 个变异体（需 bash ≥ 4.3）。
- 有 cgo + gcc 时 `run.sh` 自动启用 `-race`：解题者单测、验收器本身（含进程内的 pay-gw）以及被测的 order-svc 二进制都以 `-race` 编译；服务日志里出现 `WARNING: DATA RACE` 即判失败。
- **实际验证平台**：Linux arm64（go1.23.4，无 gcc，因此本机记录未启用 `-race`），见 [`VERIFICATION.md`](VERIFICATION.md)。Windows：验收器已处理 `.exe` 后缀，并已在 Linux 上用 `GOOS=windows` 交叉编译验收器与两个服务通过（macOS 同样交叉编译通过）；GitHub Actions 曾在 commit `d6c4aa6`（当时 22 项新功能测试、22 个错误实现）上通过（run 52462269240：Linux go1.22 / go1.23 三条命令均带 `-race`，Windows 参考解验收实跑通过；macOS 未实跑）；新增 F23 等用例之后的版本见 [`VERIFICATION.md`](VERIFICATION.md) 的本机记录。Windows 请在 Git Bash 下运行。
- order-svc 纯内存，每次启动从 JSON 种子数据重建；pay-gw 也是纯内存。验收器每次运行随机生成 API Key 与 Webhook 密钥。
- 本题为后端 API，无 UI；性能不作硬指标（只有「网关不应答时 4.5 秒内返回 502」这一时延上限）。并发正确性由 F04（20 路并发支付 × 3 轮，网关处理耗时 150 ms 拉大竞争窗口）、F12（20 路并发重复 Webhook）、F20（Webhook 与支付应答赛跑，顺序由代理确定）、F21（支付进行中取消）覆盖，有 gcc 时再加 `-race`。

## 快速开始

```bash
# 验收参考解（应全部通过，退出码 0）
./verifier/run.sh solution

# 验收初始 workspace（应失败：23 项新功能测试不过，6 项回归测试通过）
./verifier/run.sh workspace

# 检查验收器本身
JOBS=4 ./scripts/selfcheck.sh

# 参考解补丁：在 workspace 的一个副本里应用，结果与 solution/ 一致
cp -r workspace ws-copy && (cd ws-copy && git apply -p1 ../solution.patch) && diff -r ws-copy solution && rm -rf ws-copy
# Windows 上若 git 配置了 core.autocrlf=true，请先 `git -c core.autocrlf=false clone` 或保持 .gitattributes 的 LF，否则 diff 会报行尾差异

# 手动联调（先确认 8080/8090 上没有旧进程）
./scripts/run-local.sh solution
curl -s -X POST localhost:8080/orders/ord-000001/pay          # "status":"paying"
sleep 2; curl -s localhost:8080/orders/ord-000001              # "status":"paid"（网关 1 秒后自动结算并回调）
curl -s 'localhost:8090/v1/payment_intents?reference=ord-000001' -H 'Authorization: Bearer sk_test_local'
```

## 验收器设计

```
order-svc ──(故障注入代理)──▶ pay-gw ──(Webhook 中继)──▶ order-svc
     ▲                                                        ▲
     └──────────── 验收器：HTTP 调用、伪造/重放 Webhook ─────────┘
```

- **黑盒**：只从被测目录 `go build ./cmd/order-svc`，用 `verifier/fixtures/` 的种子数据（不读被测目录里的数据）在随机端口启动，只通过 HTTP 交互。
- **网关可信**：pay-gw 用验收器自带的副本（`verifier/paygw/`，与 `workspace/internal/paygw/gateway.go` 逐字节相同，selfcheck 会比对），在验收器进程内启动；解题者改网关无效。网关侧状态（每个订单有几笔支付意图、金额/币种/状态）一律直接向 pay-gw 的查询接口读取，不信任 order-svc 的自述。
- **故障注入**（order-svc → pay-gw 之间的代理）：返回 503、直接断开、**转发后丢弃应答**（网关已建意图、order-svc 收不到；另有只对下一次请求生效的一次性版本，使「自动重试」与「返回 502 由客户端重试」两种正确实现都能通过）、延迟 5 秒（超时）、篡改应答里的 `amount`/`currency`/`reference`、扣住某个应答以确定事件先后。
- **Webhook 中继**（pay-gw → order-svc）：可丢弃网关的投递（模拟 Webhook 丢失，逼出对账路径），并记录每一次真实投递供重放。
- **失败时打印 order-svc 日志尾部**；验收器只停止它自己启动的进程。
- **覆盖**

| 测试 | 检查点 |
|---|---|
| F01 | 支付创建意图（金额、小写币种、reference、`processing`，网关上恰好 1 笔），真实 Webhook → `paid`，事件精确为 `created,payment_started,paid` |
| F02 | 支付失败 → `failed`（终态）：再 `pay` 409 `ORDER_NOT_PAYABLE`、`sync` 不变、网关仍 1 笔 |
| F03 | 重复 `pay` 幂等：同一 `payment_id`、`updated_at` 不变；`paid` 后再 `pay` 200 原样 |
| F04 | 20 路并发 `pay` × 3 轮：全部 200、同一 `payment_id`、网关恰好 1 笔意图 |
| F05 / F06 | 网关 503 / 断连：502 `GATEWAY_ERROR`，订单仍 `pending`、无事件、网关 0 笔；恢复后 1 笔 |
| F07 | 网关已建意图但应答丢失（持续）：502、订单不变；恢复后重试拿到**同一笔**意图，网关仍 1 笔 |
| F08 | 应答只丢一次：接受 200（自动重试）或 502（客户端重试后 200）；最终网关恰好 1 笔 |
| F09 | 网关 5 秒不应答：4.5 秒内 502、订单不变；恢复后 1 笔 |
| F10 | 伪造 Webhook：无签名头、乱码、缺 `t`/`v1`、错误密钥、签的是别的 body、只对 body 做 HMAC、随机 MAC、多个 `v1` 全错 → 401 `INVALID_SIGNATURE`，订单不变；多个 `v1` 时任意一个正确即 200（正确的在前或在后都行），未知键（`v0=`、`extra=`）忽略 |
| F11 | 时间戳窗口：±310 秒、2 小时前 → 401 `STALE_TIMESTAMP`；过期 + 错签 → `INVALID_SIGNATURE`（先验签）；240 秒前 → 200 |
| F12 | 20 路并发重复 Webhook 只产生 1 个 `paid` 事件；重放网关真实投递 5 次无副作用；改时间戳重放 → 401 |
| F13 | 乱序：`paid` 后收到 `processing`/`failed` 不降级；`failed` 后收到 `succeeded` 不变；`paying` 收 `processing` 不变 |
| F14 | 未知支付：不存在的意图、网关上真实存在但非 order-svc 创建的意图（含其真实投递）→ 404 `UNKNOWN_PAYMENT` |
| F15 | 金额 ±1、按元计、币种不同、reference 不同、`failed` 事件金额不符 → 409 `PAYMENT_MISMATCH`；币种大小写不敏感 |
| F16 | 签名正确但请求体不合法（含 `data.payment_intent` 缺 `id`/`amount`/`currency`/`reference`）→ 400；未知事件类型 → 200 忽略（未知类型且没有 `data` 也是 200：类型判断先于意图字段校验） |
| F17 | Webhook 丢失：`sync` 从网关拉取状态 → `paid`/`failed`；迟到的投递无副作用；`pending`/`cancelled` 订单 `sync` 不调网关；404 |
| F18 | `sync` 时网关 503 / 断连 / 5 秒不应答 → 502（4.5 秒内）、订单不变；无需调网关的 `sync`/`pay` 在故障时仍 200 |
| F19 | 网关应答被篡改（`pay` 的 amount/currency/reference，`sync` 的 amount/currency/reference）→ 502、订单不变；恢复后正常、网关仍 1 笔 |
| F20 | Webhook 与 `pay` 应答赛跑（代理扣住创建应答，期间网关结算并回调）：Webhook 接受 200 或 404，最终 `paid`、事件精确 |
| F21 | 判定顺序：404 > 200（`paying` 订单原样返回、不调网关）> 409 > 502；`paying`/`paid` 不可取消；支付进行中的取消 → 409 |
| F22 | 种子订单（USD / EUR / CNY）以各自币种支付到底 |
| F23 | 创建应答丢失（502）→ 期间意图已结算、Webhook 也丢失 → 重试 `pay` 拿到网关回放的已结算意图：订单直接 `paid` / `failed`，事件精确为 `created,payment_started,paid` / `created,payment_started,payment_failed`，网关仍 1 笔；迟到的 Webhook 无副作用 |
| R01–R06 | 既有行为回归：健康检查、下单与查询、下单校验（含未知字段 / 大小写币种）、按客户列表、取消与 404、从 `ORDERS_FILE` 加载种子 |

- **区分度**：`scripts/selfcheck.sh` 证明 25 个典型错误实现各自至少被一项**具名**黑盒测试抓到（变异体必须先能编译、通过 `go vet`；编译失败或没有具名测试失败都算自检失败，杜绝「假抓」）：每次请求换新幂等键、不带幂等键、支付不加锁、大写币种、不验签、不校验时间戳、`paid` 可降级、不校验金额、币种大小写敏感、无超时、网关失败仍进入 `paying`、按 reference 匹配支付、对账不校验应答、支付应答不校验、`processing` 回退状态、对账总是调网关、先查时间戳再验签、HMAC 不含时间戳、失败订单可再付、取消不等待在途支付、拒绝未知事件类型、出错后换键重试、重试拿到已结算意图却不推进状态、签名头只看第一个 `v1`、签名头按 map 解析（后一个 `v1` 覆盖前一个）。两个另一正确实现（全局锁 + 不同幂等键格式 + 不自动重试 + 不同的币种比较写法；Webhook 等待在途支付再应用）照样通过。验收只看状态码、错误码和业务字段，不比对错误文案、不管多余字段。
