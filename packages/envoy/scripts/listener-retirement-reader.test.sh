#!/usr/bin/env bash
# packages/envoy/scripts/listener-retirement-reader.test.sh
#
# Run one group alone: bash scripts/listener-retirement-reader.test.sh <group>
# List the groups: bash scripts/listener-retirement-reader.test.sh --groups
#
# Proves every row of the Retirement state table of INFRA-8590's plan on listener-retirement-reader.sh
# behind fake kubectl, gcloud, gh, curl, nats and dispatch, and a fake date that is the reader's
# clock. Each fake answers from one case directory: a fleet of listener processes
# (lib/listener-retirement-fleet.jq writes their lines, pages and connections at the time each is
# asked), the cluster listing captured from production (testdata/listener-retirement-reader/
# cluster), the deployment repository's stack files (deployment/), GitHub's compare answers
# (compare/), NATS's answers (nats/) and Dispatch's (dispatch/), each with its README naming how it
# was captured. The Jobs the reader creates run their own scripts under sh behind the fake nats, and
# the fake dispatch keeps each document as Dispatch keeps it, so each case reads back what the
# reader wrote. Every case starts from the clean fleet with one thing changed. The inventory group
# holds one row for each rule that builds or reconciles the expected inventory. The controls and
# inventory-controls groups run a copy of the reader with one rule removed against the row that
# exists to catch it, and pass only when that row fails at the rule's own assertion.
set -euo pipefail

readonly groups=(rows records controls inventory inventory-controls)
if [ "$#" -eq 1 ] && [ "$1" = --groups ]; then
  printf '%s\n' "${groups[@]}"
  exit 0
fi
if [ "$#" -ne 1 ] || ! printf '%s\n' "${groups[@]}" | grep -qxF -- "$1"; then
  {
    printf 'usage: bash scripts/listener-retirement-reader.test.sh <group|--groups>; groups: %s\n' "${groups[*]}"
    echo 'Run all: failed=0; for g in $(bash scripts/listener-retirement-reader.test.sh --groups); do bash scripts/listener-retirement-reader.test.sh "$g" || failed=1; done; [ "$failed" = 0 ]'
  } >&2
  exit 2
fi
readonly group=$1

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
readonly here
readonly fixtures="$here/testdata/listener-retirement-reader"
root=$(mktemp -d)
readonly root
trap 'rm -rf "$root"' EXIT
fake() {
  { printf '#!%s\n' "$BASH" && cat; } >"$1"
  chmod +x "$1"
}

# The releases and builds: three real commits of cybermonklabs/legion whose compare answers are
# captured (compare/README.md): new is ahead of old, and the pull request's head is diverged from
# new.
readonly new=398b70c60159342a5175dc81bf6a27d3dfde8aac
readonly old=64b0f34a167996371ad6183a10839efe86303289
readonly diverged=feb49501f8236030f439d13206e783525a92c314
readonly hub_bus="nats://envoy-nats.envoy.svc.cluster.local:4222"
readonly vm_url="https://vm-listener.internal.example:9020"
readonly issue=INFRA-8590
readonly role_doc=test-role-series.md
readonly session_doc=test-session-series.md
# Production records each series on an issue of its own: role on (a test counterpart of)
# INFRA-8593, session on INFRA-8597. The default reading names one issue for both; row_two_issues
# names these two.
readonly role_issue=INFRA-8593
readonly session_issue=INFRA-8597

# --- the fakes ----------------------------------------------------------------------------------
mkdir -p "$root/bin" "$root/natsbin"
fake "$root/bin/date" <<'EOF'
# The reader's clock: FAKE_NOW, unless the call names its own time with -d.
case " $* " in
  *" -d "* | *" --date"*) exec /bin/date "$@" ;;
esac
exec /bin/date -d "@${FAKE_NOW:?}" "$@"
EOF
fake "$root/bin/kubectl" <<'EOF'
printf 'kubectl %s\n' "$*" >>"${FAKE:?}/calls"
args=()
while [ "$#" -gt 0 ]; do
  case "$1" in
    --context) shift 2 ;;
    --request-timeout=*) shift ;;
    *) args+=("$1"); shift ;;
  esac
done
set -- "${args[@]}"
case "$*" in
  "-n envoy get deployment envoy-listener -o json")
    [ ! -e "$FAKE/deployment.fail" ] || { echo "Error from server (Forbidden): deployments.apps \"envoy-listener\" is forbidden" >&2; exit 1; }
    cat "$FIXTURES/cluster/envoy-listener-deployment.json" ;;
  "get pods,deployments,statefulsets --all-namespaces -o json")
    [ ! -e "$FAKE/list.fail" ] || { echo "error: You must be logged in to the server (Unauthorized)" >&2; exit 1; }
    jq --argjson now "$FAKE_NOW" -L "$LIB" --slurpfile fleet "$FAKE/fleet.json" 'include "listener-retirement-fleet";
      .items as $items
      | [$fleet[0].processes[] | select(.vm | not) | select(.omit_pod != true) | current($now)] as $running
      | .items = [($items[] | select(.kind != "Pod")),
          ($running[] | . as $p | ([$items[] | select(.kind == "Pod" and .metadata.namespace == $p.ns and .spec.containers[0].name == $p.container)] | first)
            | .metadata.name = $p.pod
            | .status.containerStatuses[0].state = {running: {startedAt: ($p.start | todate)}}
            | .status.containerStatuses[0].restartCount = ($p.restarts // 0))]' "$FIXTURES/cluster/list.json" ;;
  "-n envoy create -f "*" -o name")
    spec=$5
    name=$(jq -r .metadata.name "$spec")
    what=${name#listener-retirement-}
    what=${what%-*}
    [ ! -e "$FAKE/$what.fail" ] || { echo "Error from server (Forbidden): jobs.batch is forbidden: User cannot create resource \"jobs\" in the namespace \"envoy\"" >&2; exit 1; }
    mkdir -p "$FAKE/jobs" "$FAKE/work"
    jq -r '.spec.template.spec.containers[0].command[2]' "$spec" >"$FAKE/jobs/$name.sh"
    env_args=()
    while IFS= read -r assignment; do env_args+=("$assignment"); done < <(jq -r '.spec.template.spec.containers[0].env[] | "\(.name)=\(.value)"' "$spec")
    env "${env_args[@]}" WORK_DIR="$FAKE/work" PATH="$NATSBIN:$PATH" sh "$FAKE/jobs/$name.sh" >"$FAKE/jobs/$name.log" 2>"$FAKE/jobs/$name.err"
    echo "job.batch/$name" ;;
  "-n envoy get job "*" -o json") echo '{"status":{"succeeded":1}}' ;;
  "-n envoy logs job/"*) cat "$FAKE/jobs/${4#job/}.log" ;;
  "-n envoy delete job "*) : ;;
  "-n envoy get job "*" --ignore-not-found -o name") : ;;
  "-n envoy get pods -l job-name="*" -o name") : ;;
  "-n "*" logs "*)
    ns=$2 pod=$4 since=""
    for a in "$@"; do case "$a" in --since-time=*) since=${a#--since-time=} ;; --previous) echo "previous containers' logs are not kept" >&2; exit 1 ;; esac; done
    jq -c -L "$LIB" --argjson now "$FAKE_NOW" --arg pod "$pod" --arg ns "$ns" --arg since "$since" --slurpfile t "$FIXTURES/cloud-logging/running.json" \
      'include "listener-retirement-fleet"; {processes: [.processes[] | select(.pod == $pod and .ns == $ns)]} | lines($t[0][0]; $since | fromdateiso8601; $now)[] | .jsonPayload' \
      "$FAKE/fleet.json" ;;
  *) echo "fake kubectl: no answer for: $*" >&2; exit 99 ;;
esac
EOF
fake "$root/bin/gcloud" <<'EOF'
printf 'gcloud %s\n' "$*" >>"${FAKE:?}/calls"
[ "$1 $2" = "logging read" ] || { echo "fake gcloud: unexpected command: $*" >&2; exit 2; }
[ ! -e "$FAKE/gcloud.fail" ] || { echo "ERROR: (gcloud.logging.read) PERMISSION_DENIED: Permission denied for all log views." >&2; exit 1; }
filter=$3
from=$(sed -n 's/.*timestamp>="\([^"]*\)".*/\1/p' <<<"$filter")
to=$(sed -n 's/.*timestamp<="\([^"]*\)".*/\1/p' <<<"$filter")
limit=1000
for a in "$@"; do case "$a" in --limit=*) limit=${a#--limit=} ;; esac; done
# The VM listeners' lines, gce_instance lines as Cloud Logging keeps them (cloud-logging/vm.json),
# answer a filter that names their instances.
vm_names=$(sed -n 's/.*resource\.type="gce_instance" AND jsonPayload\.instance=(\([^)]*\)).*/\1/p' <<<"$filter" | grep -o '"[^"]*"' | jq -s -c .)
{
  jq -c -L "$LIB" --arg from "$from" --arg to "$to" --slurpfile t "$FIXTURES/cloud-logging/running.json" \
    'include "listener-retirement-fleet"; lines($t[0][0]; $from | fromdateiso8601; $to | fromdateiso8601)' "$FAKE/fleet.json"
  jq -c -L "$LIB" --arg from "$from" --arg to "$to" --argjson names "$vm_names" --slurpfile t "$FIXTURES/cloud-logging/vm.json" \
    'include "listener-retirement-fleet"; vm_lines($t[0][0]; $from | fromdateiso8601; $to | fromdateiso8601; $names)' "$FAKE/fleet.json"
  for captured in "$FAKE"/captured-*.json; do [ ! -e "$captured" ] || cat "$captured"; done
} | jq -s --arg from "$from" --arg to "$to" --argjson limit "$limit" --slurpfile fleet "$FAKE/fleet.json" '
  add | map(select(.timestamp >= $from and .timestamp <= ($to | sub("Z$"; ".999999999Z"))))
  | map(. as $entry | ([$fleet[0].processes[] | select(.instance == $entry.jsonPayload.instance) | .omit_metric // empty] | first) as $missing
      | if $missing == null then . else
          .jsonPayload.metrics |= (split("\n") | map(select(contains($missing) | not)) | join("\n"))
        end)
  | sort_by(.timestamp) | .[:$limit]'
EOF
fake "$root/bin/gh" <<'EOF'
printf 'gh %s\n' "$*" >>"${FAKE:?}/calls"
[ "$1" = api ] || { echo "fake gh: unexpected command: $*" >&2; exit 2; }
shift
endpoint="" query=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    -H) shift 2 ;;
    --jq) query=$2; shift 2 ;;
    repos/*) endpoint=$1; shift ;;
    *) echo "fake gh: unexpected argument: $1" >&2; exit 2 ;;
  esac
done
path=${endpoint%%\?*}
files="$FAKE/files"
case "$path" in
  repos/example-org/deployment/contents/*)
    file="$files/${path#repos/example-org/deployment/contents/}"
    [ -f "$file" ] || { echo "gh: Not Found (HTTP 404)" >&2; exit 1; }
    [ "$query" = ".encoding, .content" ] || { echo "fake gh: unexpected query $query" >&2; exit 2; }
    echo base64
    base64 -w 76 <"$file" ;;
  repos/example-org/deployment/commits/HEAD) echo eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee ;;
  repos/example-org/deployment/git/trees/*)
    python3 - "$files" "${path##*/}" <<'PY'
