#!/bin/bash
# Case 2 of the runner test (plan v109). Runs as `legion-remote-test --sh` at a scratch ref that adds
# one synthetic migration above 20261230085833, with CI's PostgreSQL sidecar. It builds envoy-dispatch
# and dispatch-migrate as packages/envoy/docker/Dockerfile does, so both embed the synthetic migration:
#   A. the runner records every embedded version except the custody versions and the synthetic one;
#   B. the runner applies the custody versions alone: it must print exactly those three, and
#      `envoy-dispatch versions` must then list the synthetic migration as pending;
#   C. the full `envoy-dispatch migrate` must exit 0, and `envoy-dispatch versions` must then list no
#      pending migration and count every embedded version.
# Red control: the same script at a ref without the restored cmd/dispatch-migrate fails at its build.
set -euo pipefail
CUSTODY=(20261230081835 20261230085333 20261230085833)
SYNTHETIC=20261230235959
SYNTHETIC_NAME=${SYNTHETIC}_task_a_synthetic_higher.up.sql
cd packages/envoy
migrations=internal/dispatch/store/migrations
[ -f "$migrations/$SYNTHETIC_NAME" ] || { echo "UNKNOWN: this ref embeds no $SYNTHETIC_NAME"; exit 1; }
out=$(mktemp -d)
echo "case2: building envoy-dispatch and dispatch-migrate at $(git rev-parse HEAD)"
CGO_ENABLED=0 go build -o "$out/envoy-dispatch" ./cmd/dispatch
CGO_ENABLED=0 go build -o "$out/dispatch-migrate" ./cmd/dispatch-migrate
admin=${DISPATCH_TEST_DATABASE_URL:-}
if [ -z "$admin" ]; then
  echo "UNKNOWN: DISPATCH_TEST_DATABASE_URL is unset; environment names:"; env | cut -d= -f1 | sort | tr '\n' ' '; echo
  exit 1
fi
echo "case2: sidecar DSN from DISPATCH_TEST_DATABASE_URL (host $(sed -E 's|^[a-z]+://([^@]*@)?([^/:?]*).*|\2|' <<<"$admin"))"
db=task_a_case2_$$
if command -v createdb >/dev/null; then
  createdb --maintenance-db="$admin" "$db"
  base=${admin%%\?*}
  export CASE2_DSN="${base%/*}/$db${admin#"$base"}"
else
  # No client tools: use the sidecar's own database, which a fresh Job holds empty (step A checks).
  export CASE2_DSN=$admin
fi
dispatch_env=(DATABASE_URL="$CASE2_DSN" DISPATCH_AGENT_TOKEN=scratch-agent-token-0123456789abcdef
  DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1 DISPATCH_LISTEN_HOST=127.0.0.1
  DISPATCH_PORT=8080 DISPATCH_SERVER_URL=http://127.0.0.1:8080 DISPATCH_MIGRATE_STEP=on
  NATS_URLS=${NATS_URLS:-nats://127.0.0.1:4222} ENVOY_MACHINE_ID=scratch ENVOY_URL=http://127.0.0.1:9020
  ENVOY_TOKEN=scratch-envoy-token)
ls "$migrations"/*.up.sql | sed 's|.*/||; s|_.*||' | sort -n > "$out/embedded"
grep -vxF -e "${CUSTODY[0]}" -e "${CUSTODY[1]}" -e "${CUSTODY[2]}" -e "$SYNTHETIC" "$out/embedded" > "$out/phase-a"
printf '%s\n' "${CUSTODY[@]}" > "$out/custody"
"$out/dispatch-migrate" --database-url-env CASE2_DSN --versions-file "$out/phase-a" > "$out/a-printed"
[ -s "$out/a-printed" ] || { echo "UNKNOWN: step A applied nothing; the database was not empty or not reached"; exit 1; }
echo "case2: step A applied $(wc -l < "$out/a-printed") of $(wc -l < "$out/phase-a") listed versions"
"$out/dispatch-migrate" --database-url-env CASE2_DSN --versions-file "$out/custody" > "$out/b-printed"
diff <(printf '%s\n' "${CUSTODY[@]}") "$out/b-printed" || { echo "FAIL: step B printed other versions"; exit 1; }
env "${dispatch_env[@]}" "$out/envoy-dispatch" versions > "$out/b-versions" 2>&1 || true
grep '^versions: ' "$out/b-versions"
grep -q "^versions: pending, applied at the next boot: .*$SYNTHETIC_NAME" "$out/b-versions" ||
  { echo "FAIL: after step B, versions does not list $SYNTHETIC_NAME as pending"; exit 1; }
env "${dispatch_env[@]}" "$out/envoy-dispatch" migrate > "$out/full.log" 2>&1 ||
  { tail -20 "$out/full.log"; echo "FAIL: the full envoy-dispatch migrate exited non-zero"; exit 1; }
grep '^migrate: completed' "$out/full.log" || true
env "${dispatch_env[@]}" "$out/envoy-dispatch" versions > "$out/c-versions" 2>&1 ||
  { cat "$out/c-versions"; echo "FAIL: versions after the full migrate is not ok"; exit 1; }
grep '^versions: ' "$out/c-versions"
if grep -q '^versions: pending' "$out/c-versions"; then echo "FAIL: a migration is still pending"; exit 1; fi
grep -q "records $(wc -l < "$out/embedded") versions" "$out/c-versions" ||
  { echo "FAIL: versions does not count all $(wc -l < "$out/embedded") embedded versions"; exit 1; }
echo "PASS: the selective run left $SYNTHETIC unapplied and the full envoy-dispatch migrate applied it"
