# 支付站与中台接口对接说明

本文说明支付站 `https://buy.freevpn.fyi` 与中台之间的商品、付款、续费和用户注册接口。商品映射统一使用商品 `slug`，不使用支付站内部数字商品 ID。

## 沙盒测试权益开关（2026-12-07 新增）

取消订阅兼容说明：已通过登录校验的设备取消请求，也可以匹配历史 `source=web`、`device_id` 为空且账单邮箱等于 `{device_id}@apple.com` 的订单。若订单有其他明确设备 ID，不使用邮箱覆盖。不传 `subscription_id` 时取消当前支付环境下该用户全部有效订阅的后续自动续费（包括不同商品），本期权益保留。传 ID 时仅取消指定订阅。

### 批量取消与防重复订阅（2026-12-07 更新）

原设备或邮箱请求不变，无需新增参数。不传订阅 ID 的成功响应为：
```json
{"success":true,"data":{"processed":true,"duplicate":false,"request_id":"example-batch-request","scope":"all","total":2,"succeeded":2,"failed":0,"cancel_at_period_end":true,"subscriptions":[{"subscription_id":10000021,"processed":true,"duplicate":false,"status":"active","cancel_at_period_end":true,"effective_at":"2026-12-14T08:00:00Z"},{"subscription_id":10000022,"processed":true,"duplicate":false,"status":"active","cancel_at_period_end":true,"effective_at":"2026-12-14T08:00:00Z"}]}}
```
部分失败返回 HTTP 502，`success=false`、`data.processed=false`，逐笔结果在 `data.subscriptions`，失败项有 `error`。请保存并复用返回的 `request_id` 重试；目标集合固定，不会取消该请求后新增的订阅。每笔取消成功后分别发送订阅状态通知给中台。不再因匹配多笔返回 409；409 仍用于请求标识归属冲突。

同一邮箱或设备、同一商品、同一环境不允许重复购买有效订阅，且进行中的付款也会拦截，返回 HTTP 409。不同商品、单次付款、不同环境不受此规则影响。已设为期末取消但仍有效的订阅继续拦截，实际结束后可重新订阅。此规则不自动取消升级前已有重复订阅。

支付后台 → 支付设置 → 沙盒测试权益，默认关闭。该开关仅对保存后新创建的沙盒订单生效；订单创建时保存设置，后续重试、续费及订阅状态通知沿用首期设置。旧订单不自动补推。关闭全局开关不会撤销已创建测试订阅的权益；请另外取消该订阅。

- 已付款通知新增 `order.allow_test_entitlements`（布尔值）。
- 订阅状态通知新增根级 `allow_test_entitlements`（布尔值）。
- 开启时，沙盒仍保持 `test_mode: true`，并额外带 `allow_test_entitlements: true`。
- 关闭时，`allow_test_entitlements: false`，只记录沙盒订单，不开通权益。
- 正式订单始终传 `allow_test_entitlements: false`，中台按原正式流程处理。
- 中台必须配合识别：只有测试订单且显式允许测试权益时，才按约定对专门测试账号执行开通、续期、取消自动续费的测试流程；缺少该字段按 false 处理。不得改变其他正式用户的权益。
- 沙盒 App 自动注册、外部官网回调及沙盒退款隔离仍保持原规则。测试用户需预先存在；本开关不解决陌生 Web 邮箱注册。
- 推送成功仅代表中台确认接收，不能据此声称测试套餐已开通，需核对中台用户和权益。

付款通知字段示例：
```json
{"order":{"test_mode":true,"allow_test_entitlements":true}}
```
订阅状态字段示例：
```json
{"test_mode":true,"allow_test_entitlements":true}
```

## 1. 接口清单