import hashlib, json, os, sys
root, sha = sys.argv[1:3]
entries = []
for directory, dirs, names in os.walk(root):
    for name in sorted(dirs + names):
        path = os.path.join(directory, name)
        relative = os.path.relpath(path, root)
        if os.path.isfile(path):
            with open(path, "rb") as handle:
                data = handle.read()
            entries.append({"path": relative, "mode": "100644", "type": "blob", "sha": hashlib.sha1(b"blob %d\0" % len(data) + data).hexdigest()})
        else:
            entries.append({"path": relative, "mode": "040000", "type": "tree", "sha": "0" * 40})
print(json.dumps({"sha": sha, "tree": entries, "truncated": False}))
PY
    ;;
  repos/example-org/deployment/tarball/*)
    tar -czf - --sort=name -C "$files" --transform "s,^\\.,example-org-deployment-${path##*/},S" . ;;
  repos/cybermonklabs/legion/compare/*)
    pair=${path#repos/cybermonklabs/legion/compare/}
    answer="$FAKE/compare/$pair.json"
    [ -f "$answer" ] || answer="$FIXTURES/compare/$pair.json"
    [ -f "$answer" ] || { echo "gh: Not Found (HTTP 404)" >&2; exit 1; }
    jq -c "$query" "$answer" ;;
  *) echo "fake gh: unexpected api call: $endpoint" >&2; exit 2 ;;
esac
EOF
fake "$root/bin/curl" <<'EOF'
printf 'curl %s\n' "$*" >>"${FAKE:?}/calls"
out=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    -o) out=$2; shift 2 ;;
    -w | --max-time) shift 2 ;;
    *) shift ;;
  esac
done
[ ! -e "$FAKE/vm.fail" ] || { echo "curl: (7) Failed to connect to vm-listener.internal.example port 9020" >&2; exit 7; }
jq -r -L "$LIB" --argjson now "$FAKE_NOW" 'include "listener-retirement-fleet";
  [.processes[] | select(.vm) | current($now)] | first | if . == null then error("no VM listener runs") else . end
  | metrics_page(.; $now)' "$FAKE/fleet.json" >"$out" 2>/dev/null ||
  { echo "curl: (7) Failed to connect to vm-listener.internal.example port 9020" >&2; exit 7; }
# vm.nostart: the VM listener's page without the line that names its process start.
[ ! -e "$FAKE/vm.nostart" ] || sed -i '/envoy_listener_start_time_seconds/d' "$out"
printf 200
EOF
fake "$root/natsbin/nats" <<'EOF'
# The fake nats CLI of the reader's Jobs: `nats req --raw [flags] <subject> <payload>`, answered as
# nats-server 2.15.1 answered the same requests (testdata/listener-retirement-reader/nats).
positional=() connection=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    req | --raw) shift ;;
    --replies=* | --timeout=* | --reply-timeout=*) shift ;;
    --connection-name) connection=$2; shift 2 ;;
    --nkey | --inbox-prefix) shift 2 ;;
    *) positional+=("$1"); shift ;;
  esac
done
subject=${positional[0]} payload=${positional[1]:-}
nats_fixtures="$FIXTURES/nats"
case "$subject" in
  '$SYS.REQ.SERVER.PING.CONNZ')
    [ ! -e "$FAKE/connz.fail" ] || { echo "nats: error: nats: no responders available for request" >&2; exit 1; }
    [ ! -e "$FAKE/connz.garbage" ] || { echo "a census answer that is no JSON"; exit 0; }
    offset=$(jq -r .offset <<<"$payload")
    jq -c -L "$LIB" --argjson now "$FAKE_NOW" --argjson offset "$offset" --arg census "$connection" --slurpfile reply "$nats_fixtures/connz-reply.json" 'include "listener-retirement-fleet";
      ([.processes[] | current($now) | select(.conn != false) | . as $p
          | ((if $p.build == null then "" else " \($p.build)" end) as $b
             | "envoy-listener \($p.instance)\($b)", (if $p.vm then empty else "envoy-session-consumers\($b)", "envoy-role-lane\($b)" end))]
        + (.extra_connections // []) + [$census, "@sjawhar/pi-envoy@1.2.3"]) as $names
      | [range(0; $names | length) as $i | {cid: ($i + 1), name: $names[$i], account: "$G", lang: "go", version: "1.55.0"}] as $all
      | (.census_pages // {}) as $pages
      | range(0; (.census_servers // 3)) as $server
      | ($pages[$offset | tostring] // (if $server == 0 then ($all[$offset:]) else [] end)) as $connections
      | $reply[0] | .server.name = "envoy-nats-\($server)" | .server.id = "NSERVER\($server)"
      | .data.offset = $offset | .data.limit = 1024
      | .data.total = (if $server == 0 then ($pages["total@\($offset)"] // $pages.total // ($all | length)) else 0 end)
      | .data.num_connections = ($connections | length)
      | .data.connections = (if $server == 0 then $connections else [] end) | .data.now = ($now | todate)' "$FAKE/fleet.json" ;;
  '$JS.API.CONSUMER.LIST.ENVOY_NOTIFICATIONS')
    [ ! -e "$FAKE/consumers.fail" ] || { echo "nats: error: nats: timeout" >&2; exit 1; }
    jq -c --argjson now "$FAKE_NOW" '(.consumers // ["listener-machine-a"]) as $names | input
      | .total = ($names | length) | .offset = 0 | .limit = 256
      | .consumers = [.consumers[0] as $c | $names[] as $n | $c | .name = $n | .config.durable_name = $n | .ts = ($now | todate)]' \
      "$FAKE/fleet.json" "$nats_fixtures/consumer-list.json" ;;
  '$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS')
    jq -c --argjson now "$FAKE_NOW" '(.takeover // []) as $records | (.scan_clock // "server") as $clock | input
      | .state.subjects = ([$records[] | {key: .subject, value: 1}] | from_entries)
      | .state.num_subjects = ($records | length)
      | .state.first_ts = ((.first_ts_at // 0) | todate)
      | if $clock == "none" then del(.ts) else .ts = ($now | todate) end' "$FAKE/fleet.json" "$nats_fixtures/stream-info.json" ;;
  '$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS')
    seq=$(jq -r .seq <<<"$payload")
    jq -c --argjson seq "$seq" '[.takeover // [] | .[] | select(.seq >= $seq)] | sort_by(.seq) | first as $r | input as $found | input as $none
      | if $r == null then $none
        else $found | .message.subject = $r.subject | .message.seq = $r.seq | .message.time = ($r.at | todate) end' \
      "$FAKE/fleet.json" "$nats_fixtures/msg-get.json" "$nats_fixtures/msg-get-404.json" ;;
  *) echo "nats: error: unexpected subject $subject" >&2; exit 1 ;;
esac
EOF
fake "$root/bin/dispatch" <<'EOF'
# A fake dispatch that keeps each document and file under $FAKE/dispatch/<issue>/<name>, answering
# as Dispatch answered the same calls (testdata/listener-retirement-reader/dispatch).
printf 'dispatch %s\n' "$*" >>"${FAKE:?}/calls"
command=$1
shift
issue="" name="" content="" path="" force=0 precondition=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    --issue) issue=$2; shift 2 ;;
    --artifact | --name) name=$2; shift 2 ;;
    --content-file) content=$2; shift 2 ;;
    --path) path=$2; shift 2 ;;
    --force) force=1; shift ;;
    --precondition-json) precondition=$(jq -r .document <<<"$2"); shift 2 ;;
    --summary) shift 2 ;;
    *) echo "fake dispatch: unexpected argument $1" >&2; exit 2 ;;
  esac
done
# A file's slug is its name with each dot a hyphen; a read names either.
for held in "$FAKE/dispatch/$issue"/*; do
  [ -f "$held" ] && [ "$(basename "$held" | tr . -)" = "$name" ] && name=$(basename "$held")
done
doc="$FAKE/dispatch/$issue/$name"
slug=$(tr . - <<<"$name")
token() { printf 'sha256:%s' "$(sha256sum <"$doc" | cut -d' ' -f1)"; }
case "$command" in
  doc-read)
    if [ ! -f "$doc" ]; then
      echo "document \"$name\" not found by slug; this issue's documents: spec (spec.md), verification-md (verification.md), plan-md (plan.md)"
      exit 1
    fi
    if [ -e "$doc.kind-file" ]; then
      printf 'File %s: application/octet-stream, version 1, %s bytes.\nDocument token: %s\n\n' "$name" "$(wc -c <"$doc")" "$(token)"
      cat "$doc"
    else
      cat "$doc"
      printf '\n\nDocument token: %s\n' "$(token)"
    fi ;;
  artifact)
    [ ! -e "$FAKE/dispatch-down-$issue-$name" ] || { echo "INTERNAL: dispatch could not store the document" >&2; exit 1; }
    [ -z "$path" ] || [ ! -e "$FAKE/dispatch-down-$issue-files" ] || { echo "INTERNAL: dispatch could not store the file" >&2; exit 1; }
    if [ -n "$content" ] && grep -q ' $' "$content"; then
      echo "dispatch artifact was not called: 1 problem" >&2
      echo "- Dispatch stores this text under another spelling" >&2
      exit 2
    fi
    mkdir -p "$(dirname "$doc")"
    kind=doc
    [ -z "$path" ] || kind=file
    if [ -f "$doc" ]; then
      if [ "$force" != 1 ]; then
        echo "dispatch artifact was not called: 1 problem" >&2
        echo "- issue $issue already holds $name (slug $slug, kind $kind) at version 1, which session 00000000-0000-0000-0000-000000000000 wrote. An upload under the name of a $kind the owner already holds is refused" >&2
        exit 2
      fi
      if [ "$precondition" != "$(token)" ]; then
        echo 'PRECONDITION_FAILED: document edit precondition failed: document changed; read the document with `dispatch doc-read`, which prints `Document token: sha256:…`, and upload again naming that token as the upload'"'"'s precondition, `{"document":"sha256:…"}`' >&2
        exit 1
      fi
    fi
    if [ "$kind" = file ]; then
      cp "$path" "$doc"
      touch "$doc.kind-file"
      echo "Uploaded $name as version 1, a file (kind file; artifact slug $slug; dispatch://$issue/artifact/$slug) (not subscribed to $issue; envoy_subscribe notifications.dispatch.issue.INFRA.$issue.> for every event on it)"
    else
      cp "$content" "$doc"
      echo "Uploaded $name, a document (kind doc; dispatch://$issue/artifact/$name)"
    fi ;;
  *) echo "fake dispatch: unexpected command $command" >&2; exit 2 ;;
esac
EOF
export PATH="$root/bin:$PATH" FIXTURES="$fixtures" NATSBIN="$root/natsbin" LIB="$here/lib"

# --- the clean fleet ----------------------------------------------------------------------------
# The three listeners the captured cluster runs (cluster/list.json) and the VM hub's listener the
# deployment declares (deployment/envoy), each at the new build, each started an hour before the
# first reading, none used. The clock starts at t0.
readonly t0=1797112800
clean_fleet() {
  jq -n --argjson t0 "$t0" --arg new "legion@$new" '
    def p($instance; $ns; $container; $machine): {instance: $instance, pod: $instance, ns: $ns, container: $container, machine: $machine,
      start: ($t0 - 3600), end: null, final: true, role: true, vm: false, build: $new, uses: [], drop: []};
    {processes: [p("envoy-listener-gggggggggg-run01"; "envoy"; "envoy-listener"; "machine-a"),
                 p("envoy-nats-listener-hhhhhhhhhh-run01"; "envoy"; "listener"; "machine-b"),
                 p("dispatch-listener-ffffffffff-new00"; "dispatch"; "envoy-listener"; "machine-c"),
                 (p("vm-listener-0"; ""; ""; "machine-d") | .vm = true)]}'
}

# new_case <name>: finishes the case before it, then makes a fresh case directory holding the
# clean fleet and the deployment repository.
new_case() {
  finish_case
  case_open=1
  case_name=$1
  case_failed=0
  case_count=$((case_count + 1))
  FAKE="$root/cases/$(printf '%03d' "$case_count")"
  export FAKE
  mkdir -p "$FAKE/files"
  : >"$FAKE/calls"
  cp -r "$fixtures/deployment/." "$FAKE/files/"
  printf 'module example.org/deployment/envoy\n\ngo 1.27\n' >"$FAKE/files/envoy/go.mod"
  printf 'package main\n\nfunc main() {\n\thub, err := envoygcp.NewNatsHub(ctx, "hub", &envoygcp.NatsHubArgs{})\n\t_, _ = hub, err\n}\n' >"$FAKE/files/envoy/main.go"
  clean_fleet >"$FAKE/fleet.json"
  FAKE_NOW=$t0
  export FAKE_NOW
}

# fleet <jq>: changes the case's fleet by a jq expression.
fleet() {
  jq "$@" "$FAKE/fleet.json" >"$FAKE/fleet.tmp" && mv "$FAKE/fleet.tmp" "$FAKE/fleet.json"
}

readonly default_args=(--context example-cluster --deployment example-org/deployment
  --measurement-release "$old" --caller-release "$old"
  --role-issue "$issue" --role-document "$role_doc" --session-issue "$issue" --session-document "$session_doc"
  --hub-statefulset envoy-nats --logging-project example-project --logging-cluster example-cluster
  --bus-alias "$hub_bus" --vm-listener "vm-listener-0=$vm_url")

# reading [args]: one run of the reader at FAKE_NOW, with the default arguments unless args are
# given; sets status and out.
reader="$here/listener-retirement-reader.sh"
reading() {
  out="$FAKE/out.$((++reading_count))"
  set +e
  if [ "$#" -gt 0 ]; then
    bash "$reader" "$@" >"$out" 2>"$out.err"
  else
    bash "$reader" "${default_args[@]}" --since "$(/bin/date -u -d "@$((FAKE_NOW - 3600))" +%Y-%m-%dT%H:%M:%SZ)" >"$out" 2>"$out.err"
  fi
  status=$?
  set -e
}

fail() {
  echo "FAIL: $case_name: $*" >&2
  case_failed=1
}
expect_status() { [ "$status" = "$1" ] || fail "exit $status, want $1"; }
expect_line() { grep -qF -- "$1" "$out" || fail "no line holds: $1"; }
expect_no_line() { ! grep -qF -- "$1" "$out" || fail "a line holds: $1 ($(grep -F -- "$1" "$out" | head -n 1))"; }
expect_verdicts() {
  grep -q "^ROLE: $1" "$out" || fail "the role series reads $(grep '^ROLE:' "$out" || echo nothing), want $1"
  grep -q "^SESSION: $2" "$out" || fail "the session series reads $(grep '^SESSION:' "$out" || echo nothing), want $2"
}
# finish_case counts the open case, printing its output when it failed.
finish_case() {
  [ "$case_open" = 1 ] || return 0
  case_open=0
  if [ "$case_failed" = 0 ]; then
    echo "ok: $case_name"
    passed=$((passed + 1))
  else
    sed 's/^/  out: /' "$out" >&2
    sed 's/^/  err: /' "$out.err" >&2
    failed=$((failed + 1))
  fi
}
case_open=0
case_count=0
reading_count=0
passed=0
failed=0

# A minute line of the first listener a few minutes into the first window.
readonly minute=$((t0 - 3600 + 5 + 60 * 40))

# --- the rows -----------------------------------------------------------------------------------
# Each row_* function is one row of the Retirement state table, against the reader at $reader.
row_clean() {
  new_case "complete inventory, every minute, no use, daily scans, seven days after the releases, empty s- consumers, complete census: role CLEAN, session CLEAN"
  local day
  for day in 0 1 2 3 4 5 6 7; do
    FAKE_NOW=$((t0 + day * 86400))
    reading
    [ "$day" = 7 ] || grep -q '^ROLE: NOT YET' "$out" || { fail "day $day: $(grep -E '^(ROLE|SESSION|UNKNOWN|USE)' "$out" | head -n 3 | tr '\n' ' ')"; break; }
  done
  expect_status 0
  expect_verdicts CLEAN CLEAN
}
row_silent_listener() {
  new_case "a listener the cluster runs that reports no metric: its coverage UNKNOWN, both series restart"
  fleet '.processes[1].silent = true | .processes |= map(if .silent then .drop = [range(.start + 5; .start + 86400 * 9; 60)] else . end)'
  reading
  expect_status 3
  expect_line "UNKNOWN: role: envoy-nats-listener-hhhhhhhhhh-run01 serves in envoy"
  expect_line "UNKNOWN: session: envoy-nats-listener-hhhhhhhhhh-run01 serves in envoy"
  expect_verdicts UNKNOWN UNKNOWN
  new_case "an inventoried pod disappears from the observed Kubernetes list: its controller and census keep both series UNKNOWN"
  reading
  expect_verdicts "NOT YET" "NOT YET"
  FAKE_NOW=$((t0 + 3600))
  fleet '.processes[0].omit_pod = true'
  reading
  expect_status 3
  expect_line "UNKNOWN: role: the census lists the listener connection envoy-listener envoy-listener-gggggggggg-run01"
  expect_line "UNKNOWN: role: the Deployment envoy/envoy-listener wants 1 listener(s) and runs 0"
  expect_line "UNKNOWN: session: the Deployment envoy/envoy-listener wants 1 listener(s) and runs 0"
  expect_line "ROLE: UNKNOWN: the clean interval restarts at"
  expect_line "SESSION: UNKNOWN: the clean interval restarts at"
  expect_verdicts UNKNOWN UNKNOWN
}
row_silent_vm() {
  new_case "a serving VM the deployment declares, with no /metrics read: UNKNOWN"
  reading
  expect_verdicts "NOT YET" "NOT YET"
  FAKE_NOW=$((t0 + 3600))
  reading "${default_args[@]:0:$((${#default_args[@]} - 2))}" --since "$(/bin/date -u -d "@$((FAKE_NOW - 3600))" +%Y-%m-%dT%H:%M:%SZ)"
  expect_status 3
  expect_line "the deployment declares the VM hub, whose listener serves, and no --vm-listener's /metrics was read"
  expect_verdicts UNKNOWN UNKNOWN
  expect_line "ROLE: UNKNOWN: the clean interval restarts at"
  expect_line "SESSION: UNKNOWN: the clean interval restarts at"
}
row_missed_minute() {
  new_case "one missing minute line of one process: UNKNOWN for that minute, both series restart"
  fleet --argjson m "$minute" '.processes[0].drop = [$m]'
  reading
  expect_status 3
  expect_line "UNKNOWN: role: envoy-listener-gggggggggg-run01 logged no line from $(/bin/date -u -d "@$((minute - 60))" +%Y-%m-%dT%H:%M:%SZ) to $(/bin/date -u -d "@$((minute + 60))" +%Y-%m-%dT%H:%M:%SZ)"
  expect_verdicts UNKNOWN UNKNOWN
}
row_short_process() {
  # The first listener's pod restarts twice: a process that starts and stops within one minute runs
  # between the first and the one that runs now, all of the one pod and build.
  new_case "a process that starts and ends between two scheduled minutes: covered by its start and last lines"
  fleet --argjson s "$((t0 - 1800))" '.processes[0] as $p | .processes[0].end = $s
    | .processes += [($p | .start = $s + 10 | .end = $s + 50), ($p | .start = $s + 120 | .restarts = 2)]'
  reading
  expect_no_line "ended with no last line"
  expect_no_line "UNKNOWN: session"
  expect_verdicts "NOT YET" "NOT YET"
  new_case "a process that starts and ends between two minutes with no last line: the time after its last line is UNKNOWN"
  fleet --argjson s "$((t0 - 1800))" '.processes[0] as $p | .processes[0].end = $s
    | .processes += [($p | .start = $s + 10 | .end = $s + 50 | .final = false), ($p | .start = $s + 120 | .restarts = 2)]'
  reading
  expect_line "UNKNOWN: session: envoy-listener-gggggggggg-run01 ended with no last line after $(/bin/date -u -d "@$((t0 - 1800 + 15))" +%Y-%m-%dT%H:%M:%SZ)"
  expect_verdicts UNKNOWN UNKNOWN
  new_case "a process whose role counts shutdown line carries no final: the time after its last role counts line is UNKNOWN, its collector covered"
  # INFRA-8588 plan v20 gives the role counts' shutdown line final (true); a build without it ends
  # its role counts uncovered, whatever its collector's last line says.
  fleet --argjson s "$((t0 - 1800))" '.processes[0] as $p | .processes[0].end = $s
    | .processes += [($p | .start = $s + 10 | .end = $s + 50 | .role_final = false), ($p | .start = $s + 120 | .restarts = 2)]'
  reading
  expect_line "UNKNOWN: role: envoy-listener-gggggggggg-run01 (listener role retirement counts) ended with no last line after $(/bin/date -u -d "@$((t0 - 1800 + 50))" +%Y-%m-%dT%H:%M:%SZ)"
  expect_no_line "UNKNOWN: session"
  expect_verdicts UNKNOWN "NOT YET"
  new_case "a process's only observed physical count is at its start: role use, not an assumed zero"
  fleet --argjson s "$((t0 - 200))" '.processes[0].start = $s | .processes[0].first_delay = 0
    | .processes[0].drop = [range($s + 60; $s + 300; 60)]
    | .processes[0].uses = [{at: $s, series: "envoy_role_lane_arrivals", labels: {family: "role"}, n: 1}]'
  reading
  expect_status 1
  expect_line "USE: role: role-lane arrivals: envoy_role_lane_arrivals rose by 1 at envoy-listener-gggggggggg-run01"
  expect_verdicts USE "NOT YET"
}
row_missed_startup() {
  new_case "a process whose first line comes ten minutes after its start: the minutes from its start are UNKNOWN"
  # The first listener restarts; the new process's first ten minute lines are lost, so its first
  # line comes long after its start.
  local r=$((t0 - 1800))
  fleet --argjson r "$r" '.processes[0] as $p | .processes[0].end = $r
    | .processes += [$p | .start = $r + 2 | .restarts = 1 | .drop = [range($r + 7; $r + 600; 60)]]'
  reading
  expect_line "UNKNOWN: session: envoy-listener-gggggggggg-run01 started at $(/bin/date -u -d "@$((r + 2))" +%Y-%m-%dT%H:%M:%SZ) and logged its first line at $(/bin/date -u -d "@$((r + 607))" +%Y-%m-%dT%H:%M:%SZ)"
  expect_verdicts UNKNOWN UNKNOWN
}
row_vm_cadence() {
  new_case "a VM listener seen at its lines in Cloud Logging (captured gce_instance lines): covered between daily runs"
  reading
  FAKE_NOW=$((t0 + 86400))
  reading
  expect_no_line "vm-listener-0 was seen at"
  expect_no_line "UNKNOWN: session"
  expect_verdicts "NOT YET" "NOT YET"
  grep -qF 'resource.type="gce_instance" AND jsonPayload.instance=("vm-listener-0")' "$FAKE/calls" ||
    fail "the reader did not ask Cloud Logging for the VM listener's lines"
  new_case "a VM listener whose lines do not reach Cloud Logging, read by daily runs: the minutes between its reads are UNKNOWN"
  fleet '.processes[3].logged = false'
  reading
  FAKE_NOW=$((t0 + 86400))
  reading
  expect_line "UNKNOWN: session: vm-listener-0 was seen at $(/bin/date -u -d "@$t0" +%Y-%m-%dT%H:%M:%SZ) and was next seen at $(/bin/date -u -d "@$((t0 + 86400))" +%Y-%m-%dT%H:%M:%SZ)"
  expect_verdicts UNKNOWN UNKNOWN
  new_case "a VM listener whose lines do not reach Cloud Logging, read by a run every minute: covered between its reads"
  fleet '.processes[3].logged = false'
  reading
  FAKE_NOW=$((t0 + 60))
  reading
  expect_no_line "vm-listener-0 was seen at"
  expect_verdicts "NOT YET" "NOT YET"
}
row_killed() {
  new_case "a process whose last line is missing (captured: a rollout replaced dispatch's listener before it wrote one): the time after its last minute line is UNKNOWN"
  # The capture of 2026-12-12 (cloud-logging/replace.json): the old pod's minute lines, then the new
  # pod, which the fleet runs from its own start, 1797040668. The old pod's real lines count real
  # old-form names, which the window judges too.
  cp "$fixtures/cloud-logging/replace.json" "$FAKE/captured-replace.json"
  FAKE_NOW=1797041100
  fleet --argjson now "$FAKE_NOW" '.processes |= map(.start = $now - 7200 | if .instance == "dispatch-listener-ffffffffff-new00" then .start = 1797040668 else . end)'
  reading "${default_args[@]}" --since "2026-12-12T01:54:00Z"
  expect_line "UNKNOWN: session: dispatch-listener-eeeeeeeeee-old00 ended with no last line after 2026-12-12T01:56:51Z"
  expect_no_line "SESSION: NOT YET"
  expect_no_line "SESSION: CLEAN"
}
row_reset() {
  new_case "a counter reset (its start changed): covered from the new start, the time before judged on its own"
  fleet --argjson r "$((t0 - 1800))" '.processes[0] as $p | .processes[0].end = $r | .processes += [$p | .start = $r + 2 | .restarts = 1]'
  reading
  expect_no_line "UNKNOWN: session"
  expect_verdicts "NOT YET" "NOT YET"
  new_case "a counter reset whose old process wrote no last line (captured restart of 2026-11-28): the old process's tail is UNKNOWN, the new one covered"
  cp "$fixtures/cloud-logging/restart.json" "$FAKE/captured-restart.json"
  FAKE_NOW=1795860400
  fleet '.processes |= map(select(.ns != "envoy")) | .processes += [{instance: "envoy-listener-cccccccccc-rst00", pod: "envoy-listener-cccccccccc-rst00", ns: "envoy", container: "envoy-listener", machine: "machine-a", start: 1795860189, end: null, role: false, vm: false, build: "legion@'"$new"'", uses: [], drop: [range(1795860189; 1795860400)], restarts: 1}]'
  reading "${default_args[@]}" --since "2026-11-28T10:00:30Z"
  expect_line "UNKNOWN: session: envoy-listener-cccccccccc-rst00 ended with no last line after 2026-11-28T10:02:23Z"
  expect_no_line "UNKNOWN: session: envoy-listener-cccccccccc-rst00 has logged no line"
}
row_replacement() {
  new_case "a replacement pod: the old and the new process both covered"
  # A run reads the old pod while it serves; a rollout replaces it, the new pod starting 20 s before
  # the old one stops; the next run covers both.
  local r=$((t0 - 1800))
  fleet --argjson r "$r" '.processes[0] as $p | .processes[0].end = $r | .processes += [$p | .instance = "envoy-listener-gggggggggg-run02" | .pod = .instance | .start = $r - 20]'
  FAKE_NOW=$((r - 600))
  reading
  FAKE_NOW=$t0
  reading
  expect_no_line "UNKNOWN: session"
  expect_no_line "UNKNOWN: role"
  expect_verdicts "NOT YET" "NOT YET"
}
row_malformed() {
  new_case "a malformed role-lane arrival (the physical count rises, the decoded count does not): role use"
  fleet --argjson m "$minute" '.processes[0].uses = [{at: $m, series: "envoy_role_lane_arrivals", labels: {family: "role"}, n: 1}]'
  reading
  expect_status 1
  expect_line "USE: role: role-lane arrivals: envoy_role_lane_arrivals rose by 1 at envoy-listener-gggggggggg-run01"
  expect_verdicts USE "NOT YET"
}
row_outside_publisher() {
  new_case "a publish from an outside publisher on a role subject: role use"
  fleet --argjson m "$minute" '.processes[1].uses = [{at: $m, series: "envoy_role_lane_arrivals", labels: {family: "role"}, n: 1},
    {at: $m, series: "envoy_listener_legacy_subjects_total", labels: {kind: "role_read"}, n: 1}]'
  reading
  expect_status 1
  expect_line "USE: role: role-lane arrivals"
  expect_line "USE: role: decoded role-lane and holder reads"
  expect_verdicts USE "NOT YET"
}
row_routes() {
  new_case "a route counter rise on /v1/interests/subscribe or /v1/messages/send: session use"
  fleet --argjson m "$minute" '.processes[2].uses = [{at: $m, series: "envoy_listener_requests_total", labels: {credential: "broker", path: "/v1/messages/send"}, n: 2},
    {at: ($m + 60), series: "envoy_listener_requests_total", labels: {credential: "broker", path: "/v1/interests/subscribe"}, n: 1}]'
  reading
  expect_status 1
  expect_line "USE: session: send: envoy_listener_requests_total{path=/v1/messages/send} rose by 2"
  expect_line "USE: session: registration and heartbeat: envoy_listener_requests_total{path=/v1/interests/subscribe} rose by 1"
  expect_line "USE: role: renewals"
  expect_verdicts USE USE
}
row_relay() {
  new_case "the relay-socket gauge above zero: session use"
  fleet --argjson m "$minute" '.processes[0].uses = [{at: $m, series: "envoy_listener_relay_sockets", labels: {}, n: 1}, {at: ($m + 120), series: "envoy_listener_relay_sockets", labels: {}, n: -1}]'
  reading
  expect_status 1
  expect_line "USE: session: edge relay: envoy_listener_relay_sockets reads 1 at envoy-listener-gggggggggg-run01"
  expect_verdicts "NOT YET" USE
}
row_scan_missed() {
  new_case "a take-over scan missing for over 24 hours: role UNKNOWN, restart"
  reading
  FAKE_NOW=$((t0 + 86400 + 3600))
  reading
  expect_line "UNKNOWN: role: no take-over scan read the records from"
  expect_verdicts UNKNOWN "NOT YET"
}
row_scan_clock() {
  new_case "a take-over scan whose answer carries no server time: role UNKNOWN, never the reader's clock"
  fleet '.scan_clock = "none"'
  reading
  expect_line "UNKNOWN: role: the take-over scan's answer carries no server time (ts)"
  expect_verdicts UNKNOWN "NOT YET"
}
row_takeover_record() {
  new_case "a take-over record stored in the window: role use"
  fleet --argjson m "$minute" '.takeover = [{subject: "notifications.envoy.takeover.reviewer", seq: 41, at: $m}]'
  reading
  expect_line "USE: role: take-over records: notifications.envoy.takeover.reviewer (stream sequence 41)"
  expect_verdicts USE "NOT YET"
}
row_consumers() {
  new_case "an s-<session> consumer remains: session use"
  fleet '.consumers = ["listener-machine-a", "s-session-capture"]'
  reading
  expect_line "USE: session: session consumers: s-session-capture remains on ENVOY_NOTIFICATIONS"
  expect_verdicts "NOT YET" USE
  new_case "the consumer list cannot be read: session UNKNOWN"
  touch "$FAKE/consumers.fail"
  reading
  expect_line "UNKNOWN: session: the consumer list could not be read"
  expect_verdicts "NOT YET" UNKNOWN
}
row_inputs_absent() {
  new_case "production inputs absent (INFRA-8588's line not logged): role UNKNOWN, recorded"
  fleet '.processes |= map(.role = false)'
  reading
  expect_line "logs no listener role retirement counts line (dispatch://INFRA-8588/artifact/plan-md@v20, ## Measurement contract): the production input is absent"
  expect_verdicts UNKNOWN "NOT YET"
  [ -s "$FAKE/dispatch/$issue/$role_doc" ] || fail "the role series' UNKNOWN was not recorded"
  new_case "one required physical metric is absent while the other role counts remain: role UNKNOWN, session interval kept"
  reading
  expect_verdicts "NOT YET" "NOT YET"
  FAKE_NOW=$((t0 + 3600))
  fleet '.processes[0].omit_metric = "envoy_role_lane_arrivals"'
  reading
  expect_status 3
  expect_line "carries no envoy_role_lane_arrivals"
  expect_line "ROLE: UNKNOWN: the clean interval restarts at"
  expect_verdicts UNKNOWN "NOT YET"
  awk '/^```json$/ {getline; print}' "$FAKE/dispatch/$issue/$role_doc" | tail -n 1 >"$FAKE/metric.record"
  read_evidence "$FAKE/metric.record" >"$FAKE/metric.run" || fail "the missing-metric run's complete evidence could not be read back"
  jq -e '
    [.input.logs.entries[] | select(.instance == "envoy-listener-gggggggggg-run01" and .kind == "role_counts") | .metrics] as $lines
    | ($lines | length) > 0 and all($lines[];
        (contains("envoy_role_lane_arrivals") | not)
        and contains("envoy_role_publish_attempts")
        and contains("envoy_role_exception_publish_attempts")
        and contains("envoy_role_takeover_reads"))' "$FAKE/metric.run" >/dev/null ||
    fail "the recorded role counts do not omit exactly the required arrivals family while retaining the other physical families"
  local missing
  for missing in 'envoy_role_lane_arrivals{family="role"}' 'envoy_role_takeover_reads 0'; do
    new_case "a required physical sample is absent but its TYPE header remains: $missing"
    reading
    expect_verdicts "NOT YET" "NOT YET"
    FAKE_NOW=$((t0 + 3600))
    fleet --arg missing "$missing" '.processes[0].omit_metric = $missing'
    reading
    expect_status 3
    expect_line "carries no envoy_role_"
    expect_line "ROLE: UNKNOWN: the clean interval restarts at"
    expect_verdicts UNKNOWN "NOT YET"
  done
  new_case "the relay gauge sample is absent but its TYPE header remains: only session coverage restarts"
  reading
  expect_verdicts "NOT YET" "NOT YET"
  FAKE_NOW=$((t0 + 3600))
  fleet '.processes[0].omit_metric = "envoy_listener_relay_sockets 0"'
  reading
  expect_status 3
  expect_line "carries no envoy_listener_relay_sockets"
  expect_verdicts "NOT YET" UNKNOWN
}
row_no_build() {
  new_case "a serving connection that names no build: that process's release UNKNOWN, no clean start"
  fleet '.processes[2].build = null'
  reading
  expect_line "UNKNOWN: session: dispatch-listener-ffffffffff-new00's build is unknown"
  expect_verdicts UNKNOWN UNKNOWN
}
row_unknown_connection() {
  new_case "a listener connection of the census that no inventory names: coverage UNKNOWN, both restart"
  fleet '.extra_connections = ["envoy-listener envoy-listener-zzzzzzzzzz-gone0 legion@'"$new"'"]'
  reading
  expect_line "UNKNOWN: role: the census lists the listener connection envoy-listener envoy-listener-zzzzzzzzzz-gone0"
  expect_verdicts UNKNOWN UNKNOWN
  new_case "an inventoried listener loses its classified census connection: both series UNKNOWN, intervals restart"
  reading
  expect_verdicts "NOT YET" "NOT YET"
  FAKE_NOW=$((t0 + 3600))
  fleet '.processes[0].conn = false'
  reading
  expect_status 3
  expect_line "envoy-listener-gggggggggg-run01 serves, and no connection of the census names it with its build"
  expect_line "ROLE: UNKNOWN: the clean interval restarts at"
  expect_line "SESSION: UNKNOWN: the clean interval restarts at"
  expect_verdicts UNKNOWN UNKNOWN
}
row_census() {
  new_case "a census read that fails: coverage UNKNOWN, both restart"
  touch "$FAKE/connz.fail"
  reading
  expect_line "UNKNOWN: session: the census page at offset 0 failed"
  expect_verdicts UNKNOWN UNKNOWN
  new_case "a census whose pages moved between reads: coverage UNKNOWN, both restart"
  fleet '.census_pages = {"total": 2000, "0": [range(1; 1025) | {cid: ., name: "client-\(.)"}], "1023": [range(1030; 1100) | {cid: ., name: "client-\(.)"}]}'
  reading
  expect_line "moved between its pages: the page at offset 1023 does not begin with the connection the page before ended on"
  expect_verdicts UNKNOWN UNKNOWN
}
row_behind() {
  new_case "a serving process whose build is behind --measurement-release: its minutes do not count, the interval starts after it is gone"
  fleet '.processes[0].build = "legion@'"$old"'"'
  reading "${default_args[@]}" --measurement-release "$new" --since "$(/bin/date -u -d "@$((FAKE_NOW - 3600))" +%Y-%m-%dT%H:%M:%SZ)"
  expect_line "RELEASE: session: envoy-listener-gggggggggg-run01 runs legion@$old, behind the measurement release $new"
  expect_line "SESSION: NOT YET: clean from $(/bin/date -u -d "@$((t0 - 180))" +%Y-%m-%dT%H:%M:%SZ)"
}
row_behind_caller() {
  local releases release
  local -a versions caller_args
  for releases in "$new" "$old $new" "$new $old"; do
    read -r -a versions <<< "$releases"
    caller_args=()
    for release in "${versions[@]}"; do
      caller_args+=(--caller-release "$release")
    done
    new_case "a serving process at the measurement release but behind one of the caller releases ($releases): its minutes do not count"
    fleet '.processes[0].build = "legion@'"$old"'"'
    reading --context example-cluster --deployment example-org/deployment \
      --measurement-release "$old" "${caller_args[@]}" \
      --role-issue "$issue" --role-document "$role_doc" --session-issue "$issue" --session-document "$session_doc" \
      --hub-statefulset envoy-nats --logging-project example-project --logging-cluster example-cluster \
      --bus-alias "$hub_bus" --vm-listener "vm-listener-0=$vm_url" \
      --since "$(/bin/date -u -d "@$((FAKE_NOW - 3600))" +%Y-%m-%dT%H:%M:%SZ)"
    expect_line "RELEASE: session: envoy-listener-gggggggggg-run01 runs legion@$old, behind the caller release $new"
    expect_line "SESSION: NOT YET: clean from $(/bin/date -u -d "@$((t0 - 180))" +%Y-%m-%dT%H:%M:%SZ)"
  done
}
row_before_release() {
  new_case "clean minutes that begin before --measurement-release: the interval starts at the release, not at the first clean minute"
  local release=$((t0 - 1800))
  fleet --argjson r "$release" --arg old "legion@$old" '.processes[0] as $p | .processes[0].end = $r | .processes[0].build = $old
    | .processes[0].instance = "envoy-listener-gggggggggg-old00" | .processes[0].pod = .processes[0].instance
    | .processes += [$p | .start = $r - 20]'
  # A run reads the old pod, at the build before the release, while it serves; the release replaces
  # it, and the next run finds the series clean from the old pod's end alone.
  FAKE_NOW=$((release - 600))
  reading "${default_args[@]/$old/$new}" --since "$(/bin/date -u -d "@$((FAKE_NOW - 3600))" +%Y-%m-%dT%H:%M:%SZ)"
  expect_line "RELEASE: session: envoy-listener-gggggggggg-old00 runs legion@$old"
  FAKE_NOW=$t0
  reading "${default_args[@]/$old/$new}"
  expect_line "SESSION: NOT YET: clean from $(/bin/date -u -d "@$release" +%Y-%m-%dT%H:%M:%SZ)"
  expect_line "ROLE: NOT YET: clean from $(/bin/date -u -d "@$release" +%Y-%m-%dT%H:%M:%SZ)"
}
# read_evidence <record>: reads back, through Dispatch, each file the record (a JSON file) names,
# checks each against its sha256 and the whole against the evidence's, and prints the run they hold,
# put back together: its first line, with its input's log lines in place.
read_evidence() {
  local uri sha
  : >"$FAKE/evidence.read"
  while IFS=$'\t' read -r uri sha; do
    if ! dispatch doc-read --issue "$issue" --artifact "${uri##*/}" >"$FAKE/part.read" 2>&1; then
      fail "dispatch doc-read of $uri: $(sed -n 1p "$FAKE/part.read")"
      return 1
    fi
    grep -qxF "Document token: sha256:$sha" "$FAKE/part.read" || fail "$uri reads back with a token other than its record's sha256 $sha"
    tail -n +4 "$FAKE/part.read" >>"$FAKE/evidence.read"
  done < <(jq -r '.evidence.parts[] | [.uri, .sha256] | @tsv' "$1")
  [ "$(sha256sum <"$FAKE/evidence.read" | cut -d' ' -f1)" = "$(jq -r .evidence.sha256 "$1")" ] ||
    fail "the files of $(jq -r '.evidence.parts[0].uri' "$1") put together are not the evidence the record names"
  jq -s 'if .[0].entries != length - 1 then error("the evidence holds \(length - 1) log lines, its first line says \(.[0].entries)") else . end
    | . as $all | $all[0] | .input.logs.entries = $all[1:]' "$FAKE/evidence.read"
}
row_recording() {
  new_case "any run: each series appended to its own document with its sources, covered intervals and findings, and the run whole (complete input, output and route manifest) in files it names"
  reading
  FAKE_NOW=$((t0 + 3600))
  reading
  local doc n
  for doc in "$role_doc" "$session_doc"; do
    [ "$(grep -c '^## Run ending' "$FAKE/dispatch/$issue/$doc" 2>/dev/null)" = 2 ] || fail "$doc holds $(grep -c '^## Run ending' "$FAKE/dispatch/$issue/$doc" 2>/dev/null || echo no) runs, want 2"
    [ "$(grep -c '^- Source: ' "$FAKE/dispatch/$issue/$doc")" -ge 10 ] || fail "$doc's runs name fewer than five sources each"
    grep -q '^- Evidence: the run whole, sha256:[0-9a-f]\{64\}, [0-9]* bytes, in listener-retirement-run-[0-9TZ]*-1-of-1.jsonl (sha256:[0-9a-f]\{64\})$' "$FAKE/dispatch/$issue/$doc" ||
      fail "$doc names no evidence file in its text"
    awk '/^```json$/ {getline; print}' "$FAKE/dispatch/$issue/$doc" >"$FAKE/$doc.records"
    tail -n 1 "$FAKE/$doc.records" | jq -e '
      .record == "listener-retirement-series" and .run.from < .run.until and (.verdict | strings) and (.clean_since | numbers)
      and (.state.lifetimes | length) > 0 and (.evidence.parts | length) > 0' >/dev/null ||
      fail "$doc's last record lacks its window, verdict, clean start, state or evidence"
  done
  grep -q '"series":"role"' "$FAKE/dispatch/$issue/$role_doc" || fail "the role document holds no role record"
  grep -q '"series":"session"' "$FAKE/dispatch/$issue/$session_doc" || fail "the session document holds no session record"
  # Both records of a run name the same files, a later run writes files of its own, and every file
  # reads back as it was written, the first run's after the second's too.
  cmp -s <(jq -c .evidence "$FAKE/$role_doc.records") <(jq -c .evidence "$FAKE/$session_doc.records") ||
    fail "the role and the session records of one run name different evidence"
  [ "$(jq -s '[.[].evidence.parts[].name] | unique | length' "$FAKE/$session_doc.records")" = 2 ] ||
    fail "the two runs did not each write evidence of their own"
  for n in 1 2; do
    sed -n "${n}p" "$FAKE/$session_doc.records" >"$FAKE/record.$n"
    read_evidence "$FAKE/record.$n" >"$FAKE/run.$n" || fail "run $n's evidence does not read back: $(tail -n 1 "$FAKE/run.$n")"
  done
  # The second run, read back: its complete output, and its input with the route manifest, the
  # scan's and the census's every read, each with its exit status, standard output and standard
  # error, the inventory, the VM read and the log lines.
  jq -e --arg out "$(cat "$out")" '.output as $o | ($out | split("\n") | map(select(test("^(SKIP|SOURCE|USE|UNKNOWN|RELEASE|REPORT|DECLARED|VM HUB|NO VM HUB|ROLE|SESSION): ")))) as $printed
      | all($printed[]; . as $l | $o | index($l) != null) and ($o | length) == ($printed | length)' "$FAKE/run.2" >/dev/null ||
    fail "the evidence's output is not the run's complete output"
  jq -e '(.input.manifest.surfaces | length) > 20' "$FAKE/run.2" >/dev/null || fail "the evidence lacks the route manifest"
  jq -e '[.input.scan.lines[] | select(.leg == "takeover_info" or .leg == "consumers")
      | select(.rc == 0 and has("err") and (.out | fromjson | type) == "object")] | length == 2' "$FAKE/run.2" >/dev/null ||
    fail "the evidence lacks the scan's stream info and consumer list with their status, output and errors"
  jq -e '.input.scan.lines[] | select(.leg == "takeover_info") | .out | fromjson | .ts | strings' "$FAKE/run.2" >/dev/null ||
    fail "the evidence lacks the scan's server time"
  jq -e --arg c "envoy-listener envoy-listener-gggggggggg-run01 legion@$new" '[.input.census.lines[] | select(.leg == "census" and .rc == 0 and has("err"))
      | .out | split("\n")[] | select(length > 0) | fromjson | .data.connections[].name] | index($c) != null' "$FAKE/run.2" >/dev/null ||
    fail "the evidence lacks the census page that names the first listener's connection"
  jq -e '.input | (.kube.running | length) == 3 and (.vms[0].read.text | length) > 0 and (.logs.entries | length) > 100
      and .logs.read.to == .now and (.declared.pins | length) > 0' "$FAKE/run.2" >/dev/null ||
    fail "the evidence lacks the inventory, the VM read or the log lines"
  # The run's evidence holds the census's every connection, as the session series judged them, not
  # their count.
  cmp -s <(jq -c '[.input.census.lines[] | select(.leg == "census") | .out | split("\n")[] | select(length > 0) | fromjson | .data.connections[].name] | sort' "$FAKE/run.2") \
    <(jq -c '[.census[].name] | sort' "$FAKE/run.2") ||
    fail "the evidence's census is not every connection the census read"
  new_case "a run that cannot write one record ends UNKNOWN and says which"
  mkdir -p "$FAKE/dispatch/$issue"
  touch "$FAKE/dispatch-down-$issue-$session_doc"
  reading
  expect_status 3
  expect_line "UNKNOWN: session: the record could not be written to $issue's $session_doc"
  expect_line "RECORD: role: appended to $issue's $role_doc"
  expect_verdicts "NOT YET" UNKNOWN
  new_case "a run whose issue cannot take it whole: no record of it, both series UNKNOWN, naming the file"
  mkdir -p "$FAKE/dispatch/$issue"
  touch "$FAKE/dispatch-down-$issue-files"
  reading
  expect_status 3
  expect_line "UNKNOWN: role: the run could not be stored whole on $issue, so no record of it was written: dispatch artifact --name listener-retirement-run-"
  expect_line "UNKNOWN: session: the run could not be stored whole on $issue, so no record of it was written"
  expect_verdicts UNKNOWN UNKNOWN
  [ ! -e "$FAKE/dispatch/$issue/$role_doc" ] && [ ! -e "$FAKE/dispatch/$issue/$session_doc" ] ||
    fail "a record names a run its issue could not take whole"
}
# The series' document holds every run of the series, and Dispatch keeps at most 1 MiB of a
# document, so each run's record must stay small: the run's output and its route manifest go to
# the run's files alone.
readonly record_bound=6144
row_record_size() {
  new_case "each run's record stays under $record_bound bytes for the test fleet: its output and manifest are in its files alone"
  local doc first second
  reading
  for doc in "$role_doc" "$session_doc"; do wc -c <"$FAKE/dispatch/$issue/$doc" >"$FAKE/$doc.size"; done
  FAKE_NOW=$((t0 + 86400))
  reading
  for doc in "$role_doc" "$session_doc"; do
    first=$(<"$FAKE/$doc.size")
    second=$(wc -c <"$FAKE/dispatch/$issue/$doc")
    echo "record bytes: $doc: $((second - first))"
    [ "$((second - first))" -lt "$record_bound" ] || fail "$doc's second record is $((second - first)) bytes, not under $record_bound"
  done
}

