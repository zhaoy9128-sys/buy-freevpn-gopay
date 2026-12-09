# 外部网站支付接口（测试版）

外部网站后端创建订单，支付站生成付款页并负责收款。无需预先在支付站建商品；网站可按每笔订单提交商品名称和最终金额。

## 测试环境

接口：`POST https://buy.freevpn.fyi/api/v1/payments`

所有请求都用测试环境的 Stripe 配置，响应 `test_mode` 为 `true`，不会切换或使用正式 Stripe 收款。网站后端调用，不能从浏览器、App 或 URL 暴露 Token。

```http
X-Client-Id: 后台创建的客户端ID
Authorization: Bearer 后台生成的Token
Content-Type: application/json
```

## 创建付款

```json
{
  "request_id": "site-order-10001",
  "product": "VIP Monthly",
  "product_code": "vip-month",
  "email": "buyer@example.com",
  "amount": "8.99",
  "currency": "USD",
  "region": "RU",
  "client_ip": "203.0.113.10"
}
```

必填 `request_id`、`email`、`amount`。`product` 和 `product_code` 可省略；商品可每單不同，不要求预先录入。金额为最终应付金额的十进制字符串，最多两位小数。`currency` 默认 USD。`region` 使用 ISO 国家二位码；`client_ip` 可传真实买家的公网 IP。二者作为检测失败时的地区回退信息。

支付页会优先根据买家打开页面时的 IP 判断地区；识别失败时使用网站提交的 `client_ip` 对应地区，再失败时使用 `region`。支付站不会用网站服务器 IP 代替买家 IP。IP 地理查询使用 ipwho.is，可能存在查询失败或 VPN 影响地区判断的情况。

路由固定由支付站执行：检测为俄罗斯（RU）走 Dukpay 测试通道，其他地区走 Stripe 测试通道。网站不能在请求中指定或覆盖支付通道。DukPay 测试配置在支付后台 → 支付设置 → DukPay。回调地址为 https://buy.freevpn.fyi/dukpay/webhook；回调会验签、解密并核对订单、金额、币种，确认成功后发 payment.completed。签名错误或数据不匹配不会入账。下单响应不明确时只查原订单，不自动重复创建。DukPay 目前对 BANK_CARD 和 SBP 测试下单均返回 2018（no channel is currently available），需收款方为商户开通俄罗斯通道；接口部署不代表通道已开通。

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
    "payment_method": "auto",
    "region": "RU",
    "status": "pending",
    "paid": false,
    "test_mode": true,
    "payment_url": "https://buy.freevpn.fyi/pay/?key=...",
    "receipt_url": "https://buy.freevpn.fyi/orders-success/?key=...",
    "transaction_id": "",
    "paid_at": ""
  }
}
```

网站保存返回的 `id`，并让用户打开 `payment_url`。只有支付站收到并核验支付机构确认后，状态才会成为 `completed` / `paid=true`。测试环境不代表真实收款。

## 幂等、查询和付款通知

每笔新订单使用新的 `request_id`；创建超时重试必须沿用原值。可改用 `Idempotency-Key` 请求头。相同 ID 配不同邮箱、商品或金额会返回 HTTP 409。

查询：`GET https://buy.freevpn.fyi/api/v1/payments/{id}`，带相同鉴权头。每个客户端只能读取自己的订单。付款成功后支付站会向后台配置的测试回调地址发送 `payment.completed` 通知；网站校验 Token、客户端 ID 和订单金额后按 `event_id` 去重，处理成功返回 HTTP 200：`{"success":true}`。失败通知会自动重试。也可查询订单确认状态。

## 状态码

- `400`：请求参数不合法。
- `401`：客户端 ID 或 Token 错误或已停用。
- `409`：重复请求号带了不同订单数据，或订单状态不允许继续。
- `502/503`：支付服务或通道暂时不可用；使用原 `request_id` 安全重试。

此接口当前只创建单次付款，不创建订阅，也不自动把权益发到 VPN 中台。原有商品付款、订阅和中台通知流程不变。
