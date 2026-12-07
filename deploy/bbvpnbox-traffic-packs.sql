BEGIN;

SELECT pg_advisory_xact_lock(745021985);

CREATE TEMP TABLE bbvpnbox_traffic_packs (
    slug text PRIMARY KEY,
    source_slug text NOT NULL,
    image_slug text NOT NULL
) ON COMMIT DROP;

INSERT INTO bbvpnbox_traffic_packs VALUES
    ('bbvpnbox-vip-100gb', 'nexrayvpn-vip-100gb', 'bbvpnbox-vip-month'),
    ('bbvpnbox-vip-300gb', 'nexrayvpn-vip-300gb', 'bbvpnbox-vip-3months'),
    ('bbvpnbox-vip-500gb', 'nexrayvpn-vip-500gb', 'bbvpnbox-vip-6months'),
    ('bbvpnbox-svip-100gb', 'nexrayvpn-svip-100gb', 'bbvpnbox-svip-month'),
    ('bbvpnbox-svip-300gb', 'nexrayvpn-svip-300gb', 'bbvpnbox-svip-3months'),
    ('bbvpnbox-svip-500gb', 'nexrayvpn-svip-500gb', 'bbvpnbox-svip-6months');

DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM bbvpnbox_traffic_packs t
        LEFT JOIN products source ON source.slug=t.source_slug AND source.currency='usd'
        LEFT JOIN products image ON image.slug=t.image_slug AND image.image<>''
        WHERE source.id IS NULL OR image.id IS NULL
    ) THEN
        RAISE EXCEPTION 'Missing traffic pack price source or BBVPNBox image';
    END IF;
    IF EXISTS (SELECT 1 FROM bbvpnbox_traffic_packs t JOIN product_slug_aliases a USING(slug)) THEN
        RAISE EXCEPTION 'A requested BBVPNBox slug is already an alias';
    END IF;
END $$;

CREATE TEMP TABLE added_bbvpnbox_products ON COMMIT DROP AS
WITH added AS (
    INSERT INTO products(slug,name,image,currency,amount,one_time,active)
    SELECT t.slug,replace(source.name,'NexrayVPN','BBVPNBox'),image.image,source.currency,source.amount,true,true
    FROM bbvpnbox_traffic_packs t
    JOIN products source ON source.slug=t.source_slug
    JOIN products image ON image.slug=t.image_slug
    ON CONFLICT(slug) DO NOTHING
    RETURNING id,slug
)
SELECT * FROM added;

INSERT INTO plans(product_id,scheme,period,interval_count,amount,active,first_discount_percent)
SELECT target.id,pl.scheme,pl.period,pl.interval_count,pl.amount,pl.active,pl.first_discount_percent
FROM added_bbvpnbox_products target
JOIN bbvpnbox_traffic_packs t USING(slug)
JOIN products source ON source.slug=t.source_slug
JOIN plans pl ON pl.product_id=source.id;

INSERT INTO product_syncs(product_id)
SELECT id FROM added_bbvpnbox_products;

INSERT INTO audit(action,detail)
SELECT 'save product',id::text || ': ' || slug FROM added_bbvpnbox_products;

SELECT p.slug,p.name,p.currency,p.amount,p.image,pl.period,pl.interval_count
FROM bbvpnbox_traffic_packs t JOIN products p USING(slug)
LEFT JOIN plans pl ON pl.product_id=p.id ORDER BY p.slug;

COMMIT;
