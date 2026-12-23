# shellcheck shell=bash disable=SC2154 # role_proof_root and role_proof_refuse are the entry's, role_proof_logged and role_proof_out architecture.sh's
# The notice-meaning capture of scripts/e2e/envoy-role-proof.sh, and its check,
# roles-v-notice-meaning. envoy-role-proof.sh sources this file after architecture.sh, whose
# role_proof_logged and role_proof_out it uses, and after it defines role_proof_refuse.
#
# role_proof_capture --kind notice-meaning --head <commit> --out <directory>
#
# builds, from the head's packages/envoy as `git archive` gives it, natsd
# (internal/testnats/cmd/natsd), the unmodified listener (cmd/listener), the probe
# (cmd/role-notice-probe, which calls the one production builder, internal/rolenotice) and, against
# the head's NATS client, the session's relay receiver (relay-receiver.go.txt); then the probe
# twice more, each over a scratch copy of internal/rolenotice with one control patch applied
# (lost-as-expiry.patch, read-state-ignored.patch) through go build -overlay. It starts natsd with
# JetStream on a loopback port the kernel chose and the listener on 127.0.0.1 port 0, with no
# Postgres and no deployed service, has the relay receiver subscribe the sender session's relay
# subject and registers that session as a plugin does (consumer delivery). Each probe build stores
# the dead letter of every case of the head's notice-meaning-cases.json, as git show gives it, on
# the sender's agent subject under a complete notice id of its own, and the receiver keeps each
# frame the listener relays. Every case's record joins its controlled facts, the probe's subject,
# message id, stream and sequence, the listener's frame and the delivered envelope, and the checks
# that its event_id and its dedupe_key are the complete id and its read_state is the case's. The
# capture writes <out>/manifest.json (the runner's private map), <out>/reader-input.json (the blind
# cases a semantic reader judges), <out>/hashes.json (the hashes the reader's report binds to, with
# no label), <out>/cases/, <out>/deliveries/, <out>/facts/, <out>/patches/ and <out>/logs/, where
# logs/facts-table.out is the facts table it read.
#
# role_proof_notice_meaning --head <commit> --capture <directory> --semantic-report <file> --out <directory>
#
# is run --check roles-v-notice-meaning: it reads the capture, the head's
# notice-meaning-cases.json and an independent reader's semantic report, judges no English, and
# writes <out>/notice-meaning.json with each row (notice-meaning.jq) and <out>/logs/.
#
# Exit 0: the capture is complete, or every row passed. Exit 1: a capture check or a row failed,
# each named. Exit 2: refused, or a step that the command needs failed, named with its log.

# lib/rig.sh starts, waits for and stops the capture's processes. It reads root, work, evidence
# and timeout_hook, and calls note and fail.
root=$role_proof_root
work=''
evidence=''
timeout_hook=''
# shellcheck source-path=SCRIPTDIR source=../rig.sh
. "$root/scripts/e2e/lib/rig.sh"

note() { printf '   %s\n' "$*"; }
fail() {
  printf 'envoy-role-proof: capture --kind notice-meaning could not finish: %s\n' "$*" >&2
  exit 2
}

# The pids of the capture's services (start_process sets <name>_pid), and what the capture reads
# back from them.
natsd_pid=''
listener_pid=''
receiver_pid=''
role_proof_nats_url=''
role_proof_listener_url=''

# The builds of the probe, in the order the capture stores their letters: the head's own, and one
# for each control patch of this directory.
role_proof_notice_builds=(correct lost-as-expiry read-state-ignored)
# The fixed seed of the reader input's case ids: each id is the first 12 hexadecimal characters of
# the SHA-256 of "<seed>:<build>:<case>", and the cases are listed in the order of their ids.
role_proof_notice_seed='envoy-role-proof notice-meaning 1'
# The controlled facts of the capture, read at the head the capture builds and the check is held to.
role_proof_notice_table_path=scripts/e2e/lib/role-proof/notice-meaning-cases.json

# The semantic report's format, for the refusals that name it.
role_proof_report_format='one JSON object {head, reader_input_sha256, manifest_sha256, builds: {binaries: [...], patches: [...]}, reader: {agent, model, transcript, transcript_sha256}, cases: [{id, verdicts: {<loss|uncertainty|native>: {verdict: "pass"|"fail", quotes: ["<verbatim>", ...], note}}}]}, with head, the hashes and builds copied from the capture'"'"'s hashes.json (scripts/e2e/docs/envoy-role-proof.md, "The semantic report")'

# role_proof_sha256 FILE prints FILE's SHA-256 in hexadecimal.
role_proof_sha256() {
  local sum
  sum=$(sha256sum <"$1") || return 1
  printf '%s\n' "${sum%% *}"
}

# role_proof_notice_table HEAD writes HEAD's facts table, as git show gives it, to
# <out>/logs/facts-table.out, and refuses a HEAD that holds none, or whose table holds no case or
# names a case with anything but a-z, 0-9 and -.
role_proof_notice_table() {
  local head=$1 table=$role_proof_out/logs/facts-table.out
  role_proof_logged facts-table git -C "$role_proof_root" show "$head:$role_proof_notice_table_path" ||
    role_proof_refuse "--head $head holds no $role_proof_notice_table_path, the notice-meaning proof's controlled facts (logs/facts-table.err)"
  if ! jq -e '(.cases | length) > 0' "$table" >/dev/null 2>&1; then
    role_proof_refuse "--head $head's $role_proof_notice_table_path, the notice-meaning proof's controlled facts, is not readable JSON holding cases"
  fi
  if ! jq -e 'all(.cases[]; (.name | type) == "string" and (.name | test("^[a-z0-9][a-z0-9-]*$")))' "$table" >/dev/null 2>&1; then
    role_proof_refuse "--head $head's $role_proof_notice_table_path names a case that is not a plain name of a-z, 0-9 and -, which the capture writes its files under"
  fi
}

