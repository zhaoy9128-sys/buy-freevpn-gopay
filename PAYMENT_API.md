# 外部网站支付接口（测试版）

外部网站后端调用接口创建订单，网站打开返回的 `data.payment_url`。Stripe 直接进入 Stripe 收银台，DukPay 先打开支付方式选择页，买家选好后进入对应的 DukPay 收银台。无需预先在支付站建商品；网站可按每笔订单提交商品名称和最终金额。

## 测试环境

Stripe 接口：`POST https://buy.freevpn.fyi/api/v1/payments/stripe`

DukPay 接口：`POST https://buy.freevpn.fyi/api/v1/payments/dukpay`

所有订单使用测试环境，不会产生真实扣款。请求 `/stripe` 固定使用 Stripe 测试配置；请求 `/dukpay` 固定使用 DukPay 测试配置；响应 `test_mode` 为 `true`。网站后端调用，不能从浏览器、App 或 URL 暴露 Token。

```http
X-Client-Id: website-shadowgo.org
Authorization: Bearer 后台生成的Token
Content-Type: application/json
```

每个接入网站在支付后台登记一个客户端，使用自己的 `X-Client-Id` 和 Token；凭据固定不随购买用户变化。`website-shadowgo.org` 必须先注册，不能仅修改请求头。不同用户每笔提交自己的 `request_id` 和 `email`。Token 仅保存在对应网站后端。

在支付后台打开「接口管理 → 新建客户端」，将对方域名（例如 `example.com`）填入 `X-Client-Id`，显示名称可自行填写。创建后点击「查看凭据 → 复制请求头」，将该网站的两行请求头交给对方后端。

创建订单后，网站把用户导航到 `data.payment_url`。DukPay 选择页显示 SBP、SberPay、Tinkoff Pay、YooMoney、DCB 和银行卡。RUB 订单按各方式的金额限制禁用超限选项。DCB 需在支付页填写俄罗斯手机号。收银台是否可用由 DukPay 沙盒商户的渠道配置决定。Stripe 沙盒应向支付站的 `POST https://buy.freevpn.fyi/stripe/webhook` 发送 `checkout.session.completed`，异步方式付款成功时发送 `checkout.session.async_payment_succeeded`。在 Stripe 沙盒配置该地址，并在支付后台「支付设置」保存对应的沙盒签名密钥。网站使用 `GET /api/v1/payments/{id}` 查询，收到 `paid: true` 后确认付款成功。

### 多个网站共用一个回调地址

多个网站可以共用一个付款通知接收地址，前提是这个 HTTPS 接口由你方的统一后端部署，并能处理所有网站的订单。支付站不会替外部网站生成这个接收地址。

1. 在支付后台为每个网站分别创建客户端，保留各自独立的 `X-Client-Id` 和 Token。
2. 在每个客户端的“正式付款回调地址”和“沙盒付款回调地址”中填写同一个 HTTPS 接收地址。只使用一种环境时，至少填写对应环境的字段。
3. 统一接收端按请求头 `X-Client-Id` 找到该网站，再用该客户端自己的 Token 校验 `Authorization: Bearer <Token>`。不要让不同网站共用客户端 ID 或 Token。
4. 接收端按 `event_id` 去重，并在持久化订单成功后返回 HTTP 200 和 `{"success":true}`。用 `test_mode` 区分沙盒与正式订单。

测试与正式通知可以到达同一个 URL。支付站按订单所属客户端选择该订单对应环境的回调字段，并发送对应客户端的 ID 和 Token。后台没有全局回调地址设置，因此同一地址需要分别填入每个客户端。若各网站由不同后端独立处理，则各自填写已部署的接收地址。

每个客户端可使用独立的订单 `request_id`，同一客户端内必须唯一；不同客户端之间可以使用相同的 `request_id`。创建、查单和付款通知均按客户端隔离。

## 创建付款

```json
{
  "request_id": "site-order-10001",
  "product": "VIP Monthly",
  "product_code": "vip-month",
  "email": "buyer@example.com",
  "amount": "8.99",
  "currency": "USD",
  "region": "US"
}
```

必填 `request_id`、`email`、`amount`。`product` 和 `product_code` 可省略；商品可每单不同，不要求预先录入。金额为最终应付金额的十进制字符串，最多两位小数。`currency` 默认 USD。`region` 使用 ISO 国家二位码。DukPay 下单必须提供买家真实公网 `client_ip`，建议只对俄罗斯买家使用 `/dukpay`。

创建付款时，支付站优先根据网站提交的买家公网 `client_ip` 判断地区；识别失败或未提供 IP 时使用 `region`。支付站不会用网站服务器 IP 代替买家 IP。IP 地理查询使用 ipwho.is，可能存在查询失败或 VPN 影响地区判断的情况。

