#!/usr/bin/env bash
# The all-kind graph goes in the release after the one that stops reading it, and only once every
# process of an earlier reader has ended: a registry row that lapsed or was pruned is no proof.
# This proof resets only an explicitly supplied disposable loopback database.
# See docs/dispatch-cosine-retirement-two-releases.md for inputs and opt-in negative controls.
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
# lib/rig.sh reads evidence and timeout_hook.
# shellcheck disable=SC2034
evidence=''
# shellcheck disable=SC2034
timeout_hook=''
# shellcheck source-path=SCRIPTDIR source=lib/two-builds.sh
. "$root/scripts/e2e/lib/two-builds.sh"

# The defaults sit below 16000, the first ephemeral port of a gVisor pod (16000-65535, against Linux's
# 32768-60999): there a client socket of the proof's own psql and curl calls takes a port in the 19000s
# often enough that a server's bind failed with "address already in use".
base_port=${RETIREMENT_TWO_RELEASES_BASE_PORT:-15111}
head_port=${RETIREMENT_TWO_RELEASES_HEAD_PORT:-15113}
envoy_port=${RETIREMENT_TWO_RELEASES_ENVOY_PORT:-15114}
reader_port=${RETIREMENT_TWO_RELEASES_READER_PORT:-15112}
reader_commit=${RETIREMENT_TWO_RELEASES_READER_COMMIT:-}
control=${RETIREMENT_TWO_RELEASES_CONTROL:-}
call_seconds=30
two_builds_setup 'dispatch cosine retirement two releases e2e' "$@"

# The harness stops the base, the head and the fake Envoy; this proof also starts the reader
# release and a maintenance session, which its teardown stops first through the harness's
# cleanup_hook, before the harness stops the rest.
reader_pid=''
maintenance_pid=''
cleanup_hook=retirement_cleanup
retirement_cleanup() {
  stop_pid "$maintenance_pid"
  stop_pid "$reader_pid"
}

# psql_env reads the DSN through the variable's name, so no line here carries the password.
sql() { psql_env database_url -X -q -v ON_ERROR_STOP=1 "$@"; }
scalar() { sql -tA "$@"; }
database_now() {
  scalar -c "select to_char(clock_timestamp() at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"')"
}

# The registry counts a process live for processes.LiveWindow, 15 s, after its last heartbeat.
live_window="interval '15 seconds'"
# The graph's definition, as pg_get_indexdef writes it with the index's own name.
graph_definition="CREATE INDEX %I ON public.embeddings USING hnsw (embedding vector_cosine_ops) WHERE (embedding IS NOT NULL)"
# identify sets base_instance, reader_instance and head_instance through printf -v.
base_instance=''

retirement_prerequisites() {
  command -v sha256sum >/dev/null || fail "sha256sum is not on PATH"
  case "$control" in
    '' | retire-while-earlier-serves | rollback-without-rebuild | rollback-if-not-exists | obsolete-graph-left) ;;
    *) fail "RETIREMENT_TWO_RELEASES_CONTROL '$control' is none of retire-while-earlier-serves, rollback-without-rebuild, rollback-if-not-exists and obsolete-graph-left" ;;
  esac
  [ -n "$reader_commit" ] ||
    fail "RETIREMENT_TWO_RELEASES_READER_COMMIT is required: it names the reader release, whose search at a past time no longer reads embeddings_cosine and which keeps it"
  head_sha=$(git -C "$root" rev-parse --verify 'HEAD^{commit}') || fail "this checkout has no HEAD commit"
  reader_sha=$(git -C "$root" rev-parse --verify "$reader_commit^{commit}") ||
    fail "RETIREMENT_TWO_RELEASES_READER_COMMIT $reader_commit names no commit of this checkout"
  [ -z "$(git -C "$root" status --porcelain --untracked-files=no)" ] ||
    fail "this checkout has uncommitted changes, so a build stamped $head_sha would not be that commit's"
  [ -z "$(git -C "$root" ls-files --others --exclude-standard -- packages/envoy)" ] ||
    fail "packages/envoy holds untracked files, which the head build would compile beside $head_sha"
  git -C "$root" merge-base --is-ancestor "$base_sha" "$reader_sha" ||
    fail "--base-commit $base_sha is not an ancestor of the reader release $reader_sha"
  git -C "$root" merge-base --is-ancestor "$reader_sha" "$head_sha" ||
    fail "the reader release $reader_sha is not an ancestor of this checkout's HEAD $head_sha"
  git -C "$root" cat-file -e "$head_sha:packages/envoy/internal/dispatch/store/retired_indexes.go" 2>/dev/null ||
    fail "the head $head_sha retires no index (no store/retired_indexes.go)"
  ! git -C "$root" cat-file -e "$reader_sha:packages/envoy/internal/dispatch/store/retired_indexes.go" 2>/dev/null ||
    fail "the reader release $reader_sha already retires indexes, so it is not the release before the retirement"
  grep -q DISPATCH_DEV_EMBEDDER <<<"$(git -C "$root" show "$base_sha:packages/envoy/cmd/dispatch/embedder.go" 2>/dev/null)" ||
    fail "the base build at $base_sha has no dev embedder (DISPATCH_DEV_EMBEDDER), so it cannot search by meaning here"
  [ "$reader_port" != "$base_port" ] && [ "$reader_port" != "$head_port" ] && [ "$reader_port" != "$envoy_port" ] ||
    fail "the reader port $reader_port is one of the other three"
  ! port_answers "$reader_port" || fail "something already listens on the reader port 127.0.0.1:$reader_port"
  [ -z "$control" ] || note "negative control $control: this run must fail (the document names the line it fails with)"
}

