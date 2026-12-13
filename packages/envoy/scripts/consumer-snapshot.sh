#!/usr/bin/env bash
# packages/envoy/scripts/consumer-snapshot.sh read --context <kube-context> --out <file>
#   [--token-file <path>] [--inbox-prefix <prefix>]
# packages/envoy/scripts/consumer-snapshot.sh check <file>
#
# The production snapshot that a change to Envoy's bus takes before it merges: what is deployed,
# the store's identity and every consumer of every stream, with its position, so that the same
# read after the deploy can show each consumer standing where it stood or past it.
#
# `read` writes one new file, a JSON object holding:
#   - started_at and finished_at, the UTC times the read began and ended;
#   - deployments: for each of the namespaces envoy and dispatch, every Deployment and StatefulSet
#     that `kubectl get deploy,statefulset -o json` lists, kept by deployment_filter to its kind,
#     name, namespace and the name and image of each container and init container, or that read's
#     error;
#   - revisions: for each image of ghcr.io/cybermonklabs/legion/ that those name, the commit its
#     org.opencontainers.image.revision label holds (packages/envoy/docker/Dockerfile), or that
#     read's error. The images are pinned by digest with no commit in their tag, so the label is
#     where the commit is: an anonymous pull token from GHCR, the image index at the digest, its
#     first linux manifest, and that manifest's config blob. An image of any other registry keeps
#     its digest alone;
#   - nats: the NATS read, every line of it as legacy-subjects-gate.sh reads its Job's log: each
#     read's name, its argument, the nats CLI's exit status, and its output and error as the server
#     and the CLI gave them, undecoded. It reads every page of $JS.API.STREAM.NAMES, and for each
#     stream listed its $JS.API.STREAM.INFO answer and every page of its $JS.API.CONSUMER.LIST,
#     session consumers (s-<session>) included. A read the identity's grant refuses is recorded
#     with its refusal.
#
# The NATS read runs in a one-off Job in namespace envoy, the one legacy-subjects-gate.sh runs:
# the nats-box image that gate pins, and the ServiceAccount, NATS_URLS and credential of the
# listener Deployment envoy/envoy-listener as it is deployed (its seed file, or with --token-file
# its projected NATS token at that path; with --inbox-prefix the inbox prefix that identity's
# grant subscribes, for every nats call). The Job's script is lib/legacy-subjects-gate-nats.sh up
# to that script's first read, so the Job reads with that script's own request and next_page and
# presents and names the credential as the gate's Job does (by its public part alone), followed by
# the reads above. The Job runs as nobody with every capability dropped and no Kubernetes API
# token, and is deleted once its log is read and read back gone. `read` makes no write to NATS
# and changes no Kubernetes object but that Job.
#
# It prints one line for each part it read (READ) or could not read (UNREAD, with why), the Job's
# creation and deletion, and last the file it wrote. It exits 0 when it read every part, 1 when the
# file lacks a part, and 2 on a usage error, which reads nothing. It writes --out as a new file
# and overwrites none. It needs bash, kubectl (a context that may read Deployments and StatefulSets
# in envoy and dispatch, and create, read, read the logs of and delete Jobs and pods in envoy), jq,
# curl, base64 and date.
#
# `check` passes a file only when it is a whole snapshot: both times are present and in order; the
# deployment read names at least one Deployment in each namespace, each item has an image, and
# each image of ghcr.io/cybermonklabs/legion/ has a 40-hex revision; the NATS read's log ends with
# its last line; the stream list is complete by its pages and holds ENVOY_NOTIFICATIONS; each
# listed stream has its info answer, with created and its first and last sequence, and on
# ENVOY_NOTIFICATIONS the stream id (config.metadata envoy_stream_id, which no other stream
# carries), or a recorded refusal; each stream's consumer pages are contiguous by offset, each page
# beginning at the last item of the one before, and their consumers number the first page's total,
# which on ENVOY_NOTIFICATIONS is above 0; and each consumer has a name, a filter, an ack policy, a
# delivered position and an ack floor. It prints each legion image's revision (REVISION), each
# stream with its identity and consumer count (STREAM), each read the identity was refused, with
# the refusal, for the architect to judge (REFUSED), each missing part (INCOMPLETE), and last
# COMPLETE (exit 0) or INCOMPLETE (exit 1). A file that is no snapshot of this version exits 2.
set -euo pipefail