# iso <epoch seconds>: the time as the reader prints it.
iso() { /bin/date -u -d "@$1" +%Y-%m-%dT%H:%M:%SZ; }
# The rows of the clean interval's restart: an event restarts its series where the event ends, and
# the other series keeps its start.
row_restart_after_unknown() {
  new_case "after a missed minute, both series restart at the end of the unseen minutes, and the next run reads them clean from there"
  fleet --argjson m "$minute" '.processes[0].drop = [$m]'
  reading
  expect_line "ROLE: UNKNOWN: the clean interval restarts at $(iso $((minute + 60)))"
  expect_line "SESSION: UNKNOWN: the clean interval restarts at $(iso $((minute + 60)))"
  FAKE_NOW=$((t0 + 3600))
  reading
  expect_verdicts "NOT YET" "NOT YET"
  expect_line "ROLE: NOT YET: clean from $(iso $((minute + 60)))"
  expect_line "SESSION: NOT YET: clean from $(iso $((minute + 60)))"
}
row_restart_after_use() {
  new_case "role use restarts the role interval at the use, and the session interval keeps its start"
  fleet --argjson m "$minute" '.processes[0].uses = [{at: $m, series: "envoy_role_lane_arrivals", labels: {family: "role"}, n: 1}]'
  reading
  expect_line "ROLE: USE: the clean interval restarts at $(iso "$minute")"
  expect_line "SESSION: NOT YET: clean from $(iso $((t0 - 3600)))"
  FAKE_NOW=$((t0 + 3600))
  reading
  expect_line "ROLE: NOT YET: clean from $(iso "$minute")"
  expect_line "SESSION: NOT YET: clean from $(iso $((t0 - 3600)))"
  new_case "session use (a relay socket open two minutes) restarts the session interval after it, and the role interval keeps its start"
  fleet --argjson m "$minute" '.processes[0].uses = [{at: $m, series: "envoy_listener_relay_sockets", labels: {}, n: 1}, {at: ($m + 120), series: "envoy_listener_relay_sockets", labels: {}, n: -1}]'
  reading
  expect_line "SESSION: USE: the clean interval restarts at $(iso $((minute + 60)))"
  expect_line "ROLE: NOT YET: clean from $(iso $((t0 - 3600)))"
  FAKE_NOW=$((t0 + 3600))
  reading
  expect_line "SESSION: NOT YET: clean from $(iso $((minute + 60)))"
  expect_line "ROLE: NOT YET: clean from $(iso $((t0 - 3600)))"
}
row_restart_own_series() {
  new_case "a missed take-over scan restarts the role interval at the run's end, and the session interval keeps its start"
  reading
  FAKE_NOW=$((t0 + 86400 + 3600))
  reading
  expect_line "ROLE: UNKNOWN: the clean interval restarts at $(iso $((t0 + 86400 + 3600 - 180)))"
  expect_line "SESSION: NOT YET: clean from $(iso $((t0 - 3600)))"
  new_case "an unreadable consumer list restarts the session interval at the run's end, and the role interval keeps its start"
  touch "$FAKE/consumers.fail"
  reading
  expect_line "SESSION: UNKNOWN: the clean interval restarts at $(iso $((t0 - 180)))"
  expect_line "ROLE: NOT YET: clean from $(iso $((t0 - 3600)))"
}
# Each series is recorded on its own issue, and each issue holds the run whole.
row_two_issues() {
  new_case "the role series recorded on $role_issue and the session series on $session_issue, each issue holding the run whole"
  reading --context example-cluster --deployment example-org/deployment \
    --measurement-release "$old" --caller-release "$old" \
    --role-issue "$role_issue" --role-document "$role_doc" --session-issue "$session_issue" --session-document "$session_doc" \
    --hub-statefulset envoy-nats --logging-project example-project --logging-cluster example-cluster \
    --bus-alias "$hub_bus" --vm-listener "vm-listener-0=$vm_url" \
    --since "$(iso $((FAKE_NOW - 3600)))"
  expect_verdicts "NOT YET" "NOT YET"
  expect_line "RECORD: role: appended to $role_issue's $role_doc"
  expect_line "RECORD: session: appended to $session_issue's $session_doc"
  grep -q '"series":"role"' "$FAKE/dispatch/$role_issue/$role_doc" 2>/dev/null || fail "$role_issue holds no role record"
  grep -q '"series":"session"' "$FAKE/dispatch/$session_issue/$session_doc" 2>/dev/null || fail "$session_issue holds no session record"
  [ ! -e "$FAKE/dispatch/$role_issue/$session_doc" ] || fail "$role_issue holds the session series' document"
  [ ! -e "$FAKE/dispatch/$session_issue/$role_doc" ] || fail "$session_issue holds the role series' document"
  local series key doc
  for series in role session; do
    key=${series}_issue doc=${series}_doc
    ls "$FAKE/dispatch/${!key}" 2>/dev/null | grep '^listener-retirement-run-' >/dev/null || fail "${!key} holds no file of the run whole"
    awk '/^```json$/ {getline; print}' "$FAKE/dispatch/${!key}/${!doc}" 2>/dev/null | tail -n 1 |
      jq -e --arg issue "${!key}" '(.evidence.parts | length) > 0 and all(.evidence.parts[]; .uri | startswith("dispatch://\($issue)/"))' >/dev/null ||
      fail "the $series record names no file of the run on ${!key}"
  done
}

