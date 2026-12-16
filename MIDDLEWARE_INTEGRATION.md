# 支付站、App、网站与中台开发对接说明

本文依据当前源码整理，更新于 2026-12-16。支付站域名为 `https://buy.freevpn.fyi`。支付站校验后台商品价格、创建订单并跳转收银台，渠道确认扣款后异步向中台发送通知。

## 开发需要修改的地方

1. App 和网站按商品、套餐、环境选择后台同步的完整链接，运行时只替换邮箱，点击后直接导航到渠道收银台。
2. App 继续使用现有 `deviceId@apple.com` 账户邮箱，中台按 `billing_email` 和 `tracking.device_id` 找到对应账户。
3. 中台接收商品快照、已付款订单、订阅状态三个 V3 通知，分别按版本、订单号、状态事件 ID 去重。
4. 中台付款处理同时支持 `stripe` 和 `dukpay`，记录实际 USD/RUB 金额，首期和续费关联同一 `subscription_id`。
5. 取消自动续费时校验当前登录用户，按返回的到期时间保留本期权益，允许用原请求标识重试。
6. 网站若要自己的 callback，登记官网 Origin、地址和 Token，并在链接附加 `return_origin`。只接中台 V3 时使用简版链接。
7. 备用后端 API 继续使用独立客户端凭据，参数、回调确认和查询范围见第 12 至 15 节。

## 1. 环境和用户身份

| 用途 | 正式环境 | 沙盒环境 |
| --- | --- | --- |
| 商品直达链接 | `https://buy.freevpn.fyi/checkout/` | `https://buy.freevpn.fyi/go-pay/checkout/` |
| 中台取消入口 | `https://buy.freevpn.fyi/api/v3/application/woocommerce/subscription/cancel` | `https://buy.freevpn.fyi/go-pay/api/v3/application/woocommerce/subscription/cancel` |
| 备用后端 API | `https://buy.freevpn.fyi/api/v1/` | `https://buy.freevpn.fyi/go-pay/api/v1/` |

直达商品链接按路径固定环境。后台切换环境会改变商品链接弹窗的默认选择，已经发出的直达链接继续使用路径对应的环境。

备用后端 API 的主路径新订单使用后台当前的 API 环境，`/go-pay/api/v1/` 固定沙盒。返回的 `test_mode` 是实际订单环境，相同 `request_id` 重试沿用首笔订单的环境。

简版链接只用 `email` 关联用户。

- 网站用户传实际邮箱。
- App 使用现有设备账户邮箱 `{deviceId}@apple.com`。例如 `device-123@apple.com`，支付站记录 App 来源，并在中台通知中填入 `tracking.device_id="device-123"`。
- 设备 ID 转为小写，支持字母、数字、点、下划线、连字符，最长 64 个字符。符合规则的 `@apple.com` 邮箱会被视为设备账户别名。
- 邮箱用于账户关联，取消订阅另需中台服务端鉴权或用户登录凭据。
- 设备别名用于关联 App 账户，需要收信时使用用户实际可收信地址。

前端通过浏览器导航打开付款链接，接收 HTTP 303 并打开完整 `Location`。付款链接不要自动预取。

## 2. Stripe 商品付款和订阅

### 请求参数

| 参数 | 单次付款 | 自动续订 |
| --- | --- | --- |
| `product` | 商品 slug | 商品 slug |
| `email` | 用户邮箱或 App 设备邮箱，值需 URL 编码 | 同左 |
| `amount` | 商品单买原价 | 套餐每期原价 |
| `currency` | 后台商品币种，例如 `USD` | 同左 |
| `payment_method` | `stripe` | `stripe` |
| `subscribe` | `0` 或省略 | `1` |
| `scheme_id` | 省略 | 后台套餐实际编码，只有一个套餐时可省略 |

`amount` 最多两位小数，必须匹配后台商品或所选套餐原价。Stripe 首期优惠由支付站按套餐配置计算，链接仍传原价。

### 沙盒单次付款

```http
GET https://buy.freevpn.fyi/go-pay/checkout/?product=shadowgo-pro&email=test%40example.com&subscribe=0&amount=4.99&currency=USD&payment_method=stripe
```

### 沙盒季付订阅

```http
GET https://buy.freevpn.fyi/go-pay/checkout/?product=shadowgo-pro&email=test%40example.com&subscribe=1&scheme_id=month_3&amount=13.47&currency=USD&payment_method=stripe
```

### 正式单次付款

```http
GET https://buy.freevpn.fyi/checkout/?product=shadowgo-pro&email=buyer%40example.com&subscribe=0&amount=4.99&currency=USD&payment_method=stripe
```

### 正式季付订阅

```http
GET https://buy.freevpn.fyi/checkout/?product=shadowgo-pro&email=buyer%40example.com&subscribe=1&scheme_id=month_3&amount=13.47&currency=USD&payment_method=stripe
```

### App 沙盒订阅

```http
GET https://buy.freevpn.fyi/go-pay/checkout/?product=shadowgo-pro&email=device-123%40apple.com&subscribe=1&scheme_id=month_3&amount=13.47&currency=USD&payment_method=stripe
```