# The shared build stamps the base and the head with their commits, which /healthz and the registry
# row name back; the reader release, the third build, is built here from its own tree the same way.
retirement_build() {
  local name line
  two_builds_build dispatch-cosine-retirement-two-releases "$head_sha"
  mkdir -p "$work/reader" "$work/answers"
  git -C "$root" archive "$reader_sha" | tar -x -C "$work/reader" || fail "could not take the tree of $reader_sha"
  go -C "$work/reader/packages/envoy" build -ldflags "-X main.buildCommit=$reader_sha" \
    -o "$work/bin/dispatch-reader" ./cmd/dispatch >"$work/logs/build-reader.log" 2>&1 ||
    fail "the reader build failed; see $work/logs/build-reader.log"
  {
    echo "base_commit=$base_sha"
    echo "reader_commit=$reader_sha"
    echo "head_commit=$head_sha"
  } >"$work/identities.txt"
  while IFS= read -r line; do note "$line"; done <"$work/identities.txt"
  for name in base reader head; do
    go version -m "$work/bin/dispatch-$name" >"$work/build-$name.txt"
  done
  sha256sum "$work/bin/dispatch-base" "$work/bin/dispatch-reader" "$work/bin/dispatch-head" | tee -a "$work/identities.txt"
}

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

identify() {
  local name=$1 url=$2 commit=$3 served instance
  fetch "$url/healthz" "$name-healthz"
  [ "$answer_status" = 200 ] || fail "the $name build's /healthz answered $answer_status: $(cat "$answer_file")"
  served=$(json_field commit <"$answer_file") || fail "the $name build's /healthz names no commit: $(cat "$answer_file")"
  [ "$served" = "$commit" ] || fail "the $name build serves commit $served on /healthz, not $commit"
  instance=$(scalar -c "select instance from server_processes
    where commit = '$commit' and embedder_identity = 'dev:hashed-words-v1'
      and heartbeat_at > clock_timestamp() - $live_window")
  [[ "$instance" =~ ^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$ ]] ||
    fail "the registry holds no one live row of the $name build's commit $commit: [$instance]"
  printf -v "${name}_instance" '%s' "$instance"
  local pid_var=${name}_pid
  echo "${name}_instance=$instance ${name}_pid=${!pid_var}" >>"$work/identities.txt"
  note "the $name build serves commit $commit on $url as registry instance $instance, pid ${!pid_var}"
}

# The graph as the catalog holds it: identity, filenode, validity and definition.
graph_reading() {
  scalar -F ' | ' -c "select i.indexrelid, pg_relation_filenode(i.indexrelid), i.indisvalid, i.indisready, i.indislive,
    am.amname, pg_get_indexdef(i.indexrelid)
    from pg_index i join pg_class c on c.oid = i.indexrelid join pg_am am on am.oid = c.relam
    where i.indexrelid = to_regclass('public.embeddings_cosine')"
}
graph_first=''
graph_check() {
  local graph
  graph=$(graph_reading) || fail "could not read embeddings_cosine from the catalog"
  echo "$check $(database_now) $graph" >>"$work/graph.txt"
  [[ "$graph" == *' | t | t | t | hnsw | '*'USING hnsw (embedding vector_cosine_ops) WHERE (embedding IS NOT NULL)' ]] ||
    fail "embeddings_cosine is not a valid, ready and live HNSW cosine graph while an earlier reader may serve: [$graph]"
  [ -n "$graph_first" ] || graph_first=$graph
  [ "$graph" = "$graph_first" ] ||
    fail "embeddings_cosine is not the index it was at its first reading: [$graph], first [$graph_first]"
  note "embeddings_cosine is the index of its first reading, valid, ready and live"
}

# Every HNSW index of embeddings, and every index of the graph's definition, valid or not. psql
# interpolates :'definition' only in what it reads from its input, never in a -c command.
graphs_reading() {
  scalar -v definition="$graph_definition" <<'SQL'
select coalesce(string_agg(c.relname || ' ' || am.amname
    || case when i.indisvalid then ' valid' else ' not-valid' end
    || case when i.indisready then ' ready' else ' not-ready' end, ', ' order by c.relname), '')
  from pg_index i join pg_class c on c.oid = i.indexrelid join pg_am am on am.oid = c.relam
  where i.indrelid = 'public.embeddings'::regclass
    and (am.amname = 'hnsw' or pg_get_indexdef(i.indexrelid) = format(:'definition', c.relname))
SQL
}

# answer_rows FILE prints each result of a saved search answer as "kind key", one a line.
answer_rows() {
  # shellcheck disable=SC2016 # the JavaScript below is bun's, not this shell's
  bun -e 'const answer = JSON.parse(require("fs").readFileSync(process.argv[1], "utf8")); for (const r of answer.results ?? []) console.log(`${r.kind} ${r.owner?.key ?? "-"}`);' "$1"
}

# past_documents BUILD URL searches documents and comments at the cut, by meaning where the build
# still reads it, and requires what that build answers: the earlier reader finds the meaning-only
# document and comment, which only the graph serves; a later build finds the lexical rows alone.
past_documents() {
  local build=$1 url=$2 rows
  fetch "$url/api/v1/search/results?q=quasar%20drift&limit=50&kind=document&kind=comment&as_of=$cut" "$check-$build-past"
  [ "$answer_status" = 200 ] || fail "the $build build answered $answer_status to $(cat "$answer_file.url"): $(cat "$answer_file")"
  rows=$(answer_rows "$answer_file" | sort | tr '\n' ';')
  case "$build" in
    base) [ "$rows" = "comment $lexical_key;comment $meaning_key;document $lexical_key;document $meaning_key;" ] ||
      fail "the earlier reader's search at the cut answered [$rows]; want the lexical and the meaning-only document and comment" ;;
    *) [ "$rows" = "comment $lexical_key;document $lexical_key;" ] ||
      fail "the $build build's search at the cut answered [$rows]; want the lexical document and comment alone" ;;
  esac
  note "$build: past-time documents and comments [$rows]"
}

