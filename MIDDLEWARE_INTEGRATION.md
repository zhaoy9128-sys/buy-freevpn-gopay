# 支付站与中台接口对接说明

本文说明支付站 `https://buy.freevpn.fyi` 与中台之间的商品、付款、续费和用户注册接口。商品映射统一使用商品 `slug`，不使用支付站内部数字商品 ID。

## 1. 接口清单

| 方向 | 接口 | 用途 | 当前状态 |
| --- | --- | --- | --- |
| 支付站 → 中台 | `POST /api/v3/application/woocommerce/product/sync` | 新增或更新商品、套餐、图片和付款链接 | 支付站代码已接入，中台需要实现 |
| 支付站 → 中台 | `POST /api/v3/application/woocommerce/order/paid` | 首次付款和每期订阅续费通知 | 已有，沿用 |
| 支付站 → 中台 | `POST /api/v1/passport/auth/register` | App 设备账号注册 | 已有，正式环境 App 付款后异步调用 |
| 支付站 → 外部官网 | 每个白名单官网配置的 HTTPS 回调地址 | 网站付款后回传用户和订单 | 独立于中台接口，按官网配置调用 |
| Stripe → 支付站 | `POST /stripe/webhook` | Stripe 确认付款、续费和订阅状态 | 支付站接收，不能由浏览器回跳代替 |

前三个中台接口使用同一个 `GOPAY_V3_ORIGIN`、`GOPAY_V3_APP_ID` 和 `GOPAY_V3_TOKEN` 配置。请求头如下。

```http
X-App-Id: {APP_ID}
X-App-Token: {APP_TOKEN}
Content-Type: application/json
```

密钥只在服务端配置，不放在购买链接、浏览器或请求 JSON 里。

## 2. 商品和套餐同步

### 接口

```http
POST /api/v3/application/woocommerce/product/sync
```

支付后台每次保存商品或套餐，都会把该商品的完整最新快照放入同步队列。中台根据 `site.url + product.product_key` 执行新增或更新。商品下架通过 `active: false` 同步，不删除历史数据。

`product_key` 等于 `slug`，例如 `goxvpn-vip-week`。改 Slug 时请求中的 `aliases` 会包含旧 Slug，中台应将旧 Slug 继续指向同一个商品。

金额统一用最小货币单位的整数。USD 2.99 使用 `299`。`catalog_version` 按商品递增。重复收到同一版本时返回重复成功，旧版本不能覆盖新版本。

### 请求示例

```json
{
  "event": "woocommerce_product_upsert",
  "catalog_version": 2,
  "updated_at": "2026-12-03T12:00:00Z",
  "site": {
    "name": "Buy VPN",
    "url": "https://buy.freevpn.fyi"
  },
  "product": {
    "product_key": "goxvpn-vip-week",
    "slug": "goxvpn-vip-week",
    "name": "GOXVPN VIP",
    "image_url": "https://buy.freevpn.fyi/media/products/example.jpg",
    "currency": "USD",
    "active": true,
    "one_time": {
      "enabled": true,
      "amount_minor": 299
    },
    "payment_links": {
      "one_time_web": "https://buy.freevpn.fyi/checkout/?product=goxvpn-vip-week&source=web&email={email}&userid={userid}&subscribe=0",
      "one_time_app": "https://buy.freevpn.fyi/checkout/?product=goxvpn-vip-week&source=app&device_id={device_id}&subscribe=0"
    },
    "plans": [
      {
        "scheme_id": "week_1",
        "period": "week",
        "interval": 1,
        "amount_minor": 299,
        "first_payment_amount_minor": 209,
        "first_discount_percent": 30,
        "active": true,
        "payment_links": {
          "web": "https://buy.freevpn.fyi/checkout/?product=goxvpn-vip-week&source=web&email={email}&userid={userid}&subscribe=1&scheme_id=week_1",
          "app": "https://buy.freevpn.fyi/checkout/?product=goxvpn-vip-week&source=app&device_id={device_id}&subscribe=1&scheme_id=week_1"
        }
      }
    ],
    "aliases": ["old-goxvpn-vip-week"]
  }
}
```

`amount_minor` 是续费原价。`first_payment_amount_minor` 是首期折扣后的金额。无首期折扣时两者相同。`plans` 会包含启用和停用的套餐，按 `scheme_id` 更新。没有套餐时传空数组。

### 购买链接参数

- 网站单次付款使用 `source=web&subscribe=0&email={email}`，可附加 `userid={userid}`。
- App 单次付款使用 `source=app&subscribe=0&device_id={device_id}`。
- 订阅链接追加 `subscribe=1&scheme_id={scheme_id}`。
- 网站如需付款后回到来源官网，运行时附加 `return_origin={官网Origin}`。该 Origin 必须先在支付站配置白名单。

