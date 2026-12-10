# 支付站对接说明

接口域名是 `https://buy.freevpn.fyi`。对外 API 的新订单随支付后台「支付设置 → 切换环境」选择沙盒或正式收款；返回的 `test_mode` 标明该订单的实际环境。切换前的订单及重试继续使用原环境。官网后端负责创建订单、保存订单 ID，并引导用户打开 `data.payment_url`。渠道回调由支付站接收并验证，官网根据支付站通知或查单结果发放权益。

切换前先确认目标环境已配置。正式 DukPay 需要在支付站生成正式商户公钥，提交给 DukPay 后取得正式支付系统 URL、SecretID、平台 RSA 公钥和可选产品 ID。填回支付站并启用正式 DukPay。沙盒与正式资料独立保存。未配置的渠道会返回 503。

DukPay 上游地址由支付站调用。沙盒为 `https://pre-payment.dukpay.com/public/merchant`，正式为 `https://prod-payment.dukpay.com/public/merchant`。官网继续调用 `buy.freevpn.fyi` 的对外 API，并使用各网站自己的客户端 ID 和 Token。需要固定走沙盒时，使用 `/go-pay/api/v1/…`。

## 1. 鉴权

所有创建、查单和取消订阅请求都使用支付后台为该网站分配的凭据。Token 保存在网站后端。

```http
Content-Type: application/json
X-Client-Id: 支付后台分配的客户端ID
Authorization: Bearer 支付后台生成的Token
```

## 2. 单次付款

| 请求路径 | 用途 |
| --- | --- |
| `POST /api/v1/payments` | 按地区选择通道。俄区打开 DukPay 方式选择页，其他地区返回 Stripe 收银台 |
| `POST /api/v1/payments/stripe` | 固定返回 Stripe 收银台 |
| `POST /api/v1/payments/dukpay` | 固定打开俄区 DukPay 方式选择页 |
| `POST /api/v1/payments/dukpay/sbp` | 直达 SBP |
| `POST /api/v1/payments/dukpay/sberpay` | 直达 SberPay。当前沙盒通道不可用 |
| `POST /api/v1/payments/dukpay/tinkoff-pay` | 直达 Tinkoff Pay |
| `POST /api/v1/payments/dukpay/yoomoney` | 直达 YooMoney |
| `POST /api/v1/payments/dukpay/dcb` | 直达 DCB 话费支付 |
| `POST /api/v1/payments/dukpay/bank-card` | 直达银行卡 |

俄区 YooMoney 直连测试示例

```http
POST https://buy.freevpn.fyi/go-pay/api/v1/payments/dukpay/yoomoney
Content-Type: application/json
X-Client-Id: 支付后台分配的客户端ID
Authorization: Bearer 支付后台生成的Token

{
  "request_id": "site-order-10001",
  "product": "VIP Monthly",
  "product_code": "vip-month",
  "email": "buyer@example.com",
  "amount": "100.00",
  "currency": "RUB",
  "region": "RU",
  "client_ip": "77.88.8.8"
}
```

- `request_id`、`email`、`amount` 必填。新订单换新 `request_id`，超时重试使用原路径、原请求体和原 ID。
- `product`、`product_code` 可选。金额传最终应付金额，最多两位小数。币种默认 `USD`，DukPay 支持 `RUB` 和 `USD`，俄区示例使用 `RUB`。
- 地区优先识别买家公网 `client_ip`，识别失败时使用 `region` 两位国家码。DukPay 请求必须传买家的公网 `client_ip`。示例 IP 仅供联调。
- DCB 直连额外传 `"phone": "+7…"`（俄罗斯手机号）。选择页则由买家填写。
- Tinkoff Pay 直连可传 `"device_os": "Android"` 或 `"iOS"`。桌面填 `"Windows"` 或省略。
- 单次购买不提供退款接口。创建成功只表示订单已建立。

创建成功响应示例

```json
{
  "success": true,
  "data": {
    "id": 10000100,
    "request_id": "site-order-10001",
    "product": "VIP Monthly",
    "product_code": "vip-month",
    "email": "buyer@example.com",
    "amount": "100.00",
    "currency": "RUB",
    "payment_method": "dukpay",
    "region": "RU",
    "status": "pending",
    "paid": false,
    "test_mode": true,
    "payment_url": "https://渠道收银台/...",
    "receipt_url": "https://buy.freevpn.fyi/orders-success/?key=...",
    "transaction_id": "",
    "paid_at": "",
    "is_subscription": false,
    "is_renewal": false,
    "subscription_id": 0
  }
}
```

选择页订单的 `payment_url` 为支付站的 `/pay/?key=…`。直连订单和 Stripe 订单的 `payment_url` 指向渠道收银台。前端直接打开返回值，不要拼接链接。

## 3. 创建自动续费订阅

| 请求路径 | 用途 |
| --- | --- |
| `POST /api/v1/subscriptions/stripe` | 创建 Stripe 订阅，返回 Stripe Checkout |
| `POST /api/v1/subscriptions/dukpay` | 创建俄区 DukPay 订阅，返回 YooMoney 首期付款及授权链接 |

Stripe 月订阅示例

```http
POST https://buy.freevpn.fyi/api/v1/subscriptions/stripe
Content-Type: application/json
X-Client-Id: 支付后台分配的客户端ID
Authorization: Bearer 支付后台生成的Token

{
  "request_id": "site-sub-10001",
  "product": "VIP Monthly",
  "product_code": "vip-month",
  "email": "buyer@example.com",
  "amount": "8.99",
  "currency": "USD",
  "interval": "month",
  "interval_count": 1
}
```

DukPay 月订阅请求体示例