registry_state() {
  scalar -c "select coalesce((select case when heartbeat_at > clock_timestamp() - $live_window then 'live' else 'stale' end
    from server_processes where instance = '$base_instance'), 'pruned')"
}
serve_until_registry() {
  local want=$1 limit=$2 began=$SECONDS before after
  while :; do
    before=$(registry_state)
    past_documents base "$base_url"
    graph_check
    after=$(registry_state)
    echo "$check $(database_now) before=$before after=$after" >>"$work/registry.txt"
    if [ "$before" = "$want" ] && [ "$after" = "$want" ]; then
      note "the earlier reader answered by meaning while the registry read its row as $want before and after"
      return 0
    fi
    ((SECONDS - began < limit)) || fail "the registry did not read the earlier reader's row as $want within ${limit}s: it reads $after"
    sleep 5
  done
}
base_registered() { [ "$(registry_state)" = live ]; }

# terminate NAME stops the process of build NAME and records its exit: its pid, its registry
# instance, its commit and the status this shell's wait reads, the runtime's own record of its end.
terminate() {
  local name=$1 pid_var=${1}_pid instance_var=${1}_instance sha_var=${1}_sha status=0
  local pid=${!pid_var}
  kill -TERM "$pid" 2>/dev/null || fail "the $name build's process $pid is already gone, with no exit this run recorded"
  wait "$pid" || status=$?
  [ ! -e "/proc/$pid" ] || fail "the $name build's process $pid still exists after its exit"
  echo "$name pid=$pid instance=${!instance_var} commit=${!sha_var} exit_status=$status ended_at=$(database_now)" >>"$work/terminations.txt"
  note "the $name build's process $pid (instance ${!instance_var}) ended with status $status"
}

