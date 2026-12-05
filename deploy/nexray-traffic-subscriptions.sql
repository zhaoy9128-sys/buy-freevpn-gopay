BEGIN;

SELECT pg_advisory_xact_lock(745021985);

CREATE TEMP TABLE nexray_traffic_subscriptions (
    slug text PRIMARY KEY,
    price_source text NOT NULL,
    months integer NOT NULL
) ON COMMIT DROP;

INSERT INTO nexray_traffic_subscriptions(slug, price_source, months) VALUES
    ('nexrayvpn-vip-100gb',  'nexrayvpn-vip-month',    1),
    ('nexrayvpn-vip-300gb',  'nexrayvpn-vip-3months',  3),
    ('nexrayvpn-vip-500gb',  'nexrayvpn-vip-6months',  6),
    ('nexrayvpn-svip-100gb', 'nexrayvpn-svip-month',   1),
    ('nexrayvpn-svip-300gb', 'nexrayvpn-svip-3months', 3),
    ('nexrayvpn-svip-500gb', 'nexrayvpn-svip-6months', 6);

DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM nexray_traffic_subscriptions t
        LEFT JOIN products target ON target.slug=t.slug AND target.currency='usd' AND target.active
        LEFT JOIN products source ON source.slug=t.price_source AND source.currency='usd'
        LEFT JOIN plans p ON p.product_id=source.id AND p.period='month'
                         AND p.interval_count=t.months AND p.active
        GROUP BY t.slug, target.id
        HAVING target.id IS NULL OR count(p.scheme) <> 1
    ) THEN
        RAISE EXCEPTION 'Missing a traffic pack or an unambiguous USD source plan';
    END IF;
END $$;

WITH added AS (
    INSERT INTO plans(product_id, scheme, period, interval_count, amount)
    SELECT target.id, t.months::text || '_month', p.period, p.interval_count, p.amount
    FROM nexray_traffic_subscriptions t
    JOIN products target ON target.slug=t.slug
    JOIN products source ON source.slug=t.price_source
    JOIN plans p ON p.product_id=source.id AND p.period='month'
                AND p.interval_count=t.months AND p.active
    ON CONFLICT(product_id, scheme) DO NOTHING
    RETURNING product_id, scheme
), queued AS (
    INSERT INTO product_syncs(product_id)
    SELECT product_id FROM added
    ON CONFLICT(product_id) DO UPDATE SET
        version=product_syncs.version+1,
        status='queued', attempts=0, next_at=now(), last_result='', updated_at=now()
)
INSERT INTO audit(action, detail)
SELECT 'save plan', product_id::text || '/' || scheme FROM added;

SELECT p.slug, upper(p.currency) AS currency, p.one_time,
       pl.scheme, pl.period, pl.interval_count, pl.amount AS recurring_amount_minor,
       pl.active AS plan_active, s.version AS catalog_version
FROM nexray_traffic_subscriptions t
JOIN products p USING(slug)
JOIN plans pl ON pl.product_id=p.id AND pl.scheme=t.months::text || '_month'
JOIN product_syncs s ON s.product_id=p.id
ORDER BY p.slug;

COMMIT;
