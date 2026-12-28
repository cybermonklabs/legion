#!/usr/bin/env bash
# shellcheck disable=SC2016,SC2317
# Off for the whole file: NATS subjects begin with $ and are single-quoted on purpose (SC2016),
# and wait_for, the traps and the checks call functions by name (SC2317).
#
# The Job runs a three-server NATS cluster of its own in one pod and captures, from the real
# servers, the shapes the harness's readers parse. This script configures that cluster itself
# (three servers, three copies of each stream, prof_port and the monitor port, and the accounts
# ENVOY, AUDIT, SYS and NOJS with the capture users); the harness's own runs use the NATS chart's
# configuration that nats/render.sh renders.
#
#   spike.sh stage -out <file>        in a checkout: pack the exact bytes the Job runs
#   spike.sh render <inputs> -out <f> in a checkout: fill spike/job.yaml.tmpl, refusing an unset input
#   spike.sh driver                   in the Job's driver container (spike/job.yaml.tmpl starts it)
#   spike.sh node <n>                 in the Job's nats-<n> container (spike/job.yaml.tmpl starts it)
#
# Stage, upload and render (from packages/envoy; `render -h` lists every input):
#   bash loadtest/envoyload/spike.sh stage -out "$TMPDIR/spike-inputs.tgz"
#   Upload that archive to in/<folder>/envoy-harness/<run>/spike-inputs.tgz with the Cloud Storage
#   JSON API (or rewriteTo for an existing object), using a fresh metadata token in the request
#   header, never an argument or log. Keep the response's generation and stage's SHA-256 for render;
#   the Job reads that exact generation and checks its hash before running anything.
#   bash loadtest/envoyload/spike.sh render -image <ref>@sha256:<index digest> -bucket <bucket> \
#     -label-domain <domain> -results-folder <folder> -run <run> -session <id> -title '<title>' \
#     -owner <owner> -project <project> -compute-class <class> \
#     -input-object in/<folder>/envoy-harness/<run>/spike-inputs.tgz \
#     -input-generation <generation> -input-sha256 <sha256> -out "$TMPDIR/<run>.yaml"
#
# What the Job writes, under results/<folder>/envoy-harness/<run>/<pod uid>/ of the bucket, each
# object once (ifGenerationMatch=0), through the storage JSON API with the pod's metadata
# credential, fresh at each call and never in an argument or a log line:
#   started.json          the run, the pod, the image and the staged input's object, generation
#                         and SHA-256, read back and checked before anything runs
#   parts/<nn>-<name>.tgz the capture so far, after each phase, so a lost pod keeps it
#   capture.tgz           the whole capture: every file below, its manifest.jsonl (each file's
#                         actual command, container, times, exit, size and SHA-256) and the logs
#   manifest.jsonl, checks.jsonl
#   spike-complete.json   or spike-failed.json: the verdict, every check with its evidence, the
#                         critical failures by category and each object written
# The bootstrap in spike/job.yaml.tmpl writes spike-failed.json itself when the input cannot be read or
# checked, or when the driver ends without its end object.
#
# The capture (capture.tgz, paths under capture/); testdata/captured/README.md maps the files the
# harness's tests read to these paths:
#   node/nats-<n>/<tag>/   each NATS container's cgroup v2 files (memory.current, memory.stat,
#                          io.stat, the cgroup filesystem's type) and its nats-server's /proc/<pid>
#                          io, status and stat, at quiet, busy-server-<n> and end; node/driver/ the
#                          driver's own and its /proc/net/tcp while connections are open
#   nats/server-<n>/       varz (quiet, during the raw block, after), jsz and each jsz-page-<i>,
#                          raftz, heap.pb.gz and heap-debug1.txt from prof_port, the server's
#                          configuration; nats/server-<n>/varz-busy/ and server-0/burst.json for api.inflight
#   taps/server-<n>/       the raw capture block (raw_block_text), run once on each server with its RUN,
#                          PORT and MONITOR: commands.sh as run, commands.trace with each command's
#                          time, and every .wire file and connz-subs.json it writes; connz-all.json
#   audit/server-<n>/      the audit connection's advisories (audit-advisories.wire), connz of
#                          AUDIT, /subsz of each account before and after the audit connection
#                          subscribes, the NOJS request, the drain's two /varz reads, the system
#                          account's VARZ answer and the marker; audit/no-client/ the sourced
#                          stream; audit/slow/ the dropped count and the slow-consumer error
#   natscli/               nats stream backup and restore; storage/ the JSON API's answers with
#                          their status; postgres.txt; logs/server-<n>.log with every denial line
#
# The run fails, in spike-failed.json and never as a success, on each of these, with its raw
# evidence in the capture (checks.jsonl names each):
#   cgroup-memory    a NATS container without its own memory.current or memory.stat on cgroup v2
#   copies           on any server, no copy of the $JS.API requests (the last delete among them),
#                    the $JS.ACK acknowledgements (+ACK and +TERM), the stored messages with their
#                    headers, an inbox's answer and pull delivery, or the consumer advisories
#                    MAX_DELIVERIES, MSG_TERMINATED and the last delete
#   audit-readiness  on any server, no audit connection, a /subsz of ENVOY, SYS or NOJS that does
#                    not list it, or no advisory of ENVOY on it
#   infrastructure   the cluster or the notification stream never ready, or a driver step that
#                    failed
# Every required shape remains a check, including the shapes outside the three stop categories.
# A missing shape is listed under not_observed and prevents a complete capture.
set +x
set -Eeuo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
SPIKE=$here/spike
WORK=/work
CAP=$WORK/capture
CLUSTER=$WORK/cluster
CONTROL=$WORK/control
BIN=$WORK/bin
OUT=$WORK/out
PORT=(14220 14221 14222)
ROUTE=(16220 16221 16222)
MON=(18220 18221 18222)
PROF=(19220 19221 19222)
ACCOUNTS=(ENVOY AUDIT SYS NOJS)
CONTAINER=${CONTAINER:-checkout}
MANIFEST=/dev/null

die() {
	echo "spike.sh: $*" >&2
	exit 2
}

stamp() { date -u +%FT%T.%NZ; }

# quote prints its arguments as one shell-quoted command line.
quote() {
	local out="" a
	for a in "$@"; do
		out+="${out:+ }$(printf '%q' "$a")"
	done
	printf '%s' "$out"
}

# record <path> <started> <ended> <exit: a number or null> <command> [note]: one line of the
# container's manifest for a file under the capture.
record() {
	local f="$CAP/$1" bytes=0 sum=""
	if [ -f "$f" ]; then
		bytes=$(stat -c %s "$f")
		sum=$(sha256sum "$f" | cut -d' ' -f1)
	fi
	jq -nc --arg path "$1" --arg started "$2" --arg ended "$3" --argjson exit "$4" --arg command "$5" \
		--arg note "${6:-}" --arg container "$CONTAINER" --argjson bytes "$bytes" --arg sha256 "$sum" \
		'{path: $path, container: $container, command: $command, started_at: $started, ended_at: $ended,
		  exit: $exit, bytes: $bytes, sha256: (if $sha256 == "" then null else $sha256 end)}
		 + (if $note == "" then {} else {note: $note} end)' >>"$MANIFEST"
}

# cap <path> <command...>: runs the command with its standard output in the capture's <path> and
# its standard error beside it (<path>.stderr, kept when not empty), and records it. A failing
# command is recorded, never fatal: the checks read the record. CAP_NOTE adds a note.
cap() {
	local rel=$1 start end rc=0
	shift
	mkdir -p "$(dirname "$CAP/$rel")"
	start=$(stamp)
	"$@" >"$CAP/$rel" 2>"$CAP/$rel.stderr" || rc=$?
	end=$(stamp)
	[ -s "$CAP/$rel.stderr" ] || rm -f "$CAP/$rel.stderr"
	record "$rel" "$start" "$end" "$rc" "$(quote "$@")" "${CAP_NOTE:-}"
}

# bg_start <path> <command...> starts a capture in the background; bg_wait <path> [note] waits for
# it and records it; bg_stop <path> [note] ends it with SIGTERM first.
declare -A BG_PID=() BG_START=() BG_CMD=()
bg_start() {
	local rel=$1
	shift
	mkdir -p "$(dirname "$CAP/$rel")"
	BG_START[$rel]=$(stamp)
	BG_CMD[$rel]=$(quote "$@")
	"$@" >"$CAP/$rel" 2>"$CAP/$rel.stderr" &
	BG_PID[$rel]=$!
}
bg_wait() {
	local rel=$1 rc=0
	wait "${BG_PID[$rel]}" || rc=$?
	[ -s "$CAP/$rel.stderr" ] || rm -f "$CAP/$rel.stderr"
	record "$rel" "${BG_START[$rel]}" "$(stamp)" "$rc" "${BG_CMD[$rel]}" "${2:-}"
	unset "BG_PID[$rel]"
}
bg_stop() {
	kill -TERM "${BG_PID[$1]}" 2>/dev/null || true
	bg_wait "$1" "${2:-ended with SIGTERM}"
}

# wait_for <seconds> <command...>: until the command succeeds, at most that long.
wait_for() {
	local deadline=$((SECONDS + $1))
	shift
	until "$@"; do
		[ "$SECONDS" -lt "$deadline" ] || return 1
		sleep 1
	done
}

# The storage JSON API. auth_header prints one header line with a fresh metadata token, which curl
# reads from a pipe (-H @<(auth_header)): the token is never an argument, a variable or a log line.
auth_header() {
	curl -sS --fail -m 20 -H 'Metadata-Flavor: Google' \
		'http://169.254.169.254/computeMetadata/v1/instance/service-accounts/default/token' |
		jq -er 'if (.access_token | type) == "string" then "Authorization: Bearer " + .access_token else error("no metadata credential") end'
}
uri() { jq -rn --arg s "$1" '$s|@uri'; }