# require_terminated NAME holds the release gate: the build NAME's process has an exit record. A
# registry row that lapsed, was pruned, or a process that answers nothing is no such record.
require_terminated() {
  local name=$1 pid_var=${1}_pid instance_var=${1}_instance
  grep -q "^$name pid=${!pid_var} instance=${!instance_var} " "$work/terminations.txt" 2>/dev/null ||
    fail "the earlier reader pid ${!pid_var} (instance ${!instance_var}) has no termination record; its registry row reads $(registry_state)"
  ! kill -0 "${!pid_var}" 2>/dev/null || fail "the earlier reader pid ${!pid_var} still runs"
  note "the earlier reader pid ${!pid_var} (instance ${!instance_var}) has its exit record"
}

# The REINDEX CONCURRENTLY leftovers a failed rebuild leaves: _ccold (not valid, still taking
# writes) where it gives up after its swap behind a reader, _ccnew where it gives up before its
# build behind a writer. Each holder's transaction sits idle between its statements (psql's \!
# runs the sleep in the client), so it holds its lock and no snapshot, as a request's does.
make_leftovers() {
  local hold
  for hold in "select count(*) from embeddings" "lock table embeddings in row exclusive mode"; do
    sql -c 'begin' -c "$hold" -c '\! sleep 4' -c 'commit' >/dev/null &
    sleep 1
    if sql -c "set lock_timeout = '1s'" -c 'reindex index concurrently public.embeddings_cosine' >>"$work/leftovers.txt" 2>&1; then
      fail "the rebuild meant to fail behind \"$hold\" succeeded"
    fi
    wait $! || fail "the session holding \"$hold\" failed"
  done
  note "rebuilds cut short left: $(graphs_reading)"
}

# The maintenance session takes SHARE UPDATE EXCLUSIVE on embeddings and then sits idle in its
# transaction, the client sleeping, so it holds the lock and no snapshot. A vacuum holds none that a
# concurrent index build waits for either (PROC_IN_VACUUM). A session that held one, as a running
# `select pg_sleep(900)` does, would hold up every `create index concurrently` in the head's own
# migrations, whatever its table, since such a build waits for every older snapshot: main's
# 20261217112820_issues_rank_order did exactly that, and the head never answered /healthz.
maintenance_session() {
  {
    printf '%s\n' "set application_name = 'retirement-proof-maintenance';" 'begin;' \
      'lock table embeddings in share update exclusive mode;'
    sleep 900
    printf '%s\n' 'commit;'
  } | psql_env database_url -X -q -v ON_ERROR_STOP=1
}
maintenance_hold() {
  start_process maintenance maintenance_session
  until_true 30 "the maintenance session to hold SHARE UPDATE EXCLUSIVE on embeddings" maintenance_holds
}
maintenance_holds() {
  [ "$(scalar -c "select count(*) from pg_locks l join pg_stat_activity a on a.pid = l.pid
    where a.application_name = 'retirement-proof-maintenance' and l.granted and l.mode = 'ShareUpdateExclusiveLock'
      and l.relation = 'public.embeddings'::regclass")" = 1 ]
}
drop_waits() {
  [ "$(scalar -c "select count(*) from pg_stat_activity where datname = current_database()
    and query like 'drop index concurrently%embeddings_cosine%' and pid in (select pid from pg_locks where not granted)")" != 0 ]
}
# The head is this tree's server, which writes each line as one JSON object: dispatch_log_lines
# reads that form by its message.
head_logged() { [ -n "$(dispatch_log_lines "$work/logs/head.log" "$1")" ]; }