# role_proof_in_work COMMAND... runs COMMAND in the capture's scratch directory, where no
# checkout's .envoy/envoy.json is found.
role_proof_in_work() (
  cd "$work" && exec "$@"
)

# role_proof_capture_cleanup stops what the capture started and removes its scratch directory; the
# capture directory and its logs stay.
role_proof_capture_cleanup() {
  local rc=$?
  trap - EXIT
  set +e
  stop_pid "$receiver_pid"
  stop_pid "$listener_pid"
  stop_pid "$natsd_pid"
  if [ -n "$work" ]; then
    stop_marked_processes "$work" || true
  fi
  if [ -n "$role_proof_work" ]; then
    rm -rf "$role_proof_work"
  fi
  if [ "$rc" != 0 ] && [ -n "$role_proof_out" ]; then
    printf 'envoy-role-proof: the capture'"'"'s commands and services logged to %s/logs\n' "$role_proof_out" >&2
  fi
  exit "$rc"
}

role_proof_capture() {
  local kind='' head_ref='' out_arg=''
  while [ $# -gt 0 ]; do
    case "$1" in
      --kind | --head | --out)
        [ $# -ge 2 ] || role_proof_refuse "$1 takes a value"
        case "$1" in
          --kind) kind=$2 ;;
          --head) head_ref=$2 ;;
          --out) out_arg=$2 ;;
        esac
        shift 2
        ;;
      --kind=*)
        kind=${1#--kind=}
        shift
        ;;
      --head=*)
        head_ref=${1#--head=}
        shift
        ;;
      --out=*)
        out_arg=${1#--out=}
        shift
        ;;
      *) role_proof_refuse "capture takes --kind, --head and --out, not '$1'" ;;
    esac
  done
  case "$kind" in
    notice-meaning) ;;
    '') role_proof_refuse "capture needs --kind <kind>; the one kind of this head is notice-meaning" ;;
    *) role_proof_refuse "unknown capture kind '$kind': the one kind of this head is notice-meaning" ;;
  esac
  [ -n "$head_ref" ] || role_proof_refuse "capture --kind notice-meaning needs --head: the commit whose listener, probe and builder it builds"
  [ -n "$out_arg" ] || role_proof_refuse "capture --kind notice-meaning needs --out: the new or empty directory the capture goes to"
  role_proof_notice_capture "$head_ref" "$out_arg"
}

