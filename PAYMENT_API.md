# 支付站 API 对接说明

网站后端使用支付后台为该网站分配的客户端 ID 和 Token，替换示例中的 `YOUR_CLIENT_ID` 和 `YOUR_TOKEN`。

**接口 Base URL**

- 沙盒固定地址：`https://buy.freevpn.fyi/go-pay/api/v1/`，所有请求固定使用测试通道。
- 正式入口地址：`https://buy.freevpn.fyi/api/v1/`。新订单使用支付后台当前选择的环境。要进行正式收款，请先在后台切到正式环境。
- 已创建订单始终使用创建时的环境，用响应中的 `data.test_mode` 判断。

每笔新订单使用新的 `request_id`。超时重试时沿用原路径、原参数和原 ID。保存返回的 `data.id`，让用户打开 `data.payment_url`。支付成功以查单或通知中的 `status: "completed"` 和 `paid: true` 为准。单次付款接口不提供退款。

参数格式错误返回 `400`，鉴权失败返回 `401`，资源不存在或不属于当前客户端返回 `404`，请求冲突返回 `409`。渠道暂未确认时可能返回 `502`，支付配置或服务不可用时可能返回 `503`。

**按地区自动选通道**

俄区返回 DukPay 方式选择页，其他地区返回 Stripe 收银台。支付站优先使用买家公网 IP 识别地区，识别失败时使用 `region`。

```http
POST https://buy.freevpn.fyi/go-pay/api/v1/payments
Content-Type: application/json
X-Client-Id: YOUR_CLIENT_ID
Authorization: Bearer YOUR_TOKEN

{
  "request_id": "site-auto-001",
  "product": "VIP Monthly",
  "product_code": "vip-month",
  "email": "buyer@example.com",
  "amount": "8.99",
  "currency": "USD",
  "region": "US"
}
```

## Stripe 支付

**正式联调结果**。单次付款和月订阅均成功创建正式 Checkout，测试会话已关闭，实扣和正式回调尚未验证。

### Stripe 单次付款

```http
POST https://buy.freevpn.fyi/go-pay/api/v1/payments/stripe
Content-Type: application/json
X-Client-Id: YOUR_CLIENT_ID
Authorization: Bearer YOUR_TOKEN

{
  "request_id": "stripe-pay-001",
  "product": "VIP Monthly",
  "product_code": "vip-month",
  "email": "buyer@example.com",
  "amount": "8.99",
  "currency": "USD"
}
```

必填 `request_id`、`email`、`amount`。商品名和编码可选，币种默认 `USD`。

```json
{
  "success": true,
  "data": {
    "id": 10000100,
    "request_id": "stripe-pay-001",
    "product": "VIP Monthly",
    "product_code": "vip-month",
    "email": "buyer@example.com",
    "amount": "8.99",
    "currency": "USD",
    "payment_method": "stripe",
    "region": "",
    "status": "pending",
    "paid": false,
    "test_mode": true,
    "payment_url": "https://checkout.stripe.com/c/pay/...",
    "receipt_url": "https://buy.freevpn.fyi/go-pay/orders-success/?key=...",
    "transaction_id": "",
    "paid_at": "",
    "is_subscription": false,
    "is_renewal": false,
    "subscription_id": 0,
    "interval": "",
    "interval_count": 0
  }
}
```

### Stripe 自动续费

```http
POST https://buy.freevpn.fyi/go-pay/api/v1/subscriptions/stripe
Content-Type: application/json
X-Client-Id: YOUR_CLIENT_ID
Authorization: Bearer YOUR_TOKEN

{
  "request_id": "stripe-sub-001",
  "product": "VIP Monthly",
  "product_code": "vip-month",
  "email": "buyer@example.com",
  "amount": "8.99",
  "currency": "USD",
  "interval": "month",
  "interval_count": 1
}
```

`amount` 为每期金额。正式或沙盒支付链接都从响应的 `data.payment_url` 获取。首期确认后用 `data.subscription_id` 识别订阅。

| 续费周期 | `interval` | `interval_count` |
| --- | --- | --- |
| 周付 | `week` | `1` |
| 月付 | `month` | `1` |
| 季付 | `quarter` | `1` |
| 年付 | `year` | `1` |

季付也可传 `month` 和 `3`，接口响应统一用 `month` 和 `3` 表示。

### Stripe 查单

```http
GET https://buy.freevpn.fyi/go-pay/api/v1/payments/10000100
X-Client-Id: YOUR_CLIENT_ID
Authorization: Bearer YOUR_TOKEN
```

将数字换成订单或回调里的 `data.id`。客户端只可查询自己的订单。

### Stripe 到期取消订阅

```http
POST https://buy.freevpn.fyi/go-pay/api/v1/subscriptions/10000057/cancel
X-Client-Id: YOUR_CLIENT_ID
Authorization: Bearer YOUR_TOKEN
```

将数字换成首期成功后取得的 `data.subscription_id`。取消成功后停止后续自动扣款，买家可用到 `current_period_end`。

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

### Stripe 付款成功通知官网

在支付后台为当前客户端填写对应环境的官网回调地址。单次付款、首期和每次续费成功后，支付站分别发送 `payment.completed`。续费沿用原 `request_id` 和 `subscription_id`，每期有自己的 `data.id` 和 `event_id`。以下是续费通知示例。