begin prerequisites
two_builds_prerequisites \
  "--base-commit is required: it names an earlier reader, whose search at a past time still finds documents and comments by meaning through embeddings_cosine" \
  retirement_prerequisites
pass

begin build
retirement_build
pass

begin reset-database
two_builds_reset_database
pass

begin fake-envoy
two_builds_fake_envoy
pass

two_builds_identity
reader_url=http://127.0.0.1:$reader_port

begin earlier-reader
start_server base "$work/bin/dispatch-base" "$base_port" DISPATCH_DEV_EMBEDDER=1
await_start base "$base_pid" 120 "the earlier reader to answer /healthz" curl -fsS --max-time 2 "$base_url/healthz"
identify base "$base_url" "$base_sha"
graph_check
pass

begin seed
target_url=$base_url
actor='"actor":{"kind":"session","id":"retirement-proof"}'
owner=retirement-owner@example.com
sign_in "$owner" || fail "the earlier reader did not sign $owner in"
call POST /api/v1/projects "{\"key\":\"RETR\",\"name\":\"Retirement\",\"default_assignee\":\"$owner\",$actor}" >/dev/null ||
  fail "the earlier reader refused the project RETR"
lexical_key=$(call POST /api/v1/issues "{\"project\":\"RETR\",\"title\":\"Quasar drift\",\"spec\":\"Quasar drift.\",$actor}" | json_field key) ||
  fail "the earlier reader refused the lexical issue"
meaning_key=$(call POST /api/v1/issues "{\"project\":\"RETR\",\"title\":\"Quasar\",\"spec\":\"Quasar.\",$actor}" | json_field key) ||
  fail "the earlier reader refused the meaning-only issue"
call POST "/api/v1/issues/$lexical_key/comments" "{\"body\":\"Quasar drift.\",$actor}" >/dev/null ||
  fail "the earlier reader refused the lexical comment"
call POST "/api/v1/issues/$meaning_key/comments" "{\"body\":\"Quasar.\",$actor}" >/dev/null ||
  fail "the earlier reader refused the meaning-only comment"
embedded_owners() {
  [ "$(scalar -c "select count(distinct split_part(id, '#', 1)) from embeddings
    where kind in ('document_block', 'comment_block') and embedding is not null and embedded_hash = content_hash and not dead")" -ge 4 ]
}
until_true 180 "the two documents and two comments to carry current vectors" embedded_owners
cut=$(database_now)
echo "$cut" >"$work/cut.txt"
cut_reached() {
  fetch "$base_url/api/v1/search/results?q=quasar%20drift&keywords_only=true&as_of=$cut" fill-reach
  [ "$answer_status" = 200 ]
}
until_true 180 "the keyword table's fill to reach the cut $cut" cut_reached
past_documents base "$base_url"
graph_check
pass

begin reader-release
start_server reader "$work/bin/dispatch-reader" "$reader_port" DISPATCH_DEV_EMBEDDER=1
await_start reader "$reader_pid" 120 "the reader release to answer /healthz" curl -fsS --max-time 2 "$reader_url/healthz"
identify reader "$reader_url" "$reader_sha"
kill -0 "$base_pid" 2>/dev/null || fail "the earlier reader exited when the reader release started"
past_documents base "$base_url"
past_documents reader "$reader_url"
graph_check
pass

begin earlier-reader-idle
note "the earlier reader takes no request for 30 seconds"
sleep 30
past_documents reader "$reader_url"
graph_check
past_documents base "$base_url"
graph_check
pass

begin lapsed-registration
sql -v instance="$base_instance" >>"$work/registry-fixture.txt" <<'SQL'
create function retirement_proof_hold_registration() returns trigger language plpgsql as $$
begin
  if tg_op = 'INSERT' then return null; end if;
  if new.heartbeat_at > old.heartbeat_at then return null; end if;
  return new;
end
$$;
create trigger retirement_proof_hold_registration before insert or update on server_processes
  for each row when (new.instance = :'instance'::uuid) execute function retirement_proof_hold_registration();
