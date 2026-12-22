#!/usr/bin/env bash
# A stale registration does not stop an old reader, so its graph must outlive its registry row.
# This proof resets only an explicitly supplied disposable loopback database.
# See docs/dispatch-historical-search-two-builds.md for inputs and opt-in negative controls.
set -euo pipefail
# The agent bearer passes through printf's arguments, which an inherited xtrace would print.
set +x

root=$(cd "$(dirname "$0")/../.." && pwd)
started=$SECONDS
check=setup

begin() {
  check=$1
  echo "== $check"
}
note() { echo "   $*"; }
pass() { echo "ok $check"; }
fail() {
  echo "FAIL $check: $*" >&2
  exit 1
}
evidence=''
timeout_hook=''
# shellcheck source-path=SCRIPTDIR source=lib/two-builds.sh
. "$root/scripts/e2e/lib/two-builds.sh"

base_port=${HISTORICAL_TWO_BUILDS_BASE_PORT:-}
head_port=${HISTORICAL_TWO_BUILDS_HEAD_PORT:-}
envoy_port=${HISTORICAL_TWO_BUILDS_ENVOY_PORT:-}
control=${HISTORICAL_TWO_BUILDS_CONTROL:-}
call_seconds=30
two_builds_setup 'dispatch historical search two builds e2e' "$@"

# psql_env reads the DSN through the variable's name, so no line here carries the password.
sql() { psql_env database_url -X -q -v ON_ERROR_STOP=1 "$@"; }
scalar() { sql -tA "$@"; }
database_now() {
  scalar -c "select to_char(clock_timestamp() at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"')"
}

# The registry counts a process live for processes.LiveWindow, 15 s, after its last heartbeat.
live_window="interval '15 seconds'"

historical_prerequisites() {
  local base_file
  command -v sha256sum >/dev/null || fail "sha256sum is not on PATH"
  case "$control" in
    '' | graph-dropped | graph-reindexed | graph-recreated | head-without-reader-change) ;;
    *) fail "HISTORICAL_TWO_BUILDS_CONTROL '$control' is none of graph-dropped, graph-reindexed, graph-recreated and head-without-reader-change" ;;
  esac
  head_sha=$(git -C "$root" rev-parse --verify 'HEAD^{commit}') || fail "this checkout has no HEAD commit"
  [ -z "$(git -C "$root" status --porcelain --untracked-files=no)" ] ||
    fail "this checkout has uncommitted changes, so a build stamped $head_sha would not be that commit's"
  [ -z "$(git -C "$root" ls-files --others --exclude-standard -- packages/envoy)" ] ||
    fail "packages/envoy holds untracked files, which the head build would compile beside $head_sha"
  git -C "$root" merge-base --is-ancestor "$base_sha" "$head_sha" ||
    fail "--base-commit $base_sha is not an ancestor of this checkout's HEAD $head_sha"
  base_file=$(git -C "$root" show "$base_sha:packages/envoy/cmd/dispatch/build.go" 2>/dev/null) || base_file=''
  grep -q '^var buildCommit string' <<<"$base_file" ||
    fail "the base build at $base_sha has no main.buildCommit, so neither its /healthz nor its registry row can name its commit"
  base_file=$(git -C "$root" show "$base_sha:packages/envoy/cmd/dispatch/embedder.go" 2>/dev/null) || base_file=''
  grep -q DISPATCH_DEV_EMBEDDER <<<"$base_file" ||
    fail "the base build at $base_sha has no dev embedder (DISPATCH_DEV_EMBEDDER), so it cannot search by meaning here"
  head_source=$head_sha
  [ "$control" != head-without-reader-change ] || head_source=$base_sha
  [ -z "$control" ] || note "negative control $control: this run must fail (the document names the line it fails with)"
  # A head that lists embeddings_cosine among its retired indexes drops that graph once it serves
  # (packages/envoy/internal/dispatch/store/retired_indexes.go), so this proof's graph checks could
  # never pass there: it proves a pair of builds from before the retirement.
  local retired
  retired=$(git -C "$root" show "$head_source:packages/envoy/internal/dispatch/store/retired_indexes.go" 2>/dev/null) || retired=''
  if grep -q 'name: *"embeddings_cosine"' <<<"$retired"; then
    fail "the head $head_source retires embeddings_cosine (packages/envoy/internal/dispatch/store/retired_indexes.go) and drops the graph this proof checks once it serves; run the proof in a checkout of a commit before the retirement, such as the reader release's merge 91611d77"
  fi
}