成功响应是跳转，实际收银台 URL 由 Stripe 生成。

```http
HTTP/1.1 303 See Other
Location: https://checkout.stripe.com/...
```

单次订单使用 `mode=payment`，订阅订单使用 `mode=subscription`。支付站通过已验签的渠道事件确认付款，并向中台排队推送。

## 3. YooMoney 商品付款和订阅

参数与上一节相同，`payment_method=yoomoney`。支付站内部使用 DukPay 接入，回传中台的 `payment_method` 为 `dukpay`。

USD 商品在链接中传后台原 USD 价格，支付站按俄罗斯央行 USD/RUB 报价换算成 RUB。报价最多缓存 30 分钟。收银台、订单记录和付款通知使用实际 RUB 金额。后台为 RUB 的商品直接使用 RUB 原价。

YooMoney 订阅通过创建账户和创建订阅取得授权链接。首期与后续每期按相同 RUB 金额扣款，Stripe 套餐的首期百分比优惠不应用到 YooMoney 固定金额订阅。

### 沙盒单次付款

```http
GET https://buy.freevpn.fyi/go-pay/checkout/?product=shadowgo-pro&email=test%40example.com&subscribe=0&amount=4.99&currency=USD&payment_method=yoomoney
```

### 沙盒季付订阅

```http
GET https://buy.freevpn.fyi/go-pay/checkout/?product=shadowgo-pro&email=test%40example.com&subscribe=1&scheme_id=month_3&amount=13.47&currency=USD&payment_method=yoomoney
```

### 正式单次付款

```http
GET https://buy.freevpn.fyi/checkout/?product=shadowgo-pro&email=buyer%40example.com&subscribe=0&amount=4.99&currency=USD&payment_method=yoomoney
```

### 正式季付订阅

```http
GET https://buy.freevpn.fyi/checkout/?product=shadowgo-pro&email=buyer%40example.com&subscribe=1&scheme_id=month_3&amount=13.47&currency=USD&payment_method=yoomoney
```

### App 沙盒订阅

```http
GET https://buy.freevpn.fyi/go-pay/checkout/?product=shadowgo-pro&email=device-123%40apple.com&subscribe=1&scheme_id=month_3&amount=13.47&currency=USD&payment_method=yoomoney
```

```http
HTTP/1.1 303 See Other
Location: https://yoomoney.ru/...
```

进入授权页后仍需等待实际扣款确认。渠道失败或创建结果暂不明确可能返回 502，需保持原请求重试，并检查支付日志。

## 4. 周期、订单号和重复打开

中台从商品同步结果读取实际 `scheme_id`，不能跨商品猜测编码。

| 周期 | 套餐 `period` / API `interval` | 套餐 `interval` / API `interval_count` |
| --- | --- | --- |
| 周 | `week` | `1` |
| 月 | `month` | `1` |
| 季 | `month` | `3` |
| 半年 | `month` | `6` |
| 年 | `year` | `1` |

同一身份、商品、套餐、环境、渠道及来源关联条件相同的待付款订阅复用原订单和报价，更换浏览器也能恢复。更换套餐会创建该套餐自己的待付款订单。失败订单在用户重新打开链接时创建新的待付款订单。Stripe 收银台过期后请求新会话，临时失败后沿用同一替换幂等键重试。

有效订阅优先检查，当前已付周期尚未结束时阻止再次创建该商品订阅。不同渠道可能各有已打开的待付款收银台，创建保护不会自动关闭这些渠道页面，业务端应一次引导完成一个渠道付款。

| 编号 | 用途 |
| --- | --- |
| `product_key` / `product_slug` | 商品映射 |
| `scheme_id` | 商品下的具体套餐 |
| `order_id` | 每笔付款的支付站编号，续费每期有新编号 |
| `subscription_id` | 同一订阅跨期共用的支付站编号，首期确认后建立 |
| `request_id` | 备用 API 请求或取消操作的幂等标识 |
| `transaction_id` | 渠道交易编号 |

简版链接无需 `source`、`device_id`、`userid`、`middleware_trade_no`。`middleware_trade_no` 不作为支付站关联字段保存。

网站可选传 `checkout_id` 保存自己的订单号，它会在官网 callback 中返回。该值最长 128 字符，字母数字开头，可含点、下划线、冒号、@、连字符。它不属于简版必填参数。

## 5. 商品和套餐同步到中台

后台新增、保存商品或套餐后异步推送完整快照。中台实现下列接口。中台域名以双方实际服务端配置为准。