SQL
note "fixture: the earlier reader's heartbeats and re-admissions write nothing; its request pool is untouched"
serve_until_registry stale 90
pass

begin pruned-registration
sql -c "update server_processes set heartbeat_at = clock_timestamp() - interval '11 minutes' where instance = '$base_instance'" \
  >>"$work/registry-fixture.txt"
serve_until_registry pruned 180
past_documents reader "$reader_url"
graph_check
pass

begin release-gate
if [ "$control" != retire-while-earlier-serves ]; then
  terminate base
fi
require_terminated base
sql -c 'drop trigger retirement_proof_hold_registration on server_processes' \
  -c 'drop function retirement_proof_hold_registration()' >>"$work/registry-fixture.txt"
graph_check
pass

begin leftovers
make_leftovers
case "$(graphs_reading)" in
  *'embeddings_cosine_ccnew hnsw not-valid not-ready'*'embeddings_cosine_ccold hnsw not-valid ready'*) ;;
  *) fail "the cut-short rebuilds left [$(graphs_reading)]; want a _ccnew not valid and a _ccold not valid but taking writes" ;;
esac
graph_first=''
graph_check
pass

begin retirement-under-maintenance
maintenance_hold
held_at=$SECONDS
start_server head "$work/bin/dispatch-head" "$head_port" DISPATCH_DEV_EMBEDDER=1
await_start head "$head_pid" 120 "the retirement release to answer /healthz while maintenance holds embeddings" \
  curl -fsS --max-time 2 "$head_url/healthz"
identify head "$head_url" "$head_sha"
until_true 60 "the retirement's drop to wait behind the maintenance" drop_waits
waits_at=$SECONDS
note "the retirement release is ready $((SECONDS - held_at))s into the maintenance, and its drop waits behind it"
target_url=$head_url
call POST "/api/v1/issues/$lexical_key/comments" "{\"body\":\"A write while the drop waits.\",$actor}" >/dev/null ||
  fail "the retirement release refused a write while its drop waited"
past_documents head "$head_url"
past_documents reader "$reader_url"
graph_check
# until_true discards a poll's output, so the jq definitions are read before the first poll.
read_entry_fields
until_true 420 "the retirement release to log its deferred attempt" \
  head_logged 'dispatch: the retirement of an index is deferred behind maintenance of its table; trying again later'
waited=$((SECONDS - waits_at))
note "the drop gave up after about ${waited}s behind the maintenance (pgmigrate.IndexBuildLockTimeout is 300s)"
((waited >= 240 && waited <= 400)) || fail "the drop gave up after ${waited}s; want about its 300s bound"
graph_check
fetch "$head_url/healthz" head-healthz-deferred
[ "$answer_status" = 200 ] || fail "the retirement release's /healthz answered $answer_status after the deferred attempt"
pass

begin retirement
sql -c "select pg_terminate_backend(pid) from pg_stat_activity where application_name = 'retirement-proof-maintenance'" >/dev/null
note "the maintenance session ended"
until_true 150 "the retirement release to log the completed removal" \
  head_logged 'dispatch: retired the indexes this release no longer reads'
if [ "$control" = obsolete-graph-left ]; then
  sql -c "create index embeddings_cosine_ccold on public.embeddings using hnsw (embedding vector_cosine_ops) where embedding is not null"
  note "control obsolete-graph-left: built a copy of the graph that takes writes after the removal"
fi
graphs=$(graphs_reading)
want="embeddings_cosine_ask_part hnsw valid ready, embeddings_cosine_issue hnsw valid ready, embeddings_cosine_message_block hnsw valid ready"
[ "$graphs" = "$want" ] ||
  fail "after the removal embeddings holds [$graphs]; want the three per-kind graphs alone, valid: [$want]"
note "embeddings' HNSW indexes are the per-kind graphs alone: $graphs"
call POST "/api/v1/issues/$lexical_key/comments" "{\"body\":\"A write after the retirement.\",$actor}" >/dev/null ||
  fail "the retirement release refused a write after the removal"
past_documents head "$head_url"
past_documents reader "$reader_url"
pass