# The rows of the expected inventory: each rule that builds the inventory, reconciles its sources or
# makes coverage UNKNOWN because one of them was unread or disagrees, each in a row of its own that
# asserts the rule's own line (controls: the inventory-controls group).
row_inventory_census_job() {
  new_case "the census Job cannot be created: both series UNKNOWN"
  touch "$FAKE/census.fail"
  reading
  expect_line "the census of connections could not be read:"
  expect_verdicts UNKNOWN UNKNOWN
}
row_inventory_census_no_json() {
  new_case "a census page answers no JSON object: both series UNKNOWN"
  touch "$FAKE/connz.garbage"
  reading
  expect_line "the census page at offset 0 answered no JSON object"
  expect_verdicts UNKNOWN UNKNOWN
}
row_inventory_no_hub_server() {
  new_case "no hub server is named (the named StatefulSet is absent): both series UNKNOWN"
  reading --context example-cluster --deployment example-org/deployment \
    --measurement-release "$old" --caller-release "$old" \
    --role-issue "$issue" --role-document "$role_doc" --session-issue "$issue" --session-document "$session_doc" \
    --hub-statefulset envoy-nats-absent --logging-project example-project --logging-cluster example-cluster \
    --bus-alias "$hub_bus" --vm-listener "vm-listener-0=$vm_url" \
    --since "$(iso $((FAKE_NOW - 3600)))"
  expect_line "no hub server is named (--hub-statefulset, --hub-server)"
  expect_verdicts UNKNOWN UNKNOWN
}
row_inventory_unanswered_server() {
  new_case "a named hub server does not answer the census: both series UNKNOWN"
  fleet '.census_servers = 2'
  reading
  expect_line "did not answer the census"
  expect_verdicts UNKNOWN UNKNOWN
}
row_inventory_unnamed_server() {
  new_case "a server that no --hub-statefulset or --hub-server names answers the census: both series UNKNOWN"
  fleet '.census_servers = 4'
  reading
  expect_line "which no --hub-statefulset or --hub-server names, answered the census"
  expect_verdicts UNKNOWN UNKNOWN
}
row_inventory_census_total() {
  new_case "the census's count of connections changes between its pages: both series UNKNOWN"
  fleet '.census_pages = {"total@0": 1100, "total@1023": 1099, "0": [range(1; 1025) | {cid: ., name: "client-\(.)"}], "1023": [range(1024; 1100) | {cid: ., name: "client-\(.)"}]}'
  reading
  expect_line "moved between its pages: its count of connections changed"
  expect_verdicts UNKNOWN UNKNOWN
}
row_inventory_deployment_unread() {
  new_case "the listener Deployment cannot be read: its own UNKNOWN line in each series"
  touch "$FAKE/deployment.fail"
  reading
  expect_line "UNKNOWN: role: the listener Deployment envoy/envoy-listener could not be read, so the bus is not known"
  expect_line "UNKNOWN: session: the listener Deployment envoy/envoy-listener could not be read, so the bus is not known"
  expect_verdicts UNKNOWN UNKNOWN
}
row_inventory_list_unread() {
  new_case "the cluster's pods, Deployments and StatefulSets cannot be listed: both series UNKNOWN"
  touch "$FAKE/list.fail"
  reading
  expect_line "the cluster's pods, Deployments and StatefulSets could not be listed"
  expect_verdicts UNKNOWN UNKNOWN
}
row_inventory_declared_unknown() {
  new_case "the deployment's inventory reads UNKNOWN (a stack sets no listener image): both series UNKNOWN"
  sed -i '/listenerImage/d' "$FAKE/files/dispatch/Pulumi.prod.yaml"
  reading
  expect_line "the deployment's inventory: dispatch:"
  expect_verdicts UNKNOWN UNKNOWN
}
row_inventory_declared_mismatch() {
  new_case "a cluster listener the deployment declares that no controller runs, and a controller image no stack declares: both series UNKNOWN"
  local zeros
  zeros=$(printf '0%.0s' $(seq 1 64))
  sed -i "s/^\(  example-dispatch:listenerImage: ghcr.io\/cybermonklabs\/legion\/envoy@sha256:\).*/\1$zeros/" "$FAKE/files/dispatch/Pulumi.prod.yaml"
  grep -q "listenerImage: .*@sha256:$zeros" "$FAKE/files/dispatch/Pulumi.prod.yaml" || fail "the row's edit of the dispatch stack did not apply"
  reading
  expect_line "which no listener Deployment or StatefulSet on the bus runs"
  expect_line "which no stack of the deployment declares"
  expect_verdicts UNKNOWN UNKNOWN
}
row_inventory_vm_read_failed() {
  new_case "a --vm-listener's /metrics read fails: both series UNKNOWN"
  touch "$FAKE/vm.fail"
  reading
  expect_line "the VM listener vm-listener-0 at $vm_url: its /metrics could not be read"
  expect_verdicts UNKNOWN UNKNOWN
}
row_inventory_undeclared_vm() {
  new_case "a --vm-listener the deployment does not declare (its program declares no VM hub): both series UNKNOWN"
  printf 'package main\n\nfunc main() {}\n' >"$FAKE/files/envoy/main.go"
  reading
  expect_line "--vm-listener names a VM listener the deployment does not declare: it declares no VM hub"
  expect_verdicts UNKNOWN UNKNOWN
}
row_inventory_aux_count() {
  new_case "the census lists more envoy-role-lane connections than the inventory names listener processes: both series UNKNOWN"
  fleet '.extra_connections = ["envoy-role-lane legion@'"$new"'", "envoy-role-lane legion@'"$new"'"]'
  reading
  expect_line "envoy-role-lane connections, more than the 4 listener process(es) the inventory names"
  expect_verdicts UNKNOWN UNKNOWN
}
row_inventory_line_no_start() {
  new_case "a listener's lines name no process start: both series UNKNOWN"
  fleet '.processes[0].omit_metric = "envoy_listener_start_time_seconds"'
  reading
  expect_line "names no process start"
  expect_verdicts UNKNOWN UNKNOWN
}
row_inventory_vm_no_start() {
  new_case "the VM listener's /metrics names no process start: both series UNKNOWN"
  touch "$FAKE/vm.nostart"
  reading
  expect_line "names no one process start"
  expect_verdicts UNKNOWN UNKNOWN
}
row_inventory_logs_unread() {
  new_case "the collector lines cannot be read: both series UNKNOWN"
  touch "$FAKE/gcloud.fail"
  reading
  expect_line "the collector lines could not be read: gcloud logging read failed"
  expect_verdicts UNKNOWN UNKNOWN
}
row_inventory_kubectl_window() {
  new_case "lines read with kubectl, which sees no process that came or went: both series UNKNOWN"
  reading --context example-cluster --deployment example-org/deployment \
    --measurement-release "$old" --caller-release "$old" \
    --role-issue "$issue" --role-document "$role_doc" --session-issue "$issue" --session-document "$session_doc" \
    --hub-statefulset envoy-nats --bus-alias "$hub_bus" --vm-listener "vm-listener-0=$vm_url" \
    --since "$(iso $((FAKE_NOW - 3600)))"
  expect_line "kubectl logs reads the running containers alone"
  expect_verdicts UNKNOWN UNKNOWN
}