usage() {
  [ -z "${1:-}" ] || echo "consumer-snapshot.sh: $1" >&2
  echo "usage: consumer-snapshot.sh read --context <kube-context> --out <file> [--token-file <path>] [--inbox-prefix <prefix>]" >&2
  echo "       consumer-snapshot.sh check <file>" >&2
  echo "  <kube-context> is the kubectl context of the cluster that runs envoy and dispatch" >&2
  echo "  <file> is where read writes the snapshot; it must not exist" >&2
  echo "  <path> is where the listener Deployment mounts its projected NATS token, for a hub that is not static" >&2
  echo "  <prefix> is the inbox prefix the listener identity's grant subscribes, for a hub that is not static" >&2
  exit 2
}

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
readonly here
readonly snapshot_version=1
readonly namespaces=(envoy dispatch)
readonly notifications=ENVOY_NOTIFICATIONS
readonly legion_images='^ghcr\.io/cybermonklabs/legion/'

# deployment_filter keeps what the snapshot records of a `kubectl get deploy,statefulset -o json`
# answer.
readonly deployment_filter='[.items[] | {kind, name: .metadata.name, namespace: .metadata.namespace,
  containers: [.spec.template.spec.containers[]? | {name, image}],
  init_containers: [.spec.template.spec.initContainers[]? | {name, image}]}]'

# first_line prints the first line of a file that is not blank, or nothing.
first_line() {
  awk 'NF {print; exit}' "$1"
}

# --- check ----------------------------------------------------------------------------------------