# role_proof_notice_capture HEAD OUT is capture --kind notice-meaning.
role_proof_notice_capture() {
  local head_ref=$1 out_arg=$2 tool head lib cases
  for tool in git go tar curl jq sha256sum od date; do
    command -v "$tool" >/dev/null || role_proof_refuse "$tool is not on PATH, and capture --kind notice-meaning needs it"
  done
  lib=$role_proof_root/scripts/e2e/lib/role-proof
  head=$(git -C "$role_proof_root" rev-parse --verify --quiet "$head_ref^{commit}") ||
    role_proof_refuse "--head '$head_ref' names no commit the clone at $role_proof_root can read (a shallow clone holds none but its head)"
  role_proof_open_out "$out_arg"
  role_proof_work=$(mktemp -d "${TMPDIR:-/tmp}/envoy-role-proof.XXXXXXXX")
  work=$role_proof_work
  evidence=$role_proof_out
  # Every process the capture starts carries the run's mark (run_marks, lib/process-tree.sh).
  export LEGION_E2E_RUN=$work
  trap role_proof_capture_cleanup EXIT
  role_proof_notice_table "$head"
  cases=$role_proof_out/logs/facts-table.out
  mkdir -p "$work/tree" "$work/bin" "$work/receiver" "$work/faults" \
    "$role_proof_out/facts" "$role_proof_out/patches" "$role_proof_out/deliveries"
  printf 'capture notice-meaning: head %s, out %s\n' "$head" "$role_proof_out"

  # ---- the builds -------------------------------------------------------------------------------
  role_proof_logged git-archive-head git -C "$role_proof_root" archive --format=tar -o "$work/head.tar" "$head" packages/envoy ||
    role_proof_refuse "--head $head: git archive of packages/envoy failed (logs/git-archive-head.err)"
  role_proof_logged tar-head tar -x -f "$work/head.tar" -C "$work/tree" ||
    fail "the head's archive did not unpack (logs/tar-head.err)"
  rm -f "$work/head.tar"
  local envoy=$work/tree/packages/envoy
  if ! { [ -f "$envoy/cmd/role-notice-probe/main.go" ] && [ -f "$envoy/internal/rolenotice/rolenotice.go" ]; }; then
    role_proof_refuse "--head $head holds no packages/envoy/cmd/role-notice-probe or internal/rolenotice, which the capture builds"
  fi
  # Each go command builds the head's packages/envoy as the Envoy image does, as a module of its
  # own: a go.work above a TMPDIR inside a checkout would otherwise take the tree for no module.
  role_proof_logged build-natsd env GOWORK=off GOFLAGS= go -C "$envoy" build -buildvcs=false -o "$work/bin/natsd" ./internal/testnats/cmd/natsd ||
    fail "the head's ./internal/testnats/cmd/natsd did not build (logs/build-natsd.err)"
  role_proof_logged build-fixturebuckets env GOWORK=off GOFLAGS= go -C "$envoy" build -buildvcs=false -o "$work/bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets ||
    fail "the head's ./internal/testnats/cmd/fixturebuckets did not build (logs/build-fixturebuckets.err)"
  role_proof_logged build-listener env GOWORK=off GOFLAGS= go -C "$envoy" build -buildvcs=false -o "$work/bin/envoy-listener" ./cmd/listener ||
    fail "the head's ./cmd/listener did not build (logs/build-listener.err)"
  role_proof_logged build-probe env GOWORK=off GOFLAGS= go -C "$envoy" build -buildvcs=false -o "$work/bin/role-notice-probe" ./cmd/role-notice-probe ||
    fail "the head's ./cmd/role-notice-probe did not build (logs/build-probe.err)"
  cp "$lib/relay-receiver.go.txt" "$work/receiver/main.go"
  role_proof_logged build-relay-receiver env GOWORK=off GOFLAGS= go -C "$envoy" build -buildvcs=false -o "$work/bin/relay-receiver" "$work/receiver/main.go" ||
    fail "the relay receiver did not build against the head's packages/envoy (logs/build-relay-receiver.err)"
  local fault
  for fault in "${role_proof_notice_builds[@]:1}"; do
    role_proof_fault_build "$fault"
  done
  local probe_sum fault_sum
  probe_sum=$(role_proof_sha256 "$work/bin/role-notice-probe")
  for fault in "${role_proof_notice_builds[@]:1}"; do
    fault_sum=$(role_proof_sha256 "$work/bin/role-notice-probe-$fault")
    [ "$fault_sum" != "$probe_sum" ] ||
      fail "the $fault probe is the head's own probe byte for byte ($probe_sum): its patch changed nothing the probe builds"
  done
  note "built natsd, fixturebuckets, the listener, the probe, the relay receiver and the probes of ${role_proof_notice_builds[*]:1} from $head"

  # ---- the services -----------------------------------------------------------------------------
  local sid agent relay nats_address
  sid=$(jq -r '.sender_session' "$cases")
  agent=notifications.agent.$sid
  relay=notifications.envoy.deliver.$sid
  start_process natsd "$work/bin/natsd" -p -1 -store_dir "$work/nats-store"
  await_start natsd "$natsd_pid" 60 "natsd to be ready" grep -q 'Server is ready' "$evidence/logs/natsd.log"
  nats_address=$(report_address "$evidence/logs/natsd.log" 'Listening for client connections on ') ||
    fail "natsd logged no client address (logs/natsd.log)"
  role_proof_nats_url=nats://$nats_address
  # No listener creates a bucket it copies: the capture provisions its own server with them
  # before the listener starts.
  provision_fixture_buckets "$work/bin/fixturebuckets" "$role_proof_nats_url" "$evidence/logs/fixturebuckets.log"
  (
    umask 077
    od -An -N24 -tx1 /dev/urandom | tr -d ' \n' >"$work/envoy-token"
    printf 'Authorization: Bearer %s\n' "$(cat "$work/envoy-token")" >"$work/auth-header"
  )
  # The settings reach the listener through its environment (start_with_settings), so the bearer
  # token is in no process's arguments.
  start_with_settings listener PATH="$PATH" HOME=/nonexistent TMPDIR="$work" LEGION_E2E_RUN="$work" \
    ENVOY_API_TOKEN="$(cat "$work/envoy-token")" ENVOY_MACHINE_ID="envoy-role-proof-$$" \
    ENVOY_LISTEN_HOST=127.0.0.1 PORT=0 NATS_URLS="$role_proof_nats_url" \
    ENVOY_SESSION_LIVE_WINDOW=30m ENVOY_SESSION_GONE_HORIZON=1h \
    -- "$work/bin/envoy-listener"
  await_start listener "$listener_pid" 120 "the listener to serve" role_proof_listener_up
  note "NATS on $role_proof_nats_url, the listener on $role_proof_listener_url"
  start_process receiver "$work/bin/relay-receiver" -url "$role_proof_nats_url" -subject "$relay" -dir "$role_proof_out/deliveries"
  await_start receiver "$receiver_pid" 60 "the relay receiver to subscribe $relay" test -f "$role_proof_out/deliveries/ready"

  # The registration a plugin makes for consumer delivery (packages/envoy-client, subscribeBody):
  # the listener creates the session's consumer on its agent subject and relays it on $relay.
  local body status stream_id
  body=$(jq -cn --arg s "$sid" --arg d "$work" --arg t "$agent" --arg e "envoy-role-proof-$$" \
    '{session_id: $s, dir: $d, topics: [$t], title: "envoy-role-proof notice-meaning sender", driving: true,
      self_subscribed: true, delivery: {consumer: true, epoch: $e}, client_instance_id: "envoy-role-proof-capture",
      host: "envoy-role-proof-capture", plugin: "envoy-role-proof", plugin_version: "notice-meaning"}')
  role_proof_logged register curl -sS --max-time 20 -o "$role_proof_out/logs/register.json" -w '%{http_code}' \
    -X POST -H "@$work/auth-header" -H 'content-type: application/json' --data "$body" \
    "$role_proof_listener_url/v1/interests/subscribe" ||
    fail "the registration of $sid did not reach the listener (logs/register.err)"
  status=$(cat "$role_proof_out/logs/register.out")
  [ "$status" = 200 ] || fail "the listener answered the registration of $sid $status, not 200 (logs/register.json)"
  jq -e --arg r "$relay" '.delivery.mode == "consumer" and .delivery.subject == $r' "$role_proof_out/logs/register.json" >/dev/null ||
    fail "the listener's answer to the registration names no consumer delivery on $relay (logs/register.json)"
  stream_id=$(jq -r '.delivery.stream_id // ""' "$role_proof_out/logs/register.json")
  note "registered $sid for consumer delivery on $relay (stream $stream_id)"

  # ---- the letters ------------------------------------------------------------------------------
  local build probe index=0
  for build in "${role_proof_notice_builds[@]}"; do
    index=$((index + 1))
    role_proof_notice_facts "$cases" "$index" >"$role_proof_out/facts/$build.json"
    probe=$work/bin/role-notice-probe
    [ "$build" = correct ] || probe=$work/bin/role-notice-probe-$build
    role_proof_logged "probe-$build" role_proof_in_work env -i PATH="$PATH" HOME=/nonexistent TMPDIR="$work" \
      LEGION_E2E_RUN="$work" NATS_URLS="$role_proof_nats_url" "$probe" -facts "$role_proof_out/facts/$build.json" -timeout 2m ||
      fail "the $build probe could not store its letters (logs/probe-$build.err)"
  done
  cat "$role_proof_out"/logs/probe-*.out | jq -s -c '[.[].sequence]' >"$work/sequences.json"
  # shellcheck disable=SC2034 # lib/rig.sh's until_true runs it when its wait times out
  timeout_hook=role_proof_relay_progress
  until_true 120 "the listener to relay every stored letter to $sid" role_proof_relayed_all
  stop_pid "$receiver_pid"
  receiver_pid=''

  # ---- the records ------------------------------------------------------------------------------
  local name id sum record_sum envelope_sum
  : >"$work/manifest-cases.jsonl"
  : >"$work/reader-cases.jsonl"
  for build in "${role_proof_notice_builds[@]}"; do
    mkdir -p "$role_proof_out/cases/$build"
    while IFS= read -r name; do
      role_proof_notice_record "$build" "$name" "$agent" "$relay" "$stream_id"
      sum=$(printf '%s' "$role_proof_notice_seed:$build:$name" | sha256sum)
      id=n${sum:0:12}
      record_sum=$(role_proof_sha256 "$role_proof_out/cases/$build/$name.json")
      envelope_sum=$(role_proof_sha256 "$role_proof_out/cases/$build/$name.envelope.json")
      jq -c --arg id "$id" --arg rs "$record_sum" --arg es "$envelope_sum" '
        {id: $id, build, case, notice_id, facts,
         files: [{role: "record", path: "cases/\(.build)/\(.case).json", sha256: $rs},
                 {role: "envelope", path: "cases/\(.build)/\(.case).envelope.json", sha256: $es}],
         passed, failed_checks: [.checks | to_entries[] | select(.key != "delivered_bytes_are_stored_bytes" and .value != true) | .key]}' \
        "$role_proof_out/cases/$build/$name.json" >>"$work/manifest-cases.jsonl"
      jq -c --arg id "$id" '
        {id: $id,
         facts: ({reason: .facts.reason,
                  read_state: (.facts | if has("read_state") then {present: true, value: .read_state} else {present: false} end)}
                 + (if (.facts.facts // "") != "" then {recovery: .facts.facts} else {} end)),
         summary: .payload_summary, body: .payload}
        | .judge = ((if .facts.reason == "lost" then ["loss"] else [] end)
                    + (if .facts.read_state.present then ["uncertainty"] else ["native"] end))' \
        "$role_proof_out/cases/$build/$name.json" >>"$work/reader-cases.jsonl"
    done < <(jq -r '.cases[].name' "$role_proof_out/facts/$build.json")
  done
  role_proof_notice_write "$head" "$cases" "$sid" "$agent" "$relay" "$stream_id"
}

# role_proof_fault_build NAME builds the probe over a scratch copy of the head's
# internal/rolenotice with NAME.patch applied, as $work/bin/role-notice-probe-NAME. The patch may
# change files of packages/envoy/internal/rolenotice alone; the head's tree stays as git archive
# gave it, and the listener never builds over the copy.
role_proof_fault_build() {
  local name=$1 patch scratch added deleted path replace='{}'
  local -a paths=()
  patch=$role_proof_root/scripts/e2e/lib/role-proof/$name.patch
  [ -r "$patch" ] || fail "the control patch $patch is not readable"
  scratch=$work/faults/$name
  mkdir -p "$scratch"
  # git applies a patch outside a repository as patch does; the ceiling keeps it from taking a
  # repository above the scratch directory for the one to apply to.
  role_proof_logged "patch-paths-$name" env GIT_CEILING_DIRECTORIES="$work" git -C "$scratch" apply --numstat "$patch" ||
    fail "git apply --numstat could not read the control patch $name.patch (logs/patch-paths-$name.err)"
  while IFS=$'\t' read -r added deleted path; do
    case "$added$deleted" in *-*) fail "the control patch $name.patch changes $path as a binary file" ;; esac
    case "$path" in
      packages/envoy/internal/rolenotice/*) paths+=("$path") ;;
      *) fail "the control patch $name.patch changes $path, outside packages/envoy/internal/rolenotice" ;;
    esac
  done <"$role_proof_out/logs/patch-paths-$name.out"
  [ "${#paths[@]}" -gt 0 ] || fail "the control patch $name.patch changes no file"
  for path in "${paths[@]}"; do
    [ -f "$work/tree/$path" ] || fail "the control patch $name.patch changes $path, which the head does not hold"
    mkdir -p "$scratch/${path%/*}"
    cp "$work/tree/$path" "$scratch/$path"
    replace=$(jq -c --arg from "$work/tree/$path" --arg to "$scratch/$path" '. + {($from): $to}' <<<"$replace")
  done
  role_proof_logged "patch-$name" env GIT_CEILING_DIRECTORIES="$work" git -C "$scratch" apply --verbose "$patch" ||
    fail "the control patch $name.patch does not apply to the head's internal/rolenotice (logs/patch-$name.err)"
  jq -n --argjson replace "$replace" '{Replace: $replace}' >"$work/faults/$name.overlay.json"
  role_proof_logged "build-probe-$name" env GOWORK=off GOFLAGS= go -C "$work/tree/packages/envoy" build -buildvcs=false \
    -overlay "$work/faults/$name.overlay.json" -o "$work/bin/role-notice-probe-$name" ./cmd/role-notice-probe ||
    fail "the $name probe did not build (logs/build-probe-$name.err)"
  cp "$patch" "$role_proof_out/patches/$name.patch"
}

# role_proof_listener_up succeeds once the listener's log names the port it bound and the listener
# answers an authorised read there, and sets role_proof_listener_url.
role_proof_listener_up() {
  local port
  port=$(report_port "$evidence/logs/listener.log" '"msg":"envoy-listener listening".*"addr":"127\.0\.0\.1:') || return 1
  curl -fsS --max-time 3 -H "@$work/auth-header" "http://127.0.0.1:$port/v1/sessions" >/dev/null || return 1
  role_proof_listener_url=http://127.0.0.1:$port
}

# role_proof_relayed_all succeeds once the receiver has written a frame at every sequence the
# probes stored a letter at.
role_proof_relayed_all() {
  [ -s "$role_proof_out/deliveries/frames.jsonl" ] || return 1
  jq -n -e --slurpfile want "$work/sequences.json" \
    '[inputs | (.headers["Envoy-Stream-Seq"] // [])[0]] as $got | ($want[0] | map(tostring)) - $got | length == 0' \
    "$role_proof_out/deliveries/frames.jsonl" >/dev/null
}

# role_proof_relay_progress is the timeout hook of that wait: the sequences no frame came for.
role_proof_relay_progress() {
  local missing
  missing=$(jq -n -r --slurpfile want "$work/sequences.json" \
    '[inputs | (.headers["Envoy-Stream-Seq"] // [])[0]] as $got | ($want[0] | map(tostring)) - $got | join(" ")' \
    "$role_proof_out/deliveries/frames.jsonl" 2>/dev/null) || missing='all of them (no frame was written)'
  printf 'no frame came for the stored sequences %s (logs/listener.log, logs/receiver.log)\n' "$missing" >&2
}

# role_proof_notice_facts CASES INDEX prints the probe's facts document of the build numbered
# INDEX: each case of CASES under the complete notice id
# role-expired:<publication_prefix><INDEX in 8 digits><publication in 4 digits>:<nonce>, its copy
# a message the sender published to the role.
role_proof_notice_facts() {
  jq --argjson b "$2" '
    .role as $role | .sender_session as $sid | .publication_prefix as $prefix
    | {cases: [.cases[]
        | ({name, notice_id: ("role-expired:" + $prefix + ("00000000" + ($b | tostring))[-8:]
              + ("0000" + (.publication | tostring))[-4:] + ":" + .nonce),
            role: $role, reason}
           + (if has("read_state") then {read_state} else {} end)
           + (if has("recovery") then {facts: .recovery} else {} end)
           + {key: .copy.key, kept_at, dropped_at,
              copy: {event_id: .copy.event_id, source: "agent", source_session: $sid,
                     topic: ("notifications.role." + $role), dedupe_key: ("publish:" + .copy.key),
                     issued_at: ((.kept_at | fromdateiso8601) * 1000), payload_summary: .copy.summary,
                     trace_id: ("trace-" + .copy.event_id)}})]}' "$1"
}

# role_proof_notice_record BUILD CASE AGENT RELAY STREAM_ID writes cases/BUILD/CASE.json and
# cases/BUILD/CASE.envelope.json: the case's facts, the probe's line, the first frame the listener
# relayed at the probe's sequence, and the envelope that frame carried, byte for byte, with the
# record's checks.
role_proof_notice_record() {
  local build=$1 name=$2 dir=$role_proof_out/cases/$1 fact probe sequence frames data
  fact=$(jq -c --arg n "$name" '.cases[] | select(.name == $n)' "$role_proof_out/facts/$build.json")
  probe=$(jq -c --arg n "$name" 'select(.name == $n)' "$role_proof_out/logs/probe-$build.out")
  [ -n "$probe" ] || probe=null
  sequence=$(jq -r '.sequence // ""' <<<"$probe")
  frames=$(jq -s -c --arg s "$sequence" '[.[] | select((.headers["Envoy-Stream-Seq"] // [])[0] == $s)]' \
    "$role_proof_out/deliveries/frames.jsonl")
  data=$(jq -r '.[0].data // ""' <<<"$frames")
  if [ -n "$data" ] && [ -f "$role_proof_out/deliveries/$data" ]; then
    cp "$role_proof_out/deliveries/$data" "$dir/$name.envelope.json"
  else
    : >"$dir/$name.envelope.json"
  fi
  jq -n --arg build "$build" --argjson fact "$fact" --argjson probe "$probe" --argjson frames "$frames" \
    --rawfile raw "$dir/$name.envelope.json" --arg file "cases/$build/$name.envelope.json" \
    --arg sha "$(role_proof_sha256 "$dir/$name.envelope.json")" \
    --arg agent "$3" --arg relay "$4" --arg stream_id "$5" '
    def header($n): (.headers[$n] // [])[0];
    def read_state: if has("read_state") then {present: true, value: .read_state} else {present: false} end;
    (try ($raw | fromjson) catch null) as $parsed
    | (if ($parsed | type) == "object" then $parsed else {} end) as $env
    | ($frames[0] // null) as $f
    | {build: $build, case: $fact.name, notice_id: $fact.notice_id, facts: $fact,
       probe: (if $probe == null then null else ($probe | {subject, nats_msg_id, stream, sequence, duplicate}) end),
       stored_envelope: (if $probe == null then null else $probe.envelope end),
       delivery: (if $f == null then null else
         {relay_subject: $f.subject, subject: ($f | header("Envoy-Subject")),
          stream_seq: ($f | header("Envoy-Stream-Seq")), stream_id: ($f | header("Envoy-Stream-Id")),
          delivered: ($f | header("Envoy-Delivered")), stored_at: ($f | header("Envoy-Stored-At")),
          frame: $f.data, frames: ($frames | length), envelope_file: $file, envelope_sha256: $sha} end),
       payload_summary: $env.payload_summary, payload: $env.payload,
       event_id: $env.event_id, dedupe_key: $env.dedupe_key,
       read_state: (if ($parsed | type) == "object" then ($env | read_state) else null end)}
    | .checks = {
        delivered: ($f != null and ($parsed | type) == "object"),
        stored_once: ($probe != null and $probe.duplicate == false),
        stored_under_notice_id: ($probe != null and $probe.nats_msg_id == $fact.notice_id),
        stored_on_agent_subject: ($probe != null and $probe.subject == $agent),
        relayed_on_relay_subject: ($f != null and $f.subject == $relay),
        delivered_from_agent_subject: ($f != null and ($f | header("Envoy-Subject")) == $agent),
        delivered_from_registered_stream: ($f != null and ($f | header("Envoy-Stream-Id")) == $stream_id),
        event_id_is_notice_id: ($env.event_id == $fact.notice_id),
        dedupe_key_is_notice_id: ($env.dedupe_key == $fact.notice_id),
        read_state_on_wire_is_fact: (($parsed | type) == "object" and ($env | read_state) == ($fact | read_state)),
        delivered_bytes_are_stored_bytes: ($probe != null and $raw == $probe.envelope)}
    | .passed = ([.checks | to_entries[] | select(.key != "delivered_bytes_are_stored_bytes") | .value] | all)' \
    >"$dir/$name.json"
}

# role_proof_helper_hashes prints, for each build, the SHA-256 of each non-test Go file of
# internal/rolenotice that build compiled: the head's own file, or for a control the scratch copy
# its patch changed, which go build -overlay put in the head's file's place.
role_proof_helper_hashes() {
  local helper='{}' build file path compiled
  for build in "${role_proof_notice_builds[@]}"; do
    for file in "$work"/tree/packages/envoy/internal/rolenotice/*.go; do
      case "$file" in *_test.go) continue ;; esac
      path=packages/envoy/internal/rolenotice/${file##*/}
      compiled=$file
      if [ "$build" != correct ] && [ -f "$work/faults/$build/$path" ]; then
        compiled=$work/faults/$build/$path
      fi
      helper=$(jq -c --arg b "$build" --arg p "$path" --arg s "$(role_proof_sha256 "$compiled")" \
        '.[$b][$p] = $s' <<<"$helper")
    done
  done
  printf '%s\n' "$helper"
}

# role_proof_notice_write HEAD CASES SID AGENT RELAY STREAM_ID writes reader-input.json,
# manifest.json and hashes.json from the records, or, where a record's check failed, the manifest
# alone, marked incomplete, and exits 1 naming each failed check.
role_proof_notice_write() {
  local head=$1 cases=$2 failures input_sum='' manifest_sum binary fault patches='{}'
  local -a binaries=()
  for binary in "$work"/bin/*; do
    binaries+=("${binary##*/}" "$(role_proof_sha256 "$binary")")
  done
  # The patch hashes are read from the capture's own copies, which the run hashes again.
  for fault in "${role_proof_notice_builds[@]:1}"; do
    patches=$(jq -c --arg f "$fault" --arg s "$(role_proof_sha256 "$role_proof_out/patches/$fault.patch")" \
      '.[$f] = {path: "patches/\($f).patch", sha256: $s}' <<<"$patches")
  done
  failures=$(jq -s -c '[.[] | select(.passed != true) | "\(.build) \(.case): \(.failed_checks | join(", "))"]' \
    "$work/manifest-cases.jsonl")
  if [ "$failures" = '[]' ]; then
    jq -n --slurpfile table "$cases" --slurpfile cases "$work/reader-cases.jsonl" \
      '{about: $table[0].reader.about, meanings: $table[0].reader.meanings, report: $table[0].reader.report,
        cases: ($cases | sort_by(.id))}' >"$role_proof_out/reader-input.json"
    input_sum=$(role_proof_sha256 "$role_proof_out/reader-input.json")
  fi
  jq -n --arg head "$head" --arg seed "$role_proof_notice_seed" --arg sid "$3" --arg agent "$4" --arg relay "$5" \
    --arg stream_id "$6" --arg input_sum "$input_sum" --arg table_sum "$(role_proof_sha256 "$cases")" \
    --argjson failures "$failures" --argjson patches "$patches" --argjson helper "$(role_proof_helper_hashes)" \
    --slurpfile cases "$work/manifest-cases.jsonl" --args '
    ($ARGS.positional | [range(0; length; 2) as $i | {key: .[$i], value: .[$i + 1]}] | from_entries) as $binaries
    | {kind: "notice-meaning", head: $head, complete: ($failures == []), failures: $failures,
       builds: ["correct", "lost-as-expiry", "read-state-ignored"],
       sender_session: $sid, agent_subject: $agent, relay_subject: $relay, stream_id: $stream_id,
       seed: $seed, facts_table_sha256: $table_sum, binaries: $binaries, helper: $helper, patches: $patches,
       reader_input: (if $input_sum == "" then null else {path: "reader-input.json", sha256: $input_sum} end),
       cases: $cases}' "${binaries[@]}" >"$role_proof_out/manifest.json"
  if [ "$failures" != '[]' ]; then
    jq -r '.[] | "capture: \(.)"' <<<"$failures"
    printf 'capture notice-meaning: FAIL: a case'"'"'s check failed, so no reader input was written (%s/manifest.json)\n' "$role_proof_out"
    exit 1
  fi
  manifest_sum=$(role_proof_sha256 "$role_proof_out/manifest.json")
  jq -n --arg head "$head" --arg manifest_sum "$manifest_sum" --arg input_sum "$input_sum" \
    --slurpfile manifest "$role_proof_out/manifest.json" \
    '{head: $head, manifest_sha256: $manifest_sum, reader_input_sha256: $input_sum,
      binaries: ([$manifest[0].binaries[]] | sort), patches: ([$manifest[0].patches[].sha256] | sort)}' \
    >"$role_proof_out/hashes.json"
  printf 'capture notice-meaning: %s cases of %s builds relayed and recorded (%s/manifest.json)\n' \
    "$(jq '.cases | length' "$role_proof_out/manifest.json")" "${#role_proof_notice_builds[@]}" "$role_proof_out"
  printf 'capture notice-meaning: give the semantic reader %s/reader-input.json and %s/hashes.json, and nothing else of the capture\n' \
    "$role_proof_out" "$role_proof_out"
}