| 方向 | 接口 | 用途 | 当前状态 |
| --- | --- | --- | --- |
| 支付站 → 中台 | `POST /api/v3/application/woocommerce/product/sync` | 新增或更新商品、套餐、图片和付款链接 | 支付站代码已接入，中台需要实现 |
| 支付站 → 中台 | `POST /api/v3/application/woocommerce/order/paid` | 首次付款和每期订阅续费通知 | 已有，沿用 |
| 中台 → 支付站 | `POST /api/v3/application/woocommerce/subscription/cancel` | 已登录用户请求取消自己的订阅 | 支付站新增 |
| App → 支付站 | `POST /api/v3/application/woocommerce/subscription/cancel` | 用户登录凭证核验后关闭自动续费 | App 直接调用 |
| 支付站 → 中台 | `POST /api/v3/application/woocommerce/subscription/status` | 渠道确认取消或订阅状态变化后通知 | 中台需要新增 |
| 支付站 → 中台 | `POST /api/v1/passport/auth/register` | App 设备账号注册 | 已有，正式环境 App 付款后异步调用 |
| 支付站 → 外部官网 | 每个白名单官网配置的 HTTPS 回调地址 | 网站付款后回传用户和订单 | 独立于中台接口，按官网配置调用 |
| Stripe → 支付站 | `POST /stripe/webhook` | Stripe 确认付款、续费和订阅状态 | 支付站接收，不能由浏览器回跳代替 |

商品、付款订单和订阅状态这三个支付站到中台的 V3 接口使用同一个 `GOPAY_V3_ORIGIN`、`GOPAY_V3_APP_ID` 和 `GOPAY_V3_TOKEN` 配置。中台到支付站的取消接口也使用相同的 App ID/Token 请求头。请求头如下。

```http
X-App-Id: {APP_ID}
X-App-Token: {APP_TOKEN}
Content-Type: application/json
```

密钥只在服务端配置，不放在购买链接、浏览器或请求 JSON 里。