```http
POST https://merchant.example.com/payments/webhook
Content-Type: application/json
X-Client-Id: YOUR_CLIENT_ID
Authorization: Bearer YOUR_TOKEN
Idempotency-Key: https://buy.freevpn.fyi/api-payment/10000120

{
  "event": "payment.completed",
  "event_id": "https://buy.freevpn.fyi/api-payment/10000120",
  "success": true,
  "data": {
    "id": 10000120,
    "request_id": "stripe-sub-001",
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
    "subscription_id": 10000057,
    "interval": "month",
    "interval_count": 1
  }
}
```

官网核对凭据、订单、金额、币种和环境，按 `event_id` 去重。保存成功后返回 HTTP `200` 和 `{"success":true}`。处理失败返回非 `2xx`，支付站最多尝试 10 次。

### Stripe 平台 Webhook

```http
POST https://buy.freevpn.fyi/stripe/webhook
Content-Type: application/json
Stripe-Signature: t=示例时间戳,v1=Stripe生成的签名

{"id":"evt_example","type":"invoice.paid","data":{"object":{"id":"in_example"}}}
```

正式与沙盒共用地址，各自使用对应的 Stripe 签名密钥。监听 `checkout.session.completed`、`checkout.session.async_payment_succeeded`、`checkout.session.async_payment_failed`、`checkout.session.expired`、`invoice.paid`、`customer.subscription.updated`、`customer.subscription.deleted`。退款事件 `refund.created`、`refund.updated`、`refund.failed`、`charge.refund.updated` 用于内部对账。

## DukPay 俄罗斯单次付款

俄区 DukPay 仅提供以下三个直连付款接口：YooMoney、银行卡、SberPay。每个请求会直接拉起指定渠道，不显示渠道选择页。三个接口均为单次付款。

支付环境由支付后台的「支付设置」决定。正式环境请求使用 /api/v1/，沙盒环境固定使用 /go-pay/api/v1/。请求头使用支付后台给对应网站分配的凭据。

### YooMoney

~~~http
POST https://buy.freevpn.fyi/api/v1/payments/dukpay/yoomoney
Content-Type: application/json
X-Client-Id: YOUR_CLIENT_ID
Authorization: Bearer YOUR_TOKEN

{
  "request_id": "ru-yoomoney-10001",
  "product": "VIP Monthly",
  "product_code": "vip-month",
  "email": "buyer@example.com",
  "amount": "100.00",
  "currency": "RUB",
  "region": "RU",
  "client_ip": "77.88.8.8"
}
~~~

### 银行卡

~~~http
POST https://buy.freevpn.fyi/api/v1/payments/dukpay/bank-card
Content-Type: application/json
X-Client-Id: YOUR_CLIENT_ID
Authorization: Bearer YOUR_TOKEN

{
  "request_id": "ru-bank-card-10001",
  "product": "VIP Monthly",
  "product_code": "vip-month",
  "email": "buyer@example.com",
  "amount": "100.00",
  "currency": "RUB",
  "region": "RU",
  "client_ip": "77.88.8.8"
}
~~~

### SberPay

~~~http
POST https://buy.freevpn.fyi/api/v1/payments/dukpay/sberpay
Content-Type: application/json
X-Client-Id: YOUR_CLIENT_ID
Authorization: Bearer YOUR_TOKEN

{
  "request_id": "ru-sberpay-10001",
  "product": "VIP Monthly",
  "product_code": "vip-month",
  "email": "buyer@example.com",
  "amount": "100.00",
  "currency": "RUB",
  "region": "RU",
  "client_ip": "77.88.8.8"
}
~~~

每笔新订单都使用新的 request_id。超时后重试同一笔订单时，沿用原 request_id、接口地址和请求体。email、amount 和 request_id 必填。product、product_code、currency、region、client_ip 按示例传入。金额是最终应付金额，币种为 RUB，client_ip 必须是买家的公网 IP。示例 IP 仅用于接口联调。

三个接口的成功响应格式相同，payment_method 为 dukpay，payment_url 是所选渠道的收银台地址：

~~~json
{
  "success": true,
  "data": {
    "id": 10000100,
    "request_id": "ru-yoomoney-10001",
    "product": "VIP Monthly",
    "product_code": "vip-month",
    "email": "buyer@example.com",
    "amount": "100.00",
    "currency": "RUB",
    "payment_method": "dukpay",
    "region": "RU",
    "status": "pending",
    "paid": false,
    "test_mode": false,
    "payment_url": "https://provider-checkout.example/...",
    "receipt_url": "https://buy.freevpn.fyi/orders-success/?key=...",
    "transaction_id": "",
    "paid_at": "",
    "is_subscription": false,
    "is_renewal": false,
    "subscription_id": 0
  }
}
~~~

前端打开完整的 data.payment_url。以 data.status 为 completed 且 data.paid 为 true 判断付款成功。沙盒地址示例为 https://buy.freevpn.fyi/go-pay/api/v1/payments/dukpay/yoomoney，按需将尾部渠道分别替换为 bank-card 或 sberpay。