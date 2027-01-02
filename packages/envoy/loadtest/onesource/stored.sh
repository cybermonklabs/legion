#!/usr/bin/env bash
set -euo pipefail
: "${FROM:?the stored dump}" "${BUILDS:?}" "${LEGION_TEST_PG_DSN:?}" "${LEGION_TEST_NATS_URL:?}" "${RT_STORE:?}"
PROGRAM=${PROGRAM:-one-source-lists}
case $PROGRAM in
one-source-lists | values-kept) ;;
*) echo "PROGRAM is one-source-lists or values-kept" >&2; exit 2 ;;
esac
FILE_SEARCH=${FILE_SEARCH:-all}; W=${W:-/work/tmp/one-source}; JOBS=${JOBS:-4}; B=$W/bin; L=$W/log; OUT=${OUT:-/work/out/one-source}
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
[ -z "${THEN:-}" ] || [ "$PROGRAM" = values-kept ] || { echo "THEN is for values-kept" >&2; exit 2; }
build() {
  local one build commit
  servers=()
  for one in $1; do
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
}
build "${THEN:-}"; next=("${servers[@]}")
build "$BUILDS"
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
if [ -n "${NO_MEANINGS:-}" ]; then
  echo "stored.sh: the copies of the vectors of the meanings are emptied, and their fill waits at its start"
  sql first -c "truncate public.meaning_vectors" -c "update public.meaning_vectors_fill set done = false, paused = true, kind = '', id = ''"
fi
if [ -n "${OLDER_DAYS:-}" ]; then
  step "older"
  if [ "$OLDER_DAYS" = now ]; then
    OLDER_DAYS=$(sql first -At -c "select -floor(extract(epoch from now() - greatest((select max(greatest(created_at, (answer ->> 'at')::timestamptz, (resolution ->> 'at')::timestamptz)) from asks),
      (select max(created_at) from events where type in ('ask.answered', 'ask.resolved', 'comment.created')))) / 86400)::int")
  fi
  echo "stored.sh: the questions and what people wrote are $OLDER_DAYS days older"
  sql first -v days="$OLDER_DAYS" <<'END'
set session_replication_role = replica;
create function pg_temp.older(at text, days int) returns text language sql strict as $$ select to_char(left(at, 10)::date - days, 'YYYY-MM-DD') || substr(at, 11) $$;
create function pg_temp.older(held jsonb, key text, days int) returns jsonb language sql as $$ select case when held ->> key is null then held else jsonb_set(held, array[key], to_jsonb(pg_temp.older(held ->> key, days))) end $$;
update graph_nodes n set made_at = made_at - make_interval(days => :days) from asks a where n.kind = 'ask' and n.id = a.id::text;
update graph_tuples set to_id = pg_temp.older(to_id, :days) where from_kind = 'ask' and kind = 'answered_at';
update graph_tuples set to_id = replace(to_id, to_id::jsonb ->> 'at', pg_temp.older(to_id::jsonb ->> 'at', :days)) where from_kind = 'ask' and kind = 'resolution';
update asks set created_at = created_at - make_interval(days => :days), answer = pg_temp.older(answer, 'at', :days), resolution = pg_temp.older(resolution, 'at', :days);
update events set created_at = created_at - make_interval(days => :days),
  payload = case type when 'ask.answered' then jsonb_set(payload, '{answer}', pg_temp.older(payload -> 'answer', 'at', :days)) when 'ask.resolved' then jsonb_set(payload, '{resolution}', pg_temp.older(payload -> 'resolution', 'at', :days)) else payload end
  where type in ('ask.answered', 'ask.resolved', 'comment.created');
END
fi
if [ -n "${MIX:-}" ]; then
  step "the record and the credentials of the load"
  jq '.routes |= map(select(.route | endswith("/artifacts/{id}/edits") | not))' "$root/packages/envoy/loadtest/testdata/mix/$MIX" >"$W/mix.json"
  echo "stored.sh: the load edits no document, since a made-up one has no stored tree"
  "$B/loadgen" seeded-copy -pg-file "$W/first" -out "$W/copy" -credentials "$W/credentials"
  "$B/loadgen" trigger-sql | sql first