# put_object <name under the attempt's prefix> <file>: a write-once upload, recorded in
# uploads.jsonl with its answer's generation; it fails when the object was not stored.
put_object() {
	local status=000 answer=$OUT/put-answer.json
	status=$(curl -sS -m 60 -o "$answer" -w '%{http_code}' -H @<(auth_header) \
		-H 'Content-Type: application/octet-stream' --data-binary @"$2" \
		"https://storage.googleapis.com/upload/storage/v1/b/$BUCKET/o?uploadType=media&ifGenerationMatch=0&name=$(uri "$PREFIX/$1")") || true
	jq -nc --arg object "$1" --arg status "$status" --arg sha256 "$(sha256sum "$2" | cut -d' ' -f1)" \
		--argjson bytes "$(stat -c %s "$2")" --slurpfile answer <(jq -c . "$answer" 2>/dev/null || echo '{}') \
		'{object: $object, status: $status, bytes: $bytes, sha256: $sha256,
		  generation: ($answer[0].generation // null), md5_hash: ($answer[0].md5Hash // null)}' >>"$OUT/uploads.jsonl"
	echo "MARK stored $1: HTTP $status"
	[ "$status" = 200 ]
}

PART=0
upload_part() {
	local rc=0
	PART=$((PART + 1))
	tar -C "$WORK" -czf "$OUT/part.tgz" --warning=no-file-changed capture || rc=$?
	# Exit 1 means a live capture grew while tar read it. This is an interim checkpoint only;
	# capture.tgz is packed after every writer stops. Other archive errors are failures.
	if [ "$rc" -gt 1 ]; then
		echo "part $1 could not be packed (tar exit $rc)" >>"$ERRORS"
		return 0
	fi
	put_object "parts/$(printf '%02d' "$PART")-$1.tgz" "$OUT/part.tgz" || echo "part $1 was not stored" >>"$ERRORS"
}

# ---- stage and render: in a checkout ----

STAGED=(go.mod go.sum loadtest/envoyload/spike.sh loadtest/envoyload/spike/job.yaml.tmpl
	loadtest/envoyload/spike/raw-request.py loadtest/envoyload/spike/observe.py
	loadtest/envoyload/spike/pull-ack.py loadtest/envoyload/spike/burst.py
	loadtest/envoyload/spike/check.py loadtest/envoyload/spike/slow.go
	loadtest/envoyload/spike/systems.py loadtest/envoyload/spike/inventory.py)

stage() {
	local out="" descriptor="" ci_tools="" root f scratch rc=0
	while [ $# -gt 0 ]; do
		[ $# -ge 2 ] || die "stage: $1 needs a value"
		case $1 in
		-out) out=$2 ;;
		-descriptor) descriptor=$2 ;;
		-ci-tools) ci_tools=$2 ;;
		*) die "stage: unknown argument $1; usage: spike.sh stage -out <file> [-descriptor <JSON>] [-ci-tools <canonical YAML>]" ;;
		esac
		shift 2
	done
	[ -n "$out" ] || die "stage: -out <file> is required"
	: "${TMPDIR:?stage needs TMPDIR for its private scratch}"
	root=$(cd "$here/../.." && pwd)
	for f in "${STAGED[@]}"; do
		[ -f "$root/$f" ] || die "stage: $f is missing from $root"
	done
	[ -z "$descriptor" ] || [ -f "$descriptor" ] || die "stage: -descriptor does not name a file"
	[ -z "$ci_tools" ] || [ -f "$ci_tools" ] || die "stage: -ci-tools does not name a file"
	scratch=$(mktemp -d "$TMPDIR/envoy-spike-stage.XXXXXX")
	mkdir "$scratch/inputs"
	[ -z "$descriptor" ] || cp "$descriptor" "$scratch/inputs/capture-descriptor.json"
	[ -z "$ci_tools" ] || cp "$ci_tools" "$scratch/inputs/ci-tools.yaml"
	(cd "$root" && tar --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner -cf - "${STAGED[@]}" -C "$scratch" inputs) | gzip -9n >"$out" || rc=$?
	rm -rf "$scratch"
	[ "$rc" = 0 ] || die "stage: could not pack the archive"
	echo "staged $out"
	echo "sha256 $(sha256sum "$out" | cut -d' ' -f1)"
	echo "bytes $(stat -c %s "$out")"
	(cd "$root" && sha256sum "${STAGED[@]}")
	[ -z "$descriptor" ] || sha256sum "$descriptor"
	[ -z "$ci_tools" ] || sha256sum "$ci_tools"
	echo "Upload it under in/<folder>/envoy-harness/ and give render its object name, generation and SHA-256."
	echo "A missing descriptor entry is recorded as a failed system-capture prerequisite."
}

RENDER_INPUTS=(IMAGE BUCKET LABEL_DOMAIN RESULTS_FOLDER RUN SESSION TITLE OWNER PROJECT COMPUTE_CLASS INPUT_OBJECT INPUT_GENERATION INPUT_SHA256 MODE)

render_usage() {
	cat <<'USAGE'
usage: spike.sh render -image <ref>@sha256:<digest> -bucket <bucket> -label-domain <domain>
  -results-folder <folder> -run <run> -session <id> -title <title> -owner <owner>
  -project <project> -compute-class <class> -input-object <object> -input-generation <n>
  -input-sha256 <hex> [-mode capture|fail-shape] -out <file>

Every input but -mode is required, and none has a default: this public script names no bucket,
label domain, registry, project, account or compute class.
  -image             every container's image, by its index digest (the worker image)
  -bucket            the build farm's bucket for build Job inputs and results
  -label-domain      the domain of the build farm's label and annotation keys
  -results-folder    the <folder> of results/<folder>/envoy-harness/<run>/<pod uid>/
  -run               this run's id: lower-case letters, digits and '-'
  -session, -title   the submitting session's id (a label) and its title (an annotation)
  -owner, -project   the owner and project labels
  -compute-class     the class of the node the pod runs on
  -input-object      the staged archive (spike.sh stage), under in/<folder>/envoy-harness/
  -input-generation  its generation, which the Job reads and checks
  -input-sha256      its SHA-256, which the Job checks before it unpacks it
  -mode              capture (the default) runs the spike; fail-shape writes its failed end
                     object and exits 1, so its Job supplies the manager's failed Job record
USAGE
}

