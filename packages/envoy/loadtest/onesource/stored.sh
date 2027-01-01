#!/usr/bin/env bash
set -euo pipefail
: "${FROM:?the stored dump}" "${BUILDS:?}" "${LEGION_TEST_PG_DSN:?}" "${LEGION_TEST_NATS_URL:?}" "${RT_STORE:?}"
PROGRAM=${PROGRAM:-one-source-lists}
case $PROGRAM in
one-source-lists | values-kept) ;;
*) echo "PROGRAM is one-source-lists or values-kept" >&2; exit 2 ;;
esac
W=${W:-/work/tmp/one-source}; JOBS=${JOBS:-4}; B=$W/bin; L=$W/log; OUT=${OUT:-/work/out/one-source}
umask 077
NATS=$LEGION_TEST_NATS_URL
mkdir -p "$B" "$L" "$OUT"
root=$(git rev-parse --show-toplevel)
python3 -I - "$W" <<'END'
import os, sys
from urllib.parse import parse_qsl, unquote, urlsplit, urlunsplit

at = urlsplit(os.environ["LEGION_TEST_PG_DSN"])
login = {"host": at.hostname, "port": at.port, "user": unquote(at.username or ""), "password": unquote(at.password or ""), **dict(parse_qsl(at.query))}
with open(f"{sys.argv[1]}/services.conf", "w") as out:
    for service, database in {"server": at.path[1:], "first": "first_half", "second": "second_half"}.items():
        print(f"[{service}]", f"dbname={database}", *(f"{k}={v}" for k, v in login.items() if v), sep="\n", file=out)
for clone in ("first", "second"):
    with open(f"{sys.argv[1]}/{clone}", "w") as out:
        print(urlunsplit(at._replace(path=f"/{clone}_half")), file=out)
END
sql() { PGSERVICEFILE="$W/services.conf" PGOPTIONS='-c statement_timeout=0' psql -X -q -v ON_ERROR_STOP=1 -d "service=$1" "${@:2}"; }
# shellcheck source=packages/envoy/loadtest/onesource/services.sh
source "$root/packages/envoy/loadtest/onesource/services.sh"