fi
if [ -n "${PLAIN_LOGIN:-}" ]; then
  step "a login without special rights"
  secret >"$W/plain-password"
  PLAIN=$W/plain-password sql first <<'END'
\set word `cat "$PLAIN"`
select format('create role plain login createdb createrole password %L in role pg_monitor', :'word') \gexec
select format('alter database %I owner to plain', current_database()) \gexec
with own as materialized (select oid from pg_namespace where nspname !~ '^(pg_|information_schema$)'),
  held as materialized (select classid, objid from pg_depend where deptype = 'e')
select format('alter %s %s owner to plain', what, which) from (
  select 1 as n, 'schema' as what, quote_ident(nspname) as which from pg_namespace join own using (oid) where not exists (select from held where classid = 'pg_namespace'::regclass and objid = oid)
  union all select 2, case relkind when 'v' then 'view' when 'm' then 'materialized view' when 'S' then 'sequence' else 'table' end, c.oid::regclass::text from pg_class c
    where relnamespace in (select oid from own) and relkind in ('r', 'p', 'v', 'm', 'S') and not exists (select from held where classid = 'pg_class'::regclass and objid = c.oid)
      and not (relkind = 'S' and exists (select from pg_depend where classid = 'pg_class'::regclass and objid = c.oid and deptype in ('a', 'i')))
  union all select 3, 'routine', p.oid::regprocedure::text from pg_proc p where pronamespace in (select oid from own) and not exists (select from held where classid = 'pg_proc'::regclass and objid = p.oid)
  union all select 4, 'type', format_type(t.oid, null) from pg_type t where typnamespace in (select oid from own) and (typtype in ('d', 'e', 'r') or typtype = 'c' and exists (select from pg_class c where c.oid = typrelid and c.relkind = 'c'))
    and not exists (select from held where classid = 'pg_type'::regclass and objid = t.oid)
) each order by n, which \gexec
END
  for clone in first second; do
    python3 -I - "$W" "$clone" <<'END'
import sys
from urllib.parse import quote, urlsplit, urlunsplit

where = f"{sys.argv[1]}/{sys.argv[2]}"
at = urlsplit(open(where).read().strip())
word = open(f"{sys.argv[1]}/plain-password").read().strip()
with open(where, "w") as out:
    print(urlunsplit(at._replace(netloc=f"plain:{quote(word, safe='')}@{at.netloc.rpartition('@')[2]}")), file=out)
END
  done
fi
sql first -c "vacuum (analyze)"
if [ "$PROGRAM" = one-source-lists ]; then
  sql server -c "create database second_half template first_half ${PLAIN_LOGIN:+owner plain}"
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
  cat >"$W/load.sh" <<'END'
