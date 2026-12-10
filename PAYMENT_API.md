# 支付站 API 对接说明

网站后端使用支付后台为该网站分配的客户端 ID 和 Token，替换示例中的 `YOUR_CLIENT_ID` 和 `YOUR_TOKEN`。以下创建、查询和取消示例使用 `/go-pay/api/v1/`，固定走沙盒。使用 `/api/v1/` 时，新订单跟随管理后台的环境开关。已有订单沿用原环境，用 `data.test_mode` 确认。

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

## DukPay 支付

**正式联调结果**。正式密钥已保存并可读取。正式 YooMoney 单次下单 `orderCreateV2` 和订阅开户 `accountCreate` 均收到 DukPay 上游 HTTP `404`，正式收银台尚未验证。沙盒 YooMoney 的 `100.00 RUB` 已返回收银台。SberPay 沙盒仍报错，DCB 联调需要 DukPay 提供可用测试号码。

### DukPay 单次付款

必填 `request_id`、`email`、`amount` 和买家公网 `client_ip`。示例 IP 仅供联调。俄区建议明确传 `RUB`。DCB 直连需提交俄区手机号 `phone`，以下号码仅展示格式。Tinkoff Pay 可传 `device_os`，接受 `Android`、`iOS`、`Windows`，省略时默认桌面。

**俄区方式选择页**

```http
POST https://buy.freevpn.fyi/go-pay/api/v1/payments/dukpay
Content-Type: application/json
X-Client-Id: YOUR_CLIENT_ID
Authorization: Bearer YOUR_TOKEN

{
  "request_id": "dukpay-select-001",
  "product": "VIP Monthly",
  "product_code": "vip-month",
  "email": "buyer@example.com",
  "amount": "100.00",
  "currency": "RUB",
  "region": "RU",
  "client_ip": "77.88.8.8"
}
```

**SBP 快速支付**

```http
POST https://buy.freevpn.fyi/go-pay/api/v1/payments/dukpay/sbp
Content-Type: application/json
X-Client-Id: YOUR_CLIENT_ID
Authorization: Bearer YOUR_TOKEN

{
  "request_id": "dukpay-sbp-001",
  "product": "VIP Monthly",
  "product_code": "vip-month",
  "email": "buyer@example.com",
  "amount": "100.00",
  "currency": "RUB",
  "region": "RU",
  "client_ip": "77.88.8.8"
}
```

**SberPay**

```http
POST https://buy.freevpn.fyi/go-pay/api/v1/payments/dukpay/sberpay
Content-Type: application/json
X-Client-Id: YOUR_CLIENT_ID
Authorization: Bearer YOUR_TOKEN

{
  "request_id": "dukpay-sberpay-001",
  "product": "VIP Monthly",
  "product_code": "vip-month",
  "email": "buyer@example.com",
  "amount": "100.00",
  "currency": "RUB",
  "region": "RU",
  "client_ip": "77.88.8.8"
}
```

**Tinkoff Pay**

```http
POST https://buy.freevpn.fyi/go-pay/api/v1/payments/dukpay/tinkoff-pay
Content-Type: application/json
X-Client-Id: YOUR_CLIENT_ID
Authorization: Bearer YOUR_TOKEN

{
  "request_id": "dukpay-tinkoff-pay-001",
  "product": "VIP Monthly",
  "product_code": "vip-month",
  "email": "buyer@example.com",
  "amount": "100.00",
  "currency": "RUB",
  "region": "RU",
  "client_ip": "77.88.8.8",
  "device_os": "Android"
}
```

**YooMoney**

```http
POST https://buy.freevpn.fyi/go-pay/api/v1/payments/dukpay/yoomoney
Content-Type: application/json
X-Client-Id: YOUR_CLIENT_ID
Authorization: Bearer YOUR_TOKEN

{
  "request_id": "dukpay-yoomoney-001",
  "product": "VIP Monthly",
  "product_code": "vip-month",
  "email": "buyer@example.com",
  "amount": "100.00",
  "currency": "RUB",
  "region": "RU",
  "client_ip": "77.88.8.8"
}
```

**DCB 话费支付**

```http
POST https://buy.freevpn.fyi/go-pay/api/v1/payments/dukpay/dcb
Content-Type: application/json
X-Client-Id: YOUR_CLIENT_ID
Authorization: Bearer YOUR_TOKEN

{
  "request_id": "dukpay-dcb-001",
  "product": "VIP Monthly",
  "product_code": "vip-month",
  "email": "buyer@example.com",
  "amount": "100.00",
  "currency": "RUB",
  "region": "RU",
  "client_ip": "77.88.8.8",
  "phone": "+79000000000"
}
```

**银行卡**

```http
POST https://buy.freevpn.fyi/go-pay/api/v1/payments/dukpay/bank-card
Content-Type: application/json
X-Client-Id: YOUR_CLIENT_ID
Authorization: Bearer YOUR_TOKEN

{
  "request_id": "dukpay-bank-card-001",
  "product": "VIP Monthly",
  "product_code": "vip-month",
  "email": "buyer@example.com",
  "amount": "100.00",
  "currency": "RUB",
  "region": "RU",
  "client_ip": "77.88.8.8"
}
```