# control <name> <row> <want> <file> <text> <replacement>: a copy of the reader whose <file> holds
# <replacement> in place of the one <text> it holds must fail <row> at the removed rule's own
# assertion: a FAIL line of the row must hold <want>, and the copy must still judge. A copy that
# fails the row for another reason (a judge that no longer compiles, an edit of another rule) does
# not pass, and neither does a copy that passes the row.
control() {
  local name=$1 row=$2 want=$3 file=$4 copy="$root/control-$1" saved_reader=$reader saved_failed=$failed saved_passed=$passed
  rm -rf "$copy" && mkdir -p "$copy" && cp -r "$here/listener-retirement-reader.sh" "$here/lib" "$copy/"
  python3 - "$copy/$file" "$5" "$6" <<'PY'
import sys
path, old, new = sys.argv[1:4]
text = open(path).read()
if text.count(old) != 1:
    sys.exit(f"{path} holds {text.count(old)} copies of the control's text, not one")
open(path, "w").write(text.replace(old, new))
PY
  reader="$copy/listener-retirement-reader.sh"
  "$row" >"$copy/row.out" 2>&1 || true
  finish_case >>"$copy/row.out" 2>&1
  reader=$saved_reader
  failed=$saved_failed
  passed=$saved_passed
  if grep -qF 'the judgement could not read what the reader read' "$copy/row.out"; then
    failed=$((failed + 1))
    echo "FAIL: control $name: the copy's judgement did not run: $(grep -m 1 -F 'the judgement could not read what the reader read' "$copy/row.out")" >&2
  elif grep '^FAIL:' "$copy/row.out" | grep -F -- "$want" >/dev/null; then
    passed=$((passed + 1))
    echo "ok: control $name: the copy fails the row at its rule's assertion: $(grep '^FAIL:' "$copy/row.out" | grep -m 1 -F -- "$want")"
  else
    failed=$((failed + 1))
    echo "FAIL: control $name: no FAIL line of $row holds: $want" >&2
    grep '^FAIL:' "$copy/row.out" | sed 's/^/  the copy: /' >&2 || echo "  the copy passes $row" >&2
  fi
}