```http
POST https://pupu.apptilaus.com/api/v3/application/woocommerce/product/sync
Content-Type: application/json
X-App-Id: {双方约定的AppID}
X-App-Token: {双方约定的Token}
Idempotency-Key: https://buy.freevpn.fyi/shadowgo-pro/12

{
  "event": "woocommerce_product_upsert",
  "catalog_version": 12,
  "updated_at": "2026-12-16T02:00:00Z",
  "site": {"name": "Buy VPN", "url": "https://buy.freevpn.fyi"},
  "product": {
    "product_key": "shadowgo-pro",
    "slug": "shadowgo-pro",
    "name": "ShadowGo Pro",
    "image_url": "",
    "currency": "USD",
    "active": true,
    "one_time": {"enabled": true, "amount_minor": 499},
    "payment_links": {
      "one_time_web": "https://buy.freevpn.fyi/checkout/?product=shadowgo-pro&email={email}&subscribe=0&amount=4.99&currency=USD&payment_method=stripe",
      "one_time_yoomoney_web": "https://buy.freevpn.fyi/checkout/?product=shadowgo-pro&email={email}&subscribe=0&amount=4.99&currency=USD&payment_method=yoomoney",
      "one_time_app": "",
      "one_time_yoomoney_app": ""
    },
    "test_payment_links": {
      "one_time_web": "https://buy.freevpn.fyi/go-pay/checkout/?product=shadowgo-pro&email={email}&subscribe=0&amount=4.99&currency=USD&payment_method=stripe",
      "one_time_yoomoney_web": "https://buy.freevpn.fyi/go-pay/checkout/?product=shadowgo-pro&email={email}&subscribe=0&amount=4.99&currency=USD&payment_method=yoomoney",
      "one_time_app": "",
      "one_time_yoomoney_app": ""
    },
    "plans": [{
      "scheme_id": "month_3",
      "period": "month",
      "interval": 3,
      "amount_minor": 1347,
      "first_payment_amount_minor": 1347,
      "first_discount_percent": 0,
      "active": true,
      "payment_links": {
        "web": "https://buy.freevpn.fyi/checkout/?product=shadowgo-pro&email={email}&subscribe=1&scheme_id=month_3&amount=13.47&currency=USD&payment_method=stripe",
        "yoomoney_web": "https://buy.freevpn.fyi/checkout/?product=shadowgo-pro&email={email}&subscribe=1&scheme_id=month_3&amount=13.47&currency=USD&payment_method=yoomoney",
        "app": "",
        "yoomoney_app": ""
      },
      "test_payment_links": {
        "web": "https://buy.freevpn.fyi/go-pay/checkout/?product=shadowgo-pro&email={email}&subscribe=1&scheme_id=month_3&amount=13.47&currency=USD&payment_method=stripe",
        "yoomoney_web": "https://buy.freevpn.fyi/go-pay/checkout/?product=shadowgo-pro&email={email}&subscribe=1&scheme_id=month_3&amount=13.47&currency=USD&payment_method=yoomoney",
        "app": "",
        "yoomoney_app": ""
      }
    }],
    "aliases": []
  }
}
```

示例只展示一个套餐，真实 `plans` 包含全部启用和停用套餐。中台按 `site.url + product_key` 更新商品，按 `scheme_id` 更新套餐，按 `catalog_version` 防止旧快照覆盖新快照。`aliases` 用于旧 slug 映射。移除的套餐应停止售卖，历史订单保留。

`amount_minor` 是最小货币单位整数，`1347` 对应 USD 13.47。链接中的 `amount` 为主货币单位小数。`first_payment_amount_minor` 是 Stripe 首期优惠价。

正式读取 `payment_links`，沙盒读取 `test_payment_links`，替换 `{email}` 时仅对邮箱值做 URL 编码。App 同样读取 `web` 或 `yoomoney_web`，传设备账户邮箱。空链接和停用项不展示。

成功响应使用 HTTP 200。

```json
{
  "success": true,
  "data": {
    "processed": true,
    "duplicate": false,
    "product_key": "shadowgo-pro",
    "catalog_version": 12
  }
}
```

重复版本可返回 `data.duplicate=true`。支付站检查 `data.processed` 或 `data.duplicate`，如返回 `product_key` 则必须与请求相同。

## 6. 首次付款和每期续费通知中台

单次付款、订阅首期、每期续费共用下列接口。支付站验证渠道扣款成功后异步发送。

```http
POST https://pupu.apptilaus.com/api/v3/application/woocommerce/order/paid
Content-Type: application/json
X-App-Id: {双方约定的AppID}
X-App-Token: {双方约定的Token}

{
  "event": "woocommerce_order_paid",
  "time": "2026-12-16 02:10:00",
  "trigger": "completed",
  "site": {"name": "Buy VPN", "url": "https://buy.freevpn.fyi/"},
  "order": {
    "order_id": 10000500,
    "order_number": "10000500",
    "status": "completed",
    "currency": "USD",
    "total": "13.47",
    "transaction_id": "pi_example",
    "purchase_type": "subscription",
    "is_subscription": true,
    "is_renewal": false,
    "subscription_id": 10000100,
    "date_paid": "2026-12-16 02:10:00",
    "test_mode": false,
    "allow_test_entitlements": false,
    "recurring_total": "13.47",
    "product_mapping": "product_slug",
    "checkout_source": "web",
    "billing_email": "buyer@example.com",
    "payment_method": "stripe",
    "payment_method_title": "Stripe",
    "customer_id": 0
  },
  "tracking": {
    "custom_tg_id": "",
    "device_id": "",
    "middleware_user_id": "",
    "userid": "",
    "_vpn_sync_done": "no"
  },
  "items": [{
    "product_slug": "shadowgo-pro",
    "product_key": "shadowgo-pro",
    "product_id": 1339,
    "variation_id": 0,
    "name": "ShadowGo Pro",
    "variation_slug": "",
    "quantity": 1,
    "total": "13.47",
    "sku": "pro13.47",
    "purchase_type": "subscription",
    "is_subscription": true,
    "billing": "Every 3 months",
    "billing_period": "month",
    "billing_interval": 3,
    "scheme_id": "month_3"
  }]
}
```

