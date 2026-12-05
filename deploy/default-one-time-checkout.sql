BEGIN;

SELECT pg_advisory_xact_lock(745021985);

WITH enabled AS (
    UPDATE products SET one_time=true
    WHERE slug IN ('shadowgovpn-vip-week', 'shadowgovpn-vip-month') AND NOT one_time
    RETURNING id, slug
)
INSERT INTO audit(action, detail)
SELECT 'save product', id::text || ': enable one-time checkout for ' || slug FROM enabled;

INSERT INTO product_syncs(product_id)
SELECT id FROM products WHERE active
ON CONFLICT(product_id) DO UPDATE SET
    version=product_syncs.version+1,
    status='queued', attempts=0, next_at=now(), last_result='', updated_at=now();

COMMIT;
