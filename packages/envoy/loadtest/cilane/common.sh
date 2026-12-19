#!/usr/bin/env bash
# What surface.sh and load.sh share (README.md beside this file): the tools, the builds, the
# three-server hub admitted through the auth callout, the listener under test, and the CHECK lines.
# Each runs in one build Job pod at the repository root. The rig's own command (cilanehub) and
# webhook-corpus are built from the checkout the script runs in (SRC); the listener and
# envoy-infra under test from HEAD_ROOT, SRC unless set; the controls' from BASE_ROOT, the Job's
# second tree (RT_SECOND_ROOT) unless set.
# shellcheck disable=SC2034 # HERE, FIX and URL are read by the scripts that source this file
set -uo pipefail
OUT=${OUT:-/work/out}
DATA=${DATA:-/work/data}
BIN=${BIN:-/work/rigbin}
TOOLS=${TOOLS:-$DATA/tools}
SRC=${SRC:-$(git rev-parse --show-toplevel)}
HEAD_ROOT=${HEAD_ROOT:-$SRC}
BASE_ROOT=${BASE_ROOT:-${RT_SECOND_ROOT:-}}
ENVOY=$SRC/packages/envoy
HERE=$ENVOY/loadtest/cilane
SECRET=cilane-webhook-secret
MACHINE=cilane-webhook
FIX=$ENVOY/scripts/fixtures/github/recorded
URL=http://127.0.0.1:19020/webhook/github
SERVERS=nats://127.0.0.1:14222,nats://127.0.0.1:14223,nats://127.0.0.1:14224
mkdir -p "$OUT" "$DATA" "$BIN" "$TOOLS"
log() { echo "[$(date -u +%FT%TZ)] $*"; }
# own_outputs NAME: points OUT at NAME's own directory under the Job's OUT, emptied, so a run of one
# set or rates file writes and judges only its own files and empties no other's, whatever their
# names share (a set w1b and a set w1b-resize in one OUT keep both sets' files); the run's checks
# start there afresh. A NAME that is empty, null, . or .., or holds a /, names no directory of its
# own and refuses.
own_outputs() {
  case $1 in "" | null | . | .. | */*)
    log "no output directory of its own can be named \"$1\""
    return 1
    ;;
  esac
  OUT=$OUT/$1
  rm -rf -- "$OUT" && mkdir -p "$OUT" && : > "$OUT/checks.jsonl"
}

FAILED=0
CHECKED=0

# total FILE KEY: KEY's value on the "TOTAL" line a cilanehub read (notif, order) printed into FILE,
# empty when the line or the key is missing.
total() { awk -v key="$2" '/: TOTAL / {for (i = 1; i <= NF; i++) {split($i, kv, "="); if (kv[1] == key) print kv[2]}}' "$1" 2> /dev/null; }

verdict_of() {
  case $1 in
    0 | PASS) echo PASS ;;
    UNKNOWN) echo UNKNOWN ;;
    *) echo FAIL ;;
  esac
}

check() {
  local name=$1 result=$2 detail=${3:-} verdict
  verdict=$(verdict_of "$result")
  echo "CHECK $name: $verdict $detail"
  CHECKED=$((CHECKED + 1))
  [ "$verdict" = PASS ] || FAILED=$((FAILED + 1))
  jq -cn --arg name "$name" --arg verdict "$verdict" --arg detail "$detail" '{name: $name, verdict: $verdict, detail: $detail}' >> "$OUT/checks.jsonl"
}

note() {
  local name=$1 result=$2 detail=${3:-} verdict
  verdict=$(verdict_of "$result")
  echo "INFO $name: $verdict $detail"
  jq -cn --arg name "$name" --arg verdict "$verdict" --arg detail "$detail" '{name: $name, verdict: $verdict, detail: $detail, gated: false}' >> "$OUT/checks.jsonl"
}

finish() {
  [ "$CHECKED" -gt 0 ] || check "$(basename "$0" .sh)-checks-ran" UNKNOWN "the run wrote no CHECK line, so it judged nothing"
  jq -s --argjson failed "$FAILED" '{failed: $failed, checks: .}' "$OUT/checks.jsonl" > "$OUT/summary.json" 2> /dev/null
  log "==== DONE: $FAILED checks failed"
  exit $((FAILED > 255 ? 255 : FAILED))
}

# stream_clean VERIFY LANE FLOODS: verify's report VERIFY shows no stray and no double on the CI
# stream: no id stored twice, no delivery GUID no -sent line names, no id that is no delivery GUID
# (no lane publisher but the listener exists yet), no kind outside the JSON array LANE with a
# message that is not a flood's, and no flood message outside the kinds of the JSON array FLOODS.
stream_clean() {
  jq -e --argjson lane "$2" --argjson floods "$3" '.stream.stored_id_not_sent == 0 and .stream.stored_id_not_a_delivery == 0 and .stream.ids_stored_more_than_once == 0 and ([.kinds | to_entries[] | select(.value.msgs - .value.flood_msgs > 0) | .key] - $lane) == [] and ([.kinds | to_entries[] | select(.value.flood_msgs > 0) | .key] - $floods) == []' "$1" > /dev/null
}

# kind_taken VERIFY KIND: verify's report VERIFY shows one delivery of KIND or more, every one
# answered 2xx. stored-once judges only the deliveries answered 2xx, so without this a listener that
# refused most of them would pass.
kind_taken() { jq -e --arg k "$2" '.kinds[$k] | .distinct_ids > 0 and .answered_2xx == .distinct_ids' "$1" > /dev/null; }

# note_lateness NAME COMMAND...: an INFO line NAME with what COMMAND, class_lateness or
# flood_lateness, prints: PASS where it read a lateness, UNKNOWN where it read none. A send due
# while the rig was stopped goes out late, never dropped, so lateness is reported, not gated.
note_lateness() {
  local detail
  if detail=$("${@:2}"); then
    note "$1" PASS "$detail"
  else
    note "$1" UNKNOWN "$detail"
  fi
}

# class_lateness REPLAY CLASS: from cilanehub replay's output REPLAY, CLASS's largest lateness and
# count of sends later than 100 ms, as "largest lateness <ms> ms; <n> sends later than 100 ms"; it
# fails when the class table holds no row for CLASS. The class table is read only after its header,
# as class_issued reads it.
class_lateness() {
  local late max
  read -r late max <<< "$(awk -F'\t' -v c="$2" '/^class\trequested/ {t = 1; next} t && $1 == c {print $6, $7; exit}' "$1")"
  [ -n "$max" ] || {
    echo "the replay printed no row for class $2"
    return 1
  }
  echo "largest lateness $max ms; $late sends later than 100 ms"
}

# flood_lateness FLOOD: from cilanehub flood's result file FLOOD (its -out), the same line; it fails
# when the file holds no lateness.
flood_lateness() {
  jq -er 'select(.max_late_ms != null) | "largest lateness \(.max_late_ms) ms; \(.late) sends later than 100 ms"' "$1" 2> /dev/null && return
  echo "the flood wrote no lateness to $1"
  return 1
}

# class_issued REPLAY CLASS: cilanehub replay's output REPLAY shows CLASS issued its whole schedule
# and kept up with it, with no "incomplete:" line for it; it prints "<issued> of <scheduled>". The
# class table is read only after its header, since a class can share its name with an event in the
# answers table above it.
class_issued() {
  local scheduled issued
  read -r scheduled issued <<< "$(awk -F'\t' -v c="$2" '/^class\trequested/ {t = 1; next} t && $1 == c {print $3, $4; exit}' "$1")"
  echo "${issued:-?} of ${scheduled:-?}"
  [ "${scheduled:-0}" -gt 0 ] && [ "$issued" = "$scheduled" ] && ! grep -q "^incomplete: $2 " "$1"
}

# r ARGS...: jq -r ARGS over load.sh's rates file, RATES.
r() { jq -r "$@" "$RATES"; }

# gate PHASE NAME RESULT DETAIL: the check NAME of the rates file's phase PHASE, by its index,
# named <phase's name>-NAME, on an INFO line where the phase's report_only names NAME and on a
# CHECK line otherwise. The schema lets report_only name no-5xx and schedule alone.
gate() {
  local phase=$1 name=$2
  if r -e --argjson p "$phase" --arg n "$name" '(.phases[$p].report_only // []) | index($n) != null' > /dev/null; then
    note "$(r --argjson p "$phase" '.phases[$p].name')-$name" "${@:3}"
  else
    check "$(r --argjson p "$phase" '.phases[$p].name')-$name" "${@:3}"
  fi
}

# lane_classes P: the lane classes of the rates file's phase P, by its index, as one JSON array:
# each class whose lane is not false. A lane class's event is a kind a delivery of the phase may be
# stored as.
lane_classes() { r -c --argjson p "$1" '[(.phases[$p].classes // [])[] | select(.lane != false)]'; }

# judge_phase P VERIFY REPLAY STATS RC: load.sh's verdicts on the rates file's phase P, by its
# index, from cilanehub verify's report VERIFY (the lines verify printed beside it, VERIFY with .txt
# for .json), and, where the phase replayed sends, cilanehub replay's output REPLAY, cilanehub
# stats' output STATS and the replay's exit RC (REPLAY empty where it sent nothing): for each lane
# kind, <kind>-stored-once, github-lane-<kind> and <kind>-taken; then no-5xx, schedule and each lane
# class's <class>-issued, since an arrival the replay dropped is load the listener never took; then,
# where the phase put anything on ENVOY_CI_EVENTS, no-stray-or-double, in which a lane class's event
# is the only kind a delivery may be stored as and a flood's messages may be on its own kind alone,
# and stream-kept-all.
judge_phase() {
  local p=$1 v=$2 replay=$3 stats=$4 rc=$5 phase classes lane floods kind class issued took
  local lines=${v%.json}.txt
  phase=$(r --argjson p "$p" '.phases[$p].name')
  classes=$(lane_classes "$p")
  lane=$(jq -c 'map(.event) | unique' <<< "$classes")
  floods=$(r -c --argjson p "$p" '[(.phases[$p].floods // [])[] | .subject | split(".") | last] | unique')
  for kind in $(jq -r '.[]' <<< "$lane"); do
    gate "$p" "$kind-stored-once" "$(jq -r --arg k "$kind" '.kinds[$k].verdict // "UNKNOWN"' "$v")" "$(grep "^verify: $kind: " "$lines")"
    gate "$p" "github-lane-$kind" "$(jq -r --arg k "$kind" '.kinds[$k].github_lane // "UNKNOWN"' "$v")" "$(grep "^verify: $kind github lane: " "$lines")"
    gate "$p" "$kind-taken" "$(kind_taken "$v" "$kind"; echo $?)" "$(jq -c --arg k "$kind" '.kinds[$k] | {distinct_ids, answered_2xx, not_2xx}' "$v")"
  done
  if [ -n "$replay" ]; then
    gate "$p" no-5xx "$(! grep -qE '^status: .* (5[0-9][0-9]|error) ' "$stats" && grep -q '^status: ' "$stats"; echo $?)" "$(grep -E '^status:' "$stats" | tr '\n' ';')"
    gate "$p" schedule "$rc" "the replay issued every scheduled send of each class and every answer was 2xx (exit $rc)"
    for class in $(jq -r '.[].name' <<< "$classes"); do
      issued=$(class_issued "$replay" "$class")
      took=$?
      gate "$p" "$class-issued" "$took" "class $class issued $issued scheduled$(grep "^incomplete: $class " "$replay" | sed 's/^/; /')"
    done
  fi
  if [ "$(jq '.stream.read // 0' "$v")" = 0 ]; then
    note "$phase-stream-kept-all" UNKNOWN "the phase put nothing on ENVOY_CI_EVENTS: no message to keep"
  else
    gate "$p" no-stray-or-double "$(stream_clean "$v" "$lane" "$floods"; echo $?)" "$(jq -c --argjson lane "$lane" --argjson floods "$floods" '{stored_id_not_sent: .stream.stored_id_not_sent, stored_id_not_a_delivery: .stream.stored_id_not_a_delivery, ids_stored_more_than_once: .stream.ids_stored_more_than_once, other_kinds: ([.kinds | to_entries[] | select(.value.msgs - .value.flood_msgs > 0) | .key] - $lane), other_flood_kinds: ([.kinds | to_entries[] | select(.value.flood_msgs > 0) | .key] - $floods)}' "$v")"
    gate "$p" stream-kept-all "$(jq -e '.stream.first_seq == 1 and .stream.msgs == .stream.last_seq' "$v" > /dev/null; echo $?)" "ENVOY_CI_EVENTS dropped no message: $(jq -c '.stream | {first_seq, last_seq, msgs, bytes, max_bytes}' "$v")"
  fi
}

fetch_tools() {
  curl -fsSL -o "$TOOLS/nats.tgz" https://github.com/nats-io/nats-server/releases/download/v2.15.4/nats-server-v2.15.4-linux-amd64.tar.gz || return 1
  # SHA256SUMS of nats-io/nats-server v2.15.4, the release production's hub runs.
  echo "f18e89a0646174fef4eae3ba9f6e8bec96f277657f089f1c2e6b51d3f37b9d85  $TOOLS/nats.tgz" | sha256sum -c - || return 1
  tar -xzf "$TOOLS/nats.tgz" -C "$TOOLS" || return 1
  NATS=$TOOLS/nats-server-v2.15.4-linux-amd64/nats-server
  curl -fsSL -o "$TOOLS/natscli.zip" https://github.com/nats-io/natscli/releases/download/v0.5.2/nats-0.5.2-linux-amd64.zip || return 1
  # SHA256SUMS of nats-io/natscli v0.5.2.
  echo "9dddf92072bba154c11a08165718fb6ee42af1f25ce4f1bb284d2fc141abcff2  $TOOLS/natscli.zip" | sha256sum -c - || return 1
  python3 -c 'import zipfile,sys; zipfile.ZipFile(sys.argv[1]).extractall(sys.argv[2])' "$TOOLS/natscli.zip" "$TOOLS/natscli" || return 1
  NATSCLI=$(find "$TOOLS/natscli" -type f -name nats | awk 'NR == 1')
  [ -n "$NATSCLI" ] || return 1
  chmod +x "$NATSCLI"
  "$NATS" --version
  "$NATSCLI" --version
}

# build_all: the rig's commands, the listener under test, and the builds the parts asked for:
# WITH_INFRA, WITH_BASE, and WITH_BASE_CALLOUT, hub-base: the rig's cilanehub compiled against
# BASE_ROOT's packages through a go build overlay, which adds its files to the base's module under
# a directory of their own without writing into the base's tree, so its callout grants what the
# base's natsgrant grants, as a broker of the base's release answers (start_hub's HUB_CALLOUT).
build_all() {
  log "revisions rig=$(git -C "$SRC" rev-parse HEAD) head=$(git -C "$HEAD_ROOT" rev-parse HEAD) base=${BASE_ROOT:+$(git -C "$BASE_ROOT" rev-parse HEAD)}"
  go version
  (cd "$ENVOY" && go build -o "$BIN/hub" ./internal/testnats/cmd/cilanehub && go build -o "$BIN/corpus" ./loadtest/cmd/webhook-corpus) || return 1
  (cd "$HEAD_ROOT/packages/envoy" && go build -o "$BIN/listener-head" ./cmd/listener) || return 1
  if [ "${WITH_INFRA:-}" = 1 ]; then
    (cd "$HEAD_ROOT/packages/envoy/infra" && go build -o "$BIN/envoy-infra-head" ./cmd/envoy-infra) || return 1
  fi
  if [ "${WITH_BASE:-}" = 1 ]; then
    [ -n "$BASE_ROOT" ] || { log "no BASE_ROOT: run the Job with --second-ref <base commit>"; return 1; }
    (cd "$BASE_ROOT/packages/envoy" && go build -o "$BIN/listener-base" ./cmd/listener) || return 1
    if [ "${WITH_INFRA:-}" = 1 ]; then
      (cd "$BASE_ROOT/packages/envoy/infra" && go build -o "$BIN/envoy-infra-base" ./cmd/envoy-infra) || return 1
    fi
  fi
  if [ "${WITH_BASE_CALLOUT:-}" = 1 ]; then
    [ -n "$BASE_ROOT" ] || { log "no BASE_ROOT: run the Job with --second-ref <base commit>"; return 1; }
    local f src=$ENVOY/internal/testnats/cmd/cilanehub dst=$BASE_ROOT/packages/envoy/internal/testnats/cmd/cilanehub-rig
    for f in "$src"/*.go; do case $f in *_test.go) ;; *) printf '%s\n' "${f##*/}" ;; esac; done |
      jq -R -n --arg src "$src" --arg dst "$dst" '{Replace: ([inputs | {key: ($dst + "/" + .), value: ($src + "/" + .)}] | from_entries)}' > "$DATA/hub-base-overlay.json" || return 1
    (cd "$BASE_ROOT/packages/envoy" && go build -overlay "$DATA/hub-base-overlay.json" -o "$BIN/hub-base" ./internal/testnats/cmd/cilanehub-rig) || return 1
  fi
  sha256sum "$BIN"/* | tee "$OUT/binaries.sha256"
  printf '%s' "$SECRET" > "$DATA/secret"
}

H=""
NPID=()
CALLOUT=""
LPID=""
# start_hub NAME [CPU LISTS]: on failure it stops whatever it started, so a later part starts clean.
start_hub() {
  start_hub_processes "$@" && return 0
  stop_hub
  return 1
}

start_hub_processes() {
  H=$DATA/$1
  local pin=("${@:2}")
  rm -rf "$H"
  mkdir -p "$H/cfg"
  "$BIN/hub" setup -dir "$H/cfg" -data "$H" -n 3 > /dev/null || return 1
  NPID=()
  for i in 0 1 2; do
    if [ ${#pin[@]} -ge 3 ]; then
      GOMEMLIMIT=26214MiB taskset -c "${pin[$i]}" "$NATS" -c "$H/cfg/nats-$i.conf" > "$OUT/$1-nats-$i.log" 2>&1 &
    else
      "$NATS" -c "$H/cfg/nats-$i.conf" > "$OUT/$1-nats-$i.log" 2>&1 &
    fi
    NPID[i]=$!
  done
  for i in 0 1 2; do
    for _ in $(seq 1 120); do curl -fsS "http://127.0.0.1:$((18222 + i))/healthz" > /dev/null 2>&1 && break; sleep 1; done
    curl -fsS "http://127.0.0.1:$((18222 + i))/healthz" > /dev/null 2>&1 || {
      log "nats-server $i not healthy"
      tail -5 "$OUT/$1-nats-$i.log"
      return 1
    }
  done
  "${HUB_CALLOUT:-$BIN/hub}" callout -dir "$H/cfg" -machine "$MACHINE" > "$OUT/$1-callout.log" 2>&1 &
  CALLOUT=$!
  for _ in $(seq 1 120); do grep -q 'callout: ready' "$OUT/$1-callout.log" && break; sleep 1; done
  grep -q 'callout: ready' "$OUT/$1-callout.log" || {
    log "callout not ready"
    tail -20 "$OUT/$1-callout.log"
    return 1
  }
  "$BIN/hub" provision -dir "$H/cfg" || return 1
  log "hub $1 up: nats pids ${NPID[*]}, callout $CALLOUT"
}

stop_hub() {
  [ -n "$CALLOUT" ] && kill "$CALLOUT" 2> /dev/null
  for p in "${NPID[@]}"; do kill "$p" 2> /dev/null; done
  for p in "${NPID[@]}" $CALLOUT; do wait "$p" 2> /dev/null; done
  CALLOUT=""
  NPID=()
  du -sh "$H" 2> /dev/null
  rm -rf "$H"/js-*
}

start_listener() {
  local bin=$1 name=$2
  shift 2
  local pin=()
  [ -n "${LCPU:-}" ] && pin=(taskset -c "$LCPU")
  env -i PATH="$PATH" HOME="$HOME" PORT=19020 ENVOY_LISTEN_HOST=127.0.0.1 ENVOY_MACHINE_ID="$MACHINE" \
    NATS_URLS="$SERVERS" ENVOY_API_TOKEN=cilane-api \
    NATS_SERVICE_TOKEN_FILE="$H/cfg/token" ENVOY_ALLOW_REMOTE_NATS=1 ENVOY_WEBHOOKS=github \
    ENVOY_GITHUB_WEBHOOK_SECRET="$SECRET" ENVOY_REVIEWER_APP_ID=1 ENVOY_NATS_REPLICAS=3 ENVOY_STREAM_MAX_BYTES=44023414784 \
    GOMEMLIMIT=2560MiB ENVOY_SENDER_MESSAGES_PER_MINUTE=4 ENVOY_SENDER_MESSAGE_BURST=8 ENVOY_SESSION_MAX_AGE=2h "$@" \
    "${pin[@]}" "$bin" > "$DATA/$name-listener.log" 2>&1 &
  LPID=$!
  for _ in $(seq 1 300); do
    grep -q 'envoy-listener webhooks open' "$DATA/$name-listener.log" && break
    kill -0 "$LPID" 2> /dev/null || break
    sleep 1
  done
  if ! grep -q 'envoy-listener webhooks open' "$DATA/$name-listener.log"; then
    log "listener $name did not open its webhooks"
    tail -40 "$DATA/$name-listener.log"
    # A listener that is still starting holds its port: stop it, so a later part can start one.
    kill "$LPID" 2> /dev/null && wait "$LPID" 2> /dev/null
    LPID=""
    return 1
  fi
  log "listener $name up: pid $LPID"
}

stop_listener() {
  local name=$1
  [ -n "$LPID" ] && kill "$LPID" 2> /dev/null && wait "$LPID" 2> /dev/null
  LPID=""
  {
    echo "lines $(wc -l < "$DATA/$name-listener.log")"
    echo "error lines $(grep -c '"level":"ERROR"' "$DATA/$name-listener.log")"
    echo "github publish failed/refused lines $(grep -cE 'github publish (failed|refused)' "$DATA/$name-listener.log")"
    echo "ci lane lines by result: $(grep -oE 'github ci lane (stored|duplicate|marker)' "$DATA/$name-listener.log" | sort | uniq -c | tr '\n' ' ')"
    echo "nats disconnect/reconnect lines $(grep -ci 'disconnect\|reconnect' "$DATA/$name-listener.log")"
    echo "--- first 30 ERROR lines"
    grep '"level":"ERROR"' "$DATA/$name-listener.log" | awk 'NR <= 30' | cut -c1-600
    echo "--- github publish failed/refused (first 20)"
    grep -E 'github publish (failed|refused)' "$DATA/$name-listener.log" | awk 'NR <= 20' | cut -c1-600
    echo "--- github ci lane lines that are not stored/duplicate/marker (first 40)"
    grep 'github ci lane' "$DATA/$name-listener.log" | grep -vE 'github ci lane (stored|duplicate|marker)' | awk 'NR <= 40' | cut -c1-600
  } > "$OUT/$name-listener-summary.txt" 2>&1
  gzip -c "$DATA/$name-listener.log" > "$DATA/$name-listener.log.gz"
  if [ "$(stat -c %s "$DATA/$name-listener.log.gz")" -lt 400000000 ]; then cp "$DATA/$name-listener.log.gz" "$OUT/"; fi
}

natsc() { "$NATSCLI" --server "$SERVERS" --nkey "$H/cfg/admin.seed" "$@"; }

topo() {
  local bin=$1 word=$2
  shift 2
  "$bin" topology "$word" --servers "$SERVERS" --token-file "$H/cfg/topology-token" --admit-wait 60s "$@"
}

metrics() {
  curl -fsS "http://127.0.0.1:19020/metrics" > "$DATA/metrics.txt" 2> /dev/null
  grep -E '^(envoy_webhook_ci_lane_total|envoy_webhook_deliveries_total|envoy_webhook_body_refused_total|process_cpu_seconds_total|process_resident_memory_bytes|go_memstats_heap_inuse_bytes|go_goroutines)' "$DATA/metrics.txt" > "$OUT/$1-metrics.txt"
}

seqs() {
  echo "$("$BIN/hub" lastseq -dir "$H/cfg" -stream ENVOY_CI_EVENTS) $("$BIN/hub" lastseq -dir "$H/cfg" -stream ENVOY_NOTIFICATIONS | cut -d' ' -f1)"
}