#!/usr/bin/env bash
set -uo pipefail
loadgen=$1 step=$2 server=$3
shift 3
mkdir -p "$step"
"$loadgen" scrape-processes -targets "${server#http://}" -interval 5s -meta "$step/meta.json" -out "$step/envoy-processes.jsonl" &
readings=$!
"$loadgen" "$@"
ended=$?
[ "$ended" != 0 ] || sleep 12
kill "$readings" 2>/dev/null
wait "$readings"
exit "$ended"
END
  jq -n --arg loadgen "$B/loadgen" --arg w "$W" --arg nats "$LEGION_TEST_NATS_URL" --arg monitor "${LEGION_TEST_NATS_MONITOR_URL:-http://127.0.0.1:8222}" --arg rate "${RATE:-1}" --arg sessions "${SESSIONS:-1}" --args '
    def step: "{dir}/steps/{name}";
    {load: (["bash", "\($w)/load.sh", $loadgen, step, "{server}", "run", "-source", "mix", "-allow-foreign", "-live-resume", "-name", "{name}", "-out", step, "-events", "0", "-requests", "0",
        "-mix", "\($w)/mix.json", "-copy", "\($w)/copy/copy.json", "-mix-hour", "peak", "-rate-multiple", $rate, "-session-multiple", $sessions,
        "-duration", "{hour}", "-warmup", "{warm}", "-grace", "20s", "-rng-seed", "1", "-build-commit", "{name}",
        "-url", "{server}", "-metrics", "{server}", "-listener", "http://127.0.0.1:17701", "-nats", $nats, "-nats-mon", $monitor, "-pprof", "{server}", "-pg-file", "\($w)/{clone}",
        "-token-file", "\($w)/agent", "-listener-token-file", "\($w)/listener-token", "-personal-token-file", "\($w)/credentials/personal-token",
        "-broker-token-file", "\($w)/credentials/broker-token", "-broker-key-file", "\($w)/credentials/broker-key.pem",
        "-daemon-broker-tokens-file", "\($w)/credentials/daemon-broker-tokens.json"] + $ARGS.positional),
      window: "\(step)/meta.json", report: "\(step)/report.json",
      judge: [[$loadgen, "judge-input", "-step", step, "-mix", "\($w)/mix.json"], [$loadgen, "judge", "-step", step]],
      environment: ["PATH=\(env.PATH)", "HOME=\($w)/home", "TMPDIR=\($w)/tmp"]}' ${LOAD_FLAGS:-} >"$W/load.json"
fi

step "$PROGRAM"
common=(-environment-file "$W/environment" -agent-token-file "$W/agent")
if [ "$PROGRAM" = values-kept ]; then
  "$B/loadgen" values-kept -database-file "$W/first" "${servers[@]}" "${common[@]}" -dir "$OUT" "$@"
  if [ -n "${THEN:-}" ]; then
    step "$PROGRAM goes on with $THEN"
    mkdir -p "$OUT/then"
    # shellcheck disable=SC2086
    "$B/loadgen" values-kept -database-file "$W/first" "${next[@]}" "${common[@]}" -dir "$OUT/then" -own-short-answers ${THEN_FLAGS:-}
  fi
else
  common+=("${servers[@]}" -dir "$OUT")
  [ -z "${MIX:-}" ] || common+=(-load-file "$W/load.json")
  copy=$(sha256sum "$W/SHA256SUMS" | cut -c1-40)
  order=("$B/loadgen" one-source-lists -clone-file "$W/first" -clone-id first -copy-id "$copy" -clone-file "$W/second" -clone-id second -copy-id "$copy" "${common[@]}" -record "$OUT/record")
  status=0
  if [ -n "${GIVE_UP:-}" ]; then
    step "the first half is given up"
    "${order[@]}" -half 1 -give-up
  fi
  if [ -n "${KILL_AT:-}" ]; then
    IFS=";" read -ra moments <<<"$KILL_AT"
    for line in "${moments[@]}"; do
      step "a try that is killed at $line"
      "${order[@]}" "$@" >"$W/killed.log" &
      tried=$!
      until grep -qF -- "$line" "$W/killed.log"; do
        kill -0 "$tried" || { cat "$W/killed.log"; exit 1; }
        sleep 1
      done
      # shellcheck disable=SC2046
      kill -9 "$tried" $(pgrep -P "$tried" || true)
      wait "$tried" || true
      cat "$W/killed.log"
    done
    step "$PROGRAM again"
  fi
  "${order[@]}" "$@" || status=$?
  echo "$PROGRAM ends with $status"
  if [ -n "${JUDGE_AGAIN:-}" ]; then
    step "the stored hours once more, by what one request takes"
    again=(-every-limit-missed)
    for one in $JUDGE_AGAIN; do again+=(-judge-stored "$OUT/record-$one"); done
    "$B/loadgen" one-source-lists "${again[@]}" || echo "the stored hours end with $?"
  fi
  [ "$status" = 0 ] || exit "$status"
fi
step "done"