case "$group" in
  rows)
    row_silent_listener
    row_silent_vm
    row_missed_minute
    row_short_process
    row_missed_startup
    row_vm_cadence
    row_killed
    row_reset
    row_replacement
    row_malformed
    row_outside_publisher
    row_routes
    row_relay
    row_scan_missed
    row_scan_clock
    row_takeover_record
    row_consumers
    row_inputs_absent
    row_no_build
    row_unknown_connection
    row_census
    row_behind
    row_behind_caller
    row_before_release
    row_restart_after_unknown
    row_restart_after_use
    row_restart_own_series
    row_two_issues
    ;;
  records)
    row_clean
    row_recording
    row_record_size
    ;;
  inventory)
    row_inventory_census_job
    row_inventory_census_no_json
    row_inventory_no_hub_server
    row_inventory_unanswered_server
    row_inventory_unnamed_server
    row_inventory_census_total
    row_inventory_deployment_unread
    row_inventory_list_unread
    row_inventory_declared_unknown
    row_inventory_declared_mismatch
    row_inventory_vm_read_failed
    row_inventory_undeclared_vm
    row_inventory_aux_count
    row_inventory_line_no_start
    row_inventory_vm_no_start
    row_inventory_logs_unread
    row_inventory_kubectl_window
    ;;
  controls)
    control inventory-from-reporters row_silent_vm \
      "no line holds: the deployment declares the VM hub, whose listener serves, and no --vm-listener's /metrics was read" lib/listener-retirement-judge.jq \
      '(if $in.declared.vm_hub == "yes" and ([$in.vms[]? | select(.read.ok)] | length) == 0' '(if false'
    control ignore-controller-shortfall row_silent_listener \
      "no line holds: UNKNOWN: role: the Deployment envoy/envoy-listener wants 1 listener(s) and runs 0" lib/listener-retirement-judge.jq \
      'select(.running < .replicas)' 'select(false)'
    control ignore-caller-release row_behind_caller \
      "no line holds: RELEASE: session: envoy-listener-gggggggggg-run01 runs legion@$old, behind the caller release $new" listener-retirement-reader.sh \
      'callers+=("$2"); shift 2 ;;' ': "$2"; shift 2 ;;'
    control only-first-caller-release row_behind_caller \
      "no line holds: RELEASE: session: envoy-listener-gggggggggg-run01 runs legion@$old, behind the caller release $new" listener-retirement-reader.sh \
      'callers+=("$2"); shift 2 ;;' '[ "${#callers[@]}" -gt 0 ] || callers+=("$2"); shift 2 ;;'
    control only-last-caller-release row_behind_caller \
      "no line holds: RELEASE: session: envoy-listener-gggggggggg-run01 runs legion@$old, behind the caller release $new" listener-retirement-reader.sh \
      'callers+=("$2"); shift 2 ;;' 'callers=("$2"); shift 2 ;;'
    control ignore-measurement-release row_behind \
      "no line holds: RELEASE: session: envoy-listener-gggggggggg-run01 runs legion@$old, behind the measurement release $new" listener-retirement-reader.sh \
      'for release in "measurement:$measurement" ${callers[@]+"${callers[@]/#/caller:}"}; do' \
      'for release in ${callers[@]+"${callers[@]/#/caller:}"}; do'
    control ignore-missed-minute row_missed_minute \
      "no line holds: UNKNOWN: role: envoy-listener-gggggggggg-run01 logged no line from" lib/listener-retirement-judge.jq \
      'if $b.at - $a.at <= minute_bound then empty' 'if true then empty'
    control ignore-missed-startup row_missed_startup \
      "no line holds: UNKNOWN: session: envoy-listener-gggggggggg-run01 started at" lib/listener-retirement-judge.jq \
      'elif $a.start_line then' 'elif $a.start_line then empty elif false then'
    control vm-sparse-reads row_vm_cadence \
      "no line holds: UNKNOWN: session: vm-listener-0 was seen at" lib/listener-retirement-judge.jq \
      'elif $l.vm then' 'elif $l.vm then empty elif false then'
    control ignore-final-field row_killed \
      "no line holds: UNKNOWN: session: dispatch-listener-eeeeeeeeee-old00 ended with no last line after 2026-12-12T01:56:51Z" lib/listener-retirement-judge.jq \
      '| ($last != null and $last.final) as $final' '| ($last != null) as $final'
    control ignore-missed-start row_short_process \
      "no line holds: UNKNOWN: session: envoy-listener-gggggggggg-run01 ended with no last line after $(iso $((t0 - 1800 + 15)))" lib/listener-retirement-judge.jq \
      '| select(.prev != null or .current or any(.obs[]; .at > $from))' '| select(.prev != null or .current)'
    control ignore-missed-scan row_scan_missed \
      "no line holds: UNKNOWN: role: no take-over scan read the records from" lib/listener-retirement-judge.jq \
      'if $scan_at - $scan_from > scan_bound then' 'if false then'
    control local-clock-scan row_takeover_record \
      "no line holds: USE: role: take-over records: notifications.envoy.takeover.reviewer (stream sequence 41)" lib/listener-retirement-judge.jq \
      '| ($info.answer.ts // null) as $ts' '| (($in.now - 172800) | todate) as $ts'
    control no-pre-decode-counts row_malformed \
      "no line holds: USE: role: role-lane arrivals: envoy_role_lane_arrivals rose by 1 at envoy-listener-gggggggggg-run01" lib/listener-retirement-surfaces.json \
      '"series": "envoy_role_lane_arrivals", "label": {}, "use": "rise"' '"series": "envoy_role_lane_arrivals", "label": {}, "use": "report"'
    control ignore-physical-samples row_inputs_absent \
      "no line holds: carries no envoy_role_" lib/listener-retirement-judge.jq \
      'then has_required_samples($s) else true' 'then true else true'
    control ignore-first-count row_short_process \
      "no line holds: USE: role: role-lane arrivals: envoy_role_lane_arrivals rose by 1 at envoy-listener-gggggggggg-run01" lib/listener-retirement-judge.jq \
      'or ($from_ob.start_line and .at == $from_ob.at)' 'or false'
    control omit-one-record row_recording \
      "$session_doc holds no runs, want 2" listener-retirement-reader.sh \
      'for series in role session; do
  issue=${series}_issue' 'for series in role; do
  issue=${series}_issue'
    control evidence-without-scan row_recording \
      "the evidence lacks the scan's stream info and consumer list with their status, output and errors" listener-retirement-reader.sh \
      'input: (.logs.entries = [])' 'input: (.logs.entries = [] | .scan.lines = [])'
    control census-count-only row_recording \
      "the evidence's census is not every connection the census read" lib/listener-retirement-judge.jq \
      'census: (if $series == "session" then $census.connections else null end),' 'census: null,'
    control inline-output row_record_size \
      ", not under $record_bound" listener-retirement-reader.sh \
      'state: $s.state} as $record' 'state: $s.state, output: $s.output} as $record'
    control unknown-does-not-restart row_restart_after_unknown \
      "no line holds: ROLE: UNKNOWN: the clean interval restarts at $(iso $((minute + 60)))" lib/listener-retirement-judge.jq \
      '| ([$base] + [$restarts[].to] | max) as $clean_since' '| ([$base] + [$restarts[] | select(.kind != "unknown") | .to] | max) as $clean_since'
    control use-does-not-restart row_restart_after_use \
      "no line holds: ROLE: USE: the clean interval restarts at $(iso "$minute")" lib/listener-retirement-judge.jq \
      '| ([$base] + [$restarts[].to] | max) as $clean_since' '| ([$base] + [$restarts[] | select(.kind != "use") | .to] | max) as $clean_since'
    control any-event-restarts-both row_restart_own_series \
      "no line holds: SESSION: NOT YET: clean from $(iso $((t0 - 3600)))" lib/listener-retirement-judge.jq \
      '| [judge_series($in; "role"), judge_series($in; "session")] as $both' \
      '| [judge_series($in; "role"), judge_series($in; "session")] | ([.[].clean_since] | max) as $c | map(.clean_since = $c) as $both'
    control series-to-role-issue row_two_issues \
      "no line holds: RECORD: session: appended to $session_issue's $session_doc" listener-retirement-reader.sh \
      '  issue=${series}_issue' '  issue=role_issue'
    ;;
  inventory-controls)
    control census-job-error row_inventory_census_job \
      "no line holds: the census of connections could not be read:" lib/listener-retirement-judge.jq \
      '(if $job_error != null then' '(if false then'
    control census-no-json row_inventory_census_no_json \
      "no line holds: the census page at offset 0 answered no JSON object" lib/listener-retirement-judge.jq \
      '($answers[] | select(.answer | type != "object") | "the census page' '($answers[] | select(false) | "the census page'
    control no-hub-server row_inventory_no_hub_server \
      "no line holds: no hub server is named (--hub-statefulset, --hub-server)" lib/listener-retirement-judge.jq \
      '(if ($servers | length) == 0 then "no hub server' '(if false then "no hub server'
    control unanswered-hub-server row_inventory_unanswered_server \
      "no line holds: did not answer the census" lib/listener-retirement-judge.jq \
      '(($servers - $answered)[] | "the hub server' '(([])[] | "the hub server'
    control unnamed-server-answered row_inventory_unnamed_server \
      "no line holds: which no --hub-statefulset or --hub-server names, answered the census" lib/listener-retirement-judge.jq \
      '(($answered - $servers)[] | "the server' '(([])[] | "the server'
    control census-total-changed row_inventory_census_total \
      "no line holds: moved between its pages: its count of connections changed" lib/listener-retirement-judge.jq \
      '(if ([$p[].answer.data.total] | unique | length) > 1 then' '(if false then'
    control deployment-unread row_inventory_deployment_unread \
      "no line holds: UNKNOWN: role: the listener Deployment envoy/envoy-listener could not be read, so the bus is not known" lib/listener-retirement-judge.jq \
      '(if $in.kube.deployment_error != null then' '(if false then'
    control list-unread row_inventory_list_unread \
      "no line holds: the cluster's pods, Deployments and StatefulSets could not be listed" lib/listener-retirement-judge.jq \
      '(if $in.kube.list_error != null then' '(if false then'
    control declared-unknown row_inventory_declared_unknown \
      "no line holds: the deployment's inventory: dispatch:" lib/listener-retirement-judge.jq \
      '($in.declared.lines[]? | select(startswith("UNKNOWN: "))' '($in.declared.lines[]? | select(false)'
    control declared-listener-ignored row_inventory_declared_mismatch \
      "no line holds: which no listener Deployment or StatefulSet on the bus runs" lib/listener-retirement-judge.jq \
      '($in.declared.pins[]? | select(.kind == "cluster") | . as $d' '($in.declared.pins[]? | select(false) | . as $d'
    control undeclared-image-ignored row_inventory_declared_mismatch \
      "no line holds: which no stack of the deployment declares" lib/listener-retirement-judge.jq \
      '($in.kube.controllers[]? | select(.replicas > 0) | . as $c' '($in.kube.controllers[]? | select(false) | . as $c'
    control vm-read-failed row_inventory_vm_read_failed \
      "no line holds: the VM listener vm-listener-0 at $vm_url: its /metrics could not be read" lib/listener-retirement-judge.jq \
      '($in.vms[]? | select(.read.ok | not) | "the VM listener' '($in.vms[]? | select(false) | "the VM listener'
    control undeclared-vm-ignored row_inventory_undeclared_vm \
      "no line holds: --vm-listener names a VM listener the deployment does not declare: it declares no VM hub" lib/listener-retirement-judge.jq \
      '(if $in.declared.vm_hub == "no" and ($in.vms | length) > 0 then' '(if false then'
    control census-aux-count-ignored row_inventory_aux_count \
      "no line holds: envoy-role-lane connections, more than the 4 listener process(es) the inventory names" lib/listener-retirement-judge.jq \
      '| select(length > ($inventory | length))' '| select(false)'
    control line-no-start row_inventory_line_no_start \
      "no line holds: names no process start" lib/listener-retirement-judge.jq \
      '($nostart[] | {kind: "unknown"' '($nostart[] | select(false) | {kind: "unknown"'
    control vm-no-start row_inventory_vm_no_start \
      "no line holds: names no one process start" lib/listener-retirement-judge.jq \
      '($vm_reads[] | select(.start == null) | {kind' '($vm_reads[] | select(false) | {kind'
    control logs-unread row_inventory_logs_unread \
      "no line holds: the collector lines could not be read: gcloud logging read failed" lib/listener-retirement-judge.jq \
      '(if $in.logs.error != null then {kind: "unknown"' '(if false then {kind: "unknown"'
    control kubectl-window row_inventory_kubectl_window \
      "no line holds: kubectl logs reads the running containers alone" lib/listener-retirement-judge.jq \
      '(if $in.logs.source == "kubectl" and' '(if false and'
    ;;
esac
finish_case

echo "listener-retirement-reader.test.sh $group: $passed cases passed, $failed failed"
[ "$failed" = 0 ]