step "build"
servers=()
for one in $BUILDS; do
  build=${one%%=*} commit=${one#*=}
  if [ ! -x "$B/envoy-dispatch-$commit" ]; then
    [ -d "$W/tree-$commit" ] || {
      git -C "$root" cat-file -e "$commit^{commit}" 2>/dev/null || git -C "$root" fetch -q --depth 1 origin "$commit"
      git -C "$root" worktree add -q --detach "$W/tree-$commit" "$commit"
    }
    (cd "$W/tree-$commit/packages/envoy" && GOTOOLCHAIN=auto go build -o "$B/envoy-dispatch-$commit" ./cmd/dispatch)
  fi
  servers+=(-server "$build=$B/envoy-dispatch-$commit")
done
cd "$root/packages/envoy"
go build -o "$B/envoy-listener" ./cmd/listener
go build -o "$B/dev-oidc-issuer" ./cmd/dev-oidc-issuer
# shellcheck disable=SC2046
go build $(bash scripts/nats-server-stamp.sh) -o "$B/fixturebuckets" ./internal/testnats/cmd/fixturebuckets
go build -o "$B/loadgen" ./loadtest

step "get the dump"
"$RT_STORE" get "$FROM/CHECKED" "$W/checked"
for x in SHA256SUMS before-restore.sql after-restore.sql; do "$RT_STORE" get "$FROM/$x" "$W/$x"; done
while read -r sum name; do
  "$RT_STORE" get "$FROM/$name" "$W/part" >&2
  echo "$sum  $W/part" | sha256sum -c --quiet >&2
  cat "$W/part"
  rm "$W/part"
done <"$W/SHA256SUMS" | tar -C "$W" -xf -
step "restore"
sql server -c "create database first_half"
sql first -f "$W/before-restore.sql"
pg_restore -l "$W/dump" | grep -v 'COMMENT - EXTENSION' >"$W/list"
PGSERVICEFILE="$W/services.conf" pg_restore -j "$JOBS" --exit-on-error --no-owner -L "$W/list" -d service=first "$W/dump"
rm -rf "$W/dump"
sql first -f "$W/after-restore.sql"
sql first -c "delete from going_requests" -c "create extension if not exists pg_stat_statements"
if [ -n "${MIX:-}" ]; then
  step "the record and the credentials of the load"
  cp "$root/packages/envoy/loadtest/testdata/mix/$MIX" "$W/mix.json"
  "$B/loadgen" seeded-copy -pg-file "$W/first" -out "$W/copy" -credentials "$W/credentials"
fi
sql first -c "vacuum (analyze)"
if [ "$PROGRAM" = one-source-lists ]; then
  sql server -c "create database second_half template first_half"
  settings=$(sql server -At -c "select format('alter database second_half set %I = %L;', split_part(s, '=', 1), substr(s, strpos(s, '=') + 1)) from pg_db_role_setting r, unnest(r.setconfig) s, pg_database d where r.setrole = 0 and d.oid = r.setdatabase and d.datname = 'first_half'")
  sql server -c "$settings"
fi

step "services"
services

if [ -n "${MIX:-}" ]; then
  secret >"$W/broker-token"
  printf '%s' "$token" >"$W/listener-token"
  start broker "${base[@]}" "$B/loadgen" stub-broker -listen 127.0.0.1:17703 -token-file "$W/broker-token" -introspections "$W/credentials/introspections.json" -no-record 'made-up rows' -latency 5ms
  within 30 curl -sS --max-time 2 -o /dev/null http://127.0.0.1:17703/
  printf '%s\n' DISPATCH_AGENT_SECRETS_URL=http://127.0.0.1:17703 "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=$W/broker-token" >>"$W/environment"
  jq -n --arg loadgen "$B/loadgen" --arg w "$W" --arg nats "$LEGION_TEST_NATS_URL" --arg rate "${RATE:-1}" --arg sessions "${SESSIONS:-1}" --args '
    def step: "{dir}/steps/{name}";
    {load: ([$loadgen, "run", "-source", "mix", "-allow-foreign", "-live-resume", "-name", "{name}", "-out", step, "-events", "0", "-requests", "0",
        "-mix", "\($w)/mix.json", "-copy", "\($w)/copy/copy.json", "-mix-hour", "peak", "-rate-multiple", $rate, "-session-multiple", $sessions,
        "-duration", "{hour}", "-warmup", "{warm}", "-grace", "20s", "-rng-seed", "1", "-build-commit", "{name}",
        "-url", "{server}", "-metrics", "{server}", "-listener", "http://127.0.0.1:17701", "-nats", $nats, "-pg-file", "\($w)/{clone}",
        "-token-file", "\($w)/agent", "-listener-token-file", "\($w)/listener-token", "-personal-token-file", "\($w)/credentials/personal-token",
        "-broker-token-file", "\($w)/credentials/broker-token", "-broker-key-file", "\($w)/credentials/broker-key.pem",
        "-daemon-broker-tokens-file", "\($w)/credentials/daemon-broker-tokens.json"] + $ARGS.positional),
      window: "\(step)/meta.json", report: "\(step)/report.json",
      judge: [[$loadgen, "judge-input", "-step", step, "-mix", "\($w)/mix.json"], [$loadgen, "judge", "-step", step]],
      environment: ["PATH=\(env.PATH)", "HOME=\($w)/home", "TMPDIR=\($w)/tmp"]}' ${LOAD_FLAGS:-} >"$W/load.json"
fi

if [ -n "${MINUTES:-}" ]; then
  mkdir -p "$W/minutes"
  now=$(($(date -u +%s) / 60 * 60))
  for one in $MINUTES; do
    IFS='=/' read -r clone share every <<<"$one"
    jq -nc --arg clone "$clone" --argjson share "$share" --argjson every "${every:-0}" --argjson now "$now" \
      '{instance: $clone, points: [range(-120; 3000) | select($every == 0 or . % $every != 0) | {at: ($now + . * 60 | todate), utilization: $share}]}' >"$W/minutes/$clone.json"
  done
fi

step "$PROGRAM"
common=("${servers[@]}" -environment-file "$W/environment" -agent-token-file "$W/agent" -dir "$OUT")
if [ "$PROGRAM" = values-kept ]; then
  "$B/loadgen" values-kept -database-file "$W/first" "${common[@]}" "$@"
else
  [ -z "${MIX:-}" ] || common+=(-load-file "$W/load.json")
  [ -z "${MINUTES:-}" ] || common+=(-minutes-dir "$W/minutes")
  copy=$(sha256sum "$W/SHA256SUMS" | cut -c1-40)
  if [ -n "${RECORD:-}" ]; then
    original=$(sha256sum "${servers[1]#original=}" | cut -c1-40)
    jq -nc --arg copy "$copy" --arg original "$original" "$RECORD" | gzip >"$OUT/record"
  fi
  order=("$B/loadgen" one-source-lists -clone-file "$W/first" -clone-id first -copy-id "$copy" -clone-file "$W/second" -clone-id second -copy-id "$copy" "${common[@]}" -record "$OUT/record" "$@")
  if [ -n "${KILL_AT:-}" ]; then
    step "a first try, killed at $KILL_AT"
    "${order[@]}" >"$W/killed.log" &
    tried=$!
    until grep -qF -- "$KILL_AT" "$W/killed.log"; do
      kill -0 "$tried" || { cat "$W/killed.log"; exit 1; }
      sleep 1
    done
    # shellcheck disable=SC2046
    kill -9 "$tried" $(pgrep -P "$tried" || true)
    wait "$tried" || true
    cat "$W/killed.log"
    step "$PROGRAM again"
  fi
  "${order[@]}"
fi
step "done"