链接里的占位符由中台或调用官网在运行时替换。不要把 `{email}`、`{userid}`、`{device_id}` 原样当成真实用户参数提交。

### 成功响应

```json
{
  "success": true,
  "data": {
    "processed": true,
    "duplicate": false,
    "product_key": "goxvpn-vip-week",
    "catalog_version": 2
  }
}
```

中台重复接收时可以返回 `duplicate: true`。支付站用 `Idempotency-Key` 请求头标识同步版本，格式为 `{site.url}/{product_key}/{catalog_version}`。网络错误或非 2xx 会自动重试。后台商品列表会显示同步状态、版本、尝试次数和最后结果，失败可手动重试。已有商品在升级时会自动排入首次同步。

## 3. 付款和订阅续费通知

### 接口

```http
POST /api/v3/application/woocommerce/order/paid
```

Stripe webhook 确认付款后，支付站异步调用该接口。单次付款、订阅首期和每期续费共用此接口。支付站不会等待中台处理完才向用户显示付款成功页。

示例字段如下，未使用的订阅字段按实际订单发送。

```json
{
  "event": "woocommerce_order_paid",
  "time": "2026-12-03 12:00:00",
  "site": {
    "name": "Buy VPN",
    "url": "https://buy.freevpn.fyi/"
  },
  "order": {
    "order_id": 10000045,
    "order_number": "10000045",
    "status": "completed",
    "currency": "USD",
    "total": "2.09",
    "transaction_id": "pi_example",
    "purchase_type": "subscription",
    "is_subscription": true,
    "is_renewal": false,
    "subscription_id": 10000003,
    "date_paid": "2026-12-03 12:00:00",
    "test_mode": false,
    "product_mapping": "product_slug",
    "checkout_source": "web",
    "billing_email": "user@example.com",
    "payment_method": "stripe",
    "payment_method_title": "Stripe",
    "customer_id": 0,
    "recurring_total": "2.99",
    "first_discount_percent": 30,
    "discount_total": "0.90"
  },
  "tracking": {
    "custom_tg_id": "",
    "device_id": "",
    "middleware_user_id": "12345",
    "userid": "12345",
    "_vpn_sync_done": "no"
  },
  "items": [
    {
      "product_slug": "goxvpn-vip-week",
      "product_key": "goxvpn-vip-week",
      "name": "GOXVPN VIP",
      "variation_slug": "",
      "quantity": 1,
      "total": "2.09",
      "product_id": 68,
      "variation_id": 0,
      "purchase_type": "subscription",
      "is_subscription": true,
      "billing": "Every 1 week",
      "billing_period": "week",
      "billing_interval": 1,
      "scheme_id": "week_1",
      "sku": ""
    }
  ],
  "trigger": "completed"
}
```

订单映射必须用 `items[].product_key` 或 `product_slug`。请求里的 `items[].product_id` 是支付站内部数字 ID，仅供追踪，不能用作商品映射键。

网站付款时 `billing_email` 是用户填写或传入的邮箱。App 付款时，如果未提供邮箱，支付站会用 `{device_id}@apple.com` 作为账单邮箱，并在 `tracking.device_id` 传真实设备 ID。

订阅续费每期使用新的 `order_id`，`subscription_id` 保持不变。请按 `site.url + order.order_id` 幂等去重，不要只按 `subscription_id` 去重。失败重试会再次发送同一订单号。

沙盒订单也发到此接口，`order.test_mode` 为 `true`。中台应记录沙盒通知，但不得给正式用户发放权益。正式订单为 `false`。

### 中台成功响应

```json
{
  "success": true,
  "data": {
    "processed": true,
    "duplicate": false,
    "local_order_id": 12345
  }
}
```

重复订单可返回 `duplicate: true`。支付站要求 HTTP 2xx 且 `data.processed` 或 `data.duplicate` 为 `true` 才记录推送成功。中台返回的 `local_order_id` 用于后台日志显示，可不返回，但建议返回以便排查。

## 4. App 设备账号注册

正式环境 App 订单在付款确认后会异步调用中台注册接口。沙盒订单不调用。

```http
POST /api/v1/passport/auth/register
Content-Type: application/json
```

```json
{
  "email": "{device_id}@apple.com",
  "password": "{服务端生成的HMAC密码}"
}
```