# Keeping each response separates a bad HTTP answer from a bad persisted search record.
answer_count=0
answer_status=''
answer_file=''
fetch() {
  answer_count=$((answer_count + 1))
  answer_file=$(printf '%s/answers/%04d-%s.json' "$work" "$answer_count" "${2//,/-}")
  printf '%s\n' "$1" >"$answer_file.url"
  answer_status=$(printf 'Authorization: Bearer %s' "$agent_token" | curl -sS -o "$answer_file" \
    -D "$answer_file.headers" -w '%{http_code}' --max-time "$call_seconds" -H @- "$1") || answer_status=000
  printf '%s\n' "$answer_status" >"$answer_file.status"
}

# The head-without-reader-change control runs the base source twice, under distinct instances.
base_instance=''
identify() {
  local name=$1 url=$2 commit=$3 served instance
  fetch "$url/healthz" "$name-healthz"
  [ "$answer_status" = 200 ] || fail "the $name build's /healthz answered $answer_status: $(cat "$answer_file")"
  served=$(json_field commit <"$answer_file") || fail "the $name build's /healthz names no commit: $(cat "$answer_file")"
  [ "$served" = "$commit" ] || fail "the $name build serves commit $served on /healthz, not $commit"
  instance=$(scalar -c "select instance from server_processes
    where commit = '$commit' and instance::text <> '$base_instance' and embedder_identity = 'dev:hashed-words-v1'
      and heartbeat_at > clock_timestamp() - $live_window")
  [[ "$instance" =~ ^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$ ]] ||
    fail "the registry holds no one live row of the $name build's commit $commit with the dev embedder: [$instance]"
  printf -v "${name}_instance" '%s' "$instance"
  echo "${name}_instance=$instance" >>"$work/identities.txt"
  note "the $name build serves commit $commit on $url as registry instance $instance"
}

# Exact scans can answer this tiny corpus even after a graph drop or replacement.
graph_first=''
graph_check() {
  local graph
  graph=$(scalar -F ' | ' -c "
    select i.indexrelid, pg_relation_filenode(i.indexrelid), i.indisvalid, i.indisready, i.indislive,
           am.amname, pg_get_indexdef(i.indexrelid)
      from pg_index i
      join pg_class c on c.oid = i.indexrelid
      join pg_am am on am.oid = c.relam
     where i.indexrelid = to_regclass('public.embeddings_cosine')") ||
    fail "could not read embeddings_cosine from the catalog"
  echo "$check $graph" >>"$work/graph.txt"
  [[ "$graph" == *' | t | t | t | hnsw | '*'USING hnsw (embedding vector_cosine_ops) WHERE (embedding IS NOT NULL)' ]] ||
    fail "embeddings_cosine is not a valid, ready and live HNSW cosine graph of every non-null vector: [$graph]"
  [ -n "$graph_first" ] || graph_first=$graph
  [ "$graph" = "$graph_first" ] ||
    fail "embeddings_cosine is not the index it was at its first reading: [$graph], first [$graph_first]"
  note "embeddings_cosine is the index of its first reading, valid, ready and live: $graph"
}

# Coverage can precede the tick that creates windows, so require vectors for the seeded owners too.
coverage_reading=''
owners_lacking=''
owners_embedded() {
  local body
  body=$(printf 'Authorization: Bearer %s' "$agent_token" | curl -sS --max-time "$call_seconds" -H @- \
    "$base_url/api/v1/search/coverage") || return 1
  # shellcheck disable=SC2016 # the JavaScript below is bun's, not this shell's
  coverage_reading=$(printf '%s' "$body" | bun -e 'let data = ""; process.stdin.on("data", (chunk) => { data += chunk; }); process.stdin.on("end", () => { const report = JSON.parse(data); console.log(`lacking=${report.total.lacking} failed=${report.total.failed} items=${report.total.items}`); });') || return 1
  owners_lacking=$(scalar -v lexical_key="$lexical_key" -v meaning_key="$meaning_key" \
    -v lexical_comment="$lexical_comment" -v meaning_comment="$meaning_comment" \
    -v meaning_ask="$meaning_ask" -v meaning_message="$meaning_message" <<'SQL'
with embedded as (
  select e.kind, split_part(e.id, '#', 1) as owner from embeddings e
   where e.embedding is not null and e.embedded_hash = e.content_hash
     and e.model = 'dev:hashed-words-v1' and not e.dead
), spec as (
  select e.owner, a.issue_key from embedded e join artifacts a on a.id::text = e.owner
   where e.kind = 'document_block'
), wanted (what, found) as (values
  ('the lexical issue', exists (select from embedded where kind = 'issue' and owner = :'lexical_key')),
  ('the meaning-only issue', exists (select from embedded where kind = 'issue' and owner = :'meaning_key')),
  ('the lexical spec', exists (select from spec where issue_key = :'lexical_key')),
  ('the meaning-only spec', exists (select from spec where issue_key = :'meaning_key')),
  ('the lexical comment', exists (select from embedded where kind = 'comment_block' and owner = 'comment/' || :'lexical_comment')),
  ('the meaning-only comment', exists (select from embedded where kind = 'comment_block' and owner = 'comment/' || :'meaning_comment')),
  ('the meaning-only ask', exists (select from embedded where kind = 'ask_part' and owner = 'ask/' || :'meaning_ask')),
  ('the meaning-only message', exists (select from embedded where kind = 'message_block' and owner = 'message/' || :'meaning_message'))
)
select coalesce(string_agg(what, ', '), '') from wanted where not found
SQL
  ) || return 1
  [[ "$coverage_reading" == 'lacking=0 failed=0 '* ]] && [ -z "$owners_lacking" ]
}
report_embedding() { note "the last coverage reading: ${coverage_reading:-none taken}; owners lacking a current vector: ${owners_lacking:-none read}"; }

cut_reached() {
  fetch "$base_url/api/v1/search/results?q=quasar%20drift&keywords_only=true&as_of=$cut" fill-reach
  [ "$answer_status" = 200 ]
}
report_fill() { note "the last search at the cut answered $answer_status: $(cat "$answer_file" 2>/dev/null)"; }

# A search of the present reads the search engine, which indexes a new comment after its write.
late_comment=''
present_finds_late() {
  fetch "$head_url/api/v1/search/results?q=quasar%20drift&kind=comment&keywords_only=true&limit=50" present
  [ "$answer_status" = 200 ] || return 1
  # shellcheck disable=SC2016 # the JavaScript below is bun's, not this shell's
  bun -e 'const answer = JSON.parse(require("fs").readFileSync(process.argv[1], "utf8")); if (!answer.results.some((result) => result.id === process.argv[2])) process.exit(1);' \
    "$answer_file" "$late_comment"
}
report_present() { note "the last search of the present answered $answer_status: $(cat "$answer_file" 2>/dev/null)"; }

# shellcheck disable=SC2016 # the JavaScript below is bun's, not this shell's
answer_judge='
const fs = require("fs");
const [file, mode, kinds, lexical, meaning, cut] = process.argv.slice(1);
const answer = JSON.parse(fs.readFileSync(file, "utf8"));
const headers = fs.readFileSync(`${file}.headers`, "utf8");
const refuse = (why) => { console.error(why); process.exit(1); };
const micros = (time) => time.replace(/(?:\.(\d+))?Z$/, (_, fraction) => `.${(fraction ?? "").padEnd(6, "0")}Z`);
const servedAt = headers.match(/^dispatch-as-of:[ \t]*(\S+)/im)?.[1];
if (!servedAt || micros(servedAt) !== micros(cut)) refuse(`it answered at ${servedAt ?? "no cut"} (Dispatch-As-Of), not at the cut ${cut}`);
if (answer.degraded) refuse(`it answered degraded: ${answer.degraded}`);
if (!/^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$/.test(answer.search_id ?? "")) refuse("it carries no search_id");
const asked = kinds === "all" ? ["issue", "document", "comment", "ask", "message"] : kinds.split(",");
const byMeaning = { base: asked, head: ["issue", "ask", "message"], keyword: [] }[mode];
const want = [];
for (const kind of asked) {
  if (["issue", "document", "comment"].includes(kind)) want.push(`${kind} ${lexical}`);
  if (byMeaning.includes(kind)) want.push(`${kind} ${meaning}`);
}
const got = answer.results.map((result) => `${result.kind} ${result.owner?.key ?? "-"}`);
const sorted = (rows) => JSON.stringify([...rows].sort());
if (sorted(got) !== sorted(want)) refuse(`it answered [${got.join("; ")}], want [${want.join("; ")}]`);
if (answer.total !== got.length || answer.reachable !== got.length) refuse(`it answered total ${answer.total} and reachable ${answer.reachable} for ${got.length} rows`);
const windowed = answer.results.filter((result) => mode !== "base" && ["document", "comment"].includes(result.kind) && (result.block_id || /#b-/.test(result.href ?? "")));
if (windowed.length) refuse(`it names a block of a meaning window on [${windowed.map((result) => `${result.kind} ${result.id} ${result.block_id ?? result.href}`).join("; ")}]`);
console.log(`[${got.join("; ")}] total ${answer.total}, search ${answer.search_id}`);
'

# shellcheck disable=SC2016 # the JavaScript below is bun's, not this shell's
record_judge='
const fs = require("fs");
const [file, statement, keywordsOnly, cut] = process.argv.slice(1);
const record = JSON.parse(fs.readFileSync(file, "utf8"));
const refuse = (why) => { console.error(why); process.exit(1); };
const micros = (time) => time.replace(/(?:\.(\d+))?Z$/, (_, fraction) => `.${(fraction ?? "").padEnd(6, "0")}Z`);
if (record.source !== "/api/v1/search/results" || record.status !== "ok" || record.http_status !== 200) refuse(`it records source ${record.source}, status ${record.status}, http_status ${record.http_status}`);
if (!record.filters?.as_of || micros(record.filters.as_of) !== micros(cut)) refuse(`it records the cut ${record.filters?.as_of}, not ${cut}`);
if (record.keywords_only !== (keywordsOnly === "true")) refuse(`it records keywords_only ${record.keywords_only}, and the request sent ${keywordsOnly}`);
if (record.fallback_reason !== null || record.broadened) refuse(`it records fallback ${record.fallback_reason} and broadened ${record.broadened}`);
const steps = record.steps.map((step) => step.name);
const embedded = steps.includes("embed");
if (statement === "keyword") {
  if (record.shape !== "keyword" || embedded || record.embed_us !== null || record.embedder !== null || record.text_version !== null) refuse(`it records shape ${record.shape}, steps ${steps}, embed_us ${record.embed_us}, embedder ${record.embedder}: an embedding or a meaning statement`);
} else if (!record.shape.startsWith("meaning-as-of") || !embedded || record.embed_us === null || record.embedder !== "dev:hashed-words-v1") {
  refuse(`it records shape ${record.shape}, steps ${steps}, embed_us ${record.embed_us}, embedder ${record.embedder}: no meaning statement at the cut`);
}
console.log(`record: shape ${record.shape}, steps ${steps.join(",")}, embed_us ${record.embed_us}, embedder ${record.embedder}`);
'

# Search records are stored after the HTTP response, so their reads need a bounded wait.
record_file=''
record_ready() {
  scalar -c "select row_to_json(r) from search_records r where r.id = '$1'" >"$record_file" && [ -s "$record_file" ]
}

search_case() {
  local build=$1 mode=$2 kinds=$3 keywords_only=${4:-false} url=$base_url query='' kind statement=meaning id judged
  local -a requested_kinds
  [ "$build" = base ] || url=$head_url
  if [ "$kinds" != all ]; then
    IFS=, read -r -a requested_kinds <<<"$kinds"
    for kind in "${requested_kinds[@]}"; do query="$query&kind=$kind"; done
  fi
  fetch "$url/api/v1/search/results?q=quasar%20drift&limit=50$query&keywords_only=$keywords_only&as_of=$cut" \
    "$check-$build-$mode-$kinds-$keywords_only"
  [ "$answer_status" = 200 ] || fail "the $build build answered $answer_status to $(cat "$answer_file.url"): $(cat "$answer_file")"
  judged=$(bun -e "$answer_judge" "$answer_file" "$mode" "$kinds" "$lexical_key" "$meaning_key" "$cut") ||
    fail "the $build build's answer to $(cat "$answer_file.url") is not the $mode answer (above; kept in $answer_file)"
  note "$build $kinds keywords_only=$keywords_only: $judged"
  if [ "$keywords_only" = true ] || { [ "$build" = head ] && [ "$kinds" != all ]; }; then statement=keyword; fi
  id=$(json_field search_id <"$answer_file")
  record_file=$work/records/$id.json
  until_true 40 "the record of search $id" record_ready "$id"
  judged=$(bun -e "$record_judge" "$record_file" "$statement" "$keywords_only" "$cut") ||
    fail "the record of the $build build's search $id does not hold the $statement statement (above; kept in $record_file)"
  note "  $judged"
}

base_first=''
base_reads() {
  search_case base base document,comment
  if [ -z "$base_first" ]; then
    base_first=$answer_file
    return 0
  fi
  # shellcheck disable=SC2016 # the JavaScript below is bun's, not this shell's
  bun -e 'const fs = require("fs"); const [first, now] = process.argv.slice(1).map((file) => JSON.parse(fs.readFileSync(file, "utf8"))); const kept = (answer) => JSON.stringify([answer.results, answer.total, answer.reachable, answer.filters, answer.query]); if (kept(first) !== kept(now)) { console.error("the answer differs from the first"); process.exit(1); }' \
    "$base_first" "$answer_file" || fail "the base build's answer $answer_file is not its first answer $base_first"
}

head_reads() {
  local kinds plain
  for kinds in document comment document,comment; do
    search_case head head "$kinds"
    plain=$answer_file
    search_case head keyword "$kinds" true
    # shellcheck disable=SC2016 # the JavaScript below is bun's, not this shell's
    bun -e 'const fs = require("fs"); const [plain, keywords] = process.argv.slice(1).map((file) => JSON.parse(fs.readFileSync(file, "utf8"))); const kept = (answer) => JSON.stringify([answer.results, answer.total, answer.reachable]); if (kept(plain) !== kept(keywords)) { console.error("the answers differ"); process.exit(1); }' \
      "$plain" "$answer_file" || fail "the head build's search for $kinds at the cut ($plain) does not answer what its keywords_only control answers ($answer_file)"
  done
  search_case head head all
  search_case head keyword all true
}

registry_state() {
  scalar -c "select coalesce((select case when heartbeat_at > clock_timestamp() - $live_window then 'live' else 'stale' end
    from server_processes where instance = '$base_instance'), 'pruned')"
}

# Bracketing a successful request with registry reads proves it served in the requested state.
serve_until_registry() {
  local want=$1 limit=$2 began=$SECONDS before after
  while :; do
    before=$(registry_state)
    base_reads
    graph_check
    after=$(registry_state)
    echo "$check $(database_now) before=$before after=$after" >>"$work/registry.txt"
    if [ "$before" = "$want" ] && [ "$after" = "$want" ]; then
      note "the base build answered while the registry read its row as $want before and after"
      return 0
    fi
    ((SECONDS - began < limit)) || fail "the registry did not read the base build's row as $want within ${limit}s: it reads $after"
    sleep 5
  done
}

base_registered() { [ "$(registry_state)" = live ]; }

begin prerequisites
two_builds_prerequisites \
  "--base-commit is required: it names the commit of the earlier build, one whose search at a past time still finds documents and comments by meaning" \
  historical_prerequisites
pass

begin build
# The shared build stamps each binary with the commit it is built from, which this proof reads back
# from /healthz and from each build's registry row; the head is head_source's, this checkout's HEAD
# or, for the head-without-reader-change control, the base commit's tree again.
two_builds_build dispatch-historical-search-two-builds "$head_source"
mkdir -p "$work/answers" "$work/records"
{
  echo "base_commit=$base_sha"
  echo "checkout_head=$head_sha"
  echo "head_build_source=$head_source"
} >"$work/identities.txt"
while IFS= read -r line; do note "$line"; done <"$work/identities.txt"
sha256sum "$work/bin/dispatch-base" "$work/bin/dispatch-head" | tee -a "$work/identities.txt"
go version -m "$work/bin/dispatch-base" >"$work/build-base.txt"
go version -m "$work/bin/dispatch-head" >"$work/build-head.txt"
pass

begin reset-database
two_builds_reset_database
pass

begin fake-envoy
two_builds_fake_envoy
pass

begin identity
two_builds_identity
pass

begin base-build
start_server base "$work/bin/dispatch-base" "$base_port" DISPATCH_DEV_EMBEDDER=1
await_start base "$base_pid" 120 "the base build to answer /healthz" \
  curl -fsS --max-time 2 "$base_url/healthz"
identify base "$base_url" "$base_sha"
graph_check
pass

begin seed
target_url=$base_url
actor='"actor":{"kind":"session","id":"historical-proof"}'
owner=historical-owner@example.com
sign_in "$owner" || fail "the base build did not sign $owner in"
call POST /api/v1/projects "{\"key\":\"HIST\",\"name\":\"Historical search\",\"default_assignee\":\"$owner\",$actor}" >/dev/null ||
  fail "the base build refused the project HIST"
# One shared word clears the dev cosine floor but not the keyword query's two-word AND.
lexical_key=$(call POST /api/v1/issues "{\"project\":\"HIST\",\"title\":\"Quasar drift\",\"spec\":\"Quasar drift.\",$actor}" |
  json_field key) || fail "the base build refused the lexical issue"
meaning_key=$(call POST /api/v1/issues "{\"project\":\"HIST\",\"title\":\"Quasar\",\"spec\":\"Quasar.\",$actor}" |
  json_field key) || fail "the base build refused the meaning-only issue"
lexical_comment=$(call POST "/api/v1/issues/$lexical_key/comments" "{\"body\":\"Quasar drift.\",$actor}" |
  json_field id) || fail "the base build refused the lexical comment"
meaning_comment=$(call POST "/api/v1/issues/$meaning_key/comments" "{\"body\":\"Quasar.\",$actor}" |
  json_field id) || fail "the base build refused the meaning-only comment"
meaning_ask=$(call POST "/api/v1/issues/$meaning_key/asks" "{\"question\":\"Quasar?\",$actor}" |
  json_field id) || fail "the base build refused the meaning-only ask"
meaning_message=$(call POST "/api/v1/issues/$meaning_key/messages" "{\"body\":\"Quasar.\",$actor}" |
  json_field id) || fail "the base build refused the meaning-only message"
note "lexical issue, spec and comment on $lexical_key; meaning-only issue, spec, comment, ask and message on $meaning_key"
timeout_hook=report_embedding
until_true 180 "every seeded owner to carry a current vector of the dev embedder" owners_embedded
timeout_hook=''
note "coverage: $coverage_reading"
cut=$(database_now)
echo "$cut" >"$work/cut.txt"
timeout_hook=report_fill
until_true 180 "the keyword table's fill to reach the cut $cut" cut_reached
timeout_hook=''
note "every search below is at the cut $cut, taken once every seeded owner carried its vector"
pass

begin before-head
search_case base keyword document,comment true
base_reads
search_case base base all
graph_check
pass

begin head-build
start_server head "$work/bin/dispatch-head" "$head_port" DISPATCH_DEV_EMBEDDER=1
await_start head "$head_pid" 120 "the head build to answer /healthz" \
  curl -fsS --max-time 2 "$head_url/healthz"
kill -0 "$base_pid" 2>/dev/null || fail "the base build exited when the head build started"
identify head "$head_url" "$head_source"
case "$control" in
  graph-dropped)
    sql -c 'drop index concurrently public.embeddings_cosine'
    note "control graph-dropped: dropped embeddings_cosine"
    ;;
  graph-reindexed)
    sql -c 'reindex index public.embeddings_cosine'
    note "control graph-reindexed: rebuilt embeddings_cosine in place"
    ;;
  graph-recreated)
    sql -c 'drop index concurrently public.embeddings_cosine' \
      -c 'create index concurrently embeddings_cosine on public.embeddings using hnsw (embedding vector_cosine_ops) where embedding is not null'
    note "control graph-recreated: dropped embeddings_cosine and created it again from its own definition"
    ;;
