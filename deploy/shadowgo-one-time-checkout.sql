BEGIN;

WITH enabled AS (
    UPDATE products
    SET one_time = true
    WHERE slug IN ('shadowgo-pro', 'shadowgo-max', 'shadowgo-max-pro')
      AND active AND NOT one_time
    RETURNING id
)
INSERT INTO product_syncs(product_id)
SELECT id FROM enabled
ON CONFLICT(product_id) DO UPDATE SET
    version=product_syncs.version+1,
    status='queued',
    attempts=0,
    next_at=now(),
    last_result='',
    updated_at=now();

COMMIT;