`product_id` 为支付站内部编号，中台以 `product_key` / `product_slug` 和 `scheme_id` 映射商品套餐。`sku` 来自后台可选套餐商品编码，可能为空。

| 场景 | 字段差异 |
| --- | --- |
| App | `checkout_source="app"`、`billing_email="device-123@apple.com"`、`tracking.device_id="device-123"` |
| YooMoney | `payment_method="dukpay"`、`payment_method_title="DukPay"`、`currency="RUB"`，`total` 为实付 RUB |
| 续费 | 新 `order_id` 和交易号，沿用 `subscription_id`，`is_renewal=true` |
| 单次 | `purchase_type="one_time"`、`is_subscription=false`、`is_renewal=false`、`subscription_id=0`，周期字段为空或 0 |
| Stripe 首期优惠 | 包含 `first_discount_percent`、`discount_total`，`total` 为首期实付，`recurring_total` 为续费金额 |

中台以站点、订单环境和 `order_id` 去重，站点 URL 的末尾斜杠需统一规范化。重复通知不重复发放权益。付款日期 `time`、`date_paid` 使用 UTC，展示北京时间时加 8 小时。

成功持久化订单并完成中台业务处理后返回 HTTP 2xx。

```json
{
  "success": true,
  "data": {"processed": true, "duplicate": false, "local_order_id": 88001}
}
```

重复通知可返回 `data.duplicate=true`。只有 `{"success":true}` 不满足 V3 确认条件。`local_order_id` 可选，返回后可用于支付日志排查。

新网站邮箱的账户创建由中台业务处理。App 设备注册和订单通知是独立任务，可能先收到订单，中台需支持重试或先持久化再关联账户。

## 7. 中台按邮箱取消自动续费

中台后端确认登录用户身份后调用。关闭后续扣款，本期权益保留到有效期结束。

### 正式主路径

```http
POST https://buy.freevpn.fyi/api/v3/application/woocommerce/subscription/cancel
Content-Type: application/json
X-App-Id: {双方约定的AppID}
X-App-Token: {双方约定的Token}

{
  "request_id": "cancel-20261216-001",
  "user": {"email": "buyer@example.com"}
}
```

### 沙盒路径

```http
POST https://buy.freevpn.fyi/go-pay/api/v3/application/woocommerce/subscription/cancel
Content-Type: application/json
X-App-Id: {双方约定的AppID}
X-App-Token: {双方约定的Token}

{
  "request_id": "cancel-test-20261216-001",
  "user": {"email": "device-123@apple.com"}
}
```

不传 `subscription_id` 时，取消该环境下该用户全部匹配的有效订阅，包括不同商品。`/go-pay/` 固定沙盒，主路径的批量查询按后台当前支付环境选择。`request_id` 可省略，服务端会生成并返回。重试复用该值，目标集合固定为首次选中的订阅。

单笔批量取消的成功响应如下，多笔结果在同一个数组内返回。

```json
{
  "success": true,
  "data": {
    "processed": true,
    "duplicate": false,
    "request_id": "cancel-20261216-001",
    "scope": "all",
    "total": 1,
    "succeeded": 1,
    "failed": 0,
    "cancel_at_period_end": true,
    "subscription_id": 10000100,
    "status": "active",
    "effective_at": "2027-03-16T02:10:00Z",
    "subscriptions": [{
      "subscription_id": 10000100,
      "processed": true,
      "duplicate": false,
      "status": "active",
      "cancel_at_period_end": true,
      "effective_at": "2027-03-16T02:10:00Z"
    }]
  }
}
```

部分失败返回 HTTP 502、`success=false`，失败项有 `error`。按数组逐笔处理 `effective_at`，复用原 `request_id` 重试。

### 按订阅 ID 取消一笔

```http
POST https://buy.freevpn.fyi/api/v3/application/woocommerce/subscription/cancel
Content-Type: application/json
X-App-Id: {双方约定的AppID}
X-App-Token: {双方约定的Token}

{
  "request_id": "cancel-one-20261216-001",
  "subscription_id": 10000100,
  "user": {"email": "buyer@example.com"}
}
```

按原订阅环境和渠道操作，校验邮箱归属。沙盒路径不能修改正式订阅。

```json
{
  "success": true,
  "data": {
    "processed": true,
    "duplicate": false,
    "request_id": "cancel-one-20261216-001",
    "subscription_id": 10000100,
    "status": "active",
    "cancel_at_period_end": true,
    "effective_at": "2027-03-16T02:10:00Z"
  }
}
```

YooMoney 可能返回 `status="canceled"`，同时 `cancel_at_period_end=true` 且 `effective_at` 在未来。中台必须保留已付周期权益。

`user` 兼容 `device_id` 和单笔场景的 `userid`，同时传多个标识时必须全部匹配。服务端 V3 Token 只保存在中台后端。

