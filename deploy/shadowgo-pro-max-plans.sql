BEGIN;

ALTER TABLE plans ADD COLUMN IF NOT EXISTS product_code text NOT NULL DEFAULT '';
CREATE UNIQUE INDEX IF NOT EXISTS plans_product_code_unique
    ON plans(product_code) WHERE product_code <> '';

INSERT INTO products(slug,name,image,currency,amount,one_time,active)
VALUES
    ('shadowgo-pro','ShadowGo Pro','','usd',499,true,true),
    ('shadowgo-max','ShadowGo Max','','usd',999,true,true),
    ('shadowgo-max-pro','ShadowGo Max Pro','','usd',1299,true,true)
ON CONFLICT(slug) DO UPDATE SET
    name=EXCLUDED.name,
    currency=EXCLUDED.currency,
    amount=EXCLUDED.amount,
    one_time=EXCLUDED.one_time,
    active=true;

INSERT INTO plans(product_id,scheme,period,interval_count,amount,active,first_discount_percent,product_code)
SELECT p.id, v.scheme, v.period, v.interval_count, v.amount, true, 0, v.product_code
FROM (VALUES
    ('shadowgo-pro','month_1','month',1,499,'pro4.99'),
    ('shadowgo-pro','month_3','month',3,1347,'pro13.47'),
    ('shadowgo-pro','year_1','year',1,4790,'pro47.90'),
    ('shadowgo-max','month_1','month',1,999,'max9.99'),
    ('shadowgo-max','month_3','month',3,2398,'max23.98'),
    ('shadowgo-max','year_1','year',1,8392,'max83.92'),
    ('shadowgo-max-pro','month_1','month',1,1299,'promax12.99'),
    ('shadowgo-max-pro','month_3','month',3,2728,'promax27.28'),
    ('shadowgo-max-pro','year_1','year',1,9353,'promax93.53')
) AS v(product_slug,scheme,period,interval_count,amount,product_code)
JOIN products p ON p.slug=v.product_slug
ON CONFLICT(product_id,scheme) DO UPDATE SET
    period=EXCLUDED.period,
    interval_count=EXCLUDED.interval_count,
    amount=EXCLUDED.amount,
    active=true,
    first_discount_percent=0,
    product_code=EXCLUDED.product_code;

INSERT INTO product_syncs(product_id)
SELECT id FROM products WHERE slug IN ('shadowgo-pro','shadowgo-max','shadowgo-max-pro')
ON CONFLICT(product_id) DO UPDATE SET
    version=product_syncs.version+1,
    status='queued',
    attempts=0,
    next_at=now(),
    last_result='',
    updated_at=now();

COMMIT;