密码由支付站使用服务端 `GOPAY_DEVICE_SECRET` 对设备 ID 计算，支付站不会传输明文设备 ID 作为密码。接口成功响应需满足 `status: "success"` 或 `code: 0`。注册与订单通知是两条异步任务，订单通知仍以 `tracking.device_id` 关联设备。

成功响应示例：

```json
{"status":"success"}
```

## 5. 网站付款回传

网站付款回调不是中台 V3 订单接口。只有 `source=web` 且购买链接包含已白名单配置的 `return_origin` 时，支付站才会调用对应官网的 HTTPS callback。

请求使用该官网配置的 `Authorization: Bearer {网站Token}`，并带 `X-GoxVPN-Idempotency-Key`。请求含 `idempotency_key`、`return_origin`、`checkout_id`、`user.userid`、`user.email` 和已付款 `order`。官网成功响应为 HTTP 2xx 且 `success: true`。

请求示例：

```json
{
  "event": "woocommerce_order_paid",
  "idempotency_key": "https://buy.freevpn.fyi/#order-10000045",
  "site_url": "https://buy.freevpn.fyi/",
  "checkout_id": "external-checkout-7788",
  "return_origin": "https://example.com",
  "user": {
    "userid": "12345",
    "email": "user@example.com",
    "needs_registration": false
  },
  "order": {
    "order_id": 10000045,
    "order_number": "10000045",
    "status": "completed",
    "currency": "USD",
    "total": "2.09",
    "transaction_id": "pi_example",
    "purchase_type": "one_time",
    "is_subscription": false,
    "is_renewal": false,
    "subscription_id": 0,
    "date_paid": "2026-12-03 12:00:00"
  },
  "items": [
    {
      "product_slug": "goxvpn-vip-week",
      "variation_slug": "",
      "quantity": 1,
      "total": "2.09"
    }
  ]
}
```

请求头示例：

```http
Authorization: Bearer {该官网单独配置的Token}
X-GoxVPN-Idempotency-Key: https://buy.freevpn.fyi/#order-10000045
```

成功响应示例：

```json
{"success":true}
```

中台不需要重复处理这条官网回调。中台只接收第 3 节的 V3 订单通知。

## 6. Stripe 付款成功和回跳

官网或 App 先打开第 2 节商品同步返回的支付链接。结账表单随后向支付站提交 `POST /api/payment`，包含 `product`、`source`、`email`、`userid` 或 `device_id`、`subscribe` 和 `scheme_id`，支付站返回 Stripe Checkout URL。这个接口是购买端到支付站的接口，不是中台接口。

1. 浏览器向支付站 `POST /api/payment` 请求创建 Stripe Checkout Session。
2. Stripe 付款后回到支付站 `/stripe/return`，支付站验证 Checkout Session 与本地订单的关联，并立即 303 跳转到 `/orders-success/?key=...`。
3. Stripe 通过 `POST /stripe/webhook` 发送签名事件。支付站验证签名后更新订单状态为已付款，再排队通知中台和符合条件的官网。
4. 成功页以 webhook 更新的订单状态为准。若 webhook 还在处理中，页面暂时显示确认中并自动查询，不会把仅有浏览器回跳当成付款成功。

Stripe webhook 处理一次性付款、异步付款结果、`invoice.paid` 续费以及订阅状态更新。取消订阅状态目前保存在支付站，不会通过 `/order/paid` 当作付款发送。如果中台需要同步取消、退款或付款失败以撤销权益，应另定状态事件接口，不能伪装成已付款订单。

## 7. 中台开发验收清单

- 商品同步按 `site.url + product_key` upsert，同一版本重试不会生成重复商品。
- 更新价格、图片、启用状态、单次付款开关或套餐后，中台数据会更新。
- `active: false` 和停用套餐不会出现在可购买目录里，历史订单仍可查询。
- Slug 变更后新 Slug 生效，`aliases` 中的旧 Slug 仍能映射到同一商品。
- 单次付款、订阅首期和每期续费都能按 `product_key` 关联商品。
- 同一 `order_id` 重试返回 `duplicate: true`，不会重复开通权益。
- 续费订单 `order_id` 每期不同，`subscription_id` 相同，逐期记账。
- `test_mode: true` 的沙盒订单不会开通正式权益。
- 商品和订单接口返回 `data.processed` 或 `data.duplicate`，错误使用非 2xx 并返回可排查信息。
- 支付站后台能看到商品同步状态、最后回执和重试次数。

## 8. 上线顺序

先部署中台商品同步接口和幂等处理，再部署或启用支付站商品同步。支付站已将所有商品排入首次同步队列，接口暂时不可用时会保留错误并自动重试。之后在支付后台新增或修改商品、套餐，商品数据和购买链接会自动同步到中台。