## 8. App 直接取消与中台身份核验

App 携带现有登录凭据调用，成功响应与上一节批量取消相同。

```http
POST https://buy.freevpn.fyi/api/v3/application/woocommerce/subscription/cancel
Content-Type: application/json
Authorization: {登录接口返回的auth_data原值}

{
  "user": {"email": "device-123@apple.com"}
}
```

沙盒使用 `/go-pay/api/v3/application/woocommerce/subscription/cancel`。`request_id` 可省略，重试复用响应返回的值。

支付站核验身份时向中台发出下列请求。

```http
GET https://pupu.apptilaus.com/api/v3/user/profile
Authorization: {App传入的用户登录凭据原值}
Accept: application/json
```

中台返回 HTTP 200、整数 `code=0`、正整数用户 ID 和邮箱。ID 兼容 JSON 数字或数字字符串。

```json
{
  "code": 0,
  "data": {"id": 12345, "email": "device-123@apple.com", "device_id": "device-123"}
}
```

过期登录返回 401 或 403。邮箱归属不符时支付站返回 403。仅凭邮箱不能授权取消。

## 9. 订阅取消和状态变化通知中台

支付站确认用户或管理员取消后发送。Stripe webhook 引起的订阅状态变化也会触发。

```http
POST https://pupu.apptilaus.com/api/v3/application/woocommerce/subscription/status
Content-Type: application/json
X-App-Id: {双方约定的AppID}
X-App-Token: {双方约定的Token}
Idempotency-Key: https://buy.freevpn.fyi/subscription/10000100/2

{
  "event": "woocommerce_subscription_updated",
  "request_id": "https://buy.freevpn.fyi/subscription/10000100/2",
  "time": "2026-12-16 02:20:00",
  "site": {"name": "Buy VPN", "url": "https://buy.freevpn.fyi/"},
  "subscription": {
    "subscription_id": 10000100,
    "status": "active",
    "cancel_at_period_end": true,
    "effective_at": "2027-03-16T02:10:00Z"
  },
  "user": {"userid": "", "email": "device-123@apple.com", "device_id": "device-123"},
  "test_mode": false,
  "allow_test_entitlements": false
}
```

中台按 `request_id` 去重，按 `subscription_id` 更新续费状态。`effective_at` 在期末取消且已知到期时间时提供。

```json
{"success": true, "data": {"processed": true, "duplicate": false}}
```

该通知用于本地商品订阅。备用 API 订阅通过其取消接口的同步返回处理取消结果，目前没有面向客户端的独立 `subscription.canceled` 事件。

## 10. 官网自己的付款 callback

先在支付后台登记网站 Origin、HTTPS callback 地址和独立网站 Token。网站链接可选附加 `return_origin` 和自己的 `checkout_id`。

```http
GET https://buy.freevpn.fyi/checkout/?product=shadowgo-pro&email=buyer%40example.com&subscribe=1&scheme_id=month_3&amount=13.47&currency=USD&payment_method=stripe&return_origin=https%3A%2F%2Fexample.com&checkout_id=website-order-1001
```

网站来源订单包含已登记 Origin 时，另排队向该网站发送。简版链接不带 `return_origin` 时向中台发送 V3 订单通知。App 设备邮箱会被识别为 App 来源。

正式官网 callback 如下，接收地址需由网站实际部署。

```http
POST https://example.com/payment/callback
Content-Type: application/json
Authorization: Bearer {该网站在支付后台配置的Token}
X-GoxVPN-Idempotency-Key: https://buy.freevpn.fyi/#order-10000500

{
  "event": "woocommerce_order_paid",
  "idempotency_key": "https://buy.freevpn.fyi/#order-10000500",
  "site_url": "https://buy.freevpn.fyi/",
  "return_origin": "https://example.com",
  "checkout_id": "website-order-1001",
  "user": {"userid": "", "email": "buyer@example.com", "needs_registration": true},
  "order": {
    "order_id": 10000500,
    "order_number": "10000500",
    "status": "completed",
    "currency": "USD",
    "total": "13.47",
    "transaction_id": "pi_example",
    "purchase_type": "subscription",
    "is_subscription": true,
    "is_renewal": false,
    "subscription_id": 10000100,
    "date_paid": "2026-12-16 02:10:00",
    "test_mode": false,
    "recurring_total": "13.47"
  },
  "items": [{"product_slug": "shadowgo-pro", "variation_slug": "", "quantity": 1, "total": "13.47"}]
}
```

`needs_registration` 只表示链接没有传 `userid`，网站按邮箱查找账户。续费同样发送到原站点，使用新支付站订单号去重。

官网返回 HTTP 2xx。

```json
{"success": true}
```

当前这条 Origin 官网 callback 对沙盒订单保持隔离，后台状态为 `sandbox`，不主动发送。沙盒验证使用 V3 通知，或采用后面按客户端区分测试 callback 的备用 API。

## 11. App 设备账户注册

正式 App 订单确认扣款后异步调用中台注册接口，沙盒不自动注册设备账户。

```http
POST https://pupu.apptilaus.com/api/v1/passport/auth/register
Content-Type: application/json

{
  "email": "device-123@apple.com",
  "password": "{支付站服务端计算的HMAC密码}"
}
```

