#!/usr/bin/env bash
# The INFRA-979 event store beside a rig's NATS: the store's real consumer
# (packages/envoy/cmd/event-store of the stream-sink branch) reads ENVOY_NOTIFICATIONS into a
# ClickHouse started from that branch's testdata/compose.yaml, loaded with
# the schema of the event store's schema repository, and `read` checks, against what the stream itself holds, that
# events.bus_items holds each Dispatch event under its issue and project and that events.steps
# gives each run its newest write.
#
#   store.sh build <dir>
#     builds the consumer from `git archive` of EVENT_STORE_REF into <dir>/event-store, and writes
#     the commit to <dir>/COMMIT
#   EVENT_STORE_BIN=<binary> EVENT_STORE_SCHEMA_DIR=<checkout> store.sh start <nats-url> <workdir>
#     starts Keeper and one ClickHouse replica as the compose project
#     dispatch-record-events-store-<suffix>, loads the schema, makes the store's durable consumer
#     on the stream and starts the store. It returns once the store has acknowledged every message
#     the stream held and waits for more.
#   store.sh read <workdir>
#     waits, while the store runs, until it has acknowledged every message the stream holds; then
#     prints events.bus_items of family dispatch and events.steps of each issue the stream's
#     step.recorded events name, exports events.bus to <workdir>/dispatch-record-bus.jsonl, and
#     prints one ok, FAIL or UNKNOWN line per check. It exits 0 when every check is ok, 1 on a
#     FAIL, and 2 when nothing failed but a check read nothing to judge.
#   store.sh stop <workdir>
#     stops the store's process and removes the compose project's containers, network and volumes.
#
# EVENT_STORE_REF is the commit whose consumer and compose files are used, by default the
# stream-sink branch's 9645524ee99, which the checkout must hold (`git fetch origin
# INFRA-979-stream-sink`). EVENT_STORE_SCHEMA_DIR is a checkout of the event store's schema repository that holds
# transcript-store-infra/events_*.sql and transcript-store/transcript_store/schema.sql.
#
# The schema. The consumer at that commit inserts columns into events.bus that the schema repository's
# events_0001_bus.sql does not create yet (stream_created; and events.bus_accounted beside the
# bus's projection seq_coverage, which its reconciler reads). So start loads, in this order:
# the schema repository's transcripts schema, because the refreshable views of events_0002_timeline.sql read
# transcripts; the consumer's own testdata/schema.sql, which makes events.bus, events.gaps and
# events.bus_accounted as the consumer writes them; then the schema repository's events_*.sql in name order,
# whose CREATE TABLE IF NOT EXISTS of events.bus and events.gaps leave those tables as they are
# and which add events.bus_items, its split and the timeline views over the same columns. Every
# file is split as the schema repository's loader splits it (schema-transcripts.py): lines that start
# with `--` dropped, then the text cut at each `;`. The databases are Replicated, as production
# makes them, and every statement runs as the compose file's administrator, `test`.
#
# The judge. The stream is the oracle: `read` reads every message under notifications.dispatch.>
# from ENVOY_NOTIFICATIONS with an ordered consumer of its own, and each one whose envelope's
# payload is an event with a numeric id is a Dispatch event of the run. events.bus_items must hold
# an item of family dispatch keyed d<id> for each, with issue_key and project set: for a
# step.recorded or plan.recorded, to the issue its record names (payload.issue) and that issue's
# project, so a record published without issue_key or project fails rather than matching an empty
# oracle; for any other event, to the event's own issue_key and project. events.steps must give,
# for each run of the stream's step.recorded events, the newest write by event id: its result,
# returned_to, role and place. A stream that holds no Dispatch event, no step.recorded or no
# send-back leaves that check UNKNOWN, never ok.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../../.." && pwd)
ref=${EVENT_STORE_REF:-9645524ee99b3d6782b0a7945b05bdedb4c3c16d}
prefix=dispatch-record-events-store
stream=ENVOY_NOTIFICATIONS
durable=event-store
dispatch_filter='notifications.dispatch.>'
admin=test:test

die() {
  echo "store.sh: $*" >&2
  exit 1
}

