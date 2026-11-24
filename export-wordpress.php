<?php
// Read the WooCommerce HPOS tables without loading WordPress plugins.
mysqli_report(MYSQLI_REPORT_ERROR | MYSQLI_REPORT_STRICT);
$root = '/www/wwwroot/buy.freevpn.fyi';
$config = file_get_contents("$root/wp-config.php");
function configValue($config, $name) {
    if (!preg_match("~define\s*\(\s*['\"]" . preg_quote($name, '~') . "['\"]\s*,\s*'((?:\\\\.|[^'\\\\])*)'\s*\)~", $config, $m)) {
        throw new RuntimeException("Missing option $name");
    }
    return str_replace(["\\'", "\\\\"], ["'", "\\"], $m[1]);
}
preg_match('/\$table_prefix\s*=\s*\'([a-zA-Z0-9_]+)\'/', $config, $match);
$p = $match[1] ?? throw new RuntimeException('Missing table prefix');
$address = configValue($config, 'DB_HOST');
[$host, $portOrSocket] = array_pad(explode(':', $address, 2), 2, '');
$socket = str_starts_with($portOrSocket, '/') ? $portOrSocket : null;
$db = new mysqli($host, configValue($config, 'DB_USER'), configValue($config, 'DB_PASSWORD'), configValue($config, 'DB_NAME'), is_numeric($portOrSocket) ? (int)$portOrSocket : 3306, $socket);
$db->set_charset('utf8mb4');
$db->query('START TRANSACTION WITH CONSISTENT SNAPSHOT, READ ONLY');
function rows($sql) {
    global $db;
    return $db->query($sql)->fetch_all(MYSQLI_ASSOC);
}
function indexMeta($rows, $id) {
    $out = [];
    foreach ($rows as $r) { $out[$r[$id]][$r['meta_key']] = $r['meta_value']; }
    return $out;
}
function minor($value) {
    $parts = explode('.', (string)$value, 2);
    return ((int)$parts[0] * 100) + (int)str_pad(substr($parts[1] ?? '', 0, 2), 2, '0');
}
$options = array_column(rows("SELECT option_name,option_value FROM {$p}options WHERE option_name IN ('woocommerce_currency','goxvpn_global_web_return_origin')"), 'option_value', 'option_name');
$currency = strtolower($options['woocommerce_currency'] ?? 'USD');
$posts = rows("SELECT ID,post_name,post_title FROM {$p}posts WHERE post_type='product' AND post_status='publish'");
$meta = indexMeta(rows("SELECT post_id,meta_key,meta_value FROM {$p}postmeta WHERE meta_key IN ('_price','_thumbnail_id','_wp_attached_file','_wcsatt_schemes','_wcsatt_schemes_status','_wcsatt_force_subscription')"), 'post_id');
$products = [];
foreach ($posts as $post) {
    $id = (int)$post['ID'];
    $m = $meta[$id] ?? [];
    if (minor($m['_price'] ?? 0) <= 0) continue;
    $plans = [];
    $data = isset($m['_wcsatt_schemes']) && ($m['_wcsatt_schemes_status'] ?? '') !== 'disable' ? unserialize($m['_wcsatt_schemes'], ['allowed_classes' => false]) : [];
    foreach ((array)$data as $entry) {
        $period = $entry['subscription_period'] ?? '';
        $count = (int)($entry['subscription_period_interval'] ?? 0);
        if (!$count || !in_array($period, ['week','month','year'], true)) continue;
        $price = $m['_price'];
        if (($entry['subscription_pricing_method'] ?? '') === 'override') {
            $price = ($entry['subscription_sale_price'] ?? '') ?: ($entry['subscription_regular_price'] ?? $price);
        }
        $length = (int)($entry['subscription_length'] ?? 0);
        $scheme = (string)($entry['id'] ?? ($count . '_' . $period . ($length ? '_' . $length : '')));
        $plans[] = ['Scheme' => $scheme, 'Period' => $period, 'Interval' => $count, 'Amount' => minor($price)];
    }
    $image = '';
    $rel = $meta[$m['_thumbnail_id'] ?? 0]['_wp_attached_file'] ?? '';
    if (preg_match('~^\d{4}/\d{2}/[^/]+\.(png|jpe?g|webp|gif|avif)$~i', $rel) && is_file("$root/wp-content/uploads/$rel")) {
        $image = 'https://buy.freevpn.fyi/wp-content/uploads/' . implode('/', array_map('rawurlencode', explode('/', $rel)));
    }
    $products[] = ['ID'=>$id, 'Slug'=>$post['post_name'], 'Name'=>$post['post_title'], 'Currency'=>$currency, 'Amount'=>minor($m['_price']), 'OneTime'=>($m['_wcsatt_force_subscription'] ?? 'no') !== 'yes', 'Active'=>true, 'Image'=>$image, 'Plans'=>$plans];
}
$orders = $subscriptions = $deliveries = [];
$listed = rows("SELECT o.id,o.type,o.status,o.parent_order_id,o.total_amount,o.currency,o.billing_email,o.payment_method,op.order_key FROM {$p}wc_orders o LEFT JOIN {$p}wc_order_operational_data op ON op.order_id=o.id WHERE o.type IN ('shop_order','shop_subscription') AND o.status <> 'trash' ORDER BY o.id");
$om = indexMeta(rows("SELECT order_id,meta_key,meta_value FROM {$p}wc_orders_meta WHERE meta_key IN ('_goxvpn_checkout_source','_goxvpn_middleware_user_id','device_id','_device_id','_goxvpn_web_return_origin','_goxvpn_checkout_id','_goxvpn_renewal_order','_goxvpn_subscription_id','_schedule_next_payment','_stripe_customer_id','_stripe_source_id','_billing_period','_billing_interval','_goxvpn_push_status','_goxvpn_push_attempts','_goxvpn_local_order_id','_goxvpn_web_callback_status','_goxvpn_web_callback_attempts')"), 'order_id');
$productsByOrder = [];
foreach (rows("SELECT i.order_id,i.order_item_name,m.meta_value slug FROM {$p}woocommerce_order_items i LEFT JOIN {$p}woocommerce_order_itemmeta m ON i.order_item_id=m.order_item_id AND m.meta_key='_goxvpn_product_slug' WHERE i.order_item_type='line_item' ORDER BY i.order_item_id") as $row) {
    $productsByOrder[$row['order_id']] ??= $row;
}
$origins = preg_split('/[\s,]+/', (string)($options['goxvpn_global_web_return_origin'] ?? ''), -1, PREG_SPLIT_NO_EMPTY);
$active = [];
foreach ($listed as $row) {
    $id = (int)$row['id'];
    $m = $om[$id] ?? [];
    $status = preg_replace('/^wc-/', '', $row['status']);
    if ($row['type'] === 'shop_subscription') {
        $next = $m['_schedule_next_payment'] ?? '';
        $subscriptions[] = ['ID'=>$id,'OrderID'=>(int)$row['parent_order_id'],'Status'=>$status,'Next'=>preg_match('/^20\d\d-\d\d-\d\d \d\d:\d\d:\d\d$/', $next) ? $next . '+00' : ''];
        if ($status === 'active') {
            $active[] = ['id'=>$id,'initial_order_id'=>(int)$row['parent_order_id'],
                'slug'=>$productsByOrder[$id]['slug'] ?? '',
                'amount'=>minor($row['total_amount']),'currency'=>strtolower($row['currency'] ?: $currency),
                'period'=>$m['_billing_period'] ?? '', 'interval'=>(int)($m['_billing_interval'] ?? 0),
                'next_payment'=>strtotime($next . ' UTC') ?: 0,
                'customer'=>$m['_stripe_customer_id'] ?? '', 'payment_method'=>$m['_stripe_source_id'] ?? ''];
        }
        continue;
    }
    $item = $productsByOrder[$id] ?? [];
    $origin = $m['_goxvpn_web_return_origin'] ?? '';
    if ($origin) $origins[] = $origin;
    $orders[] = ['ID'=>$id,'LegacyKeyHash'=>empty($row['order_key']) ? '' : hash('sha256',$row['order_key']), 'Slug'=>$item['slug'] ?? '', 'Name'=>$item['order_item_name'] ?? 'Order', 'Amount'=>minor($row['total_amount']), 'Currency'=>strtolower($row['currency'] ?: $currency), 'Source'=>$m['_goxvpn_checkout_source'] ?? '', 'Email'=>$row['billing_email'] ?? '', 'UserID'=>$m['_goxvpn_middleware_user_id'] ?? '', 'Device'=>$m['device_id'] ?? $m['_device_id'] ?? '', 'Origin'=>$origin, 'ExternalID'=>$m['_goxvpn_checkout_id'] ?? '', 'Status'=>$status, 'Method'=>$row['payment_method'] ?? '', 'SubscriptionID'=>(int)($m['_goxvpn_subscription_id'] ?? 0), 'Renewal'=>($m['_goxvpn_renewal_order'] ?? '') === 'yes'];
    if (isset($m['_goxvpn_push_status'])) $deliveries[] = ['ID'=>$id,'Destination'=>'middleware','Status'=>$m['_goxvpn_push_status'],'Attempts'=>(int)($m['_goxvpn_push_attempts'] ?? 0),'Result'=>isset($m['_goxvpn_local_order_id']) ? '中台订单 #' . (int)$m['_goxvpn_local_order_id'] : ''];
    if (isset($m['_goxvpn_web_callback_status'])) $deliveries[] = ['ID'=>$id,'Destination'=>'website','Status'=>$m['_goxvpn_web_callback_status'],'Attempts'=>(int)($m['_goxvpn_web_callback_attempts'] ?? 0),'Result'=>''];
}
echo json_encode(['Products'=>$products,'Orders'=>$orders,'Subscriptions'=>$subscriptions,'Deliveries'=>$deliveries,'Origins'=>array_values(array_unique($origins)),'Active'=>$active], JSON_THROW_ON_ERROR | JSON_INVALID_UTF8_SUBSTITUTE);
