#!/usr/bin/env python3
"""Schedule legacy sandbox subscriptions on their original next payment dates."""
import base64
import json
import os
import re
import subprocess
import sys
import time
import urllib.error
import urllib.parse
import urllib.request


def stripe(path, data=None, idempotency_key=None):
    key = os.environ["GOPAY_STRIPE_KEY"]
    if not key.startswith("sk_test_"):
        raise ValueError("This tool only migrates Stripe sandbox subscriptions")
    auth = base64.b64encode((key + ":").encode()).decode()
    headers = {"Authorization": "Basic " + auth, "Stripe-Version": "2024-06-20"}
    if idempotency_key:
        headers["Idempotency-Key"] = idempotency_key
    body = urllib.parse.urlencode(data).encode() if data is not None else None
    req = urllib.request.Request("https://api.stripe.com/v1/" + path, body, headers)
    try:
        with urllib.request.urlopen(req, timeout=15) as response:
            return json.load(response)
    except urllib.error.HTTPError as error:
        detail = json.load(error).get("error", {})
        raise RuntimeError("Stripe HTTP {} {} {}".format(error.code, detail.get("code"), detail.get("param"))) from None


def pg(sql, params):
    args = ["docker", "exec", "-i", "gopay-buy-pg", "psql", "-X", "-Aqt", "-d",
            "gopay", "-U", "gopay", "-v", "ON_ERROR_STOP=1"]
    for name, val in params.items():
        args += ["-v", "{}={}".format(name, val)]
    return subprocess.check_output(args, input=sql.encode()).decode().strip()


def validate(row):
    assert all(isinstance(row[k], int) and row[k] > 0 for k in ("id", "initial_order_id", "amount"))
    assert 1 <= row["interval"] <= {"week": 52, "month": 36, "year": 3}[row["period"]]
    assert re.fullmatch(r"[a-z]{3}", row["currency"])
    assert re.fullmatch(r"[a-z0-9][a-z0-9-]{0,127}", row["slug"])
    assert re.fullmatch(r"cus_[a-zA-Z0-9]+", row["customer"])
    assert re.fullmatch(r"pm_[a-zA-Z0-9]+", row["payment_method"])
    assert row["next_payment"] >= time.time() + 86400
    assert stripe("payment_methods/" + row["payment_method"])["customer"] == row["customer"]


def prepare(row):
    params = {"sub": row["id"], "initial": row["initial_order_id"], "slug": row["slug"],
              "period": row["period"], "interval": row["interval"], "amount": row["amount"],
              "currency": row["currency"], "next": row["next_payment"], "customer": row["customer"]}
    existing = pg("SELECT stripe_schedule FROM subscriptions WHERE id=:'sub' AND stripe_schedule IS NOT NULL;", params)
    if existing:
        result = stripe("subscription_schedules/" + existing)
    else:
        stripe_product = "gopay_legacy_" + row["slug"].replace("-", "_")
        try:
            product = stripe("products/" + stripe_product)
        except RuntimeError as error:
            if "HTTP 404" not in str(error):
                raise
            product = stripe("products", {"id": stripe_product, "name": row["slug"] + " (sandbox migration)"}, "product-" + stripe_product)
        schedule = {
            "customer": row["customer"], "start_date": row["next_payment"],
            "end_behavior": "release",
            "default_settings[collection_method]": "charge_automatically",
            "default_settings[default_payment_method]": row["payment_method"],
            "metadata[gopay_legacy_subscription]": row["id"],
            "phases[0][metadata][gopay_legacy_subscription]": row["id"],
            "phases[0][proration_behavior]": "none", "phases[0][iterations]": "1",
            "phases[0][items][0][price_data][currency]": row["currency"],
            "phases[0][items][0][price_data][product]": product["id"],
            "phases[0][items][0][price_data][unit_amount]": row["amount"],
            "phases[0][items][0][price_data][recurring][interval]": row["period"],
            "phases[0][items][0][price_data][recurring][interval_count]": row["interval"],
        }
        result = stripe("subscription_schedules", schedule, "gopay-migrate-wc-sandbox-{}".format(row["id"]))
    assert result["status"] == "not_started"
    assert result["phases"][0]["start_date"] == row["next_payment"]
    assert result["customer"] == row["customer"]
    params["schedule"] = result["id"]
    pg("""
        BEGIN;
        UPDATE subscriptions SET stripe_schedule=:'schedule',stripe_customer=:'customer',
          next_payment=to_timestamp(:'next'),status='scheduled_test',legacy=false,
          migration_amount=:'amount',migration_currency=:'currency',
          migration_period=:'period',migration_interval=:'interval'
          WHERE id=:'sub' AND initial_order_id=:'initial' AND EXISTS (
            SELECT 1 FROM orders WHERE id=:'initial' AND legacy AND status='completed' AND product_slug=:'slug'
          );
        COMMIT;
    """, params)
    assert pg("SELECT count(*) FROM subscriptions WHERE id=:'sub' AND stripe_schedule=:'schedule' AND status='scheduled_test';", params) == "1"


def main():
    rows = json.load(open(sys.argv[1], encoding="utf-8"))["Active"]
    if len(rows) != int(sys.argv[2]):
        raise ValueError("Unexpected number of active subscriptions")
    assert len({row["id"] for row in rows}) == len(rows)
    assert len({row["initial_order_id"] for row in rows}) == len(rows)
    for row in rows:
        validate(row)
    print("Verified sandbox payment references for {} subscriptions".format(len(rows)), flush=True)
    for row in rows:
        prepare(row)
        print("Scheduled historical subscription #{}".format(row["id"]), flush=True)


if __name__ == "__main__":
    main()