begin rollback
terminate head
if [ "$control" != rollback-without-rebuild ]; then
  # A rollback can meet a graph of that name left not valid, by a drop or a build cut short, which
  # `create index ... if not exists` would leave as it is. The proof plants one: a unique build on
  # a constant fails, since embeddings holds more than one row, and leaves its index standing, not
  # valid and not ready, so no write maintains it.
  ! sql -c 'create unique index concurrently embeddings_cosine on public.embeddings ((1))' 2>/dev/null ||
    fail "the planted unique build of embeddings_cosine succeeded; it must fail and leave a not-valid index"
  [ "$(scalar -c "select indisvalid from pg_index where indexrelid = to_regclass('public.embeddings_cosine')")" = f ] ||
    fail "no not-valid embeddings_cosine stands before the rollback, so the rollback's drop would be untested"
  note "planted a not-valid embeddings_cosine, as a drop or a build cut short leaves one"
  if [ "$control" = rollback-if-not-exists ]; then
    sql -c 'create index concurrently if not exists embeddings_cosine on public.embeddings using hnsw (embedding vector_cosine_ops) where embedding is not null'
    note "negative control: the rollback ran create index ... if not exists alone, over the not-valid index"
  else
    # The rollback the store README writes ("Retired indexes"): drop whatever graph stands, then build it again.
    sql -c 'drop index concurrently if exists public.embeddings_cosine'
    sql -c 'create index concurrently embeddings_cosine on public.embeddings using hnsw (embedding vector_cosine_ops) where embedding is not null'
    note "the rollback dropped the graph that stood and rebuilt embeddings_cosine concurrently before the earlier build starts"
  fi
  # The rollback's last step: the earlier build starts only once the graph reads valid, ready and live,
  # with its migration's definition. Each flag is cast to text, which spells it true or false
  # (format's %s of a boolean gives t or f).
  graph_state=$(scalar -c "select coalesce((select format('valid %s, ready %s, live %s, %s', i.indisvalid::text, i.indisready::text, i.indislive::text, pg_get_indexdef(i.indexrelid))
    from pg_index i where i.indexrelid = to_regclass('public.embeddings_cosine')), 'absent')")
  want_state="valid true, ready true, live true, CREATE INDEX embeddings_cosine ON public.embeddings USING hnsw (embedding vector_cosine_ops) WHERE (embedding IS NOT NULL)"
  [ "$graph_state" = "$want_state" ] ||
    fail "embeddings_cosine reads ($graph_state) before the earlier build starts; the rollback starts it only once the graph reads ($want_state)"
  note "embeddings_cosine reads valid, ready and live, with its migration's definition, before the earlier build starts"
fi
# The corpus is tiny, so the earlier build reads it the way production's size makes it: by an index
# where one serves, never by a whole read and sort of the table.
sql -c "alter database $(scalar -c 'select quote_ident(current_database())') set enable_seqscan = off" \
  -c "alter database $(scalar -c 'select quote_ident(current_database())') set enable_sort = off"
start_server base "$work/bin/dispatch-base" "$base_port" DISPATCH_DEV_EMBEDDER=1
await_start base "$base_pid" 120 "the earlier build to answer /healthz after the rollback" curl -fsS --max-time 2 "$base_url/healthz"
graph_scans() { scalar -c "select coalesce((select idx_scan from pg_stat_user_indexes where indexrelid = to_regclass('public.embeddings_cosine')), -1)"; }
table_scans() { scalar -c "select seq_scan from pg_stat_user_tables where relid = 'public.embeddings'::regclass"; }
scans_before=$(graph_scans)
seq_before=$(table_scans)
past_documents base "$base_url"
graph_read() { [ "$scans_before" -ge 0 ] && [ "$(graph_scans)" -gt "$scans_before" ]; }
graph_read_within() {
  local i
  for ((i = 0; i < 30; i++)); do
    graph_read && return 0
    sleep 1
  done
  return 1
}
graph_read_within ||
  fail "the earlier build answered its past-time document search without embeddings_cosine (idx_scan $scans_before -> $(graph_scans)), reading embeddings by sequential scans (seq_scan $seq_before -> $(table_scans)): it needs the graph rebuilt before it serves"
note "the earlier build's past-time document search read embeddings_cosine (idx_scan $scans_before -> $(graph_scans)): a rollback onto it rebuilds the graph first"
pass

run_end
