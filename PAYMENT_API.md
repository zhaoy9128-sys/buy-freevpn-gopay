# 支付站后端 API 对接说明

完整请求、响应、回调、订阅取消和错误处理统一维护在 [开发对接文档](MIDDLEWARE_INTEGRATION.md)。商品直达付款链接见第 2、3 节，后端 API 见第 12 至 15 节。

## 客户端鉴权

客户端凭据由支付后台“接口管理”分配，保存在调用方后端。

```http
Content-Type: application/json
X-Client-Id: {客户端ID}
Authorization: Bearer {客户端Token}
```

## 接口清单

| 方法 | 主路径 | 用途 |
| --- | --- | --- |
| POST | `/api/v1/payments/stripe` | Stripe 单次付款 |
| POST | `/api/v1/subscriptions/stripe` | Stripe 自动续订 |
| POST | `/api/v1/payments/dukpay/yoomoney` | YooMoney 单次直达付款 |
| POST | `/api/v1/subscriptions/dukpay` | YooMoney 固定金额订阅授权 |
| GET | `/api/v1/payments/{id}` | 查询客户端自己的订单 |
| POST | `/api/v1/subscriptions/{id}/cancel` | 按订阅 ID 关闭后续续费 |

域名为 `https://buy.freevpn.fyi`。沙盒 API 使用 `/go-pay/api/v1/`。主路径新订单使用后台当前 API 环境，响应 `test_mode` 为实际订单环境，重试继承原环境。

商品直达链接与后端 API 有不同参数要求。简版链接以邮箱关联账户，并按后台商品/套餐价格校验。后端 API 使用已鉴权调用方传入的金额，DukPay 后端订阅还要求 RUB、买家公网 IP 和 device_id。

## 创建请求

```http
POST https://buy.freevpn.fyi/go-pay/api/v1/payments/stripe
Content-Type: application/json
X-Client-Id: {客户端ID}
Authorization: Bearer {客户端Token}

{
  "request_id": "site-pay-20261216-001",
  "product": "VIP Monthly",
  "product_code": "vip-month",
  "email": "buyer@example.com",
  "amount": "8.99",
  "currency": "USD"
}
```

成功响应 `data.payment_url` 为打开地址，保存 `data.id` 用于查单。每笔新订单用新 `request_id`，原请求超时重试保持 ID、路径和请求体相同。

客户端付款事件为 `payment.completed`，使用该客户端配置的测试或正式 callback。完整响应示例、YooMoney 请求、不同周期、查单和取消请求代码块均见 [开发对接文档](MIDDLEWARE_INTEGRATION.md)。