密码由支付站服务端密钥计算。中台成功响应可采用下列任一格式。

```json
{"status": "success"}
```

```json
{"code": 0}
```

注册与订单通知独立排队，接收端需处理订单先到达的情况。已存在设备账户按中台现有业务处理。

## 12. 备用后端 API 创建 Stripe 订单

网站后端携带支付后台“接口管理”分配的 `X-Client-Id` 和客户端 Token。金额由已鉴权的调用方传入，浏览器打开响应中的 `payment_url`。这套流程与商品直达链接分别使用各自定价规则。

### 沙盒单次付款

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

### 沙盒月订阅

```http
POST https://buy.freevpn.fyi/go-pay/api/v1/subscriptions/stripe
Content-Type: application/json
X-Client-Id: {客户端ID}
Authorization: Bearer {客户端Token}

{
  "request_id": "site-sub-20261216-001",
  "product": "VIP Monthly",
  "product_code": "vip-month",
  "email": "buyer@example.com",
  "amount": "8.99",
  "currency": "USD",
  "interval": "month",
  "interval_count": 1
}
```

`request_id`、`email`、`amount` 必填。`request_id` 也可用 `Idempotency-Key` 请求头传入，两处同时传须一致。`product` 默认 `Website purchase`，`product_code` 默认 `external-{客户端ID}`，订阅应传固定商品代码。币种默认 USD。

新订单换新 `request_id`，超时重试保持原路径和原请求体。相同 ID 修改参数返回 409。同客户端、邮箱、商品编码已有待付款或有效订阅时，新订阅请求返回 409，原请求 ID 可重试。

订阅支持 `interval=day/week/month/year`、`interval_count` 默认 1。季度用 `month/3`，年度用 `year/1`。后端 API 金额是每期金额，不应用商品后台首期折扣。通用响应见下一节。

后端 API 接受的金额范围为 0.01 至 999999.99，最多两位小数，DukPay 通道另有自身限额。请求 ID 和商品编码最长 128 字符，字母数字开头，支持字母、数字、下划线、点、冒号和连字符。商品名称最长 255 字符。

Stripe 订阅的 interval_count 范围为 day 1–1095、week 1–156、month 1–36、year 1–3，最终支持情况由 Stripe 账户与渠道确认。JSON 创建请求的 payment_method 以所调用路由为准。


## 13. 备用后端 API 创建 YooMoney 订单

### 沙盒单次直达

```http
POST https://buy.freevpn.fyi/go-pay/api/v1/payments/dukpay/yoomoney
Content-Type: application/json
X-Client-Id: {客户端ID}
Authorization: Bearer {客户端Token}

{
  "request_id": "site-yoo-pay-20261216-001",
  "product": "VIP Monthly",
  "product_code": "vip-month",
  "email": "buyer@example.com",
  "amount": "100.00",
  "currency": "RUB",
  "region": "RU",
  "client_ip": "77.88.8.8"
}
```

要求 RUB 和买家公网 `client_ip`，金额为 1 至 250000 RUB。示例 IP 仅供联调，正式传实际买家公网 IP。该后端接口不做 USD 转 RUB，自动换算属于商品直达链接流程。

### 沙盒自动续订

```http
POST https://buy.freevpn.fyi/go-pay/api/v1/subscriptions/dukpay
Content-Type: application/json
X-Client-Id: {客户端ID}
Authorization: Bearer {客户端Token}

{
  "request_id": "site-yoo-sub-20261216-001",
  "product": "VIP Monthly",
  "product_code": "vip-month",
  "email": "device-123@apple.com",
  "amount": "100.00",
  "currency": "RUB",
  "region": "RU",
  "client_ip": "77.88.8.8",
  "device_id": "device-123",
  "interval": "month",
  "interval_count": 1
}
```

该后端订阅接口要求 `device_id`，支持 `day/week/month/year` 配 1，或 `month` 配 3/6。`device_os` 可选，默认 `Windows`，也支持 `Android`、`iOS`。每期固定 RUB 金额，授权后仍需确认扣款。

### 创建接口通用响应

```json
{
  "success": true,
  "data": {
    "id": 10000520,
    "request_id": "site-yoo-sub-20261216-001",
    "product": "VIP Monthly",
    "product_code": "vip-month",
    "email": "device-123@apple.com",
    "amount": "100.00",
    "currency": "RUB",
    "payment_method": "dukpay",
    "region": "RU",
    "status": "pending",
    "paid": false,
    "test_mode": true,
    "payment_url": "https://yoomoney.ru/...",
    "receipt_url": "https://buy.freevpn.fyi/go-pay/orders-success/?key=...",
    "transaction_id": "",
    "paid_at": "",
    "is_subscription": true,
    "is_renewal": false,
    "subscription_id": 0,
    "interval": "month",
    "interval_count": 1
  }
}
```

Stripe 同结构，`payment_method="stripe"`、收银台为 Stripe。首期确认后在查单或通知中读取实际 `subscription_id`。