usage() {
  die "usage: store.sh build <dir> | start <nats-url> <workdir> | read <workdir> | stop <workdir>"
}

# The JetStream reads `start` and `read` make, in the checkout's own nats client, from a program
# given on stdin so that its imports resolve in the checkout. `stream` prints the stream's last
# sequence; `state` prints it with the store's durable consumer's acknowledgement floor,
# outstanding pulls and pending count; `dump` prints every message under the filter as one JSON
# line, {seq, subject, data}, and fails unless it read as many as the stream counts under that
# filter.
jetstream() {
  (cd "$root" && bun run - "$@") <<'EOF'
import { connect, type NatsConnection, StringCodec } from "nats";

const [mode, url, stream, arg] = process.argv.slice(2);
let nc: NatsConnection | undefined;
try {
  nc = await connect({ servers: url, timeout: 5000 });
  const jsm = await nc.jetstreamManager();
  if (mode === "stream") {
    const s = await jsm.streams.info(stream);
    console.log(JSON.stringify({ last_seq: s.state.last_seq }));
  } else if (mode === "state") {
    const s = await jsm.streams.info(stream);
    const c = await jsm.consumers.info(stream, arg);
    console.log(JSON.stringify({
      last_seq: s.state.last_seq,
      ack_floor: c.ack_floor.stream_seq,
      waiting: c.num_waiting,
      pending: c.num_pending,
    }));
  } else if (mode === "dump") {
    const s = await jsm.streams.info(stream, { subjects_filter: arg });
    const total = Object.values(s.state.subjects ?? {}).reduce((sum, n) => sum + n, 0);
    let seen = 0;
    if (total > 0) {
      const consumer = await nc.jetstream().consumers.get(stream, { filterSubjects: [arg] });
      const codec = StringCodec();
      for await (const m of await consumer.fetch({ max_messages: total, expires: 10_000 })) {
        console.log(JSON.stringify({ seq: m.seq, subject: m.subject, data: codec.decode(m.data) }));
        if (++seen === total) break;
      }
    }
    if (seen !== total) throw new Error(`read ${seen} of the ${total} messages the stream holds under ${arg}`);
  } else {
    throw new Error(`unknown mode ${mode}`);
  }
} catch (error) {
  console.error(`${mode} ${url} ${stream}: ${error instanceof Error ? error.message : String(error)}`);
  process.exitCode = 1;
} finally {
  await nc?.close();
}
EOF
}