role_proof_notice_meaning() {
  local head_ref='' capture_arg='' report_arg='' out_arg=''
  while [ $# -gt 0 ]; do
    case "$1" in
      --head | --capture | --semantic-report | --out)
        [ $# -ge 2 ] || role_proof_refuse "$1 takes a value"
        case "$1" in
          --head) head_ref=$2 ;;
          --capture) capture_arg=$2 ;;
          --semantic-report) report_arg=$2 ;;
          --out) out_arg=$2 ;;
        esac
        shift 2
        ;;
      --head=*)
        head_ref=${1#--head=}
        shift
        ;;
      --capture=*)
        capture_arg=${1#--capture=}
        shift
        ;;
      --semantic-report=*)
        report_arg=${1#--semantic-report=}
        shift
        ;;
      --out=*)
        out_arg=${1#--out=}
        shift
        ;;
      *) role_proof_refuse "roles-v-notice-meaning takes --head, --capture, --semantic-report and --out, not '$1'" ;;
    esac
  done
  [ -n "$head_ref" ] || role_proof_refuse "roles-v-notice-meaning needs --head: the commit the capture built and the report binds to"
  [ -n "$capture_arg" ] || role_proof_refuse "roles-v-notice-meaning needs --capture: the directory capture --kind notice-meaning wrote"
  [ -n "$report_arg" ] || role_proof_refuse "roles-v-notice-meaning needs --semantic-report: the independent reader's report, $role_proof_report_format"
  [ -n "$out_arg" ] || role_proof_refuse "roles-v-notice-meaning needs --out: the directory notice-meaning.json and logs/ go to"
  local tool head capture report file
  for tool in git jq sha256sum date; do
    command -v "$tool" >/dev/null || role_proof_refuse "$tool is not on PATH, and roles-v-notice-meaning needs it"
  done
  head=$(git -C "$role_proof_root" rev-parse --verify --quiet "$head_ref^{commit}") ||
    role_proof_refuse "--head '$head_ref' names no commit the clone at $role_proof_root can read (a shallow clone holds none but its head)"
  [ -d "$capture_arg" ] || role_proof_refuse "--capture '$capture_arg' is no directory"
  capture=$(cd "$capture_arg" && pwd)
  for file in manifest.json reader-input.json hashes.json; do
    if ! { [ -f "$capture/$file" ] && [ -r "$capture/$file" ]; }; then
      role_proof_refuse "--capture $capture holds no readable $file: capture --kind notice-meaning writes the reader input and the hashes only for a capture whose every check passed"
    fi
  done
  jq -e 'type == "object" and (.cases | type) == "array"' "$capture/manifest.json" >/dev/null 2>&1 ||
    role_proof_refuse "$capture/manifest.json is no JSON object with a cases list"
  jq -e 'type == "object" and (.cases | type) == "array"' "$capture/reader-input.json" >/dev/null 2>&1 ||
    role_proof_refuse "$capture/reader-input.json is no JSON object with a cases list"
  if ! { [ -f "$report_arg" ] && [ -r "$report_arg" ]; }; then
    role_proof_refuse "--semantic-report '$report_arg' is no readable file"
  fi
  report=$(cd "$(dirname "$report_arg")" && pwd)/${report_arg##*/}
  jq -e -s 'length == 1 and (.[0] | type) == "object" and (.[0].cases | type) == "array"' "$report" >/dev/null 2>&1 ||
    role_proof_refuse "--semantic-report $report is not $role_proof_report_format"
  role_proof_open_out "$out_arg"
  role_proof_notice_table "$head"
  printf 'roles-v-notice-meaning: head %s, capture %s, report %s, out %s\n' "$head" "$capture" "$report" "$role_proof_out"

  # What the rows read of the files: the head's facts table, with its SHA-256 and the name of each
  # case it holds, each file the manifest names, with its SHA-256 (null where it is missing or its
  # path leaves the capture), each captured envelope as JSON (null where it is none), the transcript
  # the report names, relative to the report's directory, and the hashes of the manifest, the reader
  # input and the report.
  local path sum transcript transcript_sum=''
  local -a named=() envelopes=()
  mapfile -t named < <(jq -r '[((.cases[] | objects | .files // [] | .[] | objects | .path),
      ((.patches // {}) | objects | .[] | objects | .path)) | strings] | .[]' "$capture/manifest.json")
  mapfile -t envelopes < <(jq -r '[.cases[] | objects | .files // [] | .[] | objects
      | select(.role == "envelope") | .path | strings] | .[]' "$capture/manifest.json")
  : >"$role_proof_out/logs/files.jsonl"
  for path in ${named[@]+"${named[@]}"}; do
    sum=''
    case "$path" in
      /* | .. | ../* | */.. | */../*) ;;
      *) if [ -f "$capture/$path" ]; then sum=$(role_proof_sha256 "$capture/$path"); fi ;;
    esac
    jq -cn --arg p "$path" --arg s "$sum" '{path: $p, sha256: (if $s == "" then null else $s end)}' \
      >>"$role_proof_out/logs/files.jsonl"
  done
  : >"$role_proof_out/logs/envelopes.jsonl"
  for path in ${envelopes[@]+"${envelopes[@]}"}; do
    case "$path" in
      /* | .. | ../* | */.. | */../*) path='' ;;
    esac
    if [ -n "$path" ] && [ -f "$capture/$path" ] &&
      jq -cs --arg p "$path" '{path: $p, envelope: (if length == 1 and (.[0] | type) == "object" then .[0] else null end)}' \
        "$capture/$path" >>"$role_proof_out/logs/envelopes.jsonl" 2>/dev/null; then
      continue
    fi
    [ -z "$path" ] || jq -cn --arg p "$path" '{path: $p, envelope: null}' >>"$role_proof_out/logs/envelopes.jsonl"
  done
  transcript=$(jq -r 'if (.reader | type) == "object" and (.reader.transcript | type) == "string" then .reader.transcript else "" end' "$report")
  if [ -n "$transcript" ]; then
    case "$transcript" in
      /*) ;;
      *) transcript=${report%/*}/$transcript ;;
    esac
    if [ -f "$transcript" ] && [ -r "$transcript" ]; then transcript_sum=$(role_proof_sha256 "$transcript"); fi
  fi
  jq -n --arg head "$head" --arg capture "$capture" --arg report "$report" \
    --arg report_sum "$(role_proof_sha256 "$report")" \
    --arg manifest_sum "$(role_proof_sha256 "$capture/manifest.json")" \
    --arg input_sum "$(role_proof_sha256 "$capture/reader-input.json")" \
    --arg transcript "$transcript" --arg transcript_sum "$transcript_sum" \
    --arg table_path "$role_proof_notice_table_path" --arg table_sum "$(role_proof_sha256 "$role_proof_out/logs/facts-table.out")" \
    --slurpfile table "$role_proof_out/logs/facts-table.out" \
    --slurpfile files "$role_proof_out/logs/files.jsonl" --slurpfile envelopes "$role_proof_out/logs/envelopes.jsonl" \
    '{head: $head, capture: $capture, report: $report, report_sha256: $report_sum,
      manifest_sha256: $manifest_sum, reader_input_sha256: $input_sum,
      facts_table: {path: $table_path, sha256: $table_sum, cases: [$table[0].cases[].name]},
      files: ($files | map({key: .path, value: .sha256}) | from_entries),
      envelopes: ($envelopes | map({key: .path, value: .envelope}) | from_entries),
      transcript: {path: $transcript, sha256: (if $transcript_sum == "" then null else $transcript_sum end)}}' \
    >"$role_proof_out/logs/read.json"

  local rc=0
  role_proof_logged judge jq -n --slurpfile manifest "$capture/manifest.json" \
    --slurpfile input "$capture/reader-input.json" --slurpfile report "$report" \
    --slurpfile read "$role_proof_out/logs/read.json" \
    -f "$role_proof_root/scripts/e2e/lib/role-proof/notice-meaning.jq" || rc=$?
  if [ "$rc" != 0 ]; then
    sed 's/^/  /' "$role_proof_out/logs/judge.err" >&2
    printf 'envoy-role-proof: roles-v-notice-meaning could not run: notice-meaning.jq exited %s (logs/judge.err)\n' "$rc" >&2
    exit 2
  fi
  cp "$role_proof_out/logs/judge.out" "$role_proof_out/notice-meaning.json"
  jq -r '.rows[] | .row as $row | .findings[] | "\($row): \(.)"' "$role_proof_out/notice-meaning.json"
  if [ "$(jq -r '.verdict' "$role_proof_out/notice-meaning.json")" = pass ]; then
    printf 'roles-v-notice-meaning: PASS (%s/notice-meaning.json)\n' "$role_proof_out"
    return 0
  fi
  if jq -e '[.rows[] | select(.row == "completeness" or .row == "provenance" or .row == "binding") | .verdict]
      | any(. == "fail")' "$role_proof_out/notice-meaning.json" >/dev/null; then
    printf 'roles-v-notice-meaning: the semantic report is %s\n' "$role_proof_report_format"
  fi
  printf 'roles-v-notice-meaning: FAIL (%s/notice-meaning.json)\n' "$role_proof_out"
  return 1
}