兼容入口 `/api/v1/payments` 按地区选路，`/payments/dukpay` 可能返回支付站渠道选择页，直达 YooMoney 使用 `/payments/dukpay/yoomoney`。历史 `bank-card`、`sberpay` 后端路由保留兼容，新链接使用本文的两种付款方式。

## 14. 备用后端 API 查单与取消

仅能查询同客户端通过后端 API 创建的订单。商品直达 GET 订单通过 V3 通知接收。

### 查单请求

```http
GET https://buy.freevpn.fyi/go-pay/api/v1/payments/10000520
X-Client-Id: {客户端ID}
Authorization: Bearer {客户端Token}
```

响应与创建接口同结构。成功扣款后 `status="completed"`、`paid=true`，带实际 `transaction_id`、UTC `paid_at` 和订阅 ID。`pending` 为等待确认，`failed` 为失败或关闭。

```json
{
  "success": true,
  "data": {
    "id": 10000520,
    "request_id": "site-yoo-sub-20261216-001",
    "product": "VIP Monthly",
    "product_code": "vip-month",
    "email": "device-123@apple.com",
    "amount": "100.00",
    "currency": "RUB",
    "payment_method": "dukpay",
    "region": "RU",
    "status": "completed",
    "paid": true,
    "test_mode": true,
    "payment_url": "https://buy.freevpn.fyi/go-pay/orders-success/?key=...",
    "receipt_url": "https://buy.freevpn.fyi/go-pay/orders-success/?key=...",
    "transaction_id": "dukpay_example",
    "paid_at": "2026-12-16T02:10:00Z",
    "is_subscription": true,
    "is_renewal": false,
    "subscription_id": 10000120,
    "interval": "month",
    "interval_count": 1
  }
}
```

### 按订阅 ID 取消

使用首期通知或查单返回的 `subscription_id`，请求体可空。

```http
POST https://buy.freevpn.fyi/go-pay/api/v1/subscriptions/10000120/cancel
X-Client-Id: {客户端ID}
Authorization: Bearer {客户端Token}
```

```json
{
  "success": true,
  "data": {
    "subscription_id": 10000120,
    "payment_method": "dukpay",
    "status": "canceled",
    "auto_renew": false,
    "current_period_end": "2027-01-16T02:10:00Z"
  }
}
```

Stripe 通常仍为 `active`，`auto_renew=false`。按 `current_period_end` 保留本期权益。沙盒路径不能操作正式记录。

## 15. 备用后端 API 客户端通知

支付后台每个客户端分别配置正式 callback 和测试 callback，付款成功后使用订单环境对应的地址。单次、订阅首期和每次续费均发送。

```http
POST https://example.com/api/payment-events
Content-Type: application/json
X-Client-Id: {客户端ID}
Authorization: Bearer {客户端Token}
Idempotency-Key: https://buy.freevpn.fyi/api-payment/10000520

{
  "event": "payment.completed",
  "event_id": "https://buy.freevpn.fyi/api-payment/10000520",
  "success": true,
  "data": {
    "id": 10000520,
    "request_id": "site-yoo-sub-20261216-001",
    "product": "VIP Monthly",
    "product_code": "vip-month",
    "email": "device-123@apple.com",
    "amount": "100.00",
    "currency": "RUB",
    "payment_method": "dukpay",
    "region": "RU",
    "status": "completed",
    "paid": true,
    "test_mode": true,
    "payment_url": "",
    "receipt_url": "https://buy.freevpn.fyi/orders-success/?key=...",
    "transaction_id": "dukpay_example",
    "paid_at": "2026-12-16T02:10:00Z",
    "is_subscription": true,
    "is_renewal": false,
    "subscription_id": 10000120,
    "interval": "month",
    "interval_count": 1
  }
}
```

`receipt_url` 取决于处理通知服务的路径前缀，使用完整返回值。续费有新 `data.id` 和 `event_id`，原 `request_id`、`subscription_id` 相同，`is_renewal=true`。

接收端校验客户端 Token，按 `event_id` 去重，处理后返回 HTTP 2xx。

```json
{"success": true}
```

后端 API 创建的 Stripe 订单使用客户端 callback。DukPay API 订单同时进入 V3 中台通知队列。接收端若处理多个来源，按支付站订单 ID 和环境统一去重。

## 16. 渠道 webhook 与浏览器回跳

| 渠道 | 环境 | 地址 |
| --- | --- | --- |
| Stripe | 正式/沙盒 | `POST https://buy.freevpn.fyi/stripe/webhook`，按签名密钥识别环境 |
| Stripe | 沙盒专用 | `POST https://buy.freevpn.fyi/go-pay/stripe/webhook` |
| DukPay | 正式 | `POST https://buy.freevpn.fyi/dukpay/webhook/live` |
| DukPay | 沙盒 | `POST https://buy.freevpn.fyi/go-pay/dukpay/webhook` |

主路径 `/dukpay/webhook` 是现有沙盒兼容入口。正式 DukPay 使用 `/dukpay/webhook/live`。App、网站及中台无需发送渠道 webhook。

Stripe 当前处理的事件如下。

```text
checkout.session.completed
checkout.session.async_payment_succeeded
checkout.session.async_payment_failed
checkout.session.expired
invoice.paid
customer.subscription.updated
customer.subscription.deleted
refund.created
refund.updated
refund.failed
charge.refund.updated
```