render() {
	local out="" name flag
	declare -A inputs=([MODE]=capture)
	while [ $# -gt 0 ]; do
		case $1 in
		-h | -help | --help) render_usage && return 0 ;;
		-out) out=${2:-} && shift 2 && continue ;;
		-image) name=IMAGE ;;
		-bucket) name=BUCKET ;;
		-label-domain) name=LABEL_DOMAIN ;;
		-results-folder) name=RESULTS_FOLDER ;;
		-run) name=RUN ;;
		-session) name=SESSION ;;
		-title) name=TITLE ;;
		-owner) name=OWNER ;;
		-project) name=PROJECT ;;
		-compute-class) name=COMPUTE_CLASS ;;
		-input-object) name=INPUT_OBJECT ;;
		-input-generation) name=INPUT_GENERATION ;;
		-input-sha256) name=INPUT_SHA256 ;;
		-mode) name=MODE ;;
		*) render_usage >&2 && die "render: unknown argument $1" ;;
		esac
		[ $# -ge 2 ] || die "render: $1 needs a value"
		inputs[$name]=$2
		shift 2
	done
	local missing=()
	for name in "${RENDER_INPUTS[@]}"; do
		[ -n "${inputs[$name]:-}" ] || missing+=("$name")
	done
	[ -n "$out" ] || missing+=(out)
	[ ${#missing[@]} -eq 0 ] || die "render: set ${missing[*]} (render -h lists each input)"
	local label='^[A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?$' title='^[^"\\[:cntrl:]]{1,200}$'
	[[ ${inputs[IMAGE]} =~ ^[a-z0-9][-a-z0-9._/:]*@sha256:[0-9a-f]{64}$ ]] || die "render: -image must name an image by its digest, <ref>@sha256:<64 hex>"
	[[ ${inputs[BUCKET]} =~ ^[a-z0-9][-a-z0-9_.]{1,220}[a-z0-9]$ ]] || die "render: -bucket is no bucket name"
	[[ ${inputs[LABEL_DOMAIN]} =~ ^([a-z0-9]([-a-z0-9]*[a-z0-9])?\.)+[a-z]{2,63}$ ]] || die "render: -label-domain is no domain"
	[[ ${inputs[RESULTS_FOLDER]} =~ ^[A-Za-z0-9][-A-Za-z0-9_.]{0,127}$ ]] || die "render: -results-folder must be one path segment of letters, digits, '-', '_' and '.'"
	[[ ${inputs[RUN]} =~ ^[a-z0-9]([-a-z0-9]{0,40}[a-z0-9])?$ ]] || die "render: -run must be lower-case letters, digits and '-', at most 42"
	for name in SESSION OWNER PROJECT COMPUTE_CLASS; do
		flag=${name,,}
		[[ ${inputs[$name]} =~ $label ]] || die "render: -${flag//_/-} must be a label value"
	done
	[[ ${inputs[TITLE]} =~ $title ]] || die "render: -title must be one line of at most 200 characters, with no '\"' and no '\\'"
	[[ ${inputs[INPUT_OBJECT]} == "in/${inputs[RESULTS_FOLDER]}/envoy-harness/"* ]] || die "render: -input-object must be under in/<results folder>/envoy-harness/"
	[[ ${inputs[INPUT_OBJECT]} =~ ^[-A-Za-z0-9_./]+$ && ${inputs[INPUT_OBJECT]} != *..* ]] || die "render: -input-object must be a plain object name"
	[[ ${inputs[INPUT_GENERATION]} =~ ^[0-9]{1,20}$ ]] || die "render: -input-generation must be a generation number"
	[[ ${inputs[INPUT_SHA256]} =~ ^[0-9a-f]{64}$ ]] || die "render: -input-sha256 must be 64 lower-case hex digits"
	[[ ${inputs[MODE]} =~ ^(capture|fail-shape)$ ]] || die "render: -mode must be capture or fail-shape"
	for name in "${RENDER_INPUTS[@]}"; do
		export "SPIKE_INPUT_$name=${inputs[$name]}"
	done
	SPIKE_INPUTS="${RENDER_INPUTS[*]}" python3 - "$here/spike/job.yaml.tmpl" "$out" <<'PY'
import os, re, sys
names = os.environ["SPIKE_INPUTS"].split()
text = open(sys.argv[1]).read()
absent = [n for n in names if "${" + n + "}" not in text]
if absent:
    sys.exit("spike.sh: render: spike/job.yaml.tmpl uses no ${" + "}, ${".join(absent) + "}")
text = re.sub(r"\$\{(" + "|".join(names) + r")\}", lambda m: os.environ["SPIKE_INPUT_" + m[1]], text)
with open(sys.argv[2], "w") as f:
    f.write(text)
PY
	echo "rendered $out: run ${inputs[RUN]}, mode ${inputs[MODE]}"
	echo "results: results/${inputs[RESULTS_FOLDER]}/envoy-harness/${inputs[RUN]}/<pod uid>/ in the bucket"
}

# ---- the cluster ----

# write_nats_conf <n>: server n's configuration. Every name in it is a public fixture name, so no
# wire capture of the cluster needs a substitution; the password of every capture user is the
# fixture's `test`.
write_nats_conf() {
	local n=$1 r
	mkdir -p "$CLUSTER/store-$n"
	{
		printf 'server_name: nats-%d\n' "$n"
		printf 'listen: 127.0.0.1:%d\n' "${PORT[n]}"
		printf 'http: 127.0.0.1:%d\n' "${MON[n]}"
		printf 'prof_port: %d\n' "${PROF[n]}"
		printf 'max_payload: 1MB\n'
		printf 'jetstream {\n  store_dir: "%s"\n  max_memory_store: 256MB\n  max_file_store: 2GB\n}\n' "$CLUSTER/store-$n"
		printf 'cluster {\n  name: envoy-spike\n  listen: 127.0.0.1:%d\n  routes: [\n' "${ROUTE[n]}"
		for r in "${ROUTE[@]}"; do
			printf '    "nats-route://127.0.0.1:%d"\n' "$r"
		done
		printf '  ]\n}\n'
		cat <<'CONF'
system_account: "SYS"
accounts {
  ENVOY: {
    jetstream: enabled
    users: [
      {user: capture-accepted, password: test, permissions: {
        publish: {allow: ["$JS.API.>", "$JS.ACK.>", "$JS.SNAPSHOT.>", "notifications.capture.>", "capture.>"]}
        subscribe: {allow: ["_INBOX.capture.>"]}
      }}
      # Separate users for the historical programs, whose old inbox-prefix settings did not
      # exist. These boot-only fixture grants never alter the raw success/denial users.
      {user: capture-baseline-listener, password: test}
      {user: capture-baseline-dispatch, password: test}
      {user: capture-denied, password: test, permissions: {
        publish: {deny: ["$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", "capture.stream", "$JS.API.CONSUMER.MSG.NEXT.>"]}
        subscribe: {allow: ["_INBOX.capture.>"]}
      }}
      {user: capture-observer, password: test, permissions: {
        publish: {deny: [">"]}
        subscribe: {allow: ["_INBOX.capture.>", "$JS.EVENT.ADVISORY.CONSUMER.>", "$JS.API.>", "$JS.ACK.>", "notifications.capture.>", "capture.stream"]}
      }}
    ]
    exports: [
      {stream: "$JS.EVENT.ADVISORY.API", accounts: ["AUDIT"]}
    ]
  }
  AUDIT: {
    users: [
      {user: capture-audit, password: test, permissions: {
        publish: {allow: ["$JS.EVENT.ADVISORY.API"]}
        subscribe: {allow: [">"]}
      }}
    ]
    imports: [
      {stream: {account: "ENVOY", subject: "$JS.EVENT.ADVISORY.API"}, prefix: "ENVOY"}
      {stream: {account: "SYS", subject: "$JS.EVENT.ADVISORY.API"}, prefix: "SYS"}
      {stream: {account: "NOJS", subject: "$JS.EVENT.ADVISORY.API"}, prefix: "NOJS"}
    ]
  }
  SYS: {
    users: [
      {user: capture-sys, password: test}
    ]
    exports: [
      {stream: "$JS.EVENT.ADVISORY.API", accounts: ["AUDIT"]}
    ]
  }
  NOJS: {
    users: [
      {user: capture-nojs, password: test, permissions: {
        publish: {allow: ["$JS.API.>"]}
        subscribe: {allow: ["_INBOX.capture.>"]}
      }}
    ]
    exports: [
      {stream: "$JS.EVENT.ADVISORY.API", accounts: ["AUDIT"]}
    ]
  }
}
CONF
	} >"$CLUSTER/nats-$n.conf"
}

# proc_reads <dir under the capture> <tag> [pid]: this container's cgroup v2 files and, with a pid,
# that process's /proc files, under <dir>/<tag>/.
proc_reads() {
	local base=$1/$2 pid=${3:-} f
	cap "$base/cgroup-fs-type.txt" stat -fc %T /sys/fs/cgroup
	for f in memory.current memory.stat memory.max memory.peak io.stat cpu.stat; do
		cap "$base/$f" cat "/sys/fs/cgroup/$f"
	done
	cap "$base/cgroup-listing.txt" ls -la /sys/fs/cgroup
	cap "$base/self-cgroup.txt" cat /proc/self/cgroup
	cap "$base/cgroup-mounts.txt" grep cgroup /proc/self/mountinfo
	if [ -n "$pid" ]; then
		for f in io status stat cgroup; do
			cap "$base/nats-server/$f" cat "/proc/$pid/$f"
		done
	fi
}

# node <n>: the nats-<n> container. It starts server n once the driver's ready marker exists,
# answers the driver's proc-read requests on the shared volume, and stops its server and ends at
# the driver's stop marker, or when the driver's heartbeat is 180 s old.
node() {
	local n=${1:?usage: spike.sh node <n>}
	[[ $n =~ ^[012]$ ]] || die "node: n is 0, 1 or 2"
	CONTAINER=nats-$n
	MANIFEST=$CAP/node/nats-$n/manifest.jsonl
	local state=$CLUSTER/nats-$n req tag pid up=0 died=0 lost=0 rc=0 beat
	mkdir -p "$CAP/node/nats-$n" "$CAP/logs" "$CONTROL/nats-$n"
	cap "node/nats-$n/nats-server-version.txt" nats-server --version
	nats-server -c "$CLUSTER/nats-$n.conf" -l "$CAP/logs/server-$n.log" >"$CAP/logs/server-$n.stdout" 2>&1 &
	pid=$!
	echo "MARK nats-$n started nats-server pid=$pid"
	for _ in $(seq 1 120); do
		kill -0 "$pid" 2>/dev/null || break
		if [ "$(curl -sS -m 2 -o /dev/null -w '%{http_code}' "http://127.0.0.1:${MON[n]}/varz" 2>/dev/null)" = 200 ]; then
			up=1
			break
		fi
		sleep 0.5
	done
	jq -nc --argjson pid "$pid" --argjson up "$up" --arg at "$(stamp)" '{pid: $pid, up: ($up == 1), at: $at}' >"$state.state"
	if [ "$up" = 1 ]; then
		: >"$state.ready"
	fi
	echo "MARK nats-$n up=$up"
	while :; do
		for req in "$CONTROL/nats-$n"/*.req; do
			[ -e "$req" ] || continue
			tag=$(basename "$req" .req)
			mv "$req" "$req.taken"
			proc_reads "node/nats-$n" "$tag" "$pid"
			: >"$CONTROL/nats-$n/$tag.done"
		done
		[ ! -e "$CONTROL/stop" ] || break
		beat=$(cat "$CONTROL/heartbeat" 2>/dev/null || echo 0)
		if [ $(($(date -u +%s) - beat)) -gt 180 ]; then
			lost=1
			echo "MARK nats-$n: the driver's heartbeat is over 180 s old"
			break
		fi
		if [ "$died" = 0 ] && ! kill -0 "$pid" 2>/dev/null; then
			died=1
			wait "$pid" || rc=$?
			jq -nc --argjson exit "$rc" --arg at "$(stamp)" '{exit: $exit, at: $at}' >"$state.exited"
			echo "MARK nats-$n: nats-server ended before the stop marker, exit $rc"
		fi
		sleep 0.5
	done
	if [ "$died" = 0 ]; then
		kill -TERM "$pid" 2>/dev/null || true
		for _ in $(seq 1 40); do
			kill -0 "$pid" 2>/dev/null || break
			sleep 0.5
		done
		kill -KILL "$pid" 2>/dev/null || true
		wait "$pid" || rc=$?
	fi
	jq -nc --argjson exit "$rc" --argjson died "$died" --argjson lost "$lost" --arg at "$(stamp)" \
		--arg stop "$(cat "$CONTROL/stop" 2>/dev/null || true)" \
		'{exit: $exit, ended_before_stop: ($died == 1), driver_lost: ($lost == 1), stop: $stop, at: $at}' >"$state.stopped"
	echo "MARK nats-$n stopped: exit $rc"
	[ "$died" = 0 ] && [ "$lost" = 0 ]
}

nodes_ready() { [ -e "$CLUSTER/nats-0.ready" ] && [ -e "$CLUSTER/nats-1.ready" ] && [ -e "$CLUSTER/nats-2.ready" ]; }
nodes_done() { [ -e "$CONTROL/nats-0/$1.done" ] && [ -e "$CONTROL/nats-1/$1.done" ] && [ -e "$CONTROL/nats-2/$1.done" ]; }
nodes_stopped() { [ -e "$CLUSTER/nats-0.stopped" ] && [ -e "$CLUSTER/nats-1.stopped" ] && [ -e "$CLUSTER/nats-2.stopped" ]; }

# node_reads <tag>: asks each NATS container for its proc reads and waits for all three.
node_reads() {
	local n
	for n in 0 1 2; do
		: >"$CONTROL/nats-$n/$1.req"
	done
	wait_for 60 nodes_done "$1" || echo "a NATS container did not answer its $1 reads in 60 s" >>"$ERRORS"
}

cluster_formed() {
	local n
	for n in 0 1 2; do
		curl -sS -m 3 "http://127.0.0.1:${MON[n]}/routez" 2>/dev/null | jq -e '.num_routes >= 2' >/dev/null || return 1
		curl -sS -m 3 "http://127.0.0.1:${MON[n]}/jsz" 2>/dev/null | jq -e '(.meta_cluster.leader // "") != ""' >/dev/null || return 1
		curl -sS -m 3 "http://127.0.0.1:${MON[n]}/healthz" 2>/dev/null | jq -e '.status == "ok"' >/dev/null || return 1
	done
}

audit_subscribed() {
	local n
	for n in 0 1 2; do
		curl -sS -m 3 "http://127.0.0.1:${MON[n]}/connz?subs=1&acc=AUDIT" 2>/dev/null |
			jq -e '[.connections[]? | select(.name == "capture-audit" and any(.subscriptions_list[]?; . == ">"))] | length >= 1' >/dev/null || return 1
	done
}

# ---- checks ----

# check <id> <category> <critical: true|false> <ok: 1|0> <evidence path> <detail>
check() {
	local ok=false
	[ "$4" = 1 ] && ok=true
	jq -nc --arg id "$1" --arg category "$2" --argjson critical "$3" --argjson ok "$ok" --arg evidence "$5" --arg detail "$6" \
		'{id: $id, category: $category, critical: $critical, ok: $ok, evidence: $evidence, detail: $detail}' >>"$CHECKS"
	echo "MARK check $1: $([ "$4" = 1 ] && echo ok || echo FAIL)$([ "$3" = true ] && echo ' (critical)' || true)"
}

# scan <path> <check.py tests...>: check.py's JSON line for a capture, or why there is none.
scan() {
	local rel=$1 res
	shift
	if [ -f "$CAP/$rel" ]; then
		res=$(python3 "$SPIKE/check.py" "$CAP/$rel" "$@" 2>&1) || res="check.py failed: $res"
	else
		res="the file is missing"
	fi
	printf '%s\n' "$res"
}

# expect_frames <id> <category> <critical> <path> <least frames> <check.py tests...>
expect_frames() {
	local id=$1 category=$2 critical=$3 rel=$4 least=$5 res n ok=0
	shift 5
	res=$(scan "$rel" "$@")
	n=$(jq -r '.matching // -1' <<<"$res" 2>/dev/null) || n=-1
	if [ "$n" -ge "$least" ] && [ "$(jq -r '.truncated' <<<"$res" 2>/dev/null)" = false ]; then
		ok=1
	fi
	check "$id" "$category" "$critical" "$ok" "$rel" "at least $least frames matching $(quote "$@"): $res"
}

# expect_refusals <id> <path> <least> <regex>: -ERR lines of a raw capture that check.py read
# whole, as expect_frames asks: a truncated capture holds no refusal.
expect_refusals() {
	local res n ok=0
	res=$(scan "$2" --err "$4")
	n=$(jq -r '.errors // -1' <<<"$res" 2>/dev/null) || n=-1
	if [ "$n" -ge "$3" ] && [ "$(jq -r '.truncated' <<<"$res" 2>/dev/null)" = false ]; then
		ok=1
	fi
	check "$1" shape false "$ok" "$2" "at least $3 -ERR lines matching $4: $res"
}

# expect_json <id> <category> <critical> <path> <jq test>
expect_json() {
	local ok=0
	[ -f "$CAP/$4" ] && jq -e "$5" "$CAP/$4" >/dev/null 2>&1 && ok=1
	check "$1" "$2" "$3" "$ok" "$4" "jq: $5"
}

# exit_of <path>: the exit the driver's manifest records for a path, or "missing".
exit_of() {
	jq -rs --arg p "$1" 'map(select(.path == $p)) | if length == 0 then "missing" else (last | .exit | tostring) end' \
		"$CAP/manifest-driver.jsonl" 2>/dev/null || echo missing
}

cgroup_readable() {
	local base=node/nats-$1/quiet
	[ "$(cat "$CAP/$base/cgroup-fs-type.txt" 2>/dev/null || true)" = cgroup2fs ] &&
		[ -s "$CAP/$base/memory.current" ] && [ -s "$CAP/$base/memory.stat" ] &&
		jq -es --arg base "$base" 'map(select(.path == ($base + "/memory.current") or .path == ($base + "/memory.stat")))
		  | length == 2 and all(.[]; .exit == 0)' "$CAP/node/nats-$1/manifest.jsonl" >/dev/null 2>&1
}

# observer_sid <n> <file> <subject>: the SID of <subject> on the observer that wrote <file> in
# server n's raw block, read from that block's commands.sh as it ran: observe.py sends one SUB for
# each subject of its comma-separated list, in the list's order, with the SIDs 1, 2 and so on.
observer_sid() {
	local line words list subjects i
	line=$(grep -F "> \"\$RUN/$2\"" "$CAP/taps/server-$1/commands.sh" 2>/dev/null) || return 1
	read -ra words <<<"$line"
	[[ ${words[1]:-} == *'/spike/observe.py"' ]] || return 1
	list=${words[4]:-}
	IFS=, read -ra subjects <<<"${list//\'/}"
	for i in "${!subjects[@]}"; do
		if [ "${subjects[i]}" = "$3" ]; then
			echo $((i + 1))
			return 0
		fi
	done
	return 1
}

# expect_inbox_pull <n>: the inbox observer's copy of capture_pull's delivery. JetStream sends a
# pull's delivery to the puller's reply inbox, but the frame carries the stored message's own
# subject (notifications.capture.one) and its $JS.ACK reply, not the inbox, in inbox-copies.wire as
# in pull-delivery.wire. So the copy is a frame on the SID of the observer's own _INBOX.capture.>
# SUB whose subject and reply are those of the delivery that pull-delivery.wire's puller got; the
# reply's counts and time make it that one delivery.
expect_inbox_pull() {
	local n=$1 t=taps/server-$1 sid pulled copied ok=0
	local delivery=(--subject 'notifications\.capture\.one' --reply '\$JS\.ACK\.ENVOY_NOTIFICATIONS\.capture_pull(\.[0-9]+){5}' --list)
	pulled=$(scan "$t/pull-delivery.wire" "${delivery[@]}")
	if sid=$(observer_sid "$n" inbox-copies.wire '_INBOX.capture.>'); then
		copied=$(scan "$t/inbox-copies.wire" --sid "$sid" "${delivery[@]}")
	else
		sid=none
		copied="taps/server-$n/commands.sh names no observer of inbox-copies.wire with a SUB of _INBOX.capture.>"
	fi
	if jq -en --argjson copied "$copied" --argjson pulled "$pulled" \
		'$copied.truncated == false and $pulled.truncated == false
		 and any($copied.listed[]; . as $c | any($pulled.listed[]; .subject == $c.subject and .reply == $c.reply))' >/dev/null 2>&1; then
		ok=1
	fi
	check "copies.inbox-pull.server-$n" copies true "$ok" "$t/inbox-copies.wire" \
		"a frame on SID $sid (the _INBOX.capture.> SUB of the observer of inbox-copies.wire in $t/commands.sh) with the subject and reply of a delivery in pull-delivery.wire, each matching $(quote "${delivery[@]}"): inbox-copies.wire $copied; pull-delivery.wire $pulled"
}

# expect_next_accepted <n>: nats-server sends no reply to a NEXT for a missing consumer, so the
# check asks for none. The permitted request is the $JS.API observer's copy of it from
# capture-accepted's inbox, with no permission refusal in next-accepted.wire and no denial of
# capture-accepted on that subject in the server's log. capture-denied's NEXT on the same subject
# is denied there on purpose: shape.next-denied holds its refusal.
expect_next_accepted() {
	local n=$1 t=taps/server-$1 log=logs/server-$1.log copy refused denied=unreadable ok=0
	local re='capture-accepted.*Publish Violation.*Subject "\$JS\.API\.CONSUMER\.MSG\.NEXT\.ENVOY_NOTIFICATIONS\.CAPTURE_MISSING"'
	copy=$(scan "$t/api-copies.wire" --subject '\$JS\.API\.CONSUMER\.MSG\.NEXT\.ENVOY_NOTIFICATIONS\.CAPTURE_MISSING' --reply '_INBOX\.capture\.capture_accepted')
	refused=$(scan "$t/next-accepted.wire" --err 'Permissions Violation')
	if [ -r "$CAP/$log" ]; then
		denied=$(grep -cE "$re" "$CAP/$log" || true)
	fi
	if jq -e '.matching >= 1 and .truncated == false' <<<"$copy" >/dev/null 2>&1 &&
		jq -e '.errors == 0 and .truncated == false' <<<"$refused" >/dev/null 2>&1 && [ "$denied" = 0 ]; then
		ok=1
	fi
	check "shape.next-accepted.server-$n" shape false "$ok" "$t/next-accepted.wire" \
		"capture-accepted's NEXT copied in api-copies.wire: $copy; no 'Permissions Violation' -ERR line in next-accepted.wire: $refused; no line of $log matching $re: $denied"
}

# copy_checks <n>: stop conditions for the raw block, evaluated before the next server's block.
# Finalization also calls it for blocks that did not run, to record their missing evidence.
copy_checks() {
	local n=$1 t=taps/server-$1
	jq -es --arg id "copies.api.server-$n" 'any(.[]; .id == $id)' "$CHECKS" >/dev/null 2>&1 && return 0
	expect_frames "copies.api.server-$n" copies true "$t/api-copies.wire" 1 --subject '\$JS\.API\..+'
	expect_frames "copies.api-last-delete.server-$n" copies true "$t/api-copies.wire" 1 --subject '\$JS\.API\.CONSUMER\.DELETE\.ENVOY_NOTIFICATIONS\.capture_maxdeliver'
	expect_frames "copies.ack.server-$n" copies true "$t/ack-copies.wire" 1 --subject '\$JS\.ACK\.ENVOY_NOTIFICATIONS\.capture_pull\..+' --payload '^\+ACK'
	expect_frames "copies.term.server-$n" copies true "$t/ack-copies.wire" 1 --subject '\$JS\.ACK\.ENVOY_NOTIFICATIONS\.capture_term\..+' --payload '^\+TERM'
	expect_frames "copies.stored.server-$n" copies true "$t/publish-copies.wire" 1 --subject 'notifications\.capture\.one'
	expect_frames "copies.stored-headers.server-$n" copies true "$t/publish-copies.wire" 2 --subject 'notifications\.capture\.dup' --header 'Nats-Msg-Id: capture-dup-[0-9]+'
	expect_frames "copies.inbox-answer.server-$n" copies true "$t/inbox-copies.wire" 1 --subject '_INBOX\.capture\.capture_accepted' --payload '"state"'
	expect_inbox_pull "$n"
	expect_frames "advisory.max-deliveries.server-$n" copies true "$t/consumer-advisories.wire" 1 --subject '\$JS\.EVENT\.ADVISORY\.CONSUMER\.MAX_DELIVERIES\.ENVOY_NOTIFICATIONS\.capture_maxdeliver'
	expect_frames "advisory.msg-terminated.server-$n" copies true "$t/consumer-advisories.wire" 1 --subject '\$JS\.EVENT\.ADVISORY\.CONSUMER\.MSG_TERMINATED\.ENVOY_NOTIFICATIONS\.capture_term'
	expect_frames "advisory.last-deleted.server-$n" copies true "$t/consumer-advisories.wire" 1 --subject '\$JS\.EVENT\.ADVISORY\.CONSUMER\.DELETED\.ENVOY_NOTIFICATIONS\.capture_maxdeliver'
}

run_checks() {
	local n a t q ok type cids listed last acct busy raftz
	# raftz is a /raftz answer as nats-server writes it: raft groups by name by account, with SYS's
	# meta group _meta_ among them, each group with its id, the state of a running group and its size.
	raftz='(.SYS._meta_ | type) == "object" and all(.[]; type == "object" and length > 0 and all(.[]; (.id | type) == "string" and .id != "" and (.state | IN("FOLLOWER", "LEADER", "CANDIDATE")) and (.size | type) == "number" and .size >= 1))'
	for n in 0 1 2; do
		q=node/nats-$n/quiet
		type=$(cat "$CAP/$q/cgroup-fs-type.txt" 2>/dev/null || true)
		ok=0
		if cgroup_readable "$n"; then ok=1; fi
		check "cgroup.nats-$n" cgroup-memory true "$ok" "$q" "filesystem type '$type'; memory.current $([ -s "$CAP/$q/memory.current" ] && echo read || echo missing); memory.stat $([ -s "$CAP/$q/memory.stat" ] && echo read || echo missing)"

		t=taps/server-$n
		copy_checks "$n"
		expect_frames "advisory.created.server-$n" shape false "$t/consumer-advisories.wire" 3 --subject '\$JS\.EVENT\.ADVISORY\.CONSUMER\.CREATED\.ENVOY_NOTIFICATIONS\.capture_(pull|term|maxdeliver)'
		expect_frames "advisory.deleted.server-$n" shape false "$t/consumer-advisories.wire" 3 --subject '\$JS\.EVENT\.ADVISORY\.CONSUMER\.DELETED\.ENVOY_NOTIFICATIONS\.capture_(pull|term|maxdeliver)'
		expect_json "taps.observers-ready.server-$n" shape false "$t/connz-subs.json" \
			'[.connections[]? | select(.name == "capture-observer") | .subscriptions_list[]?] as $s
			 | all("_INBOX.capture.>", "$JS.API.>", "$JS.ACK.>", "notifications.capture.>", "capture.stream", "$JS.EVENT.ADVISORY.CONSUMER.>"; . as $x | any($s[]; . == $x))'
		expect_frames "shape.api-success.server-$n" shape false "$t/api-success.wire" 1 --subject '_INBOX\.capture\.capture_accepted' --payload '"state"'
		expect_frames "shape.api-json-error.server-$n" shape false "$t/api-json-error.wire" 1 --payload '"error"'
		expect_refusals "shape.api-permission-denied.server-$n" "$t/api-permission-denied.wire" 1 'Permissions Violation for Publish'
		expect_frames "shape.publish-setup.server-$n" shape false "$t/publish-setup.wire" 1 --payload 'stream_create_response'
		expect_frames "shape.publish-purge.server-$n" shape false "$t/publish-purge.wire" 1 --payload '"success":true'
		expect_frames "shape.publish-success.server-$n" shape false "$t/publish-success.wire" 1 --payload '"seq"' --no-payload '"error"'
		expect_frames "shape.publish-json-error.server-$n" shape false "$t/publish-json-error.wire" 1 --payload '"error"'
		expect_refusals "shape.publish-permission-denied.server-$n" "$t/publish-permission-denied.wire" 1 'Permissions Violation for Publish'
		expect_frames "shape.direct-get-body.server-$n" shape false "$t/api-direct-get-json-body.wire" 1 --header 'Nats-Sequence:'
		expect_frames "shape.direct-get-missing.server-$n" shape false "$t/api-direct-get-missing.wire" 1 --header '^NATS/1\.0 404'
		expect_frames "shape.consumer-names.server-$n" shape false "$t/api-consumer-names.wire" 1 --payload '"consumers"'
		expect_next_accepted "$n"
		expect_refusals "shape.next-denied.server-$n" "$t/next-denied.wire" 1 'Permissions Violation for Publish'
		expect_frames "shape.publish-msgid-duplicate.server-$n" shape false "$t/publish-msgid-duplicate.wire" 1 --json 'duplicate=true' --json 'stream="ENVOY_NOTIFICATIONS"'
		expect_frames "shape.pull-delivery.server-$n" shape false "$t/pull-delivery.wire" 1 --reply '\$JS\.ACK\..+'
		ok=0
		[ "$(grep -c 'Publish Violation' "$CAP/logs/server-$n.log" 2>/dev/null || true)" -ge 3 ] && ok=1
		check "shape.denial-log.server-$n" shape false "$ok" "logs/server-$n.log" "at least 3 'Publish Violation' lines (the API, publish and NEXT denials of the raw block)"

		a=audit/server-$n
		cids=$(jq -c '[.connections[]? | select(.name == "capture-audit") | .cid]' "$CAP/$a/connz-audit.json" 2>/dev/null) || cids='[]'
		[ -n "$cids" ] || cids='[]'
		ok=0
		[ "$(jq 'length' <<<"$cids")" -ge 1 ] && ok=1
		check "audit.connected.server-$n" audit-readiness true "$ok" "$a/connz-audit.json" "the audit connection's ids: $cids"
		for acct in ENVOY SYS NOJS AUDIT; do
			listed=$(jq -c --argjson cids "$cids" '[.subscriptions_list[]? | select(.cid as $c | any($cids[]; . == $c)) | {subject, cid}]' "$CAP/$a/subsz-$acct-after.json" 2>/dev/null) || listed='[]'
			ok=0
			[ -n "$listed" ] && [ "$listed" != '[]' ] && ok=1
			check "audit.readiness.server-$n.$acct" "$([ "$acct" = AUDIT ] && echo shape || echo audit-readiness)" "$([ "$acct" = AUDIT ] && echo false || echo true)" "$ok" "$a/subsz-$acct-after.json" \
				"the audit connection's subscriptions listed: $listed; every subscription listed: $(jq -c '[.subscriptions_list[]? | {subject, cid}]' "$CAP/$a/subsz-$acct-after.json" 2>/dev/null || echo unreadable); before it subscribed: $(jq -c '[.subscriptions_list[]? | {subject, cid}]' "$CAP/$a/subsz-$acct-before.json" 2>/dev/null || echo unreadable)"
		done
		expect_frames "audit.import.server-$n" audit-readiness true "$a/audit-advisories.wire" 1 --subject 'ENVOY\.\$JS\.EVENT\.ADVISORY\.API'
		expect_frames "audit.nojs.server-$n" shape false "$a/audit-advisories.wire" 1 --subject 'NOJS\.\$JS\.EVENT\.ADVISORY\.API'
		expect_frames "audit.error.server-$n" shape false "$a/audit-advisories.wire" 1 --subject 'ENVOY\.\$JS\.EVENT\.ADVISORY\.API' --audit-error
		expect_frames "audit.no-client.server-$n" shape false "$a/audit-advisories.wire" 1 --subject 'ENVOY\.\$JS\.EVENT\.ADVISORY\.API' --audit-no-client
		expect_frames "audit.marker.server-$n" shape false "$a/audit-advisories.wire" 1 --subject '\$JS\.EVENT\.ADVISORY\.API' --payload "spike-nats-$n"
		expect_frames "audit.sys-varz.server-$n" shape false "$a/sys-varz.wire" 1 --subject '_INBOX\.capture\.capture_sys' --payload '"server"'
		expect_json "shape.quiet-varz.server-$n" shape false "nats/server-$n/varz-quiet.json" '.jetstream.stats.api | (.inflight // 0) == 0 and .total == 0'
		expect_json "shape.drain-equal.server-$n" shape false "$a/varz-drain-1.json" "(.jetstream.stats.api.total) == $(jq '.jetstream.stats.api.total' "$CAP/$a/varz-drain-0.json" 2>/dev/null || echo null)"
		last=$(find "$CAP/nats/server-$n" -maxdepth 1 -name 'jsz-page-*.json' 2>/dev/null | sort -V | tail -n 1)
		expect_json "shape.jsz-pages-end.server-$n" shape false "${last#"$CAP/"}" '(.server_id | type) == "string" and (.total | type) == "number" and ((.account_details // []) | length == 0)'
		expect_json "shape.jsz-complete.server-$n" shape false "nats/server-$n/jsz-pagination.json" '.complete == true'
		expect_json "shape.jsz-population.server-$n" shape false "nats/server-$n/jsz.json" '[.account_details[]?.stream_detail[]? | select(.name == "CAPTURE_PAGES") | .consumer_detail[]?] | length >= 4'
		expect_json "shape.stream-replicas.server-$n" shape false "nats/server-$n/jsz.json" '[.account_details[]?.stream_detail[]?] | length > 0 and all(.[]; .config.num_replicas == 3)'
		ok=0
		[ "$(exit_of "nats/server-$n/raftz.json")" = 0 ] && jq -e "$raftz" "$CAP/nats/server-$n/raftz.json" >/dev/null 2>&1 && ok=1
		check "shape.raftz.server-$n" shape false "$ok" "nats/server-$n/raftz.json" "curl exit $(exit_of "nats/server-$n/raftz.json"); jq: $raftz"
		expect_json "shape.connection-map.server-$n" copies true "taps/server-$n/connz-all-final.json" '.total > 0 and (.connections | length) == .total'
		ok=0
		[ "$(head -c 2 "$CAP/nats/server-$n/heap.pb.gz" 2>/dev/null | od -An -tx1 | tr -d ' \n')" = 1f8b ] && grep -q '^# runtime.MemStats' "$CAP/nats/server-$n/heap-debug1.txt" 2>/dev/null && ok=1
		check "shape.heap.server-$n" shape false "$ok" "nats/server-$n/heap-debug1.txt" "heap.pb.gz is gzip and heap-debug1.txt holds '# runtime.MemStats'"
		expect_json "nats.stopped.nats-$n" shape false "node/nats-$n.stopped" '(.ended_before_stop or .driver_lost) | not'
	done

	ok=0
	if busy=$(jq -s '[.[] | select((.jetstream.stats.api.inflight // 0) > 0)] | length' "$CAP"/nats/server-*/varz-busy/varz-*.json 2>/dev/null); then
		[ "$busy" -ge 1 ] && ok=1
		busy="$busy reads across the three servers with api.inflight above 0"
	else
		busy="no count: a busy /varz read under nats/server-*/varz-busy/ is missing or unreadable"
	fi
	check shape.busy-varz shape false "$ok" nats "$busy"
	ok=0
	jq -es '([.[] | select(.event == "summary") | .dropped] | max // 0) > 0 and any(.[]; .slow_consumer == true)' "$CAP/audit/slow/slow.jsonl" >/dev/null 2>&1 && ok=1
	check shape.slow-consumer shape false "$ok" audit/slow/slow.jsonl "a dropped count above 0 and an error handler call with nats.ErrSlowConsumer"
	ok=0
	[ "$(exit_of natscli/backup.txt)" = 0 ] && [ "$(exit_of natscli/restore.txt)" = 0 ] && ok=1
	check shape.natscli shape false "$ok" natscli "stream backup exit $(exit_of natscli/backup.txt), stream restore exit $(exit_of natscli/restore.txt)"
	ok=0
	jq -es 'map(select(.path == "postgres.txt") | .exit) | length >= 4 and all(. == 0)' "$CAP/manifest-driver.jsonl" >/dev/null 2>&1 && ok=1
	check shape.postgres shape false "$ok" postgres.txt "initdb, pg_ctl start, CREATE EXTENSION vector and pg_ctl stop each exit 0"
	for q in insert:200 get:200 list:200 precondition-failed:412 missing-generation:404; do
		ok=0
		[ "$(cat "$CAP/storage/${q%%:*}.status" 2>/dev/null || true)" = "${q#*:}" ] && ok=1
		check "shape.storage.${q%%:*}" shape false "$ok" "storage/${q%%:*}.json" "HTTP ${q#*:}; got $(cat "$CAP/storage/${q%%:*}.status" 2>/dev/null || echo none)"
	done
	expect_json shape.prometheus shape false systems/result.json '.prometheus.ok == true'
	expect_json shape.baseline shape false systems/result.json '.baseline.ok == true'
}

# ---- the driver ----

# raw_block_text is the raw capture block: each raw command with its arguments, a readiness barrier
# after the five observers subscribe, and a wait for each observer's exit rather than letting
# `wait` hide one.
raw_block_text() {
	cat <<'BLOCK'
set -eo pipefail
observer_pids=()
python3 "$RUN/spike/observe.py" "$PORT" capture-observer '_INBOX.capture.>' 240 > "$RUN/inbox-copies.wire" &
observer_pids+=("$!")
python3 "$RUN/spike/observe.py" "$PORT" capture-observer '$JS.API.>' 240 > "$RUN/api-copies.wire" &
observer_pids+=("$!")
python3 "$RUN/spike/observe.py" "$PORT" capture-observer '$JS.ACK.>' 240 > "$RUN/ack-copies.wire" &
observer_pids+=("$!")
python3 "$RUN/spike/observe.py" "$PORT" capture-observer 'notifications.capture.>,capture.stream' 240 > "$RUN/publish-copies.wire" &
observer_pids+=("$!")
python3 "$RUN/spike/observe.py" "$PORT" capture-observer '$JS.EVENT.ADVISORY.CONSUMER.>' 240 > "$RUN/consumer-advisories.wire" &
observer_pids+=("$!")
ready=0
for _ in $(seq 1 30); do
    curl -sS --fail -m 3 "http://127.0.0.1:$MONITOR/connz?subs=1" > "$RUN/observer-readiness.json"
    if jq -e '[.connections[]? | select(.name == "capture-observer") | .subscriptions_list[]?] as $s
      | all("_INBOX.capture.>", "$JS.API.>", "$JS.ACK.>", "notifications.capture.>", "capture.stream", "$JS.EVENT.ADVISORY.CONSUMER.>"; . as $x | any($s[]; . == $x))' "$RUN/observer-readiness.json" > /dev/null; then
        ready=1
        break
    fi
    sleep 1
done
[ "$ready" = 1 ] || { echo 'raw observers never became ready' >&2; exit 1; }
sleep 1
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted '$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS' > /dev/null &
sleep 0.5
curl -sS "http://127.0.0.1:$MONITOR/connz?subs=1" > "$RUN/connz-subs.json"
wait $!
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted '$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS' > "$RUN/api-success.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted '$JS.API.STREAM.INFO.CAPTURE_MISSING' > "$RUN/api-json-error.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-denied '$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS' > "$RUN/api-permission-denied.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted '$JS.API.STREAM.CREATE.CAPTURE_PUBLISH' '{"name":"CAPTURE_PUBLISH","subjects":["capture.stream"],"max_msgs":1,"discard":"new","storage":"memory","num_replicas":3}' > "$RUN/publish-setup.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted '$JS.API.STREAM.PURGE.CAPTURE_PUBLISH' > "$RUN/publish-purge.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted capture.stream > "$RUN/publish-success.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted capture.stream > "$RUN/publish-json-error.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted '$JS.API.STREAM.CREATE.CAPTURE_DIRECT' '{"name":"CAPTURE_DIRECT","subjects":["capture.direct"],"allow_direct":true,"storage":"memory","num_replicas":3}' > "$RUN/direct-setup.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted capture.direct '{"error":{"code":503,"err_code":10039,"description":"stored user data"}}' > "$RUN/direct-store.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted '$JS.API.DIRECT.GET.CAPTURE_DIRECT' '{"seq":1}' > "$RUN/api-direct-get-json-body.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted '$JS.API.DIRECT.GET.CAPTURE_DIRECT' '{"seq":999999}' > "$RUN/api-direct-get-missing.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted '$JS.API.CONSUMER.NAMES.ENVOY_NOTIFICATIONS' '{"offset":0}' > "$RUN/api-consumer-names.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-denied capture.stream > "$RUN/publish-permission-denied.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted '$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.CAPTURE_MISSING' > "$RUN/next-accepted.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-denied '$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.CAPTURE_MISSING' > "$RUN/next-denied.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted notifications.capture.one '{"capture":1}' > "$RUN/stored-one.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted '$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.capture_pull' '{"stream_name":"ENVOY_NOTIFICATIONS","config":{"durable_name":"capture_pull","ack_policy":"explicit","deliver_policy":"all"}}' > "$RUN/consumer-create.wire"
python3 "$RUN/spike/pull-ack.py" "$PORT" capture-accepted capture_pull +ACK > "$RUN/pull-delivery.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted '$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.capture_term' '{"stream_name":"ENVOY_NOTIFICATIONS","config":{"durable_name":"capture_term","ack_policy":"explicit","deliver_policy":"all"}}' > "$RUN/consumer-create-term.wire"
python3 "$RUN/spike/pull-ack.py" "$PORT" capture-accepted capture_term +TERM > "$RUN/pull-term.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted '$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.capture_maxdeliver' '{"stream_name":"ENVOY_NOTIFICATIONS","config":{"durable_name":"capture_maxdeliver","ack_policy":"explicit","deliver_policy":"all","max_deliver":1,"ack_wait":1000000000}}' > "$RUN/consumer-create-maxdeliver.wire"
python3 "$RUN/spike/pull-ack.py" "$PORT" capture-accepted capture_maxdeliver none > "$RUN/pull-maxdeliver-first.wire"
sleep 2
python3 "$RUN/spike/pull-ack.py" "$PORT" capture-accepted capture_maxdeliver none > "$RUN/pull-maxdeliver-second.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted notifications.capture.dup '{"capture":2}' "Nats-Msg-Id: capture-dup-$PORT" > "$RUN/publish-msgid-first.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted notifications.capture.dup '{"capture":2}' "Nats-Msg-Id: capture-dup-$PORT" > "$RUN/publish-msgid-duplicate.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted '$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.capture_pull' > "$RUN/consumer-delete.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted '$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.capture_term' > "$RUN/consumer-delete-term.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted '$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.capture_maxdeliver' > "$RUN/consumer-delete-maxdeliver.wire"
for observer in "${observer_pids[@]}"; do
    wait "$observer"
done
BLOCK
}

# raw_block <n>: the raw capture block on server n: spike/ copied into
# taps/server-<n>/, with RUN that directory and PORT and MONITOR server n's. commands.sh is the
# block as it ran, after three lines that set those values and turn on a timed trace
# (commands.trace); each file the block writes is recorded with its line of the block.
raw_block() {
	local n=$1 run=$CAP/taps/server-$1 start end pid rc=0 line re='> "\$RUN/([^"]+)"'
	mkdir -p "$run"
	cp -r "$SPIKE" "$run/spike"
	{
		printf '# The raw capture block, run on nats-%d by spike.sh raw_block.\n' "$n"
		printf 'RUN=%q\nPORT=%d\nMONITOR=%d\n' "$run" "${PORT[n]}" "${MON[n]}"
		printf '%s\n' "PS4='+ \$(date -u +%FT%T.%NZ) '" 'set -x'
		raw_block_text
	} >"$run/commands.sh"
	echo "MARK raw block on nats-$n"
	start=$(stamp)
	timeout 600 bash "$run/commands.sh" >"$run/commands.stdout" 2>"$run/commands.trace" &
	pid=$!
	sleep 8
	cap "nats/server-$n/varz-during-block.json" curl -sS -m 30 --fail-with-body "http://127.0.0.1:${MON[n]}/varz"
	cap "node/driver/net/tcp-during-server-$n.txt" cat /proc/net/tcp
	cap "node/driver/net/tcp6-during-server-$n.txt" cat /proc/net/tcp6
	node_reads "busy-server-$n"
	wait "$pid" || rc=$?
	end=$(stamp)
	record "taps/server-$n/commands.sh" "$start" "$end" "$rc" "bash taps/server-$n/commands.sh" "the block's own exit; commands.trace times each command"
	[ "$rc" = 0 ] || echo "raw block on nats-$n exited $rc: taps/server-$n/commands.trace" >>"$ERRORS"
	while IFS= read -r line; do
		if [[ $line =~ $re ]]; then
			record "taps/server-$n/${BASH_REMATCH[1]}" "$start" "$end" null "$line" \
				"a command of the raw capture block, with RUN=taps/server-$n, PORT=${PORT[n]}, MONITOR=${MON[n]}; its time is in commands.trace"
		fi
	done < <(raw_block_text)
	cap "taps/server-$n/connz-all.json" curl -sS -m 30 --fail-with-body "http://127.0.0.1:${MON[n]}/connz?subs=1&auth=true&state=all&limit=1024"
}

finalize() {
	local rc=$? status ended end_name n rel
	[ -z "${FINALIZING:-}" ] || return 0
	FINALIZING=1
	trap - ERR
	set +e
	[ "$rc" = 0 ] || [ -s "$ERRORS" ] || echo "the driver ended with exit $rc" >>"$ERRORS"
	for rel in "${!BG_PID[@]}"; do
		bg_stop "$rel" "ended with SIGTERM at the driver's end"
	done
	if [ -n "${BUILD_PID:-}" ]; then
		kill -TERM -- "-$BUILD_PID" 2>/dev/null
		wait "$BUILD_PID" 2>/dev/null
	fi
	if nodes_ready; then
		for n in 0 1 2; do
			cap "taps/server-$n/connz-all-final.json" curl -sS -m 5 --fail-with-body "http://127.0.0.1:${MON[n]}/connz?subs=1&auth=true&state=all&limit=1024"
		done
		node_reads end
		cap node/program-map.json jq -n \
			--slurpfile c0 "$CAP/taps/server-0/connz-all-final.json" --slurpfile n0 "$CLUSTER/nats-0.state" \
			--slurpfile c1 "$CAP/taps/server-1/connz-all-final.json" --slurpfile n1 "$CLUSTER/nats-1.state" \
			--slurpfile c2 "$CAP/taps/server-2/connz-all-final.json" --slurpfile n2 "$CLUSTER/nats-2.state" \
			'{schema:1, measured:false, servers:[{generation:$n0[0],monitor:$c0[0]},{generation:$n1[0],monitor:$c1[0]},{generation:$n2[0],monitor:$c2[0]}]}'
	fi
	proc_reads node/driver end
	printf 'stop %s\n' "$(stamp)" >"$CONTROL/stop.next" && mv "$CONTROL/stop.next" "$CONTROL/stop"
	if [ -e "$BIN/ready" ]; then
		wait_for 90 nodes_stopped || echo "a NATS container did not stop within 90 s of the stop marker" >>"$ERRORS"
	fi
	cp "$CLUSTER"/nats-*.state "$CLUSTER"/nats-*.stopped "$CLUSTER"/nats-*.exited "$CAP/node/" 2>/dev/null
	if [ "$MODE" = capture ]; then
		run_checks
	fi
	cp "$CHECKS" "$CAP/checks.jsonl"
	python3 "$SPIKE/inventory.py" "$CAP" || echo "artifact manifest finalization failed" >>"$ERRORS"
	status=complete
	if [ -s "$ERRORS" ] || jq -es 'any(.[]; .ok | not)' "$CHECKS" >/dev/null 2>&1; then
		status=failed
	fi
	if tar -C "$WORK" -czf "$OUT/capture.tgz" capture; then
		put_object capture.tgz "$OUT/capture.tgz" || echo "capture.tgz was not stored" >>"$ERRORS"
	else
		echo "capture.tgz could not be packed" >>"$ERRORS"
	fi
	put_object manifest.jsonl "$CAP/manifest.jsonl" || echo "manifest.jsonl was not stored" >>"$ERRORS"
	put_object checks.jsonl "$CHECKS" || echo "checks.jsonl was not stored" >>"$ERRORS"
	[ -s "$ERRORS" ] && status=failed
	ended=$(stamp)
	end_name=spike-$status.json
	touch "$OUT/uploads.jsonl"
	jq -n --arg status "$status" --arg ended "$ended" --rawfile errors "$ERRORS" \
		--slurpfile checks "$CHECKS" --slurpfile objects "$OUT/uploads.jsonl" \
		--slurpfile started <(cat "$OUT/started.json" 2>/dev/null || echo null) \
		'{schema: "envoy-spike/1", status: $status, started: $started[0], ended_at: $ended,
		  critical_failures: ($checks | map(select(.critical and (.ok | not)))),
		  critical_failures_by_category: ($checks | map(select(.critical and (.ok | not))) | group_by(.category)
		    | map({key: .[0].category, value: map(.id)}) | from_entries),
		  errors: ($errors | split("\n") | map(select(length > 0))),
		  not_observed: ($checks | map(select((.critical | not) and (.ok | not)) | .id)),
		  checks: $checks, objects: $objects}' >"$OUT/$end_name"
	if put_object "$end_name" "$OUT/$end_name"; then
		: >"$OUT/end-object"
	fi
	echo "VERDICT $status critical_failures=$(jq -s 'map(select(.critical and (.ok | not))) | length' "$CHECKS") errors=$(grep -c . "$ERRORS")"
	[ -e "$OUT/end-object" ] || exit 2
	[ "$status" = complete ] || exit 1
	exit 0
}

driver() {
	: "${BUCKET:?}" "${PREFIX:?}" "${MODE:?}" "${RUN:?}"
	CONTAINER=driver
	MANIFEST=$CAP/manifest-driver.jsonl
	CHECKS=$OUT/checks.jsonl
	ERRORS=$OUT/errors.txt
	local src n a i id rc f ok audit_cids s
	src=$(cd "$here/../.." && pwd)
	mkdir -p "$CAP" "$OUT" "$CLUSTER" "$CONTROL/nats-0" "$CONTROL/nats-1" "$CONTROL/nats-2" "$BIN"
	: >"$CHECKS"
	: >"$ERRORS"
	# Each failed step of this shell, not of a subshell or a command substitution whose caller
	# handles its status, is an error of the run.
	trap 'rc=$?; [ "$BASH_SUBSHELL" -gt 0 ] || echo "line $LINENO: $BASH_COMMAND: exit $rc" >>"$ERRORS"' ERR
	trap finalize EXIT
	trap 'echo "the driver received a termination signal" >>"$ERRORS"; exit 143' TERM INT

	cap env/date.txt date -u +%FT%T.%NZ
	cap env/nats-server-version.txt nats-server --version
	cap env/go-version.txt go version
	cap env/python-version.txt python3 --version
	cap env/curl-version.txt curl --version
	cap env/jq-version.txt jq --version
	cap env/uname.txt uname -a
	cap env/nproc.txt nproc
	cap env/id.txt id
	cap env/input-members.txt tar -tzvf "$OUT/input.tgz"
	cap env/input-sha256.txt sha256sum "$OUT/input.tgz"
	for f in started.json input-metadata.json input-store.json input-verified.json; do
		cap "env/$f" cat "$OUT/$f"
	done
	proc_reads node/driver quiet
	if [ "$MODE" = fail-shape ]; then
		check mode.fail-shape infrastructure true 0 "" "this run fails by design: its Job supplies the manager's record of a failed Job"
		return 0
	fi

	# The tools the image lacks, built in this container one after the other, beside the cluster's
	# start: natscli at its pinned version, and slow.go with packages/envoy's own nats.go.
	# Its own process group lets finalization stop all compiler children on an early stop.
	setsid bash "$here/spike.sh" tools-build &
	BUILD_PID=$!

	for n in 0 1 2; do
		write_nats_conf "$n"
		mkdir -p "$CAP/nats/server-$n"
		cp "$CLUSTER/nats-$n.conf" "$CAP/nats/server-$n/nats.conf"
	done
	: >"$BIN/ready"
	echo "MARK ready: the NATS containers start their servers"
	ok=0
	wait_for 120 nodes_ready && wait_for 180 cluster_formed && ok=1
	for n in 0 1 2; do
		cap "nats/server-$n/routez-start.json" curl -sS -m 30 --fail-with-body "http://127.0.0.1:${MON[n]}/routez"
		cap "nats/server-$n/healthz-start.json" curl -sS -m 30 "http://127.0.0.1:${MON[n]}/healthz"
	done
	check cluster.formed infrastructure true "$ok" nats "three servers up, each with two routes, a meta leader and /healthz ok"
	[ "$ok" = 1 ] || return 0

	# Quiet: before any JetStream API request and before the audit connections subscribe.
	for n in 0 1 2; do
		cap "nats/server-$n/varz-quiet.json" curl -sS -m 30 --fail-with-body "http://127.0.0.1:${MON[n]}/varz"
		for a in "${ACCOUNTS[@]}"; do
			cap "audit/server-$n/subsz-$a-before.json" curl -sS -m 30 --fail-with-body "http://127.0.0.1:${MON[n]}/subsz?subs=1&acc=$a&test="'$JS.EVENT.ADVISORY.API'
		done
	done
	node_reads quiet
	for n in 0 1 2; do
		if ! cgroup_readable "$n"; then
			echo "STOP: nats-$n lacks its own cgroup v2 memory files; node/nats-$n/quiet" >>"$ERRORS"
			return 0
		fi
	done

	# One audit connection to each server, subscribed to > in AUDIT, from here to the markers.
	for n in 0 1 2; do
		bg_start "audit/server-$n/audit-advisories.wire" python3 -u "$SPIKE/observe.py" "${PORT[n]}" capture-audit '>' 3000
	done
	wait_for 30 audit_subscribed || echo "an audit connection did not subscribe within 30 s" >>"$ERRORS"
	for n in 0 1 2; do
		cap "audit/server-$n/connz-audit.json" curl -sS -m 30 --fail-with-body "http://127.0.0.1:${MON[n]}/connz?subs=1&auth=true&acc=AUDIT"
		for a in "${ACCOUNTS[@]}"; do
			cap "audit/server-$n/subsz-$a-after.json" curl -sS -m 30 --fail-with-body "http://127.0.0.1:${MON[n]}/subsz?subs=1&acc=$a&test="'$JS.EVENT.ADVISORY.API'
		done
	done
	for n in 0 1 2; do
		local audit_cids
		audit_cids=$(jq -c '[.connections[]? | select(.name == "capture-audit") | .cid]' "$CAP/audit/server-$n/connz-audit.json" 2>/dev/null) || audit_cids='[]'
		for a in ENVOY SYS NOJS; do
			if ! jq -e --argjson cids "$audit_cids" 'any(.subscriptions_list[]?; .cid as $cid | any($cids[]; . == $cid))' "$CAP/audit/server-$n/subsz-$a-after.json" >/dev/null 2>&1; then
				echo "STOP: the audit connection is missing from server-$n account $a subscriptions" >>"$ERRORS"
				return 0
			fi
		done
	done
	cap node/driver/net/tcp-audit.txt cat /proc/net/tcp
	cap node/driver/net/tcp6-audit.txt cat /proc/net/tcp6

	# Consumer population is retained, but /jsz offset/limit page accounts, not consumers.
	cap setup/stream-create-envoy-notifications.wire python3 "$SPIKE/raw-request.py" "${PORT[0]}" capture-accepted \
		'$JS.API.STREAM.CREATE.ENVOY_NOTIFICATIONS' '{"name":"ENVOY_NOTIFICATIONS","subjects":["notifications.>"],"storage":"file","num_replicas":3}'
	expect_frames setup.stream infrastructure true setup/stream-create-envoy-notifications.wire 1 \
		--subject '_INBOX\.capture\.capture_accepted' --payload 'stream_create_response' --no-payload '"error"'
	jq -e 'select(.id == "setup.stream") | .ok' "$CHECKS" >/dev/null || return 0
	cap setup/stream-create-capture-pages.wire python3 "$SPIKE/raw-request.py" "${PORT[0]}" capture-accepted \
		'$JS.API.STREAM.CREATE.CAPTURE_PAGES' '{"name":"CAPTURE_PAGES","subjects":["capture.pages"],"storage":"memory","num_replicas":3}'
	for i in 0 1 2 3; do
		cap "setup/consumer-create-capture-page-$i.wire" python3 "$SPIKE/raw-request.py" "${PORT[0]}" capture-accepted \
			"\$JS.API.CONSUMER.CREATE.CAPTURE_PAGES.capture_page_$i" "{\"stream_name\":\"CAPTURE_PAGES\",\"config\":{\"durable_name\":\"capture_page_$i\",\"ack_policy\":\"explicit\"}}"
	done
	audit_imports_arrived() {
		local server
		for server in 0 1 2; do
			[ "$(python3 "$SPIKE/check.py" "$CAP/audit/server-$server/audit-advisories.wire" --subject 'ENVOY\.\$JS\.EVENT\.ADVISORY\.API' | jq -r .matching)" -ge 1 ] || return 1
		done
	}
	if ! wait_for 20 audit_imports_arrived; then
		echo "STOP: no ENVOY API advisory arrived through an audit import" >>"$ERRORS"
		return 0
	fi
	upload_part setup

	for n in 0 1 2; do
		raw_block "$n"
		upload_part "server-$n"
		copy_checks "$n"
		if jq -es 'any(.[]; .critical and (.ok | not))' "$CHECKS" >/dev/null 2>&1; then return 0; fi
	done

	# R4's reads of each server, after the blocks.
	for n in 0 1 2; do
		cap "nats/server-$n/varz.json" curl -sS -m 30 --fail-with-body "http://127.0.0.1:${MON[n]}/varz"
		cap "nats/server-$n/jsz.json" curl -sS -m 30 --fail-with-body "http://127.0.0.1:${MON[n]}/jsz?accounts=true&streams=true&consumers=true&config=true"
		for i in $(seq 0 19); do
			cap "nats/server-$n/jsz-page-$i.json" curl -sS -m 30 --fail-with-body "http://127.0.0.1:${MON[n]}/jsz?accounts=true&streams=true&consumers=true&config=true&offset=$i&limit=1"
			jq -e '(.account_details // []) | length > 0' "$CAP/nats/server-$n/jsz-page-$i.json" >/dev/null 2>&1 || break
		done
		cap "nats/server-$n/raftz.json" curl -sS -m 30 --fail-with-body "http://127.0.0.1:${MON[n]}/raftz"
		CAP_NOTE="offset/limit page accounts, not consumers; every page request retains its offset and limit in its command" \
			cap "nats/server-$n/jsz-pagination.json" jq -s \
			'{pages: [to_entries[] | {offset:.key,limit:1,total:.value.total,server_id:.value.server_id,accounts:(.value.account_details // [])}],
			  complete: (.[0].total as $total | length >= 2 and all(.[]; .total == $total and .server_id != null)
			    and ([.[].account_details[]?] | length) == $total
			    and ([.[].account_details[]?.id] | unique | length) == $total
			    and ((last.account_details // []) | length) == 0)}' "$CAP/nats/server-$n"/jsz-page-*.json
		cap "nats/server-$n/heap.pb.gz" curl -sS -m 60 --fail-with-body "http://127.0.0.1:${PROF[n]}/debug/pprof/heap"
		cap "nats/server-$n/heap-debug1.txt" curl -sS -m 60 --fail-with-body "http://127.0.0.1:${PROF[n]}/debug/pprof/heap?debug=1"
	done

	rc=0
	wait "$BUILD_PID" || rc=$?
	BUILD_PID=
	[ -x "$BIN/nats" ] || echo "natscli was not built (tools/natscli-install.txt.stderr)" >>"$ERRORS"
	[ -x "$BIN/spike-slow" ] || echo "slow.go was not built (tools/slow-build.txt.stderr)" >>"$ERRORS"

	# A busy /varz: a pipelined burst of API requests on nats-0 while it is read at once, beside
	# a slow audit subscriber with a pending limit of one message.
	if [ -x "$BIN/spike-slow" ]; then
		bg_start audit/slow/slow.jsonl "$BIN/spike-slow" -url "nats://127.0.0.1:${PORT[0]}" -user capture-audit -subject '>' -for 40s
		sleep 2
	fi
	for n in 0 1 2; do mkdir -p "$CAP/nats/server-$n/varz-busy"; done
	local poll='end=$((SECONDS + 4)); i=0; ports=("$1" "$2" "$3"); while [ "$SECONDS" -lt "$end" ]; do for n in 0 1 2; do curl -sS -m 5 "http://127.0.0.1:${ports[n]}/varz" > "$4/server-$n/varz-busy/varz-$(printf %04d "$i").json"; done; i=$((i + 1)); sleep 0.01; done'
	(CAP_NOTE="/varz of all three servers for 3 to 4 s beside burst.py, each read in server-<n>/varz-busy/varz-<i>.json" cap nats/server-0/varz-busy/poll.txt bash -c "$poll" _ "${MON[0]}" "${MON[1]}" "${MON[2]}" "$CAP/nats") &
	local poller=$!
	sleep 0.2
	cap nats/server-0/burst.json python3 "$SPIKE/burst.py" "${PORT[0]}" capture-accepted '$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS' 3000
	wait "$poller" || true
	if [ -n "${BG_PID[audit/slow/slow.jsonl]:-}" ]; then
		bg_wait audit/slow/slow.jsonl
	fi

	# The audit shapes: an advisory from NOJS, one with no client, and natscli's backup and restore.
	for n in 0 1 2; do
		cap "audit/server-$n/nojs-api-info.wire" python3 "$SPIKE/raw-request.py" "${PORT[n]}" capture-nojs '$JS.API.INFO'
	done
	local natscli=("$BIN/nats" --server "nats://127.0.0.1:${PORT[0]}" --user capture-accepted --password test --inbox-prefix _INBOX.capture.natscli)
	if [ -x "$BIN/nats" ]; then
		cap audit/no-client/stream-add-sourced.txt "${natscli[@]}" stream add CAPTURE_SOURCED --source ENVOY_NOTIFICATIONS --storage memory --replicas 3 --defaults
	fi
	if [ "$(exit_of audit/no-client/stream-add-sourced.txt)" != 0 ]; then
		CAP_NOTE="the same sourced stream through the raw API, after natscli's stream add did not exit 0" \
			cap audit/no-client/stream-create-sourced.wire python3 "$SPIKE/raw-request.py" "${PORT[0]}" capture-accepted \
			'$JS.API.STREAM.CREATE.CAPTURE_SOURCED' '{"name":"CAPTURE_SOURCED","sources":[{"name":"ENVOY_NOTIFICATIONS"}],"storage":"memory","num_replicas":3}'
	fi
	sleep 5
	cap audit/no-client/stream-info-sourced.wire python3 "$SPIKE/raw-request.py" "${PORT[0]}" capture-accepted '$JS.API.STREAM.INFO.CAPTURE_SOURCED'
	if [ -x "$BIN/nats" ]; then
		cap natscli/stream-create-backup.wire python3 "$SPIKE/raw-request.py" "${PORT[0]}" capture-accepted \
			'$JS.API.STREAM.CREATE.CAPTURE_BACKUP' '{"name":"CAPTURE_BACKUP","subjects":["capture.backup"],"storage":"file","num_replicas":3}'
		for i in 1 2 3; do
			cap "natscli/store-$i.wire" python3 "$SPIKE/raw-request.py" "${PORT[0]}" capture-accepted capture.backup "{\"backup\":$i}"
		done
		cap natscli/backup.txt "${natscli[@]}" stream backup CAPTURE_BACKUP "$CAP/natscli/backup"
		cap natscli/stream-rm.txt "${natscli[@]}" stream rm CAPTURE_BACKUP -f
		cap natscli/restore.txt "${natscli[@]}" stream restore "$CAP/natscli/backup"
		cap natscli/stream-info-restored.wire python3 "$SPIKE/raw-request.py" "${PORT[0]}" capture-accepted '$JS.API.STREAM.INFO.CAPTURE_BACKUP'
	fi

	# The drain, the system account's last read and the marker, in that order on each server.
	for n in 0 1 2; do
		cap "audit/server-$n/varz-drain-0.json" curl -sS -m 30 --fail-with-body "http://127.0.0.1:${MON[n]}/varz"
	done
	sleep 10
	for n in 0 1 2; do
		cap "audit/server-$n/varz-drain-1.json" curl -sS -m 30 --fail-with-body "http://127.0.0.1:${MON[n]}/varz"
	done
	for n in 0 1 2; do
		id=$(jq -r '.server_id // empty' "$CAP/audit/server-$n/varz-drain-1.json" 2>/dev/null || true)
		if [ -z "$id" ]; then
			echo "no server id in audit/server-$n/varz-drain-1.json" >>"$ERRORS"
			continue
		fi
		if [ -x "$BIN/nats" ]; then
			cap "audit/server-$n/sys-varz.txt" "$BIN/nats" --server "nats://127.0.0.1:${PORT[n]}" --user capture-sys --password test request "\$SYS.REQ.SERVER.$id.VARZ" ''
		fi
		cap "audit/server-$n/sys-varz.wire" python3 "$SPIKE/raw-request.py" "${PORT[n]}" capture-sys "\$SYS.REQ.SERVER.$id.VARZ" ''
		cap "audit/server-$n/marker.wire" python3 "$SPIKE/raw-request.py" "${PORT[n]}" capture-audit '$JS.EVENT.ADVISORY.API' "{\"marker\":\"spike-nats-$n\"}"
	done
	markers_arrived() {
		local m
		for m in 0 1 2; do
			[ "$(python3 "$SPIKE/check.py" "$CAP/audit/server-$m/audit-advisories.wire" --subject '\$JS\.EVENT\.ADVISORY\.API' --payload "spike-nats-$m" | jq -r .matching)" -ge 1 ] || return 1
		done
	}
	wait_for 30 markers_arrived || echo "a server's marker did not reach its audit connection within 30 s" >>"$ERRORS"
	sleep 3
	for n in 0 1 2; do
		bg_stop "audit/server-$n/audit-advisories.wire" "ended with SIGTERM 3 s after the markers (python3 -u wrote each read at once)"
	done
	upload_part audit

	# Postgres with pgvector, and the storage JSON API's answers.
	postgres_capture
	storage_capture
	if [ -f "$src/inputs/capture-descriptor.json" ]; then
		# One additional pinned tool build, after the natscli and slow builds finished.
		cap tools/crane-install.txt env GOBIN="$BIN" go install github.com/google/go-containerregistry/cmd/crane@v0.22.1
		# Every raw, audit and R4 read is taken. The spike's own streams go, so the historical
		# listener creates ENVOY_NOTIFICATIONS with its own configuration rather than meet ours.
		for s in ENVOY_NOTIFICATIONS CAPTURE_PUBLISH CAPTURE_DIRECT CAPTURE_PAGES CAPTURE_SOURCED CAPTURE_BACKUP; do
			cap "systems/stream-delete-$s.wire" python3 "$SPIKE/raw-request.py" "${PORT[0]}" capture-accepted "\$JS.API.STREAM.DELETE.$s"
		done
	fi
	cap systems/runner.txt python3 "$SPIKE/systems.py" "$src/inputs/capture-descriptor.json" "$src"
}

# pg_step <command...>: one command of postgres.txt, its output after a "$ <command>" line.
pg_step() {
	local start rc=0
	start=$(stamp)
	{
		printf '$ %s\n' "$(quote "$@")"
		"$@" 2>&1 || rc=$?
		printf '[exit %d]\n\n' "$rc"
	} >>"$CAP/postgres.txt"
	record postgres.txt "$start" "$(stamp)" "$rc" "$(quote "$@")"
}

postgres_capture() {
	local bin dir=$WORK/pg
	bin=$(find /usr/lib/postgresql -mindepth 2 -maxdepth 2 -name bin -type d 2>/dev/null | sort -V | tail -n 1 || true)
	: >"$CAP/postgres.txt"
	if [ -z "$bin" ]; then
		printf 'no /usr/lib/postgresql/<version>/bin in the image\n' >>"$CAP/postgres.txt"
		record postgres.txt "$(stamp)" "$(stamp)" 1 "find /usr/lib/postgresql -mindepth 2 -maxdepth 2 -name bin -type d"
		return 0
	fi
	mkdir -p "$dir"
	pg_step "$bin/initdb" -D "$dir/data" -U postgres --auth=trust --no-sync
	pg_step "$bin/pg_ctl" -D "$dir/data" -l "$dir/server.log" -o "-k $dir -c listen_addresses= -p 55432" -w start
	pg_step "$bin/psql" -h "$dir" -p 55432 -U postgres -d postgres -v ON_ERROR_STOP=1 -c 'CREATE EXTENSION vector' \
		-c "SELECT extversion FROM pg_extension WHERE extname = 'vector'" -c 'SELECT version()'
	pg_step "$bin/pg_ctl" -D "$dir/data" -w stop
}

# storage_call <name> <method> <url> <url as written, with $BUCKET and $OBJECT> [body file]: one
# call of the storage JSON API, its answer in storage/<name>.json and its status in <name>.status.
storage_call() {
	local rel=storage/$1 start status rc=0
	mkdir -p "$CAP/storage"
	start=$(stamp)
	if [ -n "${5:-}" ]; then
		status=$(curl -sS -m 60 -X "$2" -o "$CAP/$rel.json" -w '%{http_code}' -H @<(auth_header) -H 'Content-Type: text/plain' --data-binary @"$5" "$3") || rc=$?
	else
		status=$(curl -sS -m 60 -X "$2" -o "$CAP/$rel.json" -w '%{http_code}' -H @<(auth_header) "$3") || rc=$?
	fi
	printf '%s\n' "$status" >"$CAP/$rel.status"
	local command="curl -sS -X $2 -H @<(a fresh metadata token header) $4${5:+ --data-binary @<a small test body>}"
	record "$rel.json" "$start" "$(stamp)" "$rc" "$command" "OBJECT=\$PREFIX/storage-test/object.txt under the attempt's results prefix"
	record "$rel.status" "$start" "$(stamp)" "$rc" "$command" "the answer's HTTP status"
}

storage_capture() {
	local object=$PREFIX/storage-test/object.txt enc gen api=https://storage.googleapis.com
	enc=$(uri "$object")
	printf 'the spike storage test object\n' >"$OUT/storage-body.txt"
	storage_call insert POST "$api/upload/storage/v1/b/$BUCKET/o?uploadType=media&ifGenerationMatch=0&name=$enc" \
		'https://storage.googleapis.com/upload/storage/v1/b/$BUCKET/o?uploadType=media&ifGenerationMatch=0&name=$OBJECT' "$OUT/storage-body.txt"
	gen=$(jq -r '.generation // empty' "$CAP/storage/insert.json" 2>/dev/null || true)
	storage_call get GET "$api/storage/v1/b/$BUCKET/o/$enc?generation=${gen:-0}" \
		'https://storage.googleapis.com/storage/v1/b/$BUCKET/o/$OBJECT?generation=<the insert'"'"'s generation>'
	storage_call list GET "$api/storage/v1/b/$BUCKET/o?prefix=$(uri "$PREFIX/storage-test/")&delimiter=/" \
		'https://storage.googleapis.com/storage/v1/b/$BUCKET/o?prefix=$PREFIX/storage-test/&delimiter=/'
	storage_call precondition-failed POST "$api/upload/storage/v1/b/$BUCKET/o?uploadType=media&ifGenerationMatch=0&name=$enc" \
		'https://storage.googleapis.com/upload/storage/v1/b/$BUCKET/o?uploadType=media&ifGenerationMatch=0&name=$OBJECT' "$OUT/storage-body.txt"
	storage_call missing-generation GET "$api/storage/v1/b/$BUCKET/o/$enc?generation=1" \
		'https://storage.googleapis.com/storage/v1/b/$BUCKET/o/$OBJECT?generation=1'
}

# Private Job helper, not a public loadgen command. Tools build sequentially in the main
# driver container; GOFLAGS/GOMAXPROCS from the Job bound compiler parallelism.
tools_build() {
	CONTAINER=driver
	MANIFEST=$CAP/manifest-tools.jsonl
	local src
	src=$(cd "$here/../.." && pwd)
	cap tools/natscli-install.txt env GOBIN="$BIN" go install github.com/nats-io/natscli/nats@v0.5.2
	cap tools/slow-build.txt bash -c 'cd "$1" && go build -o "$2/spike-slow" ./loadtest/envoyload/spike/slow.go' _ "$src" "$BIN"
}

case ${1:-} in
stage) shift && stage "$@" ;;
render) shift && render "$@" ;;
driver) shift && driver "$@" ;;
node) shift && node "$@" ;;
tools-build) shift && tools_build "$@" ;;
*) die "usage: spike.sh stage -out <file> | render <inputs> -out <file> | driver | node <n>" ;;
esac
