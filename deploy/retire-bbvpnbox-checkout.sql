BEGIN;

SELECT pg_advisory_xact_lock(745021985);

WITH retired AS (
    UPDATE products SET active=false
    WHERE slug LIKE 'bbvpnbox-%' AND active
    RETURNING id, slug
), queued AS (
    INSERT INTO product_syncs(product_id)
    SELECT id FROM retired
    ON CONFLICT(product_id) DO UPDATE SET
        version=product_syncs.version+1,
        status='queued', attempts=0, next_at=now(), last_result='', updated_at=now()
)
INSERT INTO audit(action, detail)
SELECT 'save product', id::text || ': retire checkout for ' || slug FROM retired;

SELECT slug, name, active FROM products
WHERE slug LIKE 'bbvpnbox-%'
ORDER BY slug;

COMMIT;
