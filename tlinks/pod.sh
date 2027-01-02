# pod.sh: runs in the loop pod at the repository root. COMMIT, RELEASE_ONE, SERVED and STAGES come from cmd.sh.
S=$PWD; T=/tmp/tlinks; OUT=$T/out; rm -rf "$OUT"; mkdir -p "$OUT"
export GIT_TERMINAL_PROMPT=0
say() { echo "== $* ($(date -u +%T))"; }
build() {
  [ -f "$T/b-$1/COMMIT" ] && { say "build of $1 is there"; return; }
  rm -rf "$T/b-$1"; git fetch -q --depth=1 https://github.com/cybermonklabs/legion.git "$1" && git archive "$1" > "$T/$1.tar" || { say "FAIL: no source of $1"; exit 1; }
  /work/bin/rt-npm-cache packages/envoy/scripts/build-dispatch-build.sh --commit "$1" --archive "$T/$1.tar" --out "$T/b-$1" > "$T/b-$1.txt" 2>&1 ||
    { say "FAIL: build of $1"; tail -40 "$T/b-$1.txt" | cut -c1-300; exit 1; }
  rm -f "$T/$1.tar"; say "built $1"
}
build "$RELEASE_ONE"; build "$COMMIT"
/work/bin/rt-npm-cache bun install --frozen-lockfile > "$T/install.txt" 2>&1 || { say "FAIL: bun install"; tail -20 "$T/install.txt"; exit 1; }
cd packages/dispatch
{ bun run build:contracts && bun run contributions; } > "$T/contracts.txt" 2>&1 || { say "FAIL: contracts"; tail -20 "$T/contracts.txt"; exit 1; }
say "the browser tests are ready"

ADMIN=${DISPATCH_TEST_DATABASE_URL:-${LEGION_TEST_PG_DSN:-$DATABASE_URL}}; NAME=tlinks_$(date +%s)
psql "$ADMIN" -qAtc "create database $NAME" || { say "FAIL: no database"; exit 1; }
DB=$(ADMIN="$ADMIN" NAME="$NAME" bun -e 'const u = new URL(process.env.ADMIN); u.pathname = "/" + process.env.NAME; console.log(u.href)')
q() { psql "$DB" -v ON_ERROR_STOP=1 -qAt "$@"; }
migrate() { bash e2e/migrate-database.sh "$T/b-$1/envoy-dispatch" "$DB" "$T/b-$1/web" > "$OUT/migrate-$1.txt" 2>&1; local e=$?
  say "migrate by $1: exit $e, last version $(q -c 'select max(version) from schema_migrations')"; [ $e = 0 ] || { tail -20 "$OUT/migrate-$1.txt" | cut -c1-900; exit 1; }; }
migrate "$RELEASE_ONE"
q -f "$S/packages/envoy/internal/dispatch/store/messagedrop/testdata/release_one_rows.sql" > "$OUT/seed.txt" 2>&1 || { say "FAIL: seed"; tail -5 "$OUT/seed.txt" | cut -c1-600; exit 1; }
q -c "select setval(oid::regclass, 1000000) from pg_class where relkind = 'S' and relnamespace = 'public'::regnamespace" > /dev/null
# The seed's open ask has no ask.opened event. Every release refuses such a row, so no read of its issue answers.
q -c "insert into events (issue_key, seq, type, actor, payload, notify)
  select a.issue_key, (select max(seq) + 1 from events e where e.issue_key = a.issue_key), 'ask.opened', a.author,
    jsonb_build_object('id', a.id, 'issue_key', a.issue_key, 'author', a.author, 'kind', a.kind, 'question', a.question, 'options', a.options,
      'multiple', a.multiple, 'urgency', a.urgency, 'state', a.state, 'created_at', a.created_at), false
  from asks a where a.issue_key is not null and not exists (select from events e where e.type = 'ask.opened' and e.payload->>'id' = a.id::text)" || { say "FAIL: the event of the ask"; exit 1; }
