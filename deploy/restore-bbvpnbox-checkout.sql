BEGIN;

SELECT pg_advisory_xact_lock(745021985);

WITH restored AS (
    UPDATE products SET active=true
    WHERE slug IN (
        'bbvpnbox-vip-month', 'bbvpnbox-vip-3months',
        'bbvpnbox-vip-6months', 'bbvpnbox-vip-year',
        'bbvpnbox-svip-month', 'bbvpnbox-svip-3months',
        'bbvpnbox-svip-6months', 'bbvpnbox-svip-year'
    ) AND NOT active
    RETURNING id, slug
), queued AS (
    INSERT INTO product_syncs(product_id)
    SELECT id FROM restored
    ON CONFLICT(product_id) DO UPDATE SET
        version=product_syncs.version+1,
        status='queued', attempts=0, next_at=now(), last_result='', updated_at=now()
)
INSERT INTO audit(action, detail)
SELECT 'save product', id::text || ': restore checkout for ' || slug FROM restored;

SELECT slug, name, active, image, currency, amount
FROM products WHERE slug LIKE 'bbvpnbox-%' ORDER BY slug;

COMMIT;