esac
base_reads
head_reads
graph_check
pass

begin historical-cut
target_url=$head_url
late_comment=$(call POST "/api/v1/issues/$lexical_key/comments" "{\"body\":\"Quasar drift.\",$actor}" |
  json_field id) || fail "the head build refused the comment written after the cut"
timeout_hook=report_present
until_true 60 "the head build's search of the present to find the comment $late_comment written after the cut" present_finds_late
timeout_hook=''
note "the present finds the comment $late_comment written after the cut"
base_reads
head_reads
graph_check
pass

begin base-idle
note "the base build takes no request for 30 seconds"
sleep 30
base_reads
head_reads
graph_check
pass

begin lapsed-registration
# Only this instance's registry writes are suppressed; its request pool remains untouched.
sql -v instance="$base_instance" >>"$work/registry-fixture.txt" <<'SQL'
create function historical_proof_hold_registration() returns trigger language plpgsql as $$
begin
  if tg_op = 'INSERT' then return null; end if;
  if new.heartbeat_at > old.heartbeat_at then return null; end if;
  return new;
end
$$;
create trigger historical_proof_hold_registration before insert or update on server_processes
  for each row when (new.instance = :'instance'::uuid) execute function historical_proof_hold_registration();
SQL
note "fixture: the base instance $base_instance's heartbeats and re-admissions write nothing"
serve_until_registry stale 90
head_reads
[ "$(registry_state)" = stale ] || fail "the registry no longer reads the base build's row as lapsed: $(registry_state)"
graph_check
pass

begin pruned-registration
sql -c "update server_processes set heartbeat_at = clock_timestamp() - interval '11 minutes' where instance = '$base_instance'" \
  >>"$work/registry-fixture.txt"
note "fixture: the base row's heartbeat moved 11 minutes back, past the prune age of 10; the servers' own prune deletes it"
serve_until_registry pruned 180
# Leave time for a post-prune heartbeat before proving the row is still absent.
sleep 6
base_reads
head_reads
[ "$(registry_state)" = pruned ] || fail "the base build's row came back while the fixture held: $(registry_state)"
graph_check
pass

begin release-fixture
sql -c 'drop trigger historical_proof_hold_registration on server_processes' \
  -c 'drop function historical_proof_hold_registration()' >>"$work/registry-fixture.txt"
until_true 30 "the base build to return to the registry once the fixture is gone" base_registered
note "the base instance $base_instance is live in the registry again"
pass
run_end
