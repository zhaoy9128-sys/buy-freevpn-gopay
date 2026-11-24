#!/usr/bin/env bash
set -euo pipefail
umask 077

test -n "$BACKUP_DIR"
test -n "$GOPAY_REVISION"
backup="$BACKUP_DIR"
site=/www/wwwroot/buy.freevpn.fyi
conf=/www/server/panel/vhost/nginx/buy.freevpn.fyi.conf
archived="$backup/wordpress-retired"
staged="$backup/go-public"
original="$backup/active-wordpress-vhost.conf"
candidate="$backup/go-live-vhost.conf"

test -f "$site/wp-config.php"
test ! -e "$archived"
test -s "$backup/SHA256SUMS"
test -s "$backup/gopay-import.json"
test -f /opt/gopay-buy/buy-live.nginx.inc
test "$(realpath "$site")" = "$site"
test "$(stat -c '%d' "$site")" = "$(stat -c '%d' "$backup")"
systemctl is-active --quiet gopay-buy-live
curl -fsS --max-time 5 http://127.0.0.1:18086/healthz > "$backup/live-health.json"
grep -q '"payments_configured":true' "$backup/live-health.json"
test "$(docker exec gopay-buy-pg psql -d gopay -U gopay -Aqt -c \
  "SELECT count(*) FROM subscriptions WHERE status='scheduled_test' AND stripe_schedule IS NOT NULL AND next_payment>now()+interval '12 hours'")" = 17
test "$(docker exec gopay-buy-pg psql -d gopay -U gopay -Aqt -c \
  "SELECT count(*) FROM orders WHERE legacy AND status IN ('pending','processing','on-hold')")" = 0

install -d -m 0755 "$staged"
python3 - "$backup/gopay-import.json" "$site" "$staged" <<'PY'
import json, pathlib, shutil, sys, urllib.parse

snapshot, old_root, new_root = sys.argv[1:]
old = pathlib.Path(old_root)
new = pathlib.Path(new_root)
products = json.load(open(snapshot, encoding="utf-8"))["Products"]
for product in products:
    if not product["Image"]:
        continue
    image = urllib.parse.urlsplit(product["Image"])
    parts = pathlib.PurePosixPath(urllib.parse.unquote(image.path).lstrip("/")).parts
    assert image.hostname == "buy.freevpn.fyi" and parts[:2] == ("wp-content", "uploads")
    assert len(parts) == 5 and ".." not in parts
    src = (old / pathlib.Path(*parts)).resolve(strict=True)
    assert old / "wp-content" / "uploads" in src.parents and src.is_file()
    dst = new / pathlib.Path(*parts)
    dst.parent.mkdir(mode=0o755, parents=True, exist_ok=True)
    for directory in dst.parents:
        if directory == new:
            break
        directory.chmod(0o755)
    shutil.copyfile(src, dst)
    dst.chmod(0o644)
PY
if test -d "$site/.well-known"; then
    cp -a -- "$site/.well-known" "$staged/"
fi

cp -an -- "$conf" "$original"
python3 - "$original" "$candidate" <<'PY'
import sys

source, destination = sys.argv[1:]
s = open(source).read()
start = s.index("    #ERROR-PAGE-START")
assert "server_name buy.freevpn.fyi;" in s[:start]
header = s[:start].replace(
    "    index index.php index.html index.htm default.php default.htm default.html;\n",
    "",
)
# Keep TLS and the certificate renewal include from the existing vhost.
header = "\n".join(line for line in header.split("\n")
                   if "/var/log/site-guard/events.jsonl" not in line)
with open(destination, "w") as f:
    f.write(header)
    f.write("    include /opt/gopay-buy/buy-live.nginx.inc;\n")
    f.write("    error_log /www/wwwlogs/buy.freevpn.fyi.error.log;\n}\n")
PY

rollback() {
    status=$?
    if test "$status" = 0; then return; fi
    if test -d "$archived"; then
        if test -d "$site"; then mv -T -- "$site" "$staged.failed"; fi
        mv -T -- "$archived" "$site"
    fi
    cp -a -- "$original" "$conf"
    nginx -t && nginx -s reload
    echo "Cutover failed, previous site restored" >&2
}
trap rollback EXIT

install -m 0600 -- "$candidate" "$conf"
nginx -t
nginx -s reload
probe=https://buy.freevpn.fyi
fetch() {
    curl -fsS --max-time 5 --resolve buy.freevpn.fyi:443:127.0.0.1 "$probe$1"
}
for i in $(seq 1 10); do
    if fetch /healthz > "$backup/live-health.json" && grep -q '"payments_configured":true' "$backup/live-health.json"; then
        break
    fi
    test "$i" -lt 10
    sleep 1
done

# Recheck WooCommerce directly for late in-flight activity before removing it.
/www/server/php/83/bin/php /opt/gopay-buy/export-wordpress.php > "$backup/final-gopay-import.json.partial"
python3 - "$backup/final-gopay-import.json.partial" "$backup/gopay-import.json" <<'PY'
import json, sys
final, earlier = (json.load(open(p)) for p in sys.argv[1:])
assert not any(o["Status"] in ("pending", "processing", "on-hold") for o in final["Orders"])
assert final["Active"] == earlier["Active"]
assert final["Orders"] == earlier["Orders"]
PY
mv -- "$backup/final-gopay-import.json.partial" "$backup/final-gopay-import.json"

mv -T -- "$site" "$archived"
mv -T -- "$staged" "$site"
test ! -e "$site/wp-config.php"
fetch / > "$backup/live-home.html"
grep -Fq 'Choose your plan' "$backup/live-home.html"
fetch '/checkout/?product=bbvpnbox-vip-month&source=web' > "$backup/live-checkout.html"
grep -Fq 'BBVPNBox-VIP-Month' "$backup/live-checkout.html"
if grep -Fq 'Stripe test mode' "$backup/live-checkout.html"; then
    echo 'Production checkout is showing test mode' >&2
    exit 1
fi
image=$(python3 - "$backup/gopay-import.json" <<'PY'
import json, sys, urllib.parse
items = json.load(open(sys.argv[1]))["Products"]
print(urllib.parse.urlsplit(next(p["Image"] for p in items if p["Slug"] == "bbvpnbox-vip-month")).path)
PY
)
fetch "$image" >/dev/null
code=$(curl -sS --max-time 5 --resolve buy.freevpn.fyi:443:127.0.0.1 -o /dev/null -w '%{http_code}' "$probe/admin/")
test "$code" = 401
printf 'user = "admin:%s"\n' "$(cat /etc/gopay-buy/admin-password)" | \
    curl --config - -fsS --max-time 5 --resolve buy.freevpn.fyi:443:127.0.0.1 \
        "$probe/admin/" > "$backup/live-admin.html"
grep -Fq '支付管理' "$backup/live-admin.html"
code=$(curl -sS --max-time 5 --resolve buy.freevpn.fyi:443:127.0.0.1 -o /dev/null -w '%{http_code}' "$probe/wp-login.php")
test "$code" = 404
printf '%s\n' "$GOPAY_REVISION" > /opt/gopay-buy/revision
trap - EXIT
echo "Go live cutover complete"