选择页请求返回支付站的 `data.payment_url`，买家在页面选择方式。直连请求返回该方式的收银台链接。以下是 YooMoney 直连下单响应示例。

```json
{
  "success": true,
  "data": {
    "id": 10000135,
    "request_id": "dukpay-yoomoney-001",
    "product": "VIP Monthly",
    "product_code": "vip-month",
    "email": "buyer@example.com",
    "amount": "100.00",
    "currency": "RUB",
    "region": "RU",
    "payment_method": "dukpay",
    "status": "pending",
    "paid": false,
    "test_mode": true,
    "payment_url": "https://yoomoney.ru/...",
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

### DukPay 自动续费

```http
POST https://buy.freevpn.fyi/go-pay/api/v1/subscriptions/dukpay
Content-Type: application/json
X-Client-Id: YOUR_CLIENT_ID
Authorization: Bearer YOUR_TOKEN

{
  "request_id": "dukpay-sub-001",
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

使用 `RUB`，传入买家公网 `client_ip` 和 `device_id`。`amount` 为每期金额。买家打开 `data.payment_url`，通过 YooMoney 完成首期付款和授权。首期确认后用 `data.subscription_id` 识别订阅。

| 续费周期 | `interval` | `interval_count` |
| --- | --- | --- |
| 周付 | `week` | `1` |
| 月付 | `month` | `1` |
| 季付 | `quarter` | `1` |
| 年付 | `year` | `1` |

季付也可传 `month` 和 `3`，接口响应统一用 `month` 和 `3` 表示。

### DukPay 查单

```http
GET https://buy.freevpn.fyi/go-pay/api/v1/payments/10000135
X-Client-Id: YOUR_CLIENT_ID
Authorization: Bearer YOUR_TOKEN
```

将数字换成订单或回调里的 `data.id`。客户端只可查询自己的订单。

### DukPay 到期取消订阅

```http
POST https://buy.freevpn.fyi/go-pay/api/v1/subscriptions/10000061/cancel
X-Client-Id: YOUR_CLIENT_ID
Authorization: Bearer YOUR_TOKEN
```

将数字换成首期成功后取得的 `data.subscription_id`。取消成功后停止后续自动扣款，买家可用到 `current_period_end`。

```json
{
  "success": true,
  "data": {
    "subscription_id": 10000061,
    "payment_method": "dukpay",
    "status": "canceled",
    "auto_renew": false,
    "current_period_end": "2027-01-10T08:00:00Z"
  }
}
```

### DukPay 付款成功通知官网

在支付后台为当前客户端填写对应环境的官网回调地址。单次付款、首期和每次续费成功后，支付站分别发送 `payment.completed`。续费沿用原 `request_id` 和 `subscription_id`，每期有自己的 `data.id` 和 `event_id`。以下是续费通知示例。

```http
POST https://merchant.example.com/payments/webhook
Content-Type: application/json
X-Client-Id: YOUR_CLIENT_ID
Authorization: Bearer YOUR_TOKEN
Idempotency-Key: https://buy.freevpn.fyi/api-payment/10000155

{
  "event": "payment.completed",
  "event_id": "https://buy.freevpn.fyi/api-payment/10000155",
  "success": true,
  "data": {
    "id": 10000155,
    "request_id": "dukpay-sub-001",
    "product": "VIP Monthly",
    "product_code": "vip-month",
    "email": "buyer@example.com",
    "amount": "100.00",
    "currency": "RUB",
    "region": "RU",
    "payment_method": "dukpay",
    "status": "completed",
    "paid": true,
    "test_mode": true,
    "is_subscription": true,
    "is_renewal": true,
    "subscription_id": 10000061,
    "interval": "month",
    "interval_count": 1
  }
}
```

官网核对凭据、订单、金额、币种和环境，按 `event_id` 去重。保存成功后返回 HTTP `200` 和 `{"success":true}`。处理失败返回非 `2xx`，支付站最多尝试 10 次。

### DukPay 平台 Webhook

**沙盒**

```http
POST https://buy.freevpn.fyi/dukpay/webhook
Content-Type: application/json
X-DUKPAY-API: dukpay-callback
X-DUKPAY-REQ-KEY: 示例请求标识
X-DUKPAY-TIMESTAMP: 示例时间戳
X-DUKPAY-RESP-SIGN: DukPay生成的签名
callback-type: payment_order

{"cipherText":"示例密文","encryptedSymmetricKey":"示例加密密钥"}
```

**正式**

```http
POST https://buy.freevpn.fyi/dukpay/webhook/live
Content-Type: application/json
X-DUKPAY-API: dukpay-callback
X-DUKPAY-REQ-KEY: 示例请求标识
X-DUKPAY-TIMESTAMP: 示例时间戳
X-DUKPAY-RESP-SIGN: DukPay生成的签名
callback-type: payment_order

{"cipherText":"示例密文","encryptedSymmetricKey":"示例加密密钥"}
```

以上为渠道请求格式。订阅扣款使用 `callback-type: subscription_order`。支付站验签、解密并核对订单后，再向官网发送通知。

支付站的 DukPay 上游地址为沙盒 `https://pre-payment.dukpay.com/public/merchant` 和正式 `https://prod-payment.dukpay.com/public/merchant`。官网调用本文的支付站接口。