# starttime is field 22 of /proc/<pid>/stat: with the pid, it names one process, so a stop never
# signals a later process that took the same pid.
starttime() {
  local stat
  stat=$(cat "/proc/$1/stat" 2>/dev/null) || return 1
  stat=${stat##*) }
  # shellcheck disable=SC2086
  set -- $stat
  echo "${20}"
}

store_alive() {
  [ -n "${pid:-}" ] && [ "$(starttime "$pid" 2>/dev/null)" = "$pid_start" ]
}

# The state file holds what read and stop need, as shell assignments.
write_state() {
  local name
  for name in project nats_url endpoint pid pid_start containers; do
    printf '%s=%q\n' "$name" "${!name}"
  done >"$dir/state"
}

load_state() {
  dir=$1/store
  [ -f "$dir/state" ] || die "no store was started under $1 ($dir/state is missing)"
  # shellcheck disable=SC1091
  . "$dir/state"
}

compose() {
  EVENTSTORE_UID=$(id -u) EVENTSTORE_GID=$(id -g) EVENTSTORE_KEEPER_DIR=$dir/keeper \
    docker compose -p "$project" -f "$dir/compose/compose.yaml" "$@"
}

# ch SQL [PARAM=VALUE...] sends one statement to the replica as the administrator, in the body,
# with each PARAM in the URL, and prints its answer; a refusal prints the server's words and fails.
ch() {
  local sql=$1 query=() answer param
  shift
  for param in distributed_ddl_task_timeout=120 "$@"; do query+=(--url-query "$param"); done
  if ! answer=$(curl -sS --fail-with-body --max-time 300 -u "$admin" "${query[@]}" --data-binary @- \
    "http://$endpoint/" <<<"$sql" 2>&1); then
    echo "ClickHouse refused: ${sql%%$'\n'*}: $answer" >&2
    return 1
  fi
  [ -z "$answer" ] || printf '%s\n' "$answer"
}

# statements FILE [DB] prints FILE's statements, one JSON string a line, split as the schema repository's
# schema loader splits them, with {db} replaced by DB and no CREATE DATABASE.
statements() {
  jq -Rsc --arg db "${2:-}" 'split("\n") | map(select(test("^\\s*--") | not)) | join("\n")
    | split(";") | map(gsub("^\\s+|\\s+$"; "") | gsub("\\{db\\}"; $db))
    | map(select(. != "" and (startswith("CREATE DATABASE") | not))) | .[]' "$1"
}

load_file() {
  local file=$1 db=${2:-} line count=0
  while IFS= read -r line; do
    ch "$(jq -r . <<<"$line")" >/dev/null || die "loading $file failed; see above"
    count=$((count + 1))
  done < <(statements "$file" "$db")
  [ "$count" -gt 0 ] || die "$file holds no statement"
  echo "store.sh: applied $count statements of $file"
}

build() {
  local out=$1 src
  git -C "$root" cat-file -e "$ref^{commit}" 2>/dev/null ||
    die "the checkout does not hold $ref: git -C $root fetch origin INFRA-979-stream-sink"
  mkdir -p "$out"
  src=$(mktemp -d)
  git -C "$root" archive "$ref" packages/envoy | tar -x -C "$src" || die "could not take packages/envoy out of $ref"
  go -C "$src/packages/envoy" build -o "$out/event-store" ./cmd/event-store || die "./cmd/event-store of $ref did not build"
  git -C "$root" rev-parse "$ref^{commit}" >"$out/COMMIT"
  rm -rf "${src:?}"
  echo "store.sh: built $out/event-store from $(cat "$out/COMMIT")"
}

start() {
  local workdir=$2 bin=${EVENT_STORE_BIN:-} infra=${EVENT_STORE_SCHEMA_DIR:-} file state db
  [ -x "$bin" ] || die "EVENT_STORE_BIN must name a built event-store (store.sh build <dir>), got '$bin'"
  [ -f "$infra/transcript-store-infra/events_0001_bus.sql" ] && [ -f "$infra/transcript-store/transcript_store/schema.sql" ] ||
    die "EVENT_STORE_SCHEMA_DIR must name a checkout of the event store's schema repository, got '$infra'"
  git -C "$root" cat-file -e "$ref^{commit}" 2>/dev/null ||
    die "the checkout does not hold $ref: git -C $root fetch origin INFRA-979-stream-sink"
  dir=$workdir/store
  [ ! -e "$dir/state" ] || die "a store is already started under $workdir: store.sh stop $workdir"
  mkdir -p "$dir/compose" "$dir/keeper"
  jetstream stream "$1" "$stream" >/dev/null 2>"$dir/stream-check.log" ||
    die "the stream $stream at $1 cannot be read: $(cat "$dir/stream-check.log")"
  for file in compose.yaml keeper.xml first.xml second.xml schema.sql; do
    git -C "$root" show "$ref:packages/envoy/cmd/event-store/testdata/$file" >"$dir/compose/$file"
  done
  project=$prefix-$(openssl rand -hex 4)
  nats_url=$1 endpoint='' pid='' pid_start='' containers=''
  write_state
  started_under=$workdir
  trap 'status=$?; if [ "$status" != 0 ]; then echo "store.sh: start failed; stopping what it started" >&2; stop "$started_under" >&2 || true; fi' EXIT

  # One replica takes every insert at CLICKHOUSE_INSERT_QUORUM=1; the compose file's second is
  # the stream-sink acceptance's own replication case.
  compose up -d keeper first >"$dir/compose-up.log" 2>&1 || die "docker compose up failed: $(cat "$dir/compose-up.log")"
  containers=$(compose ps -a --format '{{.Name}}' | tr '\n' ' ')
  endpoint=$(compose port first 8123) || die "the replica publishes no HTTP port"
  write_state
  for _ in $(seq 120); do
    curl -fsS --max-time 2 -u "$admin" "http://$endpoint/?query=SELECT%201" >/dev/null 2>&1 && break
    sleep 1
  done
  ch "SELECT 1" >/dev/null || die "ClickHouse at $endpoint did not answer within 120 s"
  echo "store.sh: ClickHouse answers at http://$endpoint (containers: $containers)"

  for db in transcripts events; do
    ch "CREATE DATABASE IF NOT EXISTS $db ENGINE = Replicated('/dispatch-record-events-store/$project/$db', '{shard}', '{replica}')" >/dev/null
  done
  load_file "$infra/transcript-store/transcript_store/schema.sql" transcripts
  load_file "$dir/compose/schema.sql"
  for file in "$infra"/transcript-store-infra/events_*.sql; do load_file "$file"; done

  local env=(env -i "PATH=$PATH" "NATS_URLS=$nats_url" "CLICKHOUSE_URLS=http://$endpoint"
    "CLICKHOUSE_USER=${admin%%:*}" "CLICKHOUSE_PASSWORD=${admin#*:}" CLICKHOUSE_INSERT_QUORUM=1
    EVENTSTORE_BATCH_WAIT=200ms EVENTSTORE_RETRY_WAIT=500ms)
  "${env[@]}" "$bin" consumer >"$dir/consumer-job.log" 2>&1 ||
    die "event-store consumer could not make the durable consumer $durable on $stream: $(cat "$dir/consumer-job.log")"
  setsid "${env[@]}" "$bin" </dev/null >>"$dir/event-store.log" 2>&1 &
  pid=$!
  pid_start=$(starttime "$pid") || die "the store exited at once; see $dir/event-store.log"
  write_state

  for _ in $(seq 120); do
    store_alive || die "the store exited; see $dir/event-store.log"
    if state=$(jetstream state "$nats_url" "$stream" "$durable" 2>/dev/null) &&
      jq -e '.waiting > 0 and .ack_floor >= .last_seq' <<<"$state" >/dev/null; then
      echo "store.sh: the store (pid $pid) acknowledged the stream through sequence $(jq .ack_floor <<<"$state") of $(jq .last_seq <<<"$state") and waits for more"
      trap - EXIT
      return 0
    fi
    sleep 0.5
  done
  die "the store did not catch up with the stream within 60 s: ${state:-no consumer state}; see $dir/event-store.log"
}

read_store() {
  local workdir=$1 state last oracle items steps issues issue verdict status=0 lagging=''
  local numbers=output_format_json_quote_64bit_integers=0
  load_state "$workdir"
  [ -n "$endpoint" ] || die "the store under $workdir never published an HTTP port"
  if store_alive; then
    state=$(jetstream state "$nats_url" "$stream" "$durable") || { echo "UNKNOWN store: could not read the store's consumer"; exit 2; }
    last=$(jq .last_seq <<<"$state")
    for _ in $(seq 240); do
      jq -e --argjson last "$last" '.ack_floor >= $last' <<<"$state" >/dev/null && break
      store_alive || break
      sleep 0.5
      state=$(jetstream state "$nats_url" "$stream" "$durable") || { echo "UNKNOWN store: could not read the store's consumer"; exit 2; }
    done
    echo "== the store (pid $pid) acknowledged the stream through sequence $(jq .ack_floor <<<"$state"); the stream's last was $last when the read began"
    jq -e --argjson last "$last" '.ack_floor >= $last' <<<"$state" >/dev/null ||
      lagging="FAIL store catch-up: the store acknowledged through $(jq .ack_floor <<<"$state") of the stream's $last within 120 s"
  else
    echo "== the store's process is not running; reading what it stored"
  fi

  oracle=$dir/stream-dispatch.jsonl
  jetstream dump "$nats_url" "$stream" "$dispatch_filter" >"$oracle" ||
    { echo "UNKNOWN store: could not read the stream's messages under $dispatch_filter"; exit 2; }
  items=$dir/bus-items-dispatch.jsonl
  ch "SELECT stream_seq, kind, item_key, issue_key, project FROM events.bus_items WHERE family = 'dispatch'
    ORDER BY stream_seq, item_key FORMAT JSONEachRow" "$numbers" >"$items" ||
    { echo "UNKNOWN store: could not read events.bus_items"; exit 2; }
  ch "SELECT * FROM events.bus ORDER BY stream_seq FORMAT JSONEachRow" "$numbers" >"$workdir/dispatch-record-bus.jsonl" ||
    { echo "UNKNOWN store: could not export events.bus"; exit 2; }

  echo "== events.bus_items, family dispatch"
  ch "SELECT stream_seq, kind, item_key, issue_key, project FROM events.bus_items WHERE family = 'dispatch'
    ORDER BY stream_seq, item_key FORMAT TabSeparatedWithNames"

  # The issues the stream's step.recorded events name, read from the stream, so a store that lost
  # the issue key still has those issues' steps read and judged.
  mapfile -t issues < <(jq -r '(.data | fromjson? // {}) | (.payload | fromjson? // {})
    | select(.type == "step.recorded") | .payload.issue // empty' "$oracle" | sort -u)
  steps=$dir/steps.jsonl
  : >"$steps"
  for issue in "${issues[@]}"; do
    local read="SELECT issue_key, step_id, task, generation, place, kind, role, type, result, returned_to, started_at, ended_at
      FROM events.steps(issues = {issue:String}, since = '1970-01-01 00:00:00', until = '2200-01-01 00:00:00')
      ORDER BY started_at, step_id"
    echo "== events.steps of $issue"
    ch "$read FORMAT TabSeparatedWithNames" "param_issue=$issue" || { echo "UNKNOWN store: could not read events.steps of $issue"; exit 2; }
    ch "$read FORMAT JSONEachRow" "param_issue=$issue" "$numbers" >>"$steps" ||
      { echo "UNKNOWN store: could not read events.steps of $issue"; exit 2; }
  done
  echo "== events.bus exported to $workdir/dispatch-record-bus.jsonl ($(wc -l <"$workdir/dispatch-record-bus.jsonl") rows)"

  verdict=$(jq -rn --slurpfile oracle "$oracle" --slurpfile items "$items" --slurpfile steps "$steps" '
    def record: .type == "step.recorded" or .type == "plan.recorded";
    [ $oracle[] | . as $m | (.data | fromjson? // {}) | (.payload | fromjson? // {})
      | select((.id | type) == "number")
      | {id, type, seq: $m.seq, payload,
         issue: (if record then (.payload.issue // "") else (.issue_key // "") end),
         project: (if record then ((.payload.issue // "") | split("-")[0]) else (.project // "") end)} ]
    | (group_by(.id) | map(first)) as $events
    | ($items | group_by(.item_key) | map({key: .[0].item_key, value: .}) | from_entries) as $byKey
    | [ $events[] | . as $e | ($byKey["d\($e.id)"] // []) as $got
        | if ($got | length) == 0 then "event \($e.id) (\($e.type), stream sequence \($e.seq)) has no item of family dispatch"
          elif ($e.issue != "" or ($e | record)) and ($got | map(select(.issue_key != $e.issue or .project != $e.project)) | length) > 0
          then "event \($e.id) (\($e.type)) is held with \($got | map("issue_key \"\(.issue_key)\" project \"\(.project)\"") | unique | join(", ")), want issue_key \"\($e.issue)\" project \"\($e.project)\""
          else empty end ] as $itemFailures
    | [ $events[] | select(.type == "step.recorded") ] as $stepEvents
    | [ $stepEvents | group_by([.issue, .payload.id]) | .[] | max_by(.id)
        | {issue, step_id: "step/\(.payload.id)", result: (.payload.result // ""),
           returned_to: (if (.payload.returned_to | type) == "number" then (.payload.returned_to | tostring) else "" end),
           role: (.payload.role // ""), place: (.payload.step // 0), event: .id} ] as $runs
    | [ $runs[] | . as $r | [ $steps[] | select(.issue_key == $r.issue and .step_id == $r.step_id) ] as $rows
        | if ($rows | length) != 1 then "run \($r.step_id) of \($r.issue) has \($rows | length) rows in events.steps, want 1"
          elif $rows[0].result != $r.result or $rows[0].returned_to != $r.returned_to or $rows[0].role != $r.role or $rows[0].place != $r.place
          then "run \($r.step_id) of \($r.issue) reads result \"\($rows[0].result)\" returned_to \"\($rows[0].returned_to)\" role \"\($rows[0].role)\" place \($rows[0].place), want its newest write, event \($r.event): result \"\($r.result)\" returned_to \"\($r.returned_to)\" role \"\($r.role)\" place \($r.place)"
          else empty end ] as $runFailures
    | [ $steps[] | . as $s | select([ $runs[] | select(.issue == $s.issue_key and .step_id == $s.step_id) ] | length == 0)
        | "events.steps holds \(.step_id) of \(.issue_key), which no step.recorded on the stream wrote" ] as $extraRuns
    | ($events | map(select(record)) | length) as $recordCount
    | ($runs | map(select(.returned_to != "")) | length) as $sendBacks
    | if ($events | length) == 0 then
        "UNKNOWN store bus_items: the stream holds \($oracle | length) messages under notifications.dispatch.> and no Dispatch event among them, so nothing was checked"
      elif ($itemFailures | length) > 0 then
        ($itemFailures[] | "FAIL store bus_items: \(.)"),
        "FAIL store bus_items: \($itemFailures | length) of the \($events | length) Dispatch events on the stream are not held as an item of family dispatch with their issue_key and project"
      else
        "ok store bus_items: each of the \($events | length) Dispatch events on the stream (\($recordCount) of them records) is held as an item of family dispatch keyed d<id>, with its issue_key and project"
      end,
      if ($runs | length) == 0 then
        "UNKNOWN store steps: the stream holds no step.recorded, so events.steps was not checked"
      elif ($runFailures + $extraRuns | length) > 0 then
        (($runFailures + $extraRuns)[] | "FAIL store steps: \(.)"),
        "FAIL store steps: events.steps does not give each run of the step.recorded events on the stream as its newest write"
      elif $sendBacks == 0 then
        "UNKNOWN store steps: events.steps gives each of the \($runs | length) runs as its newest write, but no run sent work back, so returned_to was not checked"
      else
        "ok store steps: events.steps gives each of the \($runs | length) runs of \([$runs[].issue] | unique | join(", ")) as its newest write, \($sendBacks) of them with the returned_to of a send-back"
      end') || { echo "UNKNOWN store: the judge could not read its inputs under $dir"; exit 2; }
  [ -z "$lagging" ] || verdict=$lagging$'\n'$verdict
  echo "$verdict"
  if grep -q '^FAIL ' <<<"$verdict"; then
    status=1
  elif grep -q '^UNKNOWN ' <<<"$verdict"; then
    status=2
  fi
  return "$status"
}

stop() {
  local workdir=$1 name left=''
  load_state "$workdir"
  if store_alive; then
    kill -TERM "$pid"
    for _ in $(seq 30); do store_alive || break; sleep 0.5; done
    if store_alive; then kill -KILL "$pid"; fi
    echo "store.sh: stopped the store (pid $pid)"
  fi
  if [ -n "$containers" ]; then
    compose logs --no-color >"$dir/compose.log" 2>&1 || true
  fi
  compose down --volumes --remove-orphans >"$dir/compose-down.log" 2>&1 ||
    echo "store.sh: docker compose down failed: $(cat "$dir/compose-down.log")" >&2
  for name in $containers; do
    if docker container inspect "$name" >/dev/null 2>&1; then
      docker rm -f -v "$name" >/dev/null 2>&1 || true
      docker container inspect "$name" >/dev/null 2>&1 && left="$left $name"
    fi
  done
  [ -z "$left" ] || die "these containers are still there:$left"
  rm -rf "${dir:?}/keeper"
  rm -f "$dir/state"
  echo "store.sh: removed the compose project $project (containers: ${containers:-none})"
}

case "${1:-}" in
  build) [ $# = 2 ] || usage; build "$2" ;;
  start) [ $# = 3 ] || usage; start "$2" "$3" ;;
  read) [ $# = 2 ] || usage; read_store "$2" ;;
  stop) [ $# = 2 ] || usage; stop "$2" ;;
  *) usage ;;
esac