取消接口由中台服务端调用支付站，使用相同的 `X-App-Id`、`X-App-Token`。用户的 App 或浏览器不能直接拿这个 Token 调用。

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
      "one_time_web": "https://buy.freevpn.fyi/checkout/?product=goxvpn-vip-week&source=web&email={email}&userid={userid}&subscribe=0&amount=2.99&currency=USD&payment_method=stripe",
      "one_time_app": "https://buy.freevpn.fyi/checkout/?product=goxvpn-vip-week&source=app&device_id={device_id}&subscribe=0&amount=2.99&currency=USD&payment_method=stripe",
      "one_time_yoomoney_web": "https://buy.freevpn.fyi/checkout/?product=goxvpn-vip-week&source=web&email={email}&userid={userid}&subscribe=0&amount=2.99&currency=USD&payment_method=yoomoney",
      "one_time_yoomoney_app": "https://buy.freevpn.fyi/checkout/?product=goxvpn-vip-week&source=app&device_id={device_id}&subscribe=0&amount=2.99&currency=USD&payment_method=yoomoney"
    },
    "test_payment_links": {
      "one_time_web": "https://buy.freevpn.fyi/go-pay/checkout/?product=goxvpn-vip-week&source=web&email={email}&userid={userid}&subscribe=0&amount=2.99&currency=USD&payment_method=stripe",
      "one_time_app": "https://buy.freevpn.fyi/go-pay/checkout/?product=goxvpn-vip-week&source=app&device_id={device_id}&subscribe=0&amount=2.99&currency=USD&payment_method=stripe",
      "one_time_yoomoney_web": "https://buy.freevpn.fyi/go-pay/checkout/?product=goxvpn-vip-week&source=web&email={email}&userid={userid}&subscribe=0&amount=2.99&currency=USD&payment_method=yoomoney",
      "one_time_yoomoney_app": "https://buy.freevpn.fyi/go-pay/checkout/?product=goxvpn-vip-week&source=app&device_id={device_id}&subscribe=0&amount=2.99&currency=USD&payment_method=yoomoney"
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
          "web": "https://buy.freevpn.fyi/checkout/?product=goxvpn-vip-week&source=web&email={email}&userid={userid}&subscribe=1&scheme_id=week_1&amount=2.99&currency=USD&payment_method=stripe",
          "app": "https://buy.freevpn.fyi/checkout/?product=goxvpn-vip-week&source=app&device_id={device_id}&subscribe=1&scheme_id=week_1&amount=2.99&currency=USD&payment_method=stripe",
          "yoomoney_web": "https://buy.freevpn.fyi/checkout/?product=goxvpn-vip-week&source=web&email={email}&userid={userid}&subscribe=1&scheme_id=week_1&fixed_price=1&amount=2.99&currency=USD&payment_method=yoomoney",
          "yoomoney_app": "https://buy.freevpn.fyi/checkout/?product=goxvpn-vip-week&source=app&device_id={device_id}&subscribe=1&scheme_id=week_1&fixed_price=1&amount=2.99&currency=USD&payment_method=yoomoney"
        },
        "test_payment_links": {
          "web": "https://buy.freevpn.fyi/go-pay/checkout/?product=goxvpn-vip-week&source=web&email={email}&userid={userid}&subscribe=1&scheme_id=week_1&amount=2.99&currency=USD&payment_method=stripe",
          "app": "https://buy.freevpn.fyi/go-pay/checkout/?product=goxvpn-vip-week&source=app&device_id={device_id}&subscribe=1&scheme_id=week_1&amount=2.99&currency=USD&payment_method=stripe",
          "yoomoney_web": "https://buy.freevpn.fyi/go-pay/checkout/?product=goxvpn-vip-week&source=web&email={email}&userid={userid}&subscribe=1&scheme_id=week_1&fixed_price=1&amount=2.99&currency=USD&payment_method=yoomoney",
          "yoomoney_app": "https://buy.freevpn.fyi/go-pay/checkout/?product=goxvpn-vip-week&source=app&device_id={device_id}&subscribe=1&scheme_id=week_1&fixed_price=1&amount=2.99&currency=USD&payment_method=yoomoney"
        }
      }
    ],
    "aliases": ["old-goxvpn-vip-week"]
  }
}
```

### 直达收银台

中台按商品 slug 和套餐 scheme_id 保存两个环境的完整模板。正式读取 payment_links，沙盒读取 test_payment_links。两组字段结构相同。按 catalog_version 更新，停用商品、套餐或空链接隐藏。后台切换环境会改变默认复制的链接，已发出的直达链接由路径决定环境。正式路径 /checkout/，沙盒路径 /go-pay/checkout/。原有不含价格的商品链接继续显示旧结账页。这次调整仅涉及商品直达链接。

| 位置 | Stripe 网站 / App | YooMoney 网站 / App |
| --- | --- | --- |
| product | one_time_web / one_time_app | one_time_yoomoney_web / one_time_yoomoney_app |
| product.plans[] | web / app | yoomoney_web / yoomoney_app |

将网站模板中的 {email}、{userid} 或 App 模板中的 {device_id} 换成当前登录用户信息，分别对值进行 URL 编码，无 userid 删除整个参数。用户确认后用浏览器 GET 打开完整链接，允许 HTTP 303 跳转。禁止服务端预取。支付站按后台价格校验 amount 和 currency。单买用商品原价，订阅用每期原价，amount_minor 除以 100 后保留两位。多周期订阅必须携带同步的 scheme_id。不要用商品代码猜测周期。

Stripe 按 first_payment_amount_minor 收首期，后续按 amount_minor 续费。YooMoney 按下单汇率换算成 RUB，固定周期等额扣款。首期有折扣的套餐，YooMoney 模板带 fixed_price=1，展示每期同价，不套用 Stripe 首期优惠。须在用户打开收银台前展示渠道、价格、周期和自动续费说明。

回调沿用 V3。付款渠道为 stripe 或 dukpay，后者对应 YooMoney。保存实际币种及金额。按站点、test_mode 和 order_id 去重，按 subscription_id 关联各期，按 items 中的 product_slug 和 scheme_id 匹配套餐。只根据已鉴权的订单成功通知发放权益。取消时保留本期权益到 effective_at。沙盒严禁发放正式权益。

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

渠道确认扣款后，支付站异步调用该接口。单次付款、订阅首期和每期续费共用此接口。支付站不会等待中台处理完才向用户显示付款成功页。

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

沙盒订单也发到此接口，`order.test_mode` 为 `true`。默认仅记录沙盒通知；只有 `order.allow_test_entitlements=true` 时，才允许按上述开关约定给专门测试账号开通测试权益。正式订单的 `test_mode` 为 `false`。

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

## 4. 用户取消订阅

用户在已登录的 App 账户页面点击“取消订阅”后，App 可以直接请求支付站，携带当前用户的登录凭证。支付站通过中台现有的 `/api/v3/user/profile` 验证用户身份和请求中的邮箱或设备 ID，然后按原渠道关闭续费。客户端使用用户登录凭证，服务端 `X-App-Token` 留在中台。

### App 直接请求支付站

```http
POST https://buy.freevpn.fyi/api/v3/application/woocommerce/subscription/cancel
Authorization: {登录接口返回的 auth_data，与查询用户资料的请求头相同}
Content-Type: application/json
```

```json
{
  "user": {"device_id": "device-abc123"}
}
```

邮箱账户使用 `"user": {"email": "buyer@example.com"}`。App 可以省略 `request_id`，由支付站自动生成并在响应中返回。设备账户的中台资料需要有对应的 `device_id`，或账户邮箱为 `{device_id}@apple.com`。邮箱、设备 ID、可选的用户 ID 都必须匹配登录用户。无效或过期登录返回 401，身份不符返回 403，身份验证服务暂不可用返回 503。不传订阅 ID 时批量取消匹配的全部有效订阅，响应格式见本文“批量取消与防重复订阅”。重试请复用响应中的 `request_id`，固定最初的目标集合。

### 中台调用支付站

```http
POST /api/v3/application/woocommerce/subscription/cancel
X-App-Id: {APP_ID}
X-App-Token: {APP_TOKEN}
Content-Type: application/json
```

请求示例：

```json
{
  "request_id": "cancel-req-20261204-1001",
  "subscription_id": 10000003,
  "user": {
    "userid": "12345",
    "email": "user@example.com",
    "device_id": ""
  }
}
```

`subscription_id` 是付款通知中的支付站本地订阅 ID。中台必须从当前登录会话取得用户信息，再由服务端发起请求。传入订阅 ID 时，`userid`、邮箱、设备 ID 至少传一个。支付站会核对该订阅确实属于所传用户，然后才请求相应渠道。

也可以省略 `subscription_id`，并在 `user` 中传入付款邮箱 `email` 或设备 ID `device_id`。支付站取消当前支付环境匹配的全部有效订阅的后续自动扣款，本期权益保留。相同 `request_id` 的重试继续操作最初选中的目标集合。传入订阅 ID 时仅取消指定一笔。

App 用户传已验证的 `userid`；如果该用户尚无中台 ID，则传登录态绑定的 `device_id`。网站用户传登录态中的 `userid`，建议同时传邮箱用于匹配历史订单。不能接受用户在客户端自行填写的其他账号 ID。

取消默认在当前已付费周期结束时生效，当前权益保留到周期结束，不自动退款。相同订阅重复请求会返回当前状态，不会重复取消或退款。`request_id` 用于中台记录用户操作和排查请求，Stripe 侧也会对同一订阅取消请求执行幂等处理。

成功响应：

```json
{
  "success": true,
  "data": {
    "processed": true,
    "duplicate": false,
    "request_id": "cancel-req-20261204-1001",
    "subscription_id": 10000003,
    "status": "active",
    "cancel_at_period_end": true,
    "effective_at": "2027-01-03T12:00:00Z"
  }
}
```

重复请求返回 `duplicate: true`。成功后中台可在账户页立即显示“已设为期末取消”和 `effective_at`。支付站还会异步发送渠道确认状态，见下一节。

常见 HTTP 状态码：`400` 参数无效，`401` App ID/Token 错误，`403` 订阅不属于该用户，`404` 订阅不存在，`502` 渠道未能确认取消，`503` 支付配置或数据库暂不可用。收到 `5xx` 时可使用相同 `request_id` 重试。

## 5. 订阅状态通知

支付站确认订阅状态变化后调用中台。YooMoney 关闭续费后可能返回 canceled，已付权益保留至 effective_at。包括用户请求取消、管理员后台取消，以及 Stripe 侧发生的订阅状态更新。

```http
POST /api/v3/application/woocommerce/subscription/status
X-App-Id: {APP_ID}
X-App-Token: {APP_TOKEN}
Idempotency-Key: https://buy.freevpn.fyi/subscription/{subscription_id}/{version}
Content-Type: application/json
```

请求示例：

```json
{
  "event": "woocommerce_subscription_updated",
  "request_id": "https://buy.freevpn.fyi/subscription/10000003/2",
  "time": "2026-12-04 12:30:00",
  "site": {
    "name": "Buy VPN",
    "url": "https://buy.freevpn.fyi/"
  },
  "subscription": {
    "subscription_id": 10000003,
    "status": "active",
    "cancel_at_period_end": true,
    "effective_at": "2027-01-03T12:00:00Z"
  },
  "user": {
    "userid": "12345",
    "email": "user@example.com",
    "device_id": ""
  },
  "test_mode": false
}
```

`effective_at` 是期末取消的生效时间。若 `cancel_at_period_end` 为 `false`，`status` 和生效时间代表 Stripe 当前订阅状态。`test_mode: true` 的沙盒状态不得影响正式用户权益。支付站用 `Idempotency-Key` 及 body 中的 `request_id` 标识每个订阅的状态版本。中台应按 `request_id` 幂等更新订阅记录，并同步到该用户的网站/App 账户页。

成功响应：

```json
{
  "success": true,
  "data": {
    "processed": true,
    "duplicate": false,
    "subscription_id": 10000003
  }
}
```

支付站收到 HTTP 2xx 且 `data.processed` 或 `data.duplicate` 为 `true` 才记录通知成功。失败会自动重试，后台订阅页显示回执和失败重试入口。

## 6. App 设备账号注册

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

## 7. 网站付款回传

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

## 8. 浏览器跳转与付款确认

支付站验证商品、套餐、用户标识、币种和金额后，返回 HTTP 303，浏览器直接打开 Location 中的渠道地址。Stripe 单买使用 payment，自动续订使用 subscription。YooMoney 单买进入支付页，订阅进入授权页。授权或页面跳转成功后仍需等待渠道确认扣款。

沙盒示例与正式示例使用同一商品和套餐。下列邮箱和用户 ID 仅演示格式。收款前替换为实际登录账号，避免为示例用户开通权益。

**沙盒 · Stripe**

```text
https://buy.freevpn.fyi/go-pay/checkout/?product=shadowgo-pro&source=web&email=buyer%40example.com&userid=10001&subscribe=1&scheme_id=month_3&amount=13.47&currency=USD&payment_method=stripe
```

**沙盒 · YooMoney**

```text
https://buy.freevpn.fyi/go-pay/checkout/?product=shadowgo-pro&source=web&email=buyer%40example.com&userid=10001&subscribe=1&scheme_id=month_3&amount=13.47&currency=USD&payment_method=yoomoney
```

**正式 · Stripe**

```text
https://buy.freevpn.fyi/checkout/?product=shadowgo-pro&source=web&email=buyer%40example.com&userid=10001&subscribe=1&scheme_id=month_3&amount=13.47&currency=USD&payment_method=stripe
```

**正式 · YooMoney**

```text
https://buy.freevpn.fyi/checkout/?product=shadowgo-pro&source=web&email=buyer%40example.com&userid=10001&subscribe=1&scheme_id=month_3&amount=13.47&currency=USD&payment_method=yoomoney
```

## 9. 中台开发验收清单

- 商品同步按 `site.url + product_key` upsert，同一版本重试不会生成重复商品。
- 更新价格、图片、启用状态、单次付款开关或套餐后，中台数据会更新。
- `active: false` 和停用套餐不会出现在可购买目录里，历史订单仍可查询。
- Slug 变更后新 Slug 生效，`aliases` 中的旧 Slug 仍能映射到同一商品。
- 单次付款、订阅首期和每期续费都能按 `product_key` 关联商品。
- 同一 `order_id` 重试返回 `duplicate: true`，不会重复开通权益。
- 续费订单 `order_id` 每期不同，`subscription_id` 相同，逐期记账。
- `test_mode: true` 的沙盒订单不会开通正式权益。
- 商品和订单接口返回 `data.processed` 或 `data.duplicate`，错误使用非 2xx 并返回可排查信息。
- 取消接口支持服务端 App ID/Token 或 App 用户的 Authorization 登录凭证，并验证订阅属于当前登录用户。
- 用户取消后 Stripe 设置 `cancel_at_period_end=true`，当前周期结束前权益保持有效。
- 取消接口重复请求幂等，状态通知按 `request_id` 幂等。
- 中台账户页收到通知后显示期末取消状态和生效时间。
- 支付站后台能看到商品同步状态、最后回执和重试次数。

## 10. 上线顺序

App 将已登录账户页的“取消订阅”按钮接到支付站取消接口，携带用户的 Authorization 登录凭证和邮箱或设备 ID。中台提供现有用户资料接口供支付站核验身份，并接收商品、付款、续费和订阅状态通知。服务端调用也可以继续使用 App ID/Token。