DukPay 验签、解密 `payment_order` 和 `subscription_order`，成功处理后返回如下 JSON。

```json
{"code": 0}
```

结果页可能等待渠道确认。浏览器回跳、HTTP 303、授权成功页面都不能代替扣款确认。App 返回后查询中台用户权益，按真实状态更新界面。

## 17. 既有正式退款状态同步

当前商品接入不开放面向用户的单次退款入口，订阅使用取消后续续费。既有后台或渠道产生的 Stripe 正式退款仍可触发内部对账通知。

```http
POST https://pupu.apptilaus.com/api/v3/application/woocommerce/order/refund
Content-Type: application/json
X-App-Id: {双方约定的AppID}
X-App-Token: {双方约定的Token}
Idempotency-Key: https://buy.freevpn.fyi/refund/re_example/1

{
  "event": "woocommerce_order_refunded",
  "site": {"name": "Buy VPN", "url": "https://buy.freevpn.fyi/"},
  "order": {
    "order_id": 10000500,
    "subscription_id": 10000100,
    "product_key": "shadowgo-pro",
    "transaction_id": "pi_example",
    "checkout_source": "web",
    "billing_email": "buyer@example.com",
    "test_mode": false
  },
  "tracking": {"device_id": ""},
  "refund": {
    "refund_id": "re_example",
    "status": "succeeded",
    "amount_minor": 1347,
    "currency": "USD",
    "version": 1,
    "updated_at": "2026-12-16T02:30:00Z"
  }
}
```

按退款 ID 和版本去重，`amount_minor` 为最小货币单位。处理后返回 HTTP 2xx。

```json
{"success": true, "data": {"processed": true, "duplicate": false}}
```

后端 API 订单的正式退款使用客户端 `payment.refund.updated` 事件，包含原 `data` 和 `refund` 字段。

## 18. 确认格式、重试和沙盒权益

| 通知 | 成功确认 | 重试 |
| --- | --- | --- |
| V3 商品同步 | HTTP 2xx，`data.processed` 或 `data.duplicate` 为 true | 指数退避，失败状态仍定期重试 |
| V3 付款、订阅状态 | HTTP 2xx，`data.processed` 或 `data.duplicate` 为 true | 最多 8 次，后台可重试 |
| Origin 官网 callback | HTTP 2xx，`success=true` | 正式订单最多 8 次 |
| API 客户端 callback | HTTP 2xx，`success=true` | 最多 10 次 |

通知异步执行，网络或中台故障时重试，不保证固定秒数到达。“中台推送成功”表示返回约定确认字段，账户和权益需在中台核对。

沙盒权益开关在新建订单时固定。付款通知带 `order.test_mode`、`order.allow_test_entitlements`，订阅状态在根级提供这两个字段。只有测试订单且显式允许测试权益时，按双方约定给专门测试账户开通，缺失按 false。正式订单的 `allow_test_entitlements=false`。续费和取消继承首期设置。沙盒 Origin callback 和设备自动注册保持隔离。

## 19. 错误和验收

简版 GET、V3 取消的错误通常是纯文本，GET 成功为 HTTP 303。后端 `/api/v1/` 错误为 JSON。

```json
{
  "success": false,
  "error": {"code": "idempotency_conflict", "message": "This request_id already uses different payment details"}
}
```

| HTTP | 常见含义 | 处理 |
| --- | --- | --- |
| 303 | 创建或恢复付款 | 浏览器打开 Location |
| 400 | 价格、币种、周期、邮箱等无效 | 按后台商品数据修正 |
| 401 | 登录或接口凭据无效 | 更新对应凭据 |
| 403 | 用户归属不符 | 用当前登录身份 |
| 404 | 商品、订单或订阅不存在 | 核对环境和归属 |
| 409 | 有效订阅、幂等冲突或当前状态不允许 | 查看错误，恢复原请求或核对订阅 |
| 502 | 渠道结果或取消暂未确认 | 保持原请求标识重试，检查日志 |
| 503 | 配置、存储或报价暂不可用 | 排查后重试 |

开发验收应覆盖以下操作。

1. 保存商品和全部套餐，检查两环境链接、版本、别名及停用项。
2. 分别创建 Stripe、YooMoney 沙盒单次和订阅订单，确认进入所选渠道。
3. 同邮箱、同套餐重复打开和更换浏览器后恢复，换套餐使用对应价格和周期。
4. 错误金额被拒绝，YooMoney 按实付 RUB 记录和通知。
5. 实际完成沙盒付款，确认渠道 webhook、V3 接收确认和中台权益。
6. 同一通知重复接收仅处理一次，续费有新订单号和相同订阅 ID。
7. 校验用户登录后取消续订，检查生效时间，本期继续可用。
8. 如接官网 callback，先登记 Origin，再验证带 return_origin 的正式订单。
9. 如接后端 API，验证客户端隔离、测试 callback、查单和按订阅 ID 取消。

示例凭据和交易号仅说明格式。生成收银台链接不能替代真实扣款、周期续费和权益下发的联调验证。