# The seed's issues have no spec document, which every created issue has, and the tabs page draws no issue without one.
q -c "insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by, created_at)
    select key, project_key, 'spec', 'spec.md', 'doc', true, created_by, created_at from issues i where not exists (select from artifacts a where a.issue_key = i.key and a.is_primary);
  insert into artifact_versions (artifact_id, number, markdown, authors, created_at)
    select id, 1, E'The spec.\\n', '[]', created_at from artifacts a where is_primary and not exists (select from artifact_versions v where v.artifact_id = a.id)" || { say "FAIL: the spec documents"; exit 1; }
q -c "update issues set last_seq = (select coalesce(max(seq), 0) from events where issue_key = key)"
say "seeded: $(q -c "select count(*) || ' messages, ' || (select count(*) from comments where moved) || ' moved comments' from messages")"

stage() {
  local name=$1 commit=$2 log=$OUT/$1-log; mkdir -p "$log"
  say "stage $name: the server of $commit"
  DISPATCH_E2E_SERVER_LOG_DIR=$log DATABASE_URL=$DB DISPATCH_E2E_SERVER_BIN=$T/b-$commit/envoy-dispatch DISPATCH_E2E_WEB_DIST=$T/b-$commit/web \
    bun e2e/harness-up.ts > "$OUT/$name.env" 2> "$OUT/$name-harness.txt" & local up=$!
  for _ in $(seq 1 240); do grep -q REUSE_SERVERS "$OUT/$name.env" && break; kill -0 $up 2>/dev/null || break; sleep 1; done
  grep -q REUSE_SERVERS "$OUT/$name.env" || { say "FAIL: no server of $commit"; tail -20 "$OUT/$name-harness.txt" | cut -c1-500; return 1; }
  ( . "$OUT/$name.env"; export DATABASE_URL=$DB TLINKS_STAGE=$name TLINKS_OUT=$OUT TLINKS_SERVER_LOG=$log/dispatch-server.log
    bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --output="$OUT/pw-$name" e2e/tlinks-scratch.e2e.ts > "$OUT/$name.txt" 2>&1 )
  say "stage $name: playwright exit $?"
  kill -HUP $up; wait $up
  cat "$OUT/steps.log" 2>/dev/null; : > "$OUT/steps.log"
  echo "-- results of $name"; grep -E "^ +(✓|✘|-|ok|x) |^ +[0-9]+ (passed|failed|skipped|flaky|did not run)" "$OUT/$name.txt" | cut -c1-220
  echo "-- failures of $name"; grep -v '^{"time"' "$OUT/$name.txt" | sed -n '/^  1) /,$p' | grep -E "^  [0-9]+\) |^ +Error: |^ +(Locator|Expected|Received|Timeout)|^ +> +[0-9]+ \|" | cut -c1-260
  grep -qE "^ +[0-9]+ passed|^  1\) " "$OUT/$name.txt" || tail -40 "$OUT/$name.txt" | cut -c1-400
  for d in "$OUT/pw-$name"/*/; do last=$(ls "$d"test-failed-*.png 2>/dev/null | tail -1); [ -n "$last" ] && cp "$last" "$OUT/fail-$name-$(basename "$d" | grep -oE -- '-[0-9a-f]{5}-' | tr -d - | head -1).png"; done
  echo "-- server lines of $name above INFO"; grep -E '"severity":"(WARNING|ERROR)"' "$log/dispatch-server.log" | sed -E 's/"time":"[^"]*",//' | cut -c1-420 | sort | uniq -c | sort -rn | head -4
}
case " $STAGES " in *" release1 "*) stage release1 "$RELEASE_ONE";; esac
migrate "$SERVED"
stage after "$SERVED"
for shot in "$OUT"/*.jpg "$OUT"/*.png; do [ -f "$shot" ] && echo "SHOT $(basename "$shot") $(base64 -w0 "$shot")"; done
psql "$ADMIN" -qAtc "drop database $NAME with (force)"; say "end"