```json
{
  "request_id": "site-sub-ru-10001",
  "product": "VIP Monthly",
  "product_code": "vip-month",
  "email": "buyer@example.com",
  "amount": "100.00",
  "currency": "RUB",
  "region": "RU",
  "client_ip": "77.88.8.8",
  "device_id": "buyer-device-001",
  "interval": "month",
  "interval_count": 1
}
```

- `amount` 是每期金额。`interval` 必填，支持 `day`、`week`、`month`、`year`。省略 `interval_count` 时为 1。DukPay 支持这些单位的 1 个周期，也支持 `month` 配 3 或 6。
- DukPay 订阅要求 `RUB`、买家公网 IP 和买家设备标识 `device_id`。可传 `device_os`。
- 同一客户端下，同一邮箱和商品已有待付款、进行中或尚未到期的订阅时，新建返回 409。用固定的 `product_code` 标识不同商品。
- 返回结构与单次付款相同，`is_subscription` 为 `true`。首期确认后，保存通知或查单返回的 `subscription_id`。续费每期生成自己的付款订单 ID，沿用相同 `subscription_id` 和原始 `request_id`，且 `is_renewal` 为 `true`。
- 沙盒收银台、首期扣费和自动续费分别由对应收款方提供。SberPay 沙盒当前不可用。DCB 的真实沙盒下单待 DukPay 提供可用测试号码。

## 4. 查询订单

```http
GET https://buy.freevpn.fyi/api/v1/payments/10000100
X-Client-Id: 支付后台分配的客户端ID
Authorization: Bearer 支付后台生成的Token
```

用创建响应或回调里的数字 `data.id` 替换示例数字。每个客户端只能查询自己的订单。支付成功的结果为 `status: "completed"` 和 `paid: true`。未确认的订单通常为 `pending`，已失败的订单可能显示 `failed`。

## 5. 到期取消订阅

```http
POST https://buy.freevpn.fyi/api/v1/subscriptions/10000057/cancel
X-Client-Id: 支付后台分配的客户端ID
Authorization: Bearer 支付后台生成的Token
```

将示例数字换成首期付款通知或查单返回的 `data.subscription_id`，请求无需 JSON 正文。取消成功后停止后续自动扣款，买家在 `current_period_end` 前继续使用本期权益。重复调用同一订阅可安全重试。

```json
{
  "success": true,
  "data": {
    "subscription_id": 10000057,
    "payment_method": "stripe",
    "status": "active",
    "auto_renew": false,
    "current_period_end": "2027-01-10T08:00:00Z"
  }
}
```

`status` 随渠道状态返回。官网处理取消时以 `auto_renew` 和 `current_period_end` 为准。

## 6. 支付成功通知官网

官网后端提供一个已部署的 HTTPS 接收地址，在支付后台为该客户端填入相应的「测试回调地址」或「正式回调地址」。多个网站可共用一个接收地址，接收端根据 `X-Client-Id` 识别网站，并校验该客户端的 Token。

支付站将首期、续费和单次付款作为独立的 `payment.completed` 事件 POST 给官网。

```http
Content-Type: application/json
X-Client-Id: 支付后台分配的客户端ID
Authorization: Bearer 支付后台生成的Token
Idempotency-Key: 事件ID
```

续费通知示例

```json
{
  "event": "payment.completed",
  "event_id": "https://buy.freevpn.fyi/api-payment/10000120",
  "success": true,
  "data": {
    "id": 10000120,
    "request_id": "site-sub-10001",
    "product": "VIP Monthly",
    "product_code": "vip-month",
    "email": "buyer@example.com",
    "amount": "8.99",
    "currency": "USD",
    "payment_method": "stripe",
    "status": "completed",
    "paid": true,
    "test_mode": true,
    "is_subscription": true,
    "is_renewal": true,
    "subscription_id": 10000057
  }
}
```

官网核对账号、金额、币种和测试环境，按 `event_id` 去重。保存成功后返回 HTTP 200 和 `{"success":true}`。处理失败返回非 2xx，支付站会重试，最多尝试 10 次。前端从收银台返回后，官网可以用查单确认付款结果。

## 7. 收款方回调地址

- Stripe Webhook 为 `https://buy.freevpn.fyi/stripe/webhook`。测试和正式环境用对应的签名密钥。监听 `checkout.session.completed`、`checkout.session.async_payment_succeeded`、`checkout.session.async_payment_failed`、`checkout.session.expired`、`invoice.paid`、`customer.subscription.updated`、`customer.subscription.deleted`。现有的 Stripe 退款事件仍用于内部对账，包括 `refund.created`、`refund.updated`、`refund.failed`、`charge.refund.updated`。
- DukPay 沙盒回调为 `https://buy.freevpn.fyi/dukpay/webhook`，正式回调为 `https://buy.freevpn.fyi/dukpay/webhook/live`。支付站验签、解密并核对单次付款或订阅扣款，再更新订单和发送官网通知。

## 8. 常见返回

| HTTP 状态 | 含义 |
| --- | --- |
| 200 | 请求处理成功，付款是否完成看 `data.paid` |
| 400 | 参数缺失、格式不正确或金额超出所选渠道限制 |
| 401 | 客户端 ID 或 Token 错误 |
| 404 | 渠道、订单或订阅不存在，或不属于当前客户端 |
| 409 | 同一请求 ID 参数发生变化，或已有同商品的订阅 |
| 502 | 收款渠道暂未确认创建或取消。创建超时用原请求 ID 重试。DukPay 上游 2018 表示当前无可用通道，改用其他渠道时使用新请求 ID |
| 503 | 支付配置或服务暂不可用 |
