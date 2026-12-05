BEGIN;

SELECT pg_advisory_xact_lock(745021985);

CREATE TEMP TABLE nexray_traffic_packs (
    slug text PRIMARY KEY,
    name text NOT NULL,
    price_source text NOT NULL
) ON COMMIT DROP;

INSERT INTO nexray_traffic_packs(slug, name, price_source) VALUES
    ('nexrayvpn-vip-100gb',  'NexrayVPN-VIP-100GB',  'nexrayvpn-vip-month'),
    ('nexrayvpn-vip-300gb',  'NexrayVPN-VIP-300GB',  'nexrayvpn-vip-3months'),
    ('nexrayvpn-vip-500gb',  'NexrayVPN-VIP-500GB',  'nexrayvpn-vip-6months'),
    ('nexrayvpn-svip-100gb', 'NexrayVPN-SVIP-100GB', 'nexrayvpn-svip-month'),
    ('nexrayvpn-svip-300gb', 'NexrayVPN-SVIP-300GB', 'nexrayvpn-svip-3months'),
    ('nexrayvpn-svip-500gb', 'NexrayVPN-SVIP-500GB', 'nexrayvpn-svip-6months');

DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM nexray_traffic_packs t
        LEFT JOIN products p ON p.slug=t.price_source AND p.currency='usd'
        WHERE p.id IS NULL
    ) THEN
        RAISE EXCEPTION 'Missing a NexrayVPN USD source product';
    END IF;

    IF EXISTS (
        SELECT 1 FROM nexray_traffic_packs t
        JOIN product_slug_aliases a ON a.slug=t.slug
    ) THEN
        RAISE EXCEPTION 'A NexrayVPN traffic pack slug is already in use as an alias';
    END IF;
END $$;

WITH added AS (
    INSERT INTO products(slug, name, image, currency, amount, one_time, active)
    SELECT t.slug, t.name, p.image, p.currency, p.amount, true, true
    FROM nexray_traffic_packs t JOIN products p ON p.slug=t.price_source
    ON CONFLICT(slug) DO NOTHING
    RETURNING id, slug
), queued AS (
    INSERT INTO product_syncs(product_id)
    SELECT id FROM added
)
INSERT INTO audit(action, detail)
SELECT 'save product', id::text || ': ' || slug FROM added;

SELECT p.slug, upper(p.currency) AS currency, p.amount AS amount_minor,
       p.one_time, p.active, s.status AS sync_status
FROM nexray_traffic_packs t JOIN products p USING(slug)
LEFT JOIN product_syncs s ON s.product_id=p.id
ORDER BY p.slug;

COMMIT;