`/stripe` 固定走 Stripe，`/dukpay` 固定走 DukPay。旧的 `POST /api/v1/payments` 自动路由入口暂时保留兼容，按地区选择渠道。DukPay 测试配置在支付后台 → 支付设置 → DukPay。回调地址为 https://buy.freevpn.fyi/dukpay/webhook；回调会验签、解密并核对订单、金额、币种，确认成功后发 `payment.completed`。签名错误或数据不匹配不会入账。下单响应不明确时只查原订单，不自动重复创建。DukPay 返回 `2018` 表示当前没有可用收款通道，请联系 DukPay 核实商户和所选方式的开通状态。

成功响应示例：

```json
{
  "success": true,
  "data": {
    "id": 10000100,
    "request_id": "site-order-10001",
    "product": "VIP Monthly",
    "product_code": "vip-month",
    "email": "buyer@example.com",
    "amount": "8.99",
    "currency": "USD",
    "payment_method": "stripe",
    "region": "US",
    "status": "pending",
    "paid": false,
    "test_mode": true,
    "payment_url": "https://checkout.stripe.com/c/pay/...",
    "receipt_url": "https://buy.freevpn.fyi/orders-success/?key=...",
    "transaction_id": "",
    "paid_at": ""
  }
}
```

网站保存返回的 `id`，并将用户直接跳转到 `payment_url`。Stripe 响应链接域名为 `checkout.stripe.com`；DukPay 新订单的链接为 `https://buy.freevpn.fyi/pay/?key=…`，且 `payment_method` 为 `dukpay`。重复提交相同 `request_id` 会复用原订单和链接。待付款时查单也会返回该链接，买家选定渠道后可从同一个链接继续付款。只有支付站收到并核验支付机构确认后，状态才会成为 `completed` / `paid=true`。测试环境不代表真实收款。

## 幂等、查询和付款通知

每笔新订单使用新的 `request_id`；创建超时重试必须沿用原值。可改用 `Idempotency-Key` 请求头。相同 ID 配不同邮箱、商品或金额会返回 HTTP 409。

查询时用创建响应的数字 `data.id`，带相同鉴权头。例如 `GET https://buy.freevpn.fyi/api/v1/payments/10000100`。每个客户端只能读取自己的订单。付款成功后支付站根据订单环境向该客户端配置的对应回调地址发送 `payment.completed` 通知；网站校验 Token、客户端 ID 和订单金额后按 `event_id` 去重，处理成功返回 HTTP 200：`{"success":true}`。失败通知会自动重试。也可查询订单确认状态。

回调接收地址由网站后端提供一个已经部署的 HTTPS 接口，然后填入支付后台对应客户端的回调字段；多个客户端可以填写同一个地址。该地址不是 Stripe Webhook，也不是浏览器成功跳转页面。

支付站以 POST JSON 通知，头部为 `Content-Type: application/json`、`X-Client-Id: website-shadowgo.org`、`Authorization: Bearer <该客户端相同 Token>`、`Idempotency-Key: <event_id>`。目前采用 HTTPS + Bearer Token 校验，不额外要求 HMAC/RSA 签名。网站校验凭证、核对本地订单的金额/币种/测试环境，按事件去重并持久化成功后才应答；重复通知返回相同成功结果。

付款成功回调示例（其他订单字段可能一并返回）：

```json
{
  "event": "payment.completed",
  "event_id": "https://buy.freevpn.fyi/api-payment/10000100",
  "success": true,
  "data": {
    "id": 10000100,
    "request_id": "site-order-10001",
    "product": "VIP Monthly",
    "product_code": "vip-month",
    "email": "buyer@example.com",
    "amount": "8.99",
    "currency": "USD",
    "payment_method": "stripe",
    "region": "US",
    "status": "completed",
    "paid": true,
    "test_mode": true
  }
}
```

网站处理成功返回 HTTP 200 和 `{"success":true}`；处理失败返回非 2xx 状态，支付站最多尝试 10 次。仅创建订单成功或浏览器跳转都不能作为付款依据；测试订单只能更新测试业务数据。

## 状态码

- `400`：请求参数不合法。
- `401`：客户端 ID 或 Token 错误或已停用。
- `409`：重复请求号带了不同订单数据，或订单状态不允许继续。
- `502/503`：支付服务或通道暂时不可用；使用原 `request_id` 安全重试。

此接口当前只创建单次付款，不创建订阅，也不自动把权益发到 VPN 中台。原有商品付款、订阅和中台通知流程不变。