# check_judge reads a snapshot and prints its lines, each {kind, text}, kind REVISION, STREAM,
# REFUSED or INCOMPLETE.
# shellcheck disable=SC2016 # jq's own variables
readonly check_judge='
def iso: if type == "string" then (try fromdateiso8601 catch null) else null end;
def answer: if type == "string" and length > 0 then (try fromjson catch null) else null end;
def one_line: tostring | split("\n") | map(select(test("\\S"))) | (first // "") | gsub("[[:cntrl:]]"; "?");
def refused: ((.out // "") == "") and ((.err // "") | test("permissions violation"; "i"));
def incomplete($text): {kind: "INCOMPLETE", text: $text};
# page(items): one page of a list answer, {total, offset, items}, or null for an answer that is
# no list page.
def page(items): (.out | answer) as $a
  | if ($a | type) == "object" and $a.error == null and ($a.total | type) == "number" and ($a.offset | type) == "number"
      and (($a | items // []) | type) == "array"
    then {total: $a.total, offset: $a.offset, items: ($a | items // [])} else null end;
# list_faults(what; items; key): the faults of the pages of one list, read in this order.
def list_faults($what; items; key):
  . as $lines | [$lines[] | page(items)] as $p
  | if ($p | length) == 0 then [incomplete("\($what): no page was read")]
    elif any($p[]; . == null) then
      [range(0; $p | length) as $i | select($p[$i] == null)
        | incomplete("\($what): the read \($lines[$i].arg) is no list answer: \(if ($lines[$i].out // "") == "" then ($lines[$i].err | one_line) else ($lines[$i].out | one_line) end)")]
    else
      [if $p[0].offset != 0 then incomplete("\($what): its first page begins at offset \($p[0].offset), not 0") else empty end,
       (range(1; $p | length) as $i | $p[$i - 1] as $a | $p[$i] as $b | ($a.items | length) as $n
         | (if $n > 1 then $a.offset + $n - 1 else $a.offset + $n end) as $next
         | if $b.offset != $next then incomplete("\($what): page \($i + 1) begins at offset \($b.offset), not at \($next), the last item of page \($i)")
           elif $n > 1 and (($b.items[0] // null) | key) != ($a.items[-1] | key) then incomplete("\($what): page \($i + 1) does not begin with the last item of page \($i), so the list moved between them")
           else empty end),
       ([$p[].total] | unique) as $totals
       | if ($totals | length) > 1 then incomplete("\($what): its pages give the totals \($totals | map(tostring) | join(", ")), so the list moved between them")
         else ([$p[].items[] | key] | unique | length) as $count
           | if $count != $p[0].total then incomplete("\($what): its pages hold \($count), and its first page a total of \($p[0].total)") else empty end
         end]
    end;
def consumer_faults($stream):
  (if (.name | type) == "string" and .name != "" then .name else "(no name)" end) as $name
  | "stream \($stream): consumer \($name)" as $what
  | (if (.name | type) != "string" or .name == "" then incomplete("\($what) has no name") else empty end),
    (if ((.config.filter_subject // "") | type == "string" and length > 0) or ((.config.filter_subjects // []) | type == "array" and length > 0)
     then empty else incomplete("\($what) has no filter") end),
    (if (.config.ack_policy | type) == "string" and .config.ack_policy != "" then empty else incomplete("\($what) has no ack policy") end),
    (if (.delivered.stream_seq | type) == "number" and (.delivered.consumer_seq | type) == "number" then empty else incomplete("\($what) has no delivered position") end),
    (if (.ack_floor.stream_seq | type) == "number" and (.ack_floor.consumer_seq | type) == "number" then empty else incomplete("\($what) has no ack floor") end);
. as $s
| ($s.nats.lines // []) as $lines
| [
  # The times.
  ($s.started_at | iso) as $start | ($s.finished_at | iso) as $end
  | (if $start == null then incomplete("the snapshot holds no start time (started_at)") else empty end),
    (if $end == null then incomplete("the snapshot holds no end time (finished_at)") else empty end),
    (if $start != null and $end != null and $start > $end then incomplete("the read ended (\($s.finished_at)) before it began (\($s.started_at))") else empty end),

  # The deployment read and each legion image'"'"'s revision.
  ($ARGS.positional[] as $ns | ($s.deployments[$ns] // {error: "not read"}) as $d
    | (if $d.error != null then incomplete("the deployment read of \($ns): \($d.error | one_line)") else empty end),
      (if any(($d.items // [])[]; .kind == "Deployment" and .namespace == $ns) then empty
       else incomplete("the deployment read names no Deployment in \($ns)") end),
      (($d.items // [])[] | select([(.containers // [])[], (.init_containers // [])[] | .image | strings | select(length > 0)] | length == 0)
        | incomplete("\(.kind) \(.namespace)/\(.name) has no image"))),
  (([$s.deployments[]?.items[]? | (.containers // [])[], (.init_containers // [])[] | .image | strings | select(test($legion))] | unique[]) as $image
   | ([$s.revisions[]? | select(.image == $image)] | first) as $r
   | if ($r.revision | type) == "string" and ($r.revision | test("^[0-9a-f]{40}$")) then {kind: "REVISION", text: "\($image) \($r.revision)"}
     else incomplete("the image \($image) has no revision\(if $r.error != null then ": \($r.error | one_line)" else "" end)") end),

  # The NATS read.
  (if $s.nats.error != null then incomplete("the NATS read: \($s.nats.error | one_line)") else empty end),
  (if ($lines | last | .leg) != "end" then incomplete("the NATS read'"'"'s log ends before its last line, so what it read is not whole") else empty end),
  ([$lines[] | select(.leg == "streams")] as $pages
   | if ($pages | length) > 0 and ($pages[0] | refused) then incomplete("the stream list ($JS.API.STREAM.NAMES) was refused: \($pages[0].err | one_line)")
     else ($pages | list_faults("the stream list"; .streams; .))[] end),
  ([$lines[] | select(.leg == "streams") | page(.streams) | .items[]? | strings] | unique) as $streams
  | (if ($streams | index($notifications)) == null then incomplete("the stream list does not hold \($notifications)") else empty end),
    ($streams[] as $stream
     | [$lines[] | select(.leg == "stream_info" and .arg == $stream)] as $info
     | [$lines[] | select(.leg == "consumers" and ((.arg | split(" ") | first) == $stream))] as $pages
     | ($info | first | .out | answer) as $a
     | (if ($info | length) == 0 then incomplete("stream \($stream): its info was not read")
        elif ($info[0] | refused) then
          if $stream == $notifications then incomplete("stream \($stream): its info was refused: \($info[0].err | one_line)")
          else {kind: "REFUSED", text: "stream \($stream): its info ($JS.API.STREAM.INFO.\($stream)): \($info[0].err | one_line)"} end
        elif ($a | type) != "object" then incomplete("stream \($stream): its info is no answer: \(if ($info[0].out // "") == "" then ($info[0].err | one_line) else ($info[0].out | one_line) end)")
        elif $a.error != null then incomplete("stream \($stream): its info answered an error: \($a.error | tojson | one_line)")
        else
          (($a.config.metadata // {}).envoy_stream_id // null) as $id
          | ($a.config.name != $stream) as $other
          | (if $other then incomplete("stream \($stream): its info names the stream \($a.config.name // "none")") else empty end),
            (if ($a.created | type) != "string" or $a.created == "" then incomplete("stream \($stream): its info holds no created time") else empty end),
            (if ($a.state.first_seq | type) != "number" or ($a.state.last_seq | type) != "number" then incomplete("stream \($stream): its info holds no first and last sequence") else empty end),
            (if $stream == $notifications and (($id | type) != "string" or $id == "") then incomplete("stream \($stream): its info holds no stream id (config.metadata envoy_stream_id)") else empty end),
            ([$pages[] | page(.consumers) | .items[]?] | unique_by(.name)) as $consumers
            | {kind: "STREAM", text: "\($stream): id \($id // "none"), created \($a.created), sequences \($a.state.first_seq)-\($a.state.last_seq), consumers \($consumers | length), of them sessions'"'"' \([$consumers[] | select((.name | strings) | startswith("s-"))] | length)"}
        end),
       (if ($pages | length) > 0 and ($pages[0] | refused) then
          if $stream == $notifications then incomplete("stream \($stream): its consumer list was refused: \($pages[0].err | one_line)")
          else {kind: "REFUSED", text: "stream \($stream): its consumer list ($JS.API.CONSUMER.LIST.\($stream)): \($pages[0].err | one_line)"} end
        else
          ($pages | list_faults("stream \($stream): its consumer list"; .consumers; .name))[],
          ([$pages[] | page(.consumers) | .items[]?] | unique_by(.name // "") | .[] | consumer_faults($stream)),
          (if $stream == $notifications and ([$pages[] | page(.consumers) | .items[]?] | length) == 0 then incomplete("stream \($stream): its consumer list holds no consumer") else empty end)
        end))
] | .[]'

do_check() {
  [ "$#" = 1 ] || usage "check takes one file"
  local file=$1 lines
  [ -r "$file" ] || usage "check: $file cannot be read"
  jq -e -s --argjson version "$snapshot_version" 'length == 1 and (.[0] | type == "object" and .snapshot == "consumer-snapshot" and .version == $version)' "$file" >/dev/null 2>&1 ||
    usage "check: $file is no consumer-snapshot.sh snapshot of version $snapshot_version"
  lines=$(jq -c --arg notifications "$notifications" --arg legion "$legion_images" "$check_judge" "$file" --args "${namespaces[@]}")
  jq -r '"\(.kind): \(.text)"' <<<"$lines"
  if jq -e -s 'any(.[]; .kind == "INCOMPLETE")' <<<"$lines" >/dev/null; then
    echo "INCOMPLETE"
    exit 1
  fi
  echo "COMPLETE"
}

# --- read -----------------------------------------------------------------------------------------

# The snapshot's own reads, which follow lib/legacy-subjects-gate-nats.sh's functions in the Job's
# script. The stream names go through a file read on descriptor 3, so no nats call can read the
# list from its standard input.
# shellcheck disable=SC2016 # the Job's sh expands these
readonly snapshot_reads='
: >"$work/streams"
offset=0
while :; do
  request streams "$offset" "\$JS.API.STREAM.NAMES" "{\"offset\":$offset}"
  jq -r ".streams[]? | strings" "$work/out" >>"$work/streams" 2>/dev/null
  offset=$(next_page .streams)
  [ "$offset" = "done" ] && break
done
sort -u "$work/streams" >"$work/stream-names"
while IFS= read -r name <&3; do
  request stream_info "$name" "\$JS.API.STREAM.INFO.$name" ""
  offset=0
  while :; do
    request consumers "$name $offset" "\$JS.API.CONSUMER.LIST.$name" "{\"offset\":$offset}"
    offset=$(next_page .consumers)
    [ "$offset" = "done" ] && break
  done
done 3<"$work/stream-names"

printf "end\t-\t0\t\t\n"
'

do_read() {
  local context="" out="" token_file="" inbox_prefix=""
  while [ "$#" -gt 0 ]; do
    case "$1" in
      --context) [ "$#" -ge 2 ] || usage "--context takes a value"; context=$2; shift 2 ;;
      --out) [ "$#" -ge 2 ] || usage "--out takes a value"; out=$2; shift 2 ;;
      --token-file) [ "$#" -ge 2 ] || usage "--token-file takes a value"; token_file=$2; shift 2 ;;
      --inbox-prefix) [ "$#" -ge 2 ] || usage "--inbox-prefix takes a value"; inbox_prefix=$2; shift 2 ;;
      *) usage "unknown argument $1" ;;
    esac
  done
  [ -n "$context" ] || usage "--context <kube-context> is required: the snapshot reads no cluster it was not named"
  [ -n "$out" ] || usage "--out <file> is required"
  [ ! -e "$out" ] || usage "--out $out exists; the snapshot writes a new file and overwrites none"
  [ -d "$(dirname -- "$out")" ] && [ -w "$(dirname -- "$out")" ] ||
    usage "--out $out: its directory $(dirname -- "$out") is no directory the snapshot can write"
  [ -z "$token_file" ] || [[ $token_file =~ ^/[A-Za-z0-9._/-]+$ ]] || usage "--token-file $token_file is not an absolute path"
  case "$token_file/" in
    */../* | */./*) usage "--token-file $token_file holds a . or .. segment; name the token's own path" ;;
  esac
  [ -z "$inbox_prefix" ] || [[ $inbox_prefix =~ ^[A-Za-z0-9_-]+(\.[A-Za-z0-9_-]+)*$ ]] || usage "--inbox-prefix $inbox_prefix is not a NATS subject of literal tokens"
  for tool in kubectl jq curl base64 date; do
    command -v "$tool" >/dev/null 2>&1 || usage "$tool is required and is not on PATH"
  done

  # The gate's Job, taken from the gate's own files: its nats-box pin, and its Job script up to the
  # script's first read, which defines request and next_page and presents the credential. The
  # comment that introduces that first read is left out with it.
  local nats_box job_head
  nats_box=$(sed -n 's/^readonly nats_box="\([^"]*\)"$/\1/p' "$here/legacy-subjects-gate.sh")
  [[ $nats_box =~ ^[^[:space:]]+@sha256:[0-9a-f]{64}$ ]] ||
    usage "legacy-subjects-gate.sh beside this script holds no readonly nats_box pinned by digest, which the snapshot's Job runs"
  job_head=$(awk '/^request [a-z_]+ / {exit} /^#/ {held = held $0 "\n"; next} {printf "%s", held; held = ""; print}' \
    "$here/lib/legacy-subjects-gate-nats.sh")
  if ! grep -q '^request() {$' <<<"$job_head" || ! grep -q '^next_page() {$' <<<"$job_head"; then
    usage "lib/legacy-subjects-gate-nats.sh beside this script defines no request and next_page before its first read"
  fi

  work=$(mktemp -d)
  jobs_made=()
  declare -gA job_state=()
  trap cleanup EXIT
  owner=$(id -un 2>/dev/null || echo unknown)
  owner=$(printf '%s' "$owner" | tr -c 'A-Za-z0-9._-' '-' | cut -c1-63)
  owner=${owner%-}
  owner=${owner:-unknown}
  kube_context=$context
  local unread=0 started_at finished_at ns

  started_at=$(date -u +%Y-%m-%dT%H:%M:%SZ)

  # --- the deployment read
  for ns in "${namespaces[@]}"; do
    if kc -n "$ns" get deploy,statefulset -o json >"$work/deploy.json" 2>"$work/deploy.err" &&
      jq -c "{error: null, items: $deployment_filter}" "$work/deploy.json" >"$work/deploy-$ns.json" 2>>"$work/deploy.err"; then
      echo "READ: the Deployments and StatefulSets of $ns: $(jq '.items | length' "$work/deploy-$ns.json")"
    else
      jq -cn --arg error "$(first_line "$work/deploy.err")" '{error: $error, items: []}' >"$work/deploy-$ns.json"
      echo "UNREAD: the Deployments and StatefulSets of $ns: $(first_line "$work/deploy.err")"
      unread=1
    fi
  done
  jq -n --slurpfile envoy "$work/deploy-envoy.json" --slurpfile dispatch "$work/deploy-dispatch.json" \
    '{envoy: $envoy[0], dispatch: $dispatch[0]}' >"$work/deployments.json"

  # --- each legion image's revision
  : >"$work/revisions.jsonl"
  jq -r --arg legion "$legion_images" '[.[].items[] | .containers[], .init_containers[] | .image | strings | select(test($legion))] | unique[]' \
    "$work/deployments.json" >"$work/legion-images"
  local image record
  while IFS= read -r image <&3; do
    record=$(revision "$image")
    printf '%s\n' "$record" >>"$work/revisions.jsonl"
    if [ -n "$(jq -r '.revision // ""' <<<"$record")" ]; then
      echo "READ: the revision of $image: $(jq -r .revision <<<"$record")"
    else
      echo "UNREAD: the revision of $image: $(jq -r .error <<<"$record")"
      unread=1
    fi
  done 3<"$work/legion-images"

  # --- the NATS read, from the gate's Job
  local nats_error="" missing name
  : >"$work/job-lines.jsonl"
  if ! kc -n envoy get deployment envoy-listener -o json >"$work/listener.json" 2>"$work/listener.err"; then
    nats_error="the listener Deployment envoy/envoy-listener could not be read: $(first_line "$work/listener.err")"
  else
    jq -c --arg token "$token_file" '
      def listener_container: select(.image | test("(^|/)legion/envoy([@:]|$)"))
        | select(.command // [] | length == 0 or (.[0] | split("/") | last) == "envoy-listener");
      .spec.template.spec as $s
      | [$s.containers[] | listener_container] as $listeners
      | ($listeners | first // {}) as $c
      | ([$c.env[]? | select(.name == "NATS_URLS") | .value // empty] | first // null) as $urls
      | (if $token != "" then $token else ([$c.env[]? | select(.name == "NATS_NKEY_SEED_FILE") | .value // empty] | first // null) end) as $file
      | (if $file == null then null else ([$c.volumeMounts[]? | . as $m | select($file | startswith(($m.mountPath | rtrimstr("/")) + "/"))] | first) end) as $mount
      | (if $mount == null then null else ([$s.volumes[]? | select(.name == $mount.name)] | first) end) as $volume
      | {listeners: ($listeners | length), sa: ($s.serviceAccountName // null), urls: $urls,
         credential: (if $token != "" then "token" else "seed" end), file: $file, mount: $mount, volume: $volume}' \
      "$work/listener.json" >"$work/identity.json"
    missing=$(jq -r '[if .listeners != 1 then "one listener container (it has \(.listeners))" else empty end,
        if .sa == null then "a ServiceAccount" else empty end,
        if .urls == null then "NATS_URLS" else empty end,
        if .file == null then "a NATS seed file (NATS_NKEY_SEED_FILE): name the listener'"'"'s projected NATS token with --token-file once the hub is not static" else empty end,
        if .file != null and .mount == null then "a volume mount holding \(if .credential == "token" then "the token file" else "the seed file" end) \(.file)" else empty end,
        if .mount != null and .volume == null then "the volume \(.mount.name)" else empty end] | join("; ")' "$work/identity.json")
    if [ -n "$missing" ]; then
      nats_error="the listener Deployment envoy/envoy-listener lacks $missing"
    else
      name="consumer-snapshot-$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')"
      jq -n --arg name "$name" --arg owner "$owner" --arg image "$nats_box" \
        --arg script "$job_head$snapshot_reads" --arg inbox "$inbox_prefix" --slurpfile identity "$work/identity.json" '
        $identity[0] as $id
        | {"app.kubernetes.io/name": "consumer-snapshot", "created-by": "consumer-snapshot", owner: $owner} as $labels
        | "consumer-snapshot-work" as $scratch
        | {apiVersion: "batch/v1", kind: "Job",
           metadata: {name: $name, namespace: "envoy", labels: $labels},
           spec: {backoffLimit: 0, activeDeadlineSeconds: 300, ttlSecondsAfterFinished: 600,
             template: {metadata: {labels: $labels}, spec: {
               serviceAccountName: $id.sa, automountServiceAccountToken: false, restartPolicy: "Never",
               securityContext: {runAsNonRoot: true, runAsUser: 65534, runAsGroup: 65534, fsGroup: 65534,
                 seccompProfile: {type: "RuntimeDefault"}},
               containers: [{name: "read", image: $image, command: ["sh", "-c", $script],
                 env: ([{name: "NATS_URL", value: $id.urls},
                        (if $id.credential == "token" then {name: "NATS_TOKEN_FILE", value: $id.file} else {name: "NATS_NKEY", value: $id.file} end),
                        {name: "WORK_DIR", value: "/work"}]
                       + (if $inbox == "" then [] else [{name: "NATS_INBOX_PREFIX", value: $inbox}] end)),
                 volumeMounts: [$id.mount + {readOnly: true}, {name: $scratch, mountPath: "/work"}],
                 resources: {requests: {cpu: "250m", memory: "512Mi"}, limits: {cpu: "250m", memory: "512Mi"}},
                 securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: ["ALL"]}}}],
               volumes: [$id.volume, {name: $scratch, emptyDir: {medium: "Memory", sizeLimit: "16Mi"}}]}}}}' >"$work/job.json"
      run_job "$name" "$work/job.json" "$work/job.log" "$work/job-lines.jsonl"
      nats_error=$run_error
      [ -n "$nats_error" ] || [ "$(tail -n 1 "$work/job-lines.jsonl" | jq -r .leg 2>/dev/null)" = end ] ||
        nats_error="the Job's log ends before its last read, so what it read is not whole"
    fi
  fi
  if [ -n "$nats_error" ]; then
    echo "UNREAD: the streams and consumers: $nats_error"
    unread=1
  else
    echo "READ: the streams and consumers: $(jq -s '[.[] | select(.leg == "stream_info")] | length' "$work/job-lines.jsonl") streams, $(jq -s '[.[] | select(.leg == "consumers")] | length' "$work/job-lines.jsonl") consumer list pages"
  fi

  finished_at=$(date -u +%Y-%m-%dT%H:%M:%SZ)

  if ! (set -o noclobber && jq -n --argjson version "$snapshot_version" --arg context "$context" \
    --arg started "$started_at" --arg finished "$finished_at" \
    --slurpfile deployments "$work/deployments.json" --slurpfile revisions "$work/revisions.jsonl" \
    --slurpfile lines "$work/job-lines.jsonl" --arg nats_error "$nats_error" '
    {snapshot: "consumer-snapshot", version: $version, context: $context,
     started_at: $started, finished_at: $finished,
     deployments: $deployments[0], revisions: $revisions,
     nats: {error: (if $nats_error == "" then null else $nats_error end), lines: $lines}}' >"$out") 2>"$work/out.err"; then
    echo "consumer-snapshot.sh: $out could not be written: $(first_line "$work/out.err")" >&2
    exit 1
  fi
  echo "WROTE: $out; judge it with: consumer-snapshot.sh check $out"
  exit "$unread"
}

kc() {
  kubectl --context "$kube_context" --request-timeout=60s "$@"
}

# revision IMAGE prints the image's revision as one line of JSON: {image, manifest, config,
# revision}, or {image, error}. The pull token reaches curl on its standard input, never in its
# arguments.
revision() {
  local image=$1 repo digest token manifest config label
  repo=${image#ghcr.io/}
  repo=${repo%%@*}
  repo=${repo%%:*}
  digest=${image##*@}
  if [[ $image != *@* || ! $digest =~ ^sha256:[0-9a-f]{64}$ ]]; then
    jq -cn --arg image "$image" '{image: $image, error: "it is pinned by no digest"}'
    return
  fi
  if ! curl -fsS --max-time 60 -o "$work/token.json" "https://ghcr.io/token?scope=repository:$repo:pull" 2>"$work/ghcr.err" ||
    ! token=$(jq -er '.token | strings' "$work/token.json" 2>/dev/null); then
    jq -cn --arg image "$image" --arg error "$(first_line "$work/ghcr.err")" '{image: $image, error: "GHCR gave no pull token: \($error)"}'
    return
  fi
  if ! ghcr "$token" "https://ghcr.io/v2/$repo/manifests/$digest" \
    "application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json" "$work/index.json" ||
    ! manifest=$(jq -er '[.manifests[]? | select(.platform.os == "linux")] | first | .digest | strings | select(test("^sha256:[0-9a-f]{64}$"))' "$work/index.json" 2>/dev/null); then
    jq -cn --arg image "$image" --arg error "$(first_line "$work/ghcr.err")" '{image: $image, error: "its digest names no image index with a linux manifest: \($error)"}'
    return
  fi
  if ! ghcr "$token" "https://ghcr.io/v2/$repo/manifests/$manifest" \
    "application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json" "$work/manifest.json" ||
    ! config=$(jq -er '.config.digest | strings | select(test("^sha256:[0-9a-f]{64}$"))' "$work/manifest.json" 2>/dev/null); then
    jq -cn --arg image "$image" --arg manifest "$manifest" --arg error "$(first_line "$work/ghcr.err")" '{image: $image, manifest: $manifest, error: "its linux manifest names no config: \($error)"}'
    return
  fi
  if ! ghcr "$token" "https://ghcr.io/v2/$repo/blobs/$config" "" "$work/config.json" ||
    ! label=$(jq -er '.config.Labels["org.opencontainers.image.revision"] | strings' "$work/config.json" 2>/dev/null); then
    jq -cn --arg image "$image" --arg manifest "$manifest" --arg config "$config" --arg error "$(first_line "$work/ghcr.err")" \
      '{image: $image, manifest: $manifest, config: $config, error: "its config holds no org.opencontainers.image.revision label: \($error)"}'
    return
  fi
  jq -cn --arg image "$image" --arg manifest "$manifest" --arg config "$config" --arg revision "$label" \
    '{image: $image, manifest: $manifest, config: $config, revision: $revision}'
}

# ghcr TOKEN URL ACCEPT OUT makes one GHCR read with the pull token, its answer in OUT and curl's
# error in $work/ghcr.err.
ghcr() {
  printf 'Authorization: Bearer %s\n' "$1" |
    curl -fsSL --max-time 60 -H @- ${3:+-H "Accept: $3"} -o "$4" "$2" 2>"$work/ghcr.err"
}

# delete_job NAME deletes the snapshot's Job NAME and its pod, once, and reads back that envoy
# holds neither, and prints the line saying which.
delete_job() {
  local name=$1 left_job="" left_pods=""
  [ "${job_state[$name]:-}" = made ] || return 0
  job_state[$name]=tried
  kc -n envoy delete job "$name" --cascade=foreground --wait=true --timeout=120s >/dev/null 2>"$work/delete.err" || true
  if left_job=$(kc -n envoy get job "$name" --ignore-not-found -o name 2>"$work/get.err") &&
    left_pods=$(kc -n envoy get pods -l "job-name=$name" -o name 2>>"$work/get.err") &&
    [ -z "$left_job$left_pods" ]; then
    job_state[$name]=deleted
    echo "JOB: deleted envoy/$name, and envoy holds no Job or pod of that name"
  else
    job_state[$name]=kept
    echo "JOB: envoy/$name was not shown deleted${left_job:+ (still listed: $left_job)}$(first_line "$work/delete.err" | sed 's/^/ (/; s/$/)/'); delete it: kubectl --context $kube_context -n envoy delete job $name"
  fi
}

# run_job NAME SPEC LOG LINES creates the Job the file SPEC describes, named NAME, waits for it to
# end, keeps its log in LOG and its lines, read as the Job's script prints them, in LINES, and
# deletes it; it sets run_error to why the Job's reads are not whole, or "". A Job it could not
# create is never reported deleted.
run_job() {
  local name=$1 spec=$2 log=$3 lines=$4 deadline outcome=""
  run_error=""
  : >"$lines"
  if ! kc -n envoy create -f "$spec" -o name >"$work/create.out" 2>"$work/create.err"; then
    run_error="the Job could not be created: $(first_line "$work/create.err")"
    return 0
  fi
  jobs_made+=("$name")
  job_state[$name]=made
  echo "JOB: created envoy/$name at $(date -u +%Y-%m-%dT%H:%M:%SZ), owner $owner"
  deadline=$((SECONDS + 360))
  while :; do
    if kc -n envoy get job "$name" -o json >"$work/job-status.json" 2>"$work/job-status.err"; then
      outcome=$(jq -r 'if (.status.succeeded // 0) >= 1 then "succeeded" elif (.status.failed // 0) >= 1 then "failed" else "" end' "$work/job-status.json")
    fi
    [ -z "$outcome" ] || break
    if [ "$SECONDS" -ge "$deadline" ]; then
      outcome="not finished after 360 s"
      break
    fi
    sleep 2
  done
  if ! kc -n envoy logs "job/$name" >"$log" 2>"$work/logs.err"; then
    run_error="the Job ($outcome) left no log that could be read: $(first_line "$work/logs.err")"
  elif ! jq -R -c 'split("\t") | select(length == 5)
      | {leg: .[0], arg: .[1], rc: (.[2] | tonumber? // -1), out: (.[3] | @base64d), err: (.[4] | @base64d)}' \
    "$log" >"$lines" 2>"$work/parse.err"; then
    run_error="the Job's log could not be read: $(first_line "$work/parse.err")"
  elif [ "$outcome" != succeeded ]; then
    run_error="the Job $outcome; its log ends: $(tail -n 1 "$log" | cut -c1-200)"
  fi
  delete_job "$name"
}

# cleanup deletes each Job when read stops before its own deletion ran (an error, a signal).
# shellcheck disable=SC2329 # cleanup runs through the EXIT trap do_read sets
cleanup() {
  local name
  for name in ${jobs_made[@]+"${jobs_made[@]}"}; do
    delete_job "$name" >&2 || true
  done
  rm -rf "$work"
}

[ "$#" -ge 1 ] || usage "name a command: read or check"
command=$1
shift
case "$command" in
  read) do_read "$@" ;;
  check) do_check "$@" ;;
  *) usage "unknown command $command" ;;
esac
