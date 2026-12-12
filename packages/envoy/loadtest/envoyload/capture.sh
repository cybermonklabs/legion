#!/usr/bin/env bash
# shellcheck disable=SC2016,SC2317
# Off for the whole file: NATS subjects begin with $ and are single-quoted on purpose (SC2016),
# and wait_for, the traps and the steps call functions by name (SC2317).
#
# loadtest/envoyload/capture.sh: side B's capture Jobs (COUNTERS.md, "The checks of side B", the
# capture runs). Each case runs inside a builds Job through side A's external_test executor
# (runs/capture-head.yaml, runs/capture-baseline.yaml, runs/capture-contract.yaml, each with
# `mode: capture`), from packages/envoy of the harness checkout:
#
#   bash loadtest/envoyload/capture.sh head "$RUN"
#   bash loadtest/envoyload/capture.sh baseline "$RUN"
#   bash loadtest/envoyload/capture.sh contract "$RUN"
#
# It captures what real programs write before any reader of it exists: no step parses a capture
# into a result, and no step keeps a grep of a log as the evidence of an absence: every process's
# stdout and stderr are kept whole, from byte 0, each in a file of its own, with the process's
# exit. The head and baseline cases run their programs beside a three-server NATS cluster of
# their own, started here from the harness's chart render and authorization (spike/capture_rig.go
# cluster), every user a public fixture user with the fixture password `test`.
#
# What a case writes, under $RUN:
#   <case>/                  the raw capture, a directory for each fixture below
#   <case>/commands.sh       this script as it ran, and the line that ran it
#   <case>/commands.trace    its set -x trace, each command with its UTC time
#   <case>/commands.stdout   its standard output, and commands.stderr its standard error
#   <case>/manifest.jsonl    each captured file: its command, start and end (UTC), exit, size and
#                            SHA-256
#   <case>/errors.txt        each step that failed, and status.json the case's end
#   <case>.tgz               the whole of <case>/
#   <case>-<fixture>.tgz     each fixture directory of <case>/, for the executor's artifacts
# <case>-work/ holds the cluster's store, the binaries and the scratch, and is kept by no artifact.
#
# The head case (COUNTERS.md's capture runs table; the fixtures of the plan's captured fixtures
# table under captured/head-<sha>/):
#   listener-missing-consumer.log  the listener's lines naming the session whose consumer the
#                            harness deleted (a grep extract beside the whole log in processes/)
#   listener-control/        registration-before-confirm's arm, report and release on a tagged
#                            listener; census-before-fetch armed on three tagged listeners with the
#                            census running: each arm, the holds and events each answers (the
#                            holder's reach, the others' none) and each release; a normal build's
#                            answer on /test/ and its refusal of ENVOY_OBSERVATION_ADDR
#   probe-control/           every control of the probe's observation build, each answer beside the
#                            JSON lines it caused; the normal build started with
#                            ENVOY_PROBE_CONTROL_ADDR, its exit and standard error
#   binding-never-relayed/   the never-relayed plant's state table (rows U1 to U17) with raw
#                            `curl -sS -i` answers of relay-before-first-start's arm, report and
#                            discard, and the same registration timing without arming once
#   listener-relay-events/   the relay log records of the steps on listener-0 and listener-1 with
#                            ENVOY_RELAY_LOG=1 and a third listener with it off, the stream's last
#                            sequence read just before and after each step, and the stop tries.
#                            Its step pull-end makes forget pull_end: the listener's session-consumer
#                            connection is closed by its server's KICK while a frame is held. Its
#                            step binding-lost makes relay_end binding_lost and bind same: a hold of
#                            listener-before-health-check catches the self-health probe, the
#                            harness deletes the machine's binding durable, and the released probe
#                            finds it gone, which is the one path that clears a held binding (a
#                            stop cancels the monitor before the relay loop ends the relays as
#                            listener_stopping, so the stop tries rarely, if ever, make it). Its
#                            step run-returning makes run_replaced returning: a hold of
#                            relay-after-exit-before-done keeps the session's run returning on its
#                            own (its consumer deleted) with its done channel open, and the session
#                            registers while it holds; steps/<n>-run-returning/run-replaced.jsonl
#                            keeps the record, and a step with no such record fails the case.
#   binding-reads/           the binding durable's info, every server's /connz?subs=1 pages and
#                            /varz at each step of the rolling restart, between host clock reads
#   relay-frames/            the frames one session takes from listener-0 and then listener-1, and
#                            each server's /connz?subs=1 while both run
#   relay-acks/              the acknowledgement copies of each answer case, each on a session of its
#                            own, with a scrape of listener-0's /metrics after each
#   api/                     API requests, replies, JSON errors, denials and NEXT through a measured
#                            listener's native client and as the fixture users, one-response /metrics
#                            cuts with host brackets and the request observer's offsets around them,
#                            /connz with auth=true, the program and reply-prefix maps
#   metrics/                 each program's /metrics at its start and at the end
#   role-send/               the role sends and the listener's role-send caller lines
#   recipient-row-observed/  recipient-row-observed of two tagged listeners
#   binding-read-settled/    the binding read events of a tagged listener: a read with its durable,
#                            the probe's return, and the reads after the durable's delete
#   metric-clock/            the metric-freshness clock's reads and move
#   cluster/, servers/       the configs, users, every server's complete log with its manifest
#   processes/               every shared process's complete output, exit and manifest
#
# The baseline case: the same metrics, role sends and route answers of the baseline build the
# render resolved (`commit: baseline`, `before_counters: true`), with an absent program or route
# recorded as absent. The contract case: the inherited J1 to J10 test with its API proof sink, the
# catalogue capture, the producer's other capture helpers and TestCaptureConsumerContractShapes,
# each with its whole standard output and error and the testdata each wrote; postgres/ is the
# case's own Postgres, which the J test runs against: its CI settings, their read-back and its log.
# No -e and no -u: a step that fails, or a process that never started, is an error of errors.txt
# and the steps after it still run, so each fixture keeps what it reached.
set -o pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
SRC=$(cd "$here/../.." && pwd)
SPIKE=$here/spike
# The cluster's loopback ports, as spike.sh lays them out.
PORT=(14320 14321 14322)
ROUTE=(16320 16321 16322)
MON=(18320 18321 18322)
PROF=(19320 19321 19322)
# Every NATS user's password and the listeners' /v1 bearer are public fixture values.
PASSWORD='test'
TOKEN=capture-shared-token

usage() {
	echo "usage: capture.sh head|baseline|contract <run directory>" >&2
	exit 2
}
[ $# -eq 2 ] || usage
CASE=$1
case $CASE in head | baseline | contract) ;; *) usage ;; esac
RUN=$(mkdir -p "$2" && cd "$2" && pwd)
OUT=$RUN/$CASE
WORK=$RUN/$CASE-work
BIN=$WORK/bin
AUTH=$WORK/auth-header
mkdir -p "$OUT" "$WORK" "$BIN"
MANIFEST=$OUT/manifest.jsonl
ERRORS=$OUT/errors.txt
: >"$MANIFEST"
: >"$ERRORS"
printf 'Authorization: Bearer %s\n' "$TOKEN" >"$AUTH"
printf '%s\n' "$TOKEN" >"$WORK/token"

stamp() { date -u +%FT%T.%NZ; }

# quote prints its arguments as one shell-quoted command line.
quote() {
	local out="" a
	for a in "$@"; do
		out+="${out:+ }$(printf '%q' "$a")"
	done
	printf '%s' "$out"
}

err() { printf '%s %s\n' "$(stamp)" "$*" >>"$ERRORS"; }

# record <path under OUT> <started> <ended> <exit: a number or null> <command> [note]: one line of
# the manifest.
record() {
	local f="$OUT/$1" bytes=0 sum=""
	if [ -f "$f" ]; then
		bytes=$(stat -c %s "$f")
		sum=$(sha256sum "$f" | cut -d' ' -f1)
	fi
	jq -nc --arg path "$1" --arg started "$2" --arg ended "$3" --argjson exit "$4" --arg command "$5" \
		--arg note "${6:-}" --argjson bytes "$bytes" --arg sha256 "$sum" \
		'{path: $path, command: $command, started_at: $started, ended_at: $ended, exit: $exit, bytes: $bytes,
		  sha256: (if $sha256 == "" then null else $sha256 end)} + (if $note == "" then {} else {note: $note} end)' >>"$MANIFEST"
}

# cap <path> <command...>: runs the command with its standard output in <path> under OUT and its
# standard error beside it (<path>.stderr, kept when not empty), and records it. A failing command
# is recorded and answered, never fatal. CAP_NOTE adds a note.
cap() {
	local rel=$1 start end rc=0
	shift
	mkdir -p "$(dirname "$OUT/$rel")"
	start=$(stamp)
	"$@" >"$OUT/$rel" 2>"$OUT/$rel.stderr" || rc=$?
	end=$(stamp)
	[ -s "$OUT/$rel.stderr" ] || rm -f "$OUT/$rel.stderr"
	record "$rel" "$start" "$end" "$rc" "$(quote "$@")" "${CAP_NOTE:-}"
	return "$rc"
}

# need <path> <what>: an error unless the manifest records path with exit 0.
need() {
	if [ "$(exit_of "$1")" != 0 ]; then
		err "$2: $1 exited $(exit_of "$1")"
		return 1
	fi
}

# exit_of <path>: the exit the manifest records last for a path, or "missing".
exit_of() {
	jq -rs --arg p "$1" '[.[] | select(.path == $p)] | if length == 0 then "missing" else (last.exit | tostring) end' "$MANIFEST"
}

# get <path> <url>: a GET of a loopback route with the listeners' bearer, the whole answer with its
# status line and headers. post <path> <url> <JSON body> and delete <path> <url> likewise.
get() { cap "$1" curl -sS -i -m 60 -H @"$AUTH" "$2"; }
post() { cap "$1" curl -sS -i -m 60 -H @"$AUTH" -H 'Content-Type: application/json' -X POST --data-binary "$3" "$2"; }
# ctl <path> <method> <control address> <route> [JSON body]: a call of an observation control
# server, which takes no bearer.
ctl() {
	if [ $# -ge 5 ]; then
		cap "$1" curl -sS -i -m 60 -H 'Content-Type: application/json' -X "$2" --data-binary "$5" "http://$3$4"
	else
		cap "$1" curl -sS -i -m 60 -X "$2" "http://$3$4"
	fi
}
# status_of <path>: the HTTP status of the last answer an `-i` capture holds, or 000.
status_of() {
	awk '/^HTTP\//{s=$2} END{print (s == "" ? "000" : s)}' "$OUT/$1" 2>/dev/null || echo 000
}
# body_of <path>: the body of an `-i` capture, after its last header block.
body_of() {
	awk 'BEGIN{RS="\r\n\r\n"; ORS=""} {b=$0} END{print b}' "$OUT/$1"
}

# bg_start <path> <command...> starts a capture in the background; bg_wait <path> [note] waits for
# it and records it; bg_stop <path> [note] ends it with SIGTERM first.
declare -A BG_PID=() BG_START=() BG_CMD=()
bg_start() {
	local rel=$1
	shift
	mkdir -p "$(dirname "$OUT/$rel")"
	BG_START[$rel]=$(stamp)
	BG_CMD[$rel]=$(quote "$@")
	"$@" >"$OUT/$rel" 2>"$OUT/$rel.stderr" &
	BG_PID[$rel]=$!
}
bg_wait() {
	local rel=$1 rc=0
	wait "${BG_PID[$rel]}" || rc=$?
	[ -s "$OUT/$rel.stderr" ] || rm -f "$OUT/$rel.stderr"
	record "$rel" "${BG_START[$rel]}" "$(stamp)" "$rc" "${BG_CMD[$rel]}" "${2:-}"
	unset "BG_PID[$rel]"
	return "$rc"
}
bg_stop() {
	kill -TERM "${BG_PID[$1]}" 2>/dev/null
	bg_wait "$1" "${2:-ended with SIGTERM}"
}

# wait_for <seconds> <command...>: until the command succeeds, at most that long.
wait_for() {
	local deadline=$((SECONDS + $1))
	shift
	until "$@"; do
		[ "$SECONDS" -lt "$deadline" ] || return 1
		sleep 0.5
	done
}

# ---- builds and tools ----

# build_tools: the capture's helper and natscli at its pinned version.
build_tools() {
	cap tools/capture-rig-build.txt bash -c 'cd "$1" && go build -o "$2/capture-rig" ./loadtest/envoyload/spike/capture_rig.go' _ "$SRC" "$BIN" ||
		err "the capture's helper did not build"
	cap tools/natscli-install.txt env GOBIN="$BIN" go install github.com/nats-io/natscli/nats@v0.5.2 ||
		err "natscli did not install"
}

# build_program <path> <program> <out> [go build flags...]: one build of a program of this checkout.
build_program() {
	local rel=$1 program=$2 out=$3
	shift 3
	cap "$rel" bash -c 'src=$1 out=$2; shift 2; cd "$src" && go build "$@" -o "$out" "./cmd/$0"' "$program" "$SRC" "$out" "$@" ||
		err "$program did not build: $rel"
	cap "${rel%.txt}-version.txt" go version -m "$out"
	cap "${rel%.txt}-sha256.txt" sha256sum "$out"
}

# driver_build <program>: the driver's build of program (the run file's builds), which
# CAPTURE_BUILDS names; its version and SHA-256 are recorded.
driver_build() {
	local binary=${CAPTURE_BUILDS:?CAPTURE_BUILDS names the directory of the run file builds}/$1
	cap "env/builds/$1-version.txt" go version -m "$binary"
	cap "env/builds/$1-sha256.txt" sha256sum "$binary"
	printf '%s' "$binary"
}

record_env() {
	cap env/date.txt date -u +%FT%T.%NZ
	cap env/nats-server-version.txt nats-server --version
	cap env/go-version.txt go version
	cap env/go-env.txt go env GOVERSION GOOS GOARCH GOFLAGS
	cap env/nats-server-module.txt bash -c 'cd "$1" && go list -m github.com/nats-io/nats-server/v2' _ "$SRC"
	cap env/python-version.txt python3 --version
	cap env/curl-version.txt curl --version
	cap env/jq-version.txt jq --version
	cap env/uname.txt uname -a
	cap env/nproc.txt nproc
	cap env/id.txt id
	cap env/source-head.txt git -C "$SRC" rev-parse HEAD
	cap env/source-status.txt git -C "$SRC" status --porcelain
	if [ -n "${RUN_FILE_B64:-}" ]; then
		cap env/run-file.yaml bash -c 'printf %s "$RUN_FILE_B64" | base64 -d'
	fi
	cap env/run-env.txt bash -c 'printf "RUN_ID=%s\nRUN_FILE=%s\nHARNESS_COMMIT=%s\nPOD_NAME=%s\nJOB_NAME=%s\n" "${RUN_ID:-}" "${RUN_FILE:-}" "${HARNESS_COMMIT:-}" "${POD_NAME:-}" "${JOB_NAME:-}"'
}

# ---- the cluster ----

declare -a SPEC_LISTENERS=() SPEC_OPEN=() SPEC_DISPATCH=() SPEC_SESSIONS=()
declare -A SERVER_PID=()

# cluster_start: the three servers, from the spec the case gathered: each listener generation
# (instance:machine, and :subject,subject... for publishes its grant denies), Dispatch's, and each
# session's user.
cluster_start() {
	local n listeners dispatch sessions g inst machine deny
	listeners='[]'
	for g in "${SPEC_LISTENERS[@]}"; do
		IFS=: read -r inst machine deny <<<"$g"
		listeners=$(jq -c --arg i "$inst" --arg m "$machine" --arg d "$deny" \
			'. + [{instance: $i, machine: $m} + (if $d == "" then {} else {deny_publish: ($d | split(","))} end)]' <<<"$listeners")
	done
	dispatch='[]'
	for g in "${SPEC_DISPATCH[@]}"; do
		IFS=: read -r inst machine <<<"$g"
		dispatch=$(jq -c --arg i "$inst" --arg m "$machine" '. + [{instance: $i, machine: $m}]' <<<"$dispatch")
	done
	sessions=$(printf '%s\n' "${SPEC_SESSIONS[@]}" | jq -Rsc 'split("\n") | map(select(length > 0))')
	jq -n --arg pw "$PASSWORD" --argjson l "$listeners" --argjson d "$dispatch" --argjson s "$sessions" \
		--argjson port "$(printf '%s\n' "${PORT[@]}" | jq -sc .)" --argjson route "$(printf '%s\n' "${ROUTE[@]}" | jq -sc .)" \
		--argjson mon "$(printf '%s\n' "${MON[@]}" | jq -sc .)" --argjson prof "$(printf '%s\n' "${PROF[@]}" | jq -sc .)" \
		'{password: $pw, cluster_name: "envoy-capture", listeners: $l, dispatch: $d, sessions: $s,
		  servers: [range(0; 3) as $n | {name: "nats-\($n)", client: $port[$n], cluster: $route[$n], monitor: $mon[$n], prof: $prof[$n]}]}' \
		>"$WORK/cluster-spec.json"
	cap cluster/spec.json cat "$WORK/cluster-spec.json"
	cap cluster/render.txt "$BIN/capture-rig" cluster -spec "$WORK/cluster-spec.json" -template "$here/nats/nats.conf.tmpl" -out "$WORK/cluster" ||
		{ err "the cluster's configs did not render"; return 1; }
	# The open users of a baseline build: the head's grants are no grant of an older program.
	if [ "${#SPEC_OPEN[@]}" -gt 0 ]; then
		for g in "${SPEC_OPEN[@]}"; do
			printf '  {user: "%s", password: "%s", permissions: {publish: {allow: [">"]}, subscribe: {allow: [">"]}}}\n' "$g" "$PASSWORD"
		done >"$WORK/open-users.conf"
		cap cluster/open-users.txt python3 -c '
import sys
path, extra = sys.argv[1], open(sys.argv[2]).read()
text = open(path).read()
head, sep, tail = text.rpartition("\n]")
open(path, "w").write(head + ",\n" + extra.rstrip("\n") + sep + tail)
' "$WORK/cluster/auth/ENVOY.conf" "$WORK/open-users.conf" || { err "the open users were not added"; return 1; }
	fi
	# capture-sys-kick in SYS asks a server to close one client connection by its id
	# ($SYS.REQ.SERVER.<id>.KICK): the pull-end steps end a listener's pull this way.
	printf '  {user: "capture-sys-kick", password: "%s", permissions: {publish: {allow: ["$SYS.REQ.SERVER.*.KICK"]}, subscribe: {allow: ["_INBOX.capture.>"]}}}\n' "$PASSWORD" >"$WORK/kick-user.conf"
	cap cluster/kick-user.txt python3 -c '
import sys
path, extra = sys.argv[1], open(sys.argv[2]).read()
text = open(path).read()
head, sep, tail = text.rpartition("\n]")
open(path, "w").write(head + ",\n" + extra.rstrip("\n") + sep + tail)
' "$WORK/cluster/auth/SYS.conf" "$WORK/kick-user.conf" || { err "the kick user was not added"; return 1; }
	cap cluster/users.json cat "$WORK/cluster/users.json"
	for f in AUDIT ENVOY SYS; do
		cap "cluster/auth/$f.conf" cat "$WORK/cluster/auth/$f.conf"
	done
	mkdir -p "$OUT/servers"
	for n in 0 1 2; do
		cap "cluster/nats-$n.conf" cat "$WORK/cluster/nats-$n.conf"
		BG_START[servers/server-$n.stdout]=$(stamp)
		BG_CMD[servers/server-$n.stdout]=$(quote nats-server -c "$WORK/cluster/nats-$n.conf" -l "$OUT/servers/server-$n.log")
		nats-server -c "$WORK/cluster/nats-$n.conf" -l "$OUT/servers/server-$n.log" >"$OUT/servers/server-$n.stdout" 2>"$OUT/servers/server-$n.stdout.stderr" &
		SERVER_PID[$n]=$!
		BG_PID[servers/server-$n.stdout]=${SERVER_PID[$n]}
	done
	if ! wait_for 120 cluster_formed; then
		err "the cluster did not form within 120 s"
		return 1
	fi
	for n in 0 1 2; do
		cap "cluster/routez-start-$n.json" curl -sS -m 30 "http://127.0.0.1:${MON[n]}/routez"
		cap "cluster/varz-start-$n.json" curl -sS -m 30 "http://127.0.0.1:${MON[n]}/varz"
	done
}

cluster_formed() {
	local n
	for n in 0 1 2; do
		curl -sS -m 3 "http://127.0.0.1:${MON[n]}/routez" 2>/dev/null | jq -e '.num_routes >= 2' >/dev/null || return 1
		curl -sS -m 3 "http://127.0.0.1:${MON[n]}/jsz" 2>/dev/null | jq -e '(.meta_cluster.leader // "") != ""' >/dev/null || return 1
		curl -sS -m 3 "http://127.0.0.1:${MON[n]}/healthz" 2>/dev/null | jq -e '.status == "ok"' >/dev/null || return 1
	done
}

# nats_urls <user>: the cluster's three client URLs with user's fixture credentials.
nats_urls() {
	local n urls=""
	for n in 0 1 2; do
		urls+="${urls:+,}nats://$1:$PASSWORD@127.0.0.1:${PORT[n]}"
	done
	printf '%s' "$urls"
}

# natscli <path> <args...>: natscli at its pin, as the harness's own user harness-admin.
natscli() {
	local rel=$1
	shift
	if [ -x "$BIN/nats" ]; then
		cap "$rel" "$BIN/nats" --server "nats://127.0.0.1:${PORT[0]}" --user harness-admin --password "$PASSWORD" "$@"
		return
	fi
	# With no natscli (its install failed), the same consumer call through the raw JetStream API.
	err "natscli is not installed: ${rel%.*}.wire takes $* through the raw JetStream API"
	case "$1 $2" in
	"consumer rm") raw "${rel%.*}.wire" 0 capture-accepted "\$JS.API.CONSUMER.DELETE.$3.$4" ;;
	"consumer info") raw "${rel%.*}.wire" 0 capture-accepted "\$JS.API.CONSUMER.INFO.$3.$4" ;;
	"consumer ls") raw "${rel%.*}.wire" 0 capture-accepted "\$JS.API.CONSUMER.NAMES.$3" '{"offset":0}' ;;
	*) return 1 ;;
	esac
}

# raw <path> <server> <user> <subject> [payload] [header]: one raw request of spike/raw-request.py.
raw() {
	local rel=$1 n=$2
	shift 2
	cap "$rel" python3 "$SPIKE/raw-request.py" "${PORT[n]}" "$@"
}

# stream_read <path>: the harness's stream reader, the stream's last sequence as capture-accepted
# reads it, the read's times in the manifest.
stream_read() { raw "$1" 0 capture-accepted '$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS'; }

# connz_pages <dir> <server>: every page of /connz?subs=1 of a server, by offset and limit.
connz_pages() {
	local dir=$1 n=$2 offset=0 limit=256 total
	while :; do
		cap "$dir/connz-server-$n-offset-$offset.json" curl -sS -m 30 "http://127.0.0.1:${MON[n]}/connz?subs=1&auth=true&offset=$offset&limit=$limit" || return 1
		total=$(jq -r '.total // 0' "$OUT/$dir/connz-server-$n-offset-$offset.json" 2>/dev/null || echo 0)
		offset=$((offset + limit))
		[ "$offset" -lt "$total" ] || break
	done
}

# kick <dir> <instance>: closes the listener generation's session-consumer connection on the server
# that holds it, through that server's $SYS.REQ.SERVER.<id>.KICK, so each pull on it ends with the
# connection; every /connz page of each server (auth=true, by offset and limit) just before, and the
# server's answer, are kept. The connection is the one under the generation's user whose client
# name's first word is envoy-session-consumers: a listener names a connection `<client>`, then
# ` legion@<commit>` where its binary carries its build, then ` privacy-required` where its client
# asks it (internal/bus/nats.go, connectionName), so the head's Job build presents
# `envoy-session-consumers legion@<commit>`. A lookup that finds none on any server fails the step.
kick() {
	local dir=$1 inst=$2 n cid id offset total page limit=256
	for n in 0 1 2; do
		offset=0
		while :; do
			page=$dir/kick-connz-server-$n-offset-$offset.json
			cap "$page" curl -sS -m 30 "http://127.0.0.1:${MON[n]}/connz?auth=true&offset=$offset&limit=$limit" || break
			cid=$(jq -r --arg u "envoy-listener-$inst" \
				'[.connections[]? | select(.authorized_user == $u and ((.name // "") | split(" ") | .[0]) == "envoy-session-consumers") | .cid][0] // empty' \
				"$OUT/$page" 2>/dev/null)
			if [ -n "$cid" ]; then
				id=$(jq -r '.server_id // empty' "$OUT/$page")
				raw "$dir/kick-server-$n-cid-$cid.wire" "$n" capture-sys-kick "\$SYS.REQ.SERVER.$id.KICK" "{\"cid\":$cid}"
				return
			fi
			total=$(jq -r '.total // 0' "$OUT/$page" 2>/dev/null || echo 0)
			offset=$((offset + limit))
			[ "$offset" -lt "$total" ] || break
		done
	done
	err "kick: no server's /connz pages hold a connection of envoy-listener-$inst whose client name begins envoy-session-consumers: $dir/kick-connz-server-*"
	return 1
}

# ---- programs ----

declare -A PID=() PDIR=() ADDR=() CTL=() PSTARTED=()
declare -a PROCS=()

# start_program <dir> <instance> <program> <binary> [NAME=value...]: a program with a clean
# environment of the settings given, its stdout and stderr each in a file of its own from byte 0,
# under <dir>/processes/<instance>/.
start_program() {
	local dir=$1/processes/$2 inst=$2 program=$3 binary=$4
	dir=${dir#./}
	shift 4
	mkdir -p "$OUT/$dir" "$WORK/home/$inst"
	PDIR[$inst]=$dir
	PSTARTED[$inst]=$(stamp)
	env -i PATH="$PATH" HOME="$WORK/home/$inst" TMPDIR="$WORK/home/$inst" "$@" "$binary" \
		>"$OUT/$dir/stdout" 2>"$OUT/$dir/stderr" &
	PID[$inst]=$!
	PROCS+=("$inst")
	jq -n --arg instance "$inst" --arg program "$program" --arg binary "$binary" --argjson pid "${PID[$inst]}" \
		--arg started "${PSTARTED[$inst]}" --arg sha256 "$(sha256sum "$binary" | cut -d' ' -f1)" \
		'{instance: $instance, program: $program, binary: $binary, binary_sha256: $sha256, pid: $pid,
		  started_at: $started, env: $ARGS.positional}' --args "$@" >"$OUT/$dir/process.json"
	record "$dir/process.json" "${PSTARTED[$inst]}" "$(stamp)" 0 "$(quote env -i "$@" "$binary")" \
		"stdout and stderr redirected to files of their own before exec"
}

# stop_program <instance> [signal]: the signal, then the program's exit and each stream's bytes
# and SHA-256 once it has exited, which closes both.
stop_program() {
	local inst=$1 sig=${2:-TERM} rc=0 sent ended dir
	dir=${PDIR[$inst]}
	[ -n "${PID[$inst]:-}" ] || return 0
	sent=$(stamp)
	kill "-$sig" "${PID[$inst]}" 2>/dev/null
	wait "${PID[$inst]}" || rc=$?
	ended=$(stamp)
	unset "PID[$inst]"
	jq -n --arg signal "$sig" --arg sent "$sent" --arg ended "$ended" --argjson exit "$rc" \
		--argjson out "$(stream_entry "$OUT/$dir/stdout")" --argjson errout "$(stream_entry "$OUT/$dir/stderr")" \
		'{signal: $signal, signal_sent_at: $sent, exited_at: $ended, wait_status: $exit,
		  streams: {stdout: $out, stderr: $errout}}' >"$OUT/$dir/exit.json"
	record "$dir/exit.json" "$sent" "$ended" "$rc" "kill -$sig $inst; wait"
	record "$dir/stdout" "${PSTARTED[$inst]}" "$ended" "$rc" "the process's whole standard output"
	record "$dir/stderr" "${PSTARTED[$inst]}" "$ended" "$rc" "the process's whole standard error"
}

# exited_program <instance>: the exit of a program that ended on its own, recorded as stop_program
# records one it stopped.
exited_program() {
	local inst=$1 rc=0 ended dir
	dir=${PDIR[$inst]}
	wait "${PID[$inst]}" || rc=$?
	ended=$(stamp)
	unset "PID[$inst]"
	jq -n --arg ended "$ended" --argjson exit "$rc" \
		--argjson out "$(stream_entry "$OUT/$dir/stdout")" --argjson errout "$(stream_entry "$OUT/$dir/stderr")" \
		'{signal: null, exited_at: $ended, wait_status: $exit, streams: {stdout: $out, stderr: $errout}}' >"$OUT/$dir/exit.json"
	record "$dir/exit.json" "$ended" "$ended" "$rc" "wait"
	record "$dir/stdout" "${PSTARTED[$inst]}" "$ended" "$rc" "the process's whole standard output"
	record "$dir/stderr" "${PSTARTED[$inst]}" "$ended" "$rc" "the process's whole standard error"
}

stream_entry() {
	jq -n --arg path "${1#"$OUT/"}" --argjson bytes "$(stat -c %s "$1")" --arg sha256 "$(sha256sum "$1" | cut -d' ' -f1)" \
		'{path: $path, parts: [{index: 0, offset: 0, length: $bytes, sha256: $sha256}], bytes: $bytes, eof: true}'
}

running() { [ -n "${PID[$1]:-}" ] && kill -0 "${PID[$1]}" 2>/dev/null; }

# log_lines <instance>: every line of the program's two streams, stdout's first.
log_lines() { cat "$OUT/${PDIR[$1]}/stdout" "$OUT/${PDIR[$1]}/stderr"; }

# relay_records <instance> [jq filter]: the program's relay log records, as JSON lines.
relay_records() {
	log_lines "$1" | jq -Rc "fromjson? | objects | select(.msg == \"session relay record\") | select(${2:-true})"
}

# start_listener <dir> <instance> <machine> <port> <binary> <relay log 0|1> <observe 0|1>
# [NAME=value...]: a listener generation with its own instance, address, inbox prefix and NATS user,
# ready once /readyz answers 200; an observed one's control address is read from its log.
start_listener() {
	local dir=$1 inst=$2 machine=$3 port=$4 binary=$5 relaylog=$6 observe=$7
	shift 7
	local settings=(ENVOY_MACHINE_ID="$machine" ENVOY_INSTANCE_ID="$inst" ENVOY_INBOX_PREFIX="_INBOX.$inst"
		NATS_URLS="$(nats_urls "envoy-listener-$inst")" ENVOY_NATS_REPLICAS=3 ENVOY_API_TOKEN="$TOKEN"
		ENVOY_LISTEN_HOST=127.0.0.1 PORT="$port" ENVOY_PROFILE_PORT=0)
	[ "$relaylog" = 1 ] && settings+=(ENVOY_RELAY_LOG=1)
	[ "$observe" = 1 ] && settings+=(ENVOY_OBSERVATION_ADDR=127.0.0.1:0)
	start_program "$dir" "$inst" listener "$binary" "${settings[@]}" "$@"
	ADDR[$inst]=127.0.0.1:$port
	if [ "$observe" = 1 ]; then
		control_logged() { CTL[$inst]=$(log_lines "$inst" | jq -Rr 'fromjson? | objects | select(.msg == "observation control listening") | .addr' | head -n1) && [ -n "${CTL[$inst]}" ]; }
		wait_for 60 control_logged || err "listener $inst logged no control address within 60 s"
	fi
	if ! wait_for 120 listener_ready "$inst"; then
		err "listener $inst did not answer /readyz 200 within 120 s"
		return 1
	fi
	get "${PDIR[$inst]}/readyz.http" "http://${ADDR[$inst]}/readyz"
	get "${PDIR[$inst]}/v1.http" "http://${ADDR[$inst]}/v1"
}

listener_ready() {
	running "$1" || return 1
	[ "$(curl -sS -m 5 -o /dev/null -w '%{http_code}' -H @"$AUTH" "http://${ADDR[$1]}/readyz" 2>/dev/null)" = 200 ]
}

# scrape <path> <instance>: one /metrics answer of a program, between two host clock readings.
scrape() {
	cap "${1%.prom}.clock-before.txt" date -u +%FT%T.%NZ
	cap "$1" curl -sS -m 60 -H @"$AUTH" "http://${ADDR[$2]}/metrics"
	cap "${1%.prom}.clock-after.txt" date -u +%FT%T.%NZ
}

# ---- sessions ----

declare -A SESS_FD=() SESS_FILE=()

# session_start <dir> <name> <session id> <instance of the listener>: a scripted session
# (spike/capture_rig.go session) as the session's own NATS user, its transcript in
# <dir>/sessions/<name>.jsonl. It connects and does nothing else until told.
session_start() {
	local dir=$1 name=$2 id=$3 inst=$4 fd
	mkdir -p "$OUT/$dir/sessions"
	mkfifo "$WORK/fifo-$name"
	SESS_FILE[$name]=$dir/sessions/$name.jsonl
	BG_START[${SESS_FILE[$name]}]=$(stamp)
	BG_CMD[${SESS_FILE[$name]}]=$(quote "$BIN/capture-rig" session -nats "$(nats_urls "session-$id" | cut -d, -f1)" \
		-listener "http://${ADDR[$inst]}" -token-file "$WORK/token" -session "$id")
	# The fifo is opened in the background child, so the parent's open for writing meets it.
	"$BIN/capture-rig" session -nats "$(nats_urls "session-$id" | cut -d, -f1)" -listener "http://${ADDR[$inst]}" \
		-token-file "$WORK/token" -session "$id" <"$WORK/fifo-$name" >"$OUT/${SESS_FILE[$name]}" 2>"$OUT/${SESS_FILE[$name]}.stderr" &
	BG_PID[${SESS_FILE[$name]}]=$!
	exec {fd}>"$WORK/fifo-$name"
	SESS_FD[$name]=$fd
	say "$name" connect
}

# say <name> <command...>: one command to a session, waiting until it ran (at most 120 s).
say() {
	local name=$1 before
	shift
	before=$(count_events "$name" command)
	printf '%s\n' "$*" >&"${SESS_FD[$name]}"
	wait_for 120 events_at_least "$name" command $((before + 1)) || err "session $name did not run: $*"
}

count_events() { grep -c "\"event\":\"$2\"" "$OUT/${SESS_FILE[$1]}" 2>/dev/null || true; }
events_at_least() { [ "$(count_events "$1" "$2")" -ge "$3" ]; }
# frames_at_least <name> <n> <seconds>: waits until the session took n frames.
frames_at_least() { wait_for "$3" events_at_least "$1" frame "$2" || err "session $1 took fewer than $2 frames in $3 s"; }

session_end() {
	local name=$1 fd
	say "$name" quit
	fd=${SESS_FD[$name]}
	exec {fd}>&-
	bg_wait "${SESS_FILE[$name]}"
	rm -f "$WORK/fifo-$name"
	unset "SESS_FD[$name]"
}

# register_raw <path> <instance> <session id> <epoch>: a registration with consumer delivery sent
# through the real /v1 route by curl, for a session no scripted session holds.
register_raw() {
	post "$1" "http://${ADDR[$2]}/v1/interests/subscribe" "$(jq -nc --arg s "$3" --arg e "$4" \
		'{session_id: $s, dir: ("/work/" + $s), title: ("capture " + $s), topics: ["notifications.agent." + $s], capabilities: [],
		  self_subscribed: true, delivery: {consumer: true, epoch: $e}, client_instance_id: ($s + "-instance")}')"
}

# ---- the head case ----

# The head's listener processes: instance, machine, port. m6a is the binding-loss step's process;
# m1c to m1v are the stop tries.
LISTENER_SPECS=(c0a:ctl-0:18400 n0a:ctl-1:18401 n0x:ctl-9:18412 m0a:machine-0:18402 m1a:machine-1:18403
	m1b:machine-1:18404 m2a:machine-2:18405 m3a:machine-3:18406 m3b:machine-3:18407 m5a:machine-5:18408
	m4a:machine-4:18409 m4b:machine-4:18410 m6a:machine-6:18413 r0a:role-0:18414)
# The stop tries' instances, m1c to m1v.
TRY_LETTERS=cdefghijklmnopqrstuv
for i in $(seq 0 19); do
	LISTENER_SPECS+=("m1${TRY_LETTERS:i:1}:machine-1:$((18420 + i))")
done
declare -A MACHINE=() LPORT=()
for s in "${LISTENER_SPECS[@]}"; do
	IFS=: read -r i m p <<<"$s"
	MACHINE[$i]=$m
	LPORT[$i]=$p
done
# The denied fixture user of the API rows: a listener generation's grant with three publishes
# denied, as the traffic change's W2 denies them.
DENIED_SUBJECTS='$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.denied,notifications.team.capture_denied,$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.denied'
HEAD_SESSIONS=(cap-rel-a cap-rel-b cap-rel-c cap-ack-done cap-ack-received cap-ack-nak cap-ack-received-nak
	cap-ack-received-pull-end cap-ack-progress-pull-end-done cap-ack-eleven cap-ref-3 cap-ref-4 cap-ref-5
	cap-role-holder cap-row cap-probe cap-rel-d)

head_case() {
	local l
	record_env
	build_tools
	TAGGED_LISTENER=$(driver_build listener)
	TAGGED_PROBE=$(driver_build envoy-probe)
	DISPATCH=$(driver_build dispatch)
	NORMAL_LISTENER=$BIN/listener-normal
	NORMAL_PROBE=$BIN/envoy-probe-normal
	build_program tools/listener-normal-build.txt listener "$NORMAL_LISTENER"
	build_program tools/envoy-probe-normal-build.txt envoy-probe "$NORMAL_PROBE"

	for l in "${LISTENER_SPECS[@]}"; do
		SPEC_LISTENERS+=("${l%:*}")
	done
	SPEC_LISTENERS+=("cdn:ctl-0:$DENIED_SUBJECTS")
	SPEC_DISPATCH=(dispatch-a:dispatch-0)
	SPEC_SESSIONS=("${HEAD_SESSIONS[@]}")
	cluster_start || return 1

	# The shared programs: a tagged listener of the controls beside a normal build, listener-0,
	# listener-1 and the third listener with the relay log off, and Dispatch.
	start_listener . c0a ctl-0 "${LPORT[c0a]}" "$TAGGED_LISTENER" 1 1 || return 1
	start_listener . n0a ctl-1 "${LPORT[n0a]}" "$NORMAL_LISTENER" 1 0 || return 1
	start_listener . m0a machine-0 "${LPORT[m0a]}" "$TAGGED_LISTENER" 1 1 || return 1
	start_listener . m1a machine-1 "${LPORT[m1a]}" "$TAGGED_LISTENER" 1 1 || return 1
	start_listener . m2a machine-2 "${LPORT[m2a]}" "$TAGGED_LISTENER" 0 1 || return 1
	start_dispatch
	for l in c0a n0a m0a m1a m2a; do
		scrape "metrics/start/$l.prom" "$l"
	done

	head_listener_control
	head_api
	head_relay_events
	head_relay_acks
	head_role_send
	head_recipient_rows
	head_binding_settled
	head_probe_control
	head_never_relayed
	head_final_cut
}

start_dispatch() {
	if [ -z "${LEGION_TEST_PG_DSN:-}" ]; then
		err "LEGION_TEST_PG_DSN is unset: Dispatch has no database, and its metrics are not captured"
		return 1
	fi
	start_program . dispatch-a dispatch "$DISPATCH" DATABASE_URL="$LEGION_TEST_PG_DSN" \
		DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_PORT=18411 NATS_URLS="$(nats_urls envoy-dispatch-dispatch-a)" \
		DISPATCH_NATS_INBOX_PREFIX=_INBOX.dispatch-a ENVOY_NATS_REPLICAS=3 DISPATCH_AGENT_TOKEN="$TOKEN" \
		DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1 DISPATCH_SIGNING_KEY=capture-signing-key \
		DISPATCH_PROJECT_OWNER_FALLBACK=capture-person@example.invalid ENVOY_URL="http://${ADDR[m0a]}" ENVOY_TOKEN="$TOKEN"
	ADDR[dispatch-a]=127.0.0.1:18411
	dispatch_healthy() { running dispatch-a && curl -sS -m 5 "http://${ADDR[dispatch-a]}/healthz" 2>/dev/null | jq -e '.ok == true' >/dev/null; }
	wait_for 120 dispatch_healthy || err "Dispatch did not answer /healthz ok within 120 s"
	get processes/dispatch-a/healthz.http "http://${ADDR[dispatch-a]}/healthz"
	scrape metrics/start/dispatch-a.prom dispatch-a
}

# listener-control/: the tagged control's answers at the routes the observation build serves.
head_listener_control() {
	local d=listener-control sid=cap-confirm-1 id i rc=0
	# registration-before-confirm on c0a, for one session.
	ctl "$d/registration-before-confirm/arm.http" POST "${CTL[c0a]}" /test/holds \
		"$(jq -nc --arg s "$sid" '{barrier: "registration-before-confirm", session_id: $s}')"
	id=$(body_of "$d/registration-before-confirm/arm.http" | jq -r '.id // empty')
	[ -n "$id" ] || err "registration-before-confirm was not armed: $d/registration-before-confirm/arm.http"
	ctl "$d/registration-before-confirm/events-before.http" GET "${CTL[c0a]}" '/test/events?after=0'
	bg_start "$d/registration-before-confirm/registration.http" curl -sS -i -m 120 -H @"$AUTH" -H 'Content-Type: application/json' \
		-X POST --data-binary "$(jq -nc --arg s "$sid" '{session_id: $s, topics: ["notifications.agent." + $s], capabilities: [], self_subscribed: true,
		  delivery: {consumer: true, epoch: ($s + "-epoch")}, client_instance_id: ($s + "-instance")}')" "http://${ADDR[c0a]}/v1/interests/subscribe"
	reached() {
		curl -sS -m 5 "http://${CTL[c0a]}/test/holds" 2>/dev/null | jq -e --arg id "$id" '.holds[] | select(.id == $id) | .reached | length > 0' >/dev/null
	}
	wait_for 30 reached || err "registration-before-confirm was not reached within 30 s"
	ctl "$d/registration-before-confirm/report-holds.http" GET "${CTL[c0a]}" /test/holds
	ctl "$d/registration-before-confirm/report-events.http" GET "${CTL[c0a]}" '/test/events?after=0'
	ctl "$d/registration-before-confirm/release.http" POST "${CTL[c0a]}" "/test/holds/$id/release"
	bg_wait "$d/registration-before-confirm/registration.http" || err "the held registration's call failed"
	ctl "$d/registration-before-confirm/events-after.http" GET "${CTL[c0a]}" '/test/events?after=0'
	ctl "$d/registration-before-confirm/release-again.http" POST "${CTL[c0a]}" "/test/holds/$id/release"

	# A normal build: no control server; its own port answers /test/ as it answers any route it lacks,
	# and its start with ENVOY_OBSERVATION_ADDR set is refused.
	get "$d/normal-build/test-holds.http" "http://${ADDR[n0a]}/test/holds"
	cap "$d/normal-build/test-holds-no-bearer.http" curl -sS -i -m 30 "http://${ADDR[n0a]}/test/holds"
	start_program "$d" n0x listener "$NORMAL_LISTENER" ENVOY_MACHINE_ID=ctl-9 ENVOY_INSTANCE_ID=n0x ENVOY_INBOX_PREFIX=_INBOX.n0x \
		NATS_URLS="$(nats_urls envoy-listener-n0x)" ENVOY_API_TOKEN="$TOKEN" ENVOY_LISTEN_HOST=127.0.0.1 PORT="${LPORT[n0x]}" \
		ENVOY_RELAY_LOG=1 ENVOY_OBSERVATION_ADDR=127.0.0.1:0
	exited() { ! running n0x; }
	if wait_for 30 exited; then
		exited_program n0x
	else
		err "the normal build with ENVOY_OBSERVATION_ADDR still ran after 30 s"
		stop_program n0x
	fi

	# census-before-fetch on three tagged listeners with the census running: stored messages keep
	# the census fetching while each listener is armed.
	session_start "$d" census cap-row m0a
	say census register
	say census send 3 census-running
	for i in c0a m0a m2a; do
		ctl "$d/census-before-fetch/$i/arm.http" POST "${CTL[$i]}" /test/holds '{"barrier":"census-before-fetch"}'
	done
	say census send 2 census-held
	sleep 8
	# The census durable's info names the pinned client, the holder, beside each listener's reach.
	natscli "$d/census-before-fetch/census-consumer-info.json" consumer info ENVOY_NOTIFICATIONS envoy-stream-census --json
	for i in c0a m0a m2a; do
		ctl "$d/census-before-fetch/$i/holds.http" GET "${CTL[$i]}" /test/holds
		ctl "$d/census-before-fetch/$i/events.http" GET "${CTL[$i]}" '/test/events?after=0'
		ctl "$d/census-before-fetch/$i/census.http" GET "${CTL[$i]}" /test/census
		scrape "$d/census-before-fetch/$i/metrics.prom" "$i"
	done
	for i in c0a m0a m2a; do
		id=$(body_of "$d/census-before-fetch/$i/arm.http" | jq -r '.id // empty')
		ctl "$d/census-before-fetch/$i/release.http" POST "${CTL[$i]}" "/test/holds/$id/release"
		ctl "$d/census-before-fetch/$i/events-after-release.http" GET "${CTL[$i]}" '/test/events?after=0'
	done
	session_end census
	return "$rc"
}

# api/: the API rows through a measured listener's own native client (/test/jsapi of c0a), the raw
# requests of the fixture users, cuts of c0a's /metrics between host clock readings and the
# request observer's offsets, /connz with auth=true and the maps.
head_api() {
	local d=api n call c
	bg_start "$d/api-copies.wire" python3 -u "$SPIKE/observe.py" "${PORT[0]}" capture-observer '$JS.API.>,_INBOX.>' 900
	bg_start "$d/publish-copies.wire" python3 -u "$SPIKE/observe.py" "${PORT[0]}" capture-observer 'notifications.team.>,capture.stream' 900
	observer_ready() {
		curl -sS -m 3 "http://127.0.0.1:${MON[0]}/connz?subs=1&auth=true" 2>/dev/null |
			jq -e '[.connections[]? | select(.name == "capture-observer") | .subscriptions_list[]?] | length >= 4' >/dev/null
	}
	wait_for 30 observer_ready || err "the API observers did not subscribe within 30 s"
	api_cut "$d/cut-0-before"
	ctl "$d/jsapi/open-ok.http" POST "${CTL[c0a]}" /test/jsapi \
		"$(jq -nc --arg u "nats://envoy-listener-c0a:$PASSWORD@127.0.0.1:${PORT[0]}" '{action: "open", client: "ok", url: $u, prefix: "_INBOX.c0a_fixture"}')"
	ctl "$d/jsapi/open-denied.http" POST "${CTL[c0a]}" /test/jsapi \
		"$(jq -nc --arg u "nats://envoy-listener-cdn:$PASSWORD@127.0.0.1:${PORT[0]}" '{action: "open", client: "denied", url: $u, prefix: "_INBOX.cdn"}')"
	n=0
	for call in \
		'ok legacy_stream_info ENVOY_NOTIFICATIONS -' \
		'ok legacy_consumer_info ENVOY_NOTIFICATIONS capture-missing' \
		'ok typed_stream_info CAPTURE_MISSING -' \
		'ok typed_consumer_info ENVOY_NOTIFICATIONS capture-missing' \
		'ok raw_consumer_names ENVOY_NOTIFICATIONS -' \
		'ok raw_stream_state ENVOY_NOTIFICATIONS -' \
		'ok publish - notifications.team.capture_api' \
		'ok direct_get ENVOY_NOTIFICATIONS notifications.team.capture_api' \
		'ok direct_get ENVOY_NOTIFICATIONS notifications.team.capture_none' \
		'ok next ENVOY_NOTIFICATIONS capture-missing' \
		'ok raw_update_consumer ENVOY_NOTIFICATIONS capture-missing oversized' \
		'ok legacy_add_stream CAPTURE_OVERSIZED - oversized' \
		'denied legacy_consumer_info ENVOY_NOTIFICATIONS denied' \
		'denied publish - notifications.team.capture_denied' \
		'denied next ENVOY_NOTIFICATIONS denied'; do
		n=$((n + 1))
		read -r c method stream name oversized <<<"$call"
		[ "$stream" = - ] && stream=""
		[ "$name" = - ] && name=""
		ctl "$d/jsapi/$(printf %02d "$n")-$c-$method.http" POST "${CTL[c0a]}" /test/jsapi \
			"$(jq -nc --arg c "$c" --arg m "$method" --arg s "$stream" --arg nm "$name" --arg n "call-$n" --arg o "${oversized:-}" \
				'{action: "call", client: $c, call: $n, method: $m, stream: $s, name: $nm, timeout: "10s"} + (if $o == "" then {} else {oversized: true} end)')"
	done
	api_cut "$d/cut-1-after-calls"
	# A raw refusal of a draining connection: drain the client, then call it.
	ctl "$d/jsapi/drain-ok.http" POST "${CTL[c0a]}" /test/jsapi '{"action":"drain","client":"ok"}'
	ctl "$d/jsapi/after-drain-call.http" POST "${CTL[c0a]}" /test/jsapi '{"action":"call","client":"ok","call":"call-drained","method":"legacy_stream_info","stream":"ENVOY_NOTIFICATIONS","timeout":"10s"}'
	ctl "$d/jsapi/status-ok.http" POST "${CTL[c0a]}" /test/jsapi '{"action":"status","client":"ok"}'
	ctl "$d/jsapi/stop-denied.http" POST "${CTL[c0a]}" /test/jsapi '{"action":"stop","client":"denied"}'
	api_cut "$d/cut-2-after-refusal"
	ctl "$d/jsapi/events.http" GET "${CTL[c0a]}" '/test/events?after=0'

	# The raw requests of the fixture users on nats-0, as t-spike's block makes them.
	raw "$d/raw/api-success.wire" 0 capture-accepted '$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS'
	raw "$d/raw/api-json-error.wire" 0 capture-accepted '$JS.API.STREAM.INFO.CAPTURE_MISSING'
	raw "$d/raw/api-permission-denied.wire" 0 capture-denied '$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS'
	raw "$d/raw/publish-setup.wire" 0 capture-accepted '$JS.API.STREAM.CREATE.CAPTURE_PUBLISH' \
		'{"name":"CAPTURE_PUBLISH","subjects":["capture.stream"],"max_msgs":1,"discard":"new","storage":"memory","num_replicas":3}'
	raw "$d/raw/publish-purge.wire" 0 capture-accepted '$JS.API.STREAM.PURGE.CAPTURE_PUBLISH'
	raw "$d/raw/publish-success.wire" 0 capture-accepted capture.stream
	raw "$d/raw/publish-json-error.wire" 0 capture-accepted capture.stream
	raw "$d/raw/publish-permission-denied.wire" 0 capture-denied capture.stream
	raw "$d/raw/next-accepted.wire" 0 capture-accepted '$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.CAPTURE_MISSING'
	raw "$d/raw/next-denied.wire" 0 capture-denied '$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.CAPTURE_MISSING'
	raw "$d/raw/stream-delete-capture-publish.wire" 0 capture-accepted '$JS.API.STREAM.DELETE.CAPTURE_PUBLISH'
	api_cut "$d/cut-3-after-raw"
	for n in 0 1 2; do
		cap "$d/connz-subs-server-$n.json" curl -sS -m 30 "http://127.0.0.1:${MON[n]}/connz?subs=1&auth=true&limit=1024"
	done
	bg_stop "$d/api-copies.wire" "ended with SIGTERM after the API rows"
	bg_stop "$d/publish-copies.wire" "ended with SIGTERM after the API rows"
	api_maps "$d"
}

# api_cut <prefix>: one /metrics answer of c0a, the cut of one response, between two host clock
# readings, each beside the request observer's byte offset read just before and just after it.
api_cut() {
	cap "$1.recorder-before.txt" bash -c 'date -u +%FT%T.%NZ; stat -c %s "$1"' _ "$OUT/api/api-copies.wire"
	scrape "$1.prom" c0a
	cap "$1.recorder-after.txt" bash -c 'date -u +%FT%T.%NZ; stat -c %s "$1"' _ "$OUT/api/api-copies.wire"
}

# api_maps <dir>: the program map, each process generation's instance, program, inbox prefix and
# NATS user, joined later to the connections /connz names by user.
api_maps() {
	local inst rows='[]'
	for inst in "${PROCS[@]}"; do
		rows=$(jq -c --arg i "$inst" --arg m "${MACHINE[$inst]:-}" --arg a "${ADDR[$inst]:-}" --arg d "${PDIR[$inst]}" \
			'. + [{instance: $i, machine: $m, address: $a, inbox_prefix: ("_INBOX." + $i), process: $d}]' <<<"$rows")
	done
	cap "$1/program-map.json" jq -n --argjson rows "$rows" --slurpfile users "$WORK/cluster/users.json" \
		'{programs: $rows, users: $users[0], fixture_clients: [{client: "ok", user: "envoy-listener-c0a", prefix: "_INBOX.c0a_fixture"},
		  {client: "denied", user: "envoy-listener-cdn", prefix: "_INBOX.cdn"}]}'
}

# listener-relay-events/, binding-reads/, relay-frames/ and listener-missing-consumer.log: the
# steps of one session on listener-0 and listener-1, a rolling restart of listener-1, a session's
# clean stop and the stop tries.
head_relay_events() {
	local d=listener-relay-events b=binding-reads f=relay-frames step=0 try inst found=0 lost=0 hid cid mark n
	session_start "$d" rel-a cap-rel-a m0a
	rstep() {
		step=$((step + 1))
		STEP=$(printf '%02d-%s' "$step" "$1")
		stream_read "$d/steps/$STEP/stream-before.wire"
	}
	rend() { stream_read "$d/steps/$STEP/stream-after.wire"; }

	rstep first-registration
	say rel-a register
	rend
	rstep reconnect-new-pass
	say rel-a close
	say rel-a connect
	say rel-a register resume
	rend
	rstep new-delivery-epoch
	say rel-a epoch new
	say rel-a register resume
	rend
	rstep receipt-pause
	say rel-a answers none none
	mark=$(count_events rel-a frame)
	say rel-a send 2 pause
	frames_at_least rel-a $((mark + 2)) 30
	sleep 4
	say rel-a sleep 6s
	rend
	rstep consumer-deleted
	natscli "$d/steps/$STEP/consumer-rm.txt" consumer rm ENVOY_NOTIFICATIONS s-cap-rel-a -f
	missing_line() { log_lines m0a | grep -F 'session relay paused: the session has no consumer; its next registration creates one' | grep -qF cap-rel-a; }
	wait_for 30 missing_line || err "listener-0 did not log the missing-consumer line for cap-rel-a within 30 s"
	CAP_NOTE="the lines of listener-0's whole log naming cap-rel-a; the whole log is processes/m0a" \
		cap listener-missing-consumer.log bash -c 'cat "$1" "$2" | grep -F "$3"' _ "$OUT/processes/m0a/stdout" "$OUT/processes/m0a/stderr" cap-rel-a
	say rel-a register resume
	rend
	rstep run-returning
	# relay-after-exit-before-done, armed on listener-0 for cap-rel-a, holds the session's run once it
	# returned on its own, its consumer deleted again, after it marked itself returning and before
	# its done channel closes. The registration sent while it holds makes the relay loop start a run
	# in its place, which writes run_replaced with cause returning. The barrier makes the cause, not
	# a race: a step that armed it and got no returning record fails the case.
	ctl "$d/steps/$STEP/arm.http" POST "${CTL[m0a]}" /test/holds '{"barrier":"relay-after-exit-before-done","session_id":"cap-rel-a"}'
	hid=$(body_of "$d/steps/$STEP/arm.http" | jq -r '.id // empty')
	if [ -z "$hid" ]; then
		err "run-returning: relay-after-exit-before-done was not armed on listener-0: $d/steps/$STEP/arm.http"
	else
		replacements() { relay_records m0a '.event == "run_replaced" and .session_id == "cap-rel-a"' | tail -n +"$1"; }
		n=$(replacements 1 | wc -l)
		natscli "$d/steps/$STEP/consumer-rm.txt" consumer rm ENVOY_NOTIFICATIONS s-cap-rel-a -f
		exit_held() { curl -sS -m 5 "http://${CTL[m0a]}/test/holds" 2>/dev/null | jq -e --arg id "$hid" '.holds[] | select(.id == $id) | .reached | length > 0' >/dev/null; }
		wait_for 90 exit_held || err "run-returning: relay-after-exit-before-done held no run of cap-rel-a within 90 s"
		ctl "$d/steps/$STEP/holds-reached.http" GET "${CTL[m0a]}" /test/holds
		say rel-a register resume
		replaced() { [ "$(replacements $((n + 1)) | wc -l)" -gt 0 ]; }
		wait_for 30 replaced
		ctl "$d/steps/$STEP/events-held.http" GET "${CTL[m0a]}" '/test/events?after=0'
		CAP_NOTE="listener-0's run_replaced records of cap-rel-a that this step's registration made while relay-after-exit-before-done held the run (replacements <first new line>); the whole log is processes/m0a" \
			cap "$d/steps/$STEP/run-replaced.jsonl" replacements $((n + 1))
		if [ "$(jq -sc 'map(.cause)' "$OUT/$d/steps/$STEP/run-replaced.jsonl")" != '["returning"]' ]; then
			err "run-returning: the held run's replacement wrote $(jq -sc 'map(.cause)' "$OUT/$d/steps/$STEP/run-replaced.jsonl"), not one run_replaced of cause returning: $d/steps/$STEP/run-replaced.jsonl"
		fi
		ctl "$d/steps/$STEP/release.http" POST "${CTL[m0a]}" "/test/holds/$hid/release"
		mark=$(count_events rel-a frame)
		say rel-a send 1 after-returning
		frames_at_least rel-a $((mark + 1)) 30
	fi
	rend
	rstep register-at-listener-1
	mark=$(count_events rel-a frame)
	say rel-a send 1 before-move
	frames_at_least rel-a $((mark + 1)) 30
	for n in 0 1 2; do
		cap "$f/connz-subs-server-$n-both-listeners.json" curl -sS -m 30 "http://127.0.0.1:${MON[n]}/connz?subs=1&auth=true&limit=1024"
	done
	say rel-a listener "http://${ADDR[m1a]}"
	say rel-a register resume
	mark=$(count_events rel-a frame)
	say rel-a send 1 after-move
	frames_at_least rel-a $((mark + 1)) 30
	rend
	rstep rolling-restart
	binding_read "$b" 1-one-process-holds machine-1
	start_listener . m1b machine-1 "${LPORT[m1b]}" "$TAGGED_LISTENER" 1 1
	binding_read "$b" 2-two-processes-run machine-1
	scrape "$d/steps/$STEP/m1a-before-sigterm.prom" m1a
	stop_program m1a
	binding_read "$b" 3-after-the-holders-stop machine-1
	say rel-a listener "http://${ADDR[m1b]}"
	say rel-a register resume
	say rel-a send 1 after-restart
	moved_start() { relay_records m1b '.event == "relay_start" and .session_id == "cap-rel-a"' | grep -q .; }
	wait_for 60 moved_start || err "m1b wrote no relay_start of cap-rel-a within 60 s"
	natscli "$b/4-moved-session/consumer-info-s-cap-rel-a.json" consumer info ENVOY_NOTIFICATIONS s-cap-rel-a --json
	binding_read "$b" 4-moved-session machine-1
	rend
	# A forget at a pull's end: the pull's own 30-second expiry renews it and forgets nothing, so the
	# step ends the pull with its connection while the relay holds a frame answered received; the
	# relay forgets that frame (pull_end) once its restart starts a new pull.
	rstep pull-end
	say rel-a answers received
	mark=$(count_events rel-a frame)
	say rel-a send 1 pull-end
	frames_at_least rel-a $((mark + 1)) 30
	kick "$d/steps/$STEP" m1b
	pull_end_forget() { relay_records m1b '.event == "forget" and .cause == "pull_end" and .session_id == "cap-rel-a"' | grep -q .; }
	wait_for 60 pull_end_forget || err "m1b wrote no forget of cause pull_end for cap-rel-a within 60 s of its connection's kick"
	rend
	rstep sigterm
	scrape "$d/steps/$STEP/m1b-before-sigterm.prom" m1b
	stop_program m1b
	rend
	session_end rel-a
	cp "$OUT/$d/sessions/rel-a.jsonl" "$OUT/$f/rel-a-transcript.jsonl"
	record "$f/rel-a-transcript.jsonl" "$(stamp)" "$(stamp)" 0 "cp $d/sessions/rel-a.jsonl"

	# A second session stops cleanly at listener-0: its registration's delete deletes its consumer.
	rstep clean-stop
	session_start "$d" rel-b cap-rel-b m0a
	say rel-b register
	say rel-b send 1 clean-stop
	frames_at_least rel-b 1 30
	say rel-b stop
	sleep 3
	rend
	session_end rel-b
	# binding_lost, made while the process runs and relays one session. Only the self-health
	# monitor's probe clears a held binding (setOwned(false) where the durable is gone or unbound),
	# and a stop cancels that monitor before the relay loop's own stopAll, which names
	# listener_stopping, so no stop orders it (the tries below keep trying). Here a hold of
	# listener-before-health-check catches the monitor's next probe, the harness's admin deletes
	# the machine's binding durable, and the release lets the probe find it gone: the relay loop
	# ends the relay with cause binding_lost, and the monitor's rebuild binds again (branch same)
	# and starts the relay again (cause binding).
	rstep binding-lost
	start_listener "$d" m6a machine-6 "${LPORT[m6a]}" "$TAGGED_LISTENER" 1 1
	session_start "$d" rel-d cap-rel-d m6a
	say rel-d register
	mark=$(count_events rel-d frame)
	say rel-d send 1 before-loss
	frames_at_least rel-d $((mark + 1)) 30
	natscli "$d/steps/$STEP/consumer-info-listener-machine-6-before.json" consumer info ENVOY_NOTIFICATIONS listener-machine-6 --json
	ctl "$d/steps/$STEP/arm-health-check.http" POST "${CTL[m6a]}" /test/holds '{"barrier":"listener-before-health-check"}'
	hid=$(body_of "$d/steps/$STEP/arm-health-check.http" | jq -r '.id // empty')
	health_held() {
		curl -sS -m 5 "http://${CTL[m6a]}/test/holds" 2>/dev/null | jq -e --arg id "$hid" '.holds[] | select(.id == $id) | .reached | length > 0' >/dev/null
	}
	wait_for 90 health_held || err "m6a's self-health probe did not reach listener-before-health-check within 90 s"
	ctl "$d/steps/$STEP/health-check-held.http" GET "${CTL[m6a]}" /test/holds
	stream_read "$d/steps/$STEP/stream-before-delete.wire"
	natscli "$d/steps/$STEP/consumer-rm-listener-machine-6.txt" consumer rm ENVOY_NOTIFICATIONS listener-machine-6 -f
	ctl "$d/steps/$STEP/release-health-check.http" POST "${CTL[m6a]}" "/test/holds/$hid/release"
	lost_end() { relay_records m6a '.event == "relay_end" and .cause == "binding_lost"' | grep -q .; }
	if wait_for 60 lost_end; then
		lost=1
	else
		err "m6a wrote no relay_end of cause binding_lost within 60 s of its binding durable's delete"
	fi
	stream_read "$d/steps/$STEP/stream-after-loss.wire"
	rebound() { relay_records m6a '.event == "bind" and .branch == "same"' | grep -q .; }
	wait_for 90 rebound || err "m6a did not bind again (branch same) within 90 s of the loss"
	natscli "$d/steps/$STEP/consumer-info-listener-machine-6-after.json" consumer info ENVOY_NOTIFICATIONS listener-machine-6 --json
	mark=$(count_events rel-d frame)
	say rel-d send 1 after-rebind
	frames_at_least rel-d $((mark + 1)) 60
	rend
	session_end rel-d
	scrape "$d/steps/$STEP/m6a-before-sigterm.prom" m6a
	stop_program m6a

	# Stop tries on machine-1, each a new process with one session relayed, kept for each stop's
	# relay ends; a stop's binding_lost, where the drain clears the binding first, ends them.
	session_start "$d" rel-c cap-rel-c m0a
	for try in $(seq 0 19); do
		inst=m1${TRY_LETTERS:try:1}
		rstep "stop-try-$try-$inst"
		start_listener "$d/stop-tries" "$inst" machine-1 "${LPORT[$inst]}" "$TAGGED_LISTENER" 1 1 || { rend; continue; }
		say rel-c listener "http://${ADDR[$inst]}"
		say rel-c register resume
		say rel-c send 1 "try-$try"
		tried_start() { relay_records "$inst" '.event == "relay_start" and .session_id == "cap-rel-c"' | grep -q .; }
		wait_for 60 tried_start || err "$inst wrote no relay_start of cap-rel-c within 60 s"
		scrape "$d/steps/$STEP/$inst-before-sigterm.prom" "$inst"
		stop_program "$inst"
		rend
		if relay_records "$inst" '.event == "relay_end" and .cause == "binding_lost"' | grep -q .; then
			found=1
			break
		fi
	done
	[ "$found" = 1 ] || [ "$lost" = 1 ] || err "no step wrote a relay_end of cause binding_lost: neither the binding-loss step nor a stop try"
	session_end rel-c
	jq -n --argjson found "$found" --argjson lost "$lost" --arg last "${inst:-}" \
		'{binding_lost_at_a_stop: ($found == 1), binding_lost_at_the_durables_delete: ($lost == 1), last_try: $last}' >"$OUT/$d/stop-tries/result.json"
	record "$d/stop-tries/result.json" "$(stamp)" "$(stamp)" 0 "the stop tries' end"
	for cid in cap-rel-a cap-rel-b cap-rel-c cap-rel-d; do
		for inst in m0a m1a m1b m2a m6a; do
			CAP_NOTE="the lines of $inst's whole log naming $cid" cap "$d/grep/$inst-$cid.txt" bash -c 'cat "$1" "$2" | grep -F "$3"' \
				_ "$OUT/${PDIR[$inst]}/stdout" "$OUT/${PDIR[$inst]}/stderr" "$cid"
		done
	done
}

# binding_read <dir> <tag> <machine>: the machine's binding durable's info and the stream's
# consumers, every server's /connz?subs=1 pages and /varz, between two host clock readings.
binding_read() {
	local dir=$1/$2 machine=$3 n
	cap "$dir/clock-before.txt" date -u +%FT%T.%NZ
	natscli "$dir/consumer-info-listener-$machine.json" consumer info ENVOY_NOTIFICATIONS "listener-$machine" --json
	natscli "$dir/consumer-names.txt" consumer ls ENVOY_NOTIFICATIONS --names
	for n in 0 1 2; do
		connz_pages "$dir" "$n"
		cap "$dir/varz-server-$n.json" curl -sS -m 30 "http://127.0.0.1:${MON[n]}/varz"
	done
	cap "$dir/clock-after.txt" date -u +%FT%T.%NZ
}

# relay-acks/: each answer case on a session of its own on listener-0, the acknowledgement and
# pull-delivery copies on the ack subjects and listener-0's inbox prefix, and listener-0's /metrics
# after each case.
head_relay_acks() {
	local d=relay-acks
	bg_start "$d/relay-acks.wire" python3 -u "$SPIKE/observe.py" "${PORT[0]}" capture-observer '$JS.ACK.ENVOY_NOTIFICATIONS.>,_INBOX.m0a.>' 1200
	sleep 2
	ack_case() {
		local name=$1 id=$2 count=$3
		shift 3
		session_start "$d" "$name" "$id" m0a
		say "$name" "$@"
		say "$name" register
		say "$name" send "$count" "$name"
	}
	ack_end() {
		say "$1" stop
		sleep 2
		session_end "$1"
		scrape "$d/metrics-after-$1.prom" m0a
	}
	ack_case a-done cap-ack-done 1 answers 'done'
	frames_at_least a-done 1 30
	sleep 2
	ack_end a-done
	ack_case a-received cap-ack-received 1 answers received
	frames_at_least a-received 1 30
	sleep 2
	ack_end a-received
	ack_case a-nak cap-ack-nak 1 answers nak
	frames_at_least a-nak 1 30
	sleep 2
	ack_end a-nak
	ack_case a-received-nak cap-ack-received-nak 1 answers received
	frames_at_least a-received-nak 1 30
	say a-received-nak reply 1 nak
	sleep 2
	ack_end a-received-nak
	# A receipt, then the pull's end forgets the frame: the pull's own 30-second expiry renews it,
	# so the listener's session-consumer connection is closed under it (kick), and the relay forgets
	# the frame (pull_end) once its restart starts a new pull.
	ack_case a-received-pull-end cap-ack-received-pull-end 1 answers received
	frames_at_least a-received-pull-end 1 30
	kick "$d/kick-a-received-pull-end" m0a
	sleep 10
	ack_end a-received-pull-end
	# A frame held unwritten (progress, no receipt), forgotten at the pull's end the same way, then
	# answered done on its first frame's reply subject.
	ack_case a-progress-pull-end-done cap-ack-progress-pull-end-done 1 answers progress
	frames_at_least a-progress-pull-end-done 1 30
	kick "$d/kick-a-progress-pull-end-done" m0a
	sleep 10
	say a-progress-pull-end-done reply 1 'done'
	sleep 2
	ack_end a-progress-pull-end-done
	# Ten receipts and one frame left unanswered: the receipt pause forgets all eleven, the next
	# pass sends them again in the same relay, and the session's default answer, done, takes each.
	ack_case a-eleven cap-ack-eleven 11 answers received received received received received received received received received received none
	frames_at_least a-eleven 22 60
	sleep 3
	ack_end a-eleven
	bg_stop "$d/relay-acks.wire" "ended with SIGTERM after the last case's scrape"
	CAP_NOTE="listener-0's relay log records of the relay-acks sessions" cap "$d/listener-0-relay-records.jsonl" \
		bash -c 'cat "$1" "$2" | jq -Rc "fromjson? | objects | select(.msg == \"session relay record\") | select((.session_id // \"\") | startswith(\"cap-ack-\"))"' \
		_ "$OUT/processes/m0a/stdout" "$OUT/processes/m0a/stderr"
}

# role-send/: role sends of each caller class the capture can make, and the listeners' role-send
# caller lines (censusSeries.roleRequest): shared_token from the shared bearer at listener-0, and
# session from a broker token with its DPoP proof at r0a, a listener that takes broker tokens from
# side A's broker stand-in (capture-rig broker). Four classes no harness run makes, each for its
# reason:
#   daemon    needs a broker token of a Legion daemon's own session (legion-daemon:<project>,
#             scope legion-status); the stand-in's daemon identity, built from the one captured
#             introspection answer, is refused not_a_session by the listener's broker-token
#             verifier, so its send is kept as that 401 and r0a's refusal line, and no harness run
#             holds a real daemon's token.
#   service   needs an identity token that an OIDC issuer the listener trusts proves
#             (ENVOY_OIDC_ISSUER, ENVOY_OIDC_AUDIENCE); no harness run serves such an issuer.
#   dispatch  needs that same proof of the principal ENVOY_DISPATCH_PRINCIPAL names; the harness's
#             Dispatch presents the shared bearer (ENVOY_TOKEN), so its role sends are shared_token.
#   other     is a request the open /v1 admits with no credential it knows (credential none or
#             none_broker_token), which only a listener with no shared token and no broker serves;
#             every harness listener runs with ENVOY_API_TOKEN.
head_role_send() {
	local d=role-send bfd
	session_start "$d" holder cap-role-holder m0a
	say holder register
	post "$d/role-set.http" "http://${ADDR[m0a]}/v1/roles/set" '{"session_id":"cap-role-holder","role":"capture-role","client_instance_id":"cap-role-holder-instance"}'
	post "$d/publish-role-1.http" "http://${ADDR[m0a]}/v1/messages/publish" \
		'{"topic":"notifications.role.capture-role","source_session":"cap-role-sender","message":"capture role send 1"}'
	post "$d/publish-role-2.http" "http://${ADDR[m0a]}/v1/messages/publish" \
		'{"topic":"notifications.role.capture-role","source_session":"cap-role-sender","message":"capture role send 2"}'
	post "$d/send-role-marked.http" "http://${ADDR[m0a]}/v1/messages/send" \
		'{"target_session":"cap-role-holder","role":"capture-role","source_session":"cap-role-sender","message":"capture role-marked send"}'
	post "$d/publish-role-unclaimed.http" "http://${ADDR[m0a]}/v1/messages/publish" \
		'{"topic":"notifications.role.capture-role-unclaimed","source_session":"cap-role-sender","message":"capture unclaimed role send"}'
	# The broker classes, at r0a, to the same claimed role.
	mkfifo "$WORK/fifo-broker"
	BG_START[$d/broker.jsonl]=$(stamp)
	BG_CMD[$d/broker.jsonl]=$(quote "$BIN/capture-rig" broker -bearer-file "$WORK/token" -template "$here/testdata/introspection-active.json" -project CAPTURE)
	"$BIN/capture-rig" broker -bearer-file "$WORK/token" -template "$here/testdata/introspection-active.json" -project CAPTURE \
		<"$WORK/fifo-broker" >"$OUT/$d/broker.jsonl" 2>"$OUT/$d/broker.jsonl.stderr" &
	BG_PID[$d/broker.jsonl]=$!
	exec {bfd}>"$WORK/fifo-broker"
	broker_url() { jq -r 'select(.event == "listening") | .url' "$OUT/$d/broker.jsonl" 2>/dev/null | head -n1; }
	broker_listening() { [ -n "$(broker_url)" ]; }
	broker_sent() { [ "$(grep -c '"event":"command"' "$OUT/$d/broker.jsonl" 2>/dev/null)" -ge 2 ]; }
	if wait_for 30 broker_listening; then
		start_listener "$d" r0a role-0 "${LPORT[r0a]}" "$TAGGED_LISTENER" 1 1 ENVOY_AGENT_SECRETS_URL="$(broker_url)" \
			ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="$WORK/token" ENVOY_PUBLIC_URL="http://127.0.0.1:${LPORT[r0a]}"
		printf 'publish http://127.0.0.1:%s session capture-role\n' "${LPORT[r0a]}" >&"$bfd"
		printf 'publish http://127.0.0.1:%s daemon capture-role\n' "${LPORT[r0a]}" >&"$bfd"
		wait_for 60 broker_sent || err "the broker stand-in's role sends had no answers within 60 s"
	else
		err "the broker stand-in named no address within 30 s"
	fi
	printf 'quit\n' >&"$bfd"
	exec {bfd}>&-
	bg_wait "$d/broker.jsonl"
	rm -f "$WORK/fifo-broker"
	sleep 3
	session_end holder
	running r0a && stop_program r0a
	CAP_NOTE="the role-send caller lines of listener-0's and r0a's whole logs, which processes/m0a and role-send/processes/r0a keep" \
		cap listener-role-send.txt bash -c 'cat "$@" | grep -F "\"msg\":\"listener role send caller\""' _ \
		"$OUT/processes/m0a/stdout" "$OUT/processes/m0a/stderr" "$OUT/$d/processes/r0a/stdout" "$OUT/$d/processes/r0a/stderr"
	cp "$OUT/listener-role-send.txt" "$OUT/$d/listener-role-send.txt"
	record "$d/listener-role-send.txt" "$(stamp)" "$(stamp)" 0 "cp listener-role-send.txt"
}

# recipient-row-observed/: the tagged read-only report of a registered session's row, on the
# listener it registered with and on another tagged listener, with no subject and with its agent
# subject.
head_recipient_rows() {
	local d=recipient-row-observed i
	session_start "$d" row cap-row m0a
	say row register
	sleep 2
	for i in m0a c0a; do
		ctl "$d/$i-no-subject.http" GET "${CTL[$i]}" '/test/recipient-row-observed?session_id=cap-row'
		ctl "$d/$i-agent-subject.http" GET "${CTL[$i]}" '/test/recipient-row-observed?session_id=cap-row&subject=notifications.agent.cap-row'
		ctl "$d/$i-team-subject.http" GET "${CTL[$i]}" '/test/recipient-row-observed?session_id=cap-row&subject=notifications.team.capture'
		ctl "$d/$i-unknown-session.http" GET "${CTL[$i]}" '/test/recipient-row-observed?session_id=cap-never-registered'
	done
	session_end row
}

# binding-read-settled/ and metric-clock/: c0a's binding read events with its durable, the probe's
# return, the reads after the durable is deleted, and the metric-freshness clock.
head_binding_settled() {
	local d=binding-read-settled m=metric-clock
	ctl "$d/events-start.http" GET "${CTL[c0a]}" '/test/events?after=0'
	ctl "$d/binding-probe-1.http" POST "${CTL[c0a]}" /test/binding-probe
	sleep 3
	ctl "$d/events-after-probe-1.http" GET "${CTL[c0a]}" '/test/events?after=0'
	natscli "$d/consumer-info-listener-ctl-0-before.json" consumer info ENVOY_NOTIFICATIONS listener-ctl-0 --json
	natscli "$d/consumer-rm-listener-ctl-0.txt" consumer rm ENVOY_NOTIFICATIONS listener-ctl-0 -f
	ctl "$d/binding-probe-2.http" POST "${CTL[c0a]}" /test/binding-probe
	sleep 10
	ctl "$d/events-after-probe-2.http" GET "${CTL[c0a]}" '/test/events?after=0'
	natscli "$d/consumer-info-listener-ctl-0-after.json" consumer info ENVOY_NOTIFICATIONS listener-ctl-0 --json
	scrape "$d/metrics.prom" c0a
	ctl "$m/get-1.http" GET "${CTL[c0a]}" /test/metric-clock
	ctl "$m/advance-30s.http" POST "${CTL[c0a]}" /test/metric-clock '{"advance":"30s"}'
	ctl "$m/get-2.http" GET "${CTL[c0a]}" /test/metric-clock
	scrape "$m/metrics-after-advance.prom" c0a
	ctl "$m/advance-negative.http" POST "${CTL[c0a]}" /test/metric-clock '{"advance":"-1s"}'
	ctl "$m/clock.http" GET "${CTL[c0a]}" /test/clock
}

# probe-control/: the probe's observation build against listener-0, each control's answer beside
# the JSON lines it caused, and the normal build's refusal of ENVOY_PROBE_CONTROL_ADDR.
head_probe_control() {
	local d=probe-control n=0 at
	local settings=(ENVOY_PROBE_LISTENER_URL="http://${ADDR[m0a]}" NATS_URLS="$(nats_urls session-cap-probe)"
		ENVOY_PROBE_SESSION_ID=cap-probe ENVOY_PROBE_SENDER_ID=cap-probe-sender ENVOY_PROBE_ROLE=capture-probe-role
		ENVOY_PROBE_INTERVAL=15s ENVOY_PROBE_RECEIPT_BOUND=60s ENVOY_PROBE_METRICS_ADDR=127.0.0.1:0
		ENVOY_PROBE_TOKEN_FILE="$WORK/token")
	start_program "$d" probe-obs envoy-probe "$TAGGED_PROBE" "${settings[@]}" ENVOY_PROBE_CONTROL_ADDR=127.0.0.1:0
	probe_line() { jq -Rr "fromjson? | objects | select($1) | $2" "$OUT/$d/processes/probe-obs/stdout" 2>/dev/null | head -n1; }
	probe_listening() { [ -n "$(probe_line '.event == "listening" and .server == "control"' .addr)" ]; }
	probe_ready() { [ -n "$(probe_line '.event == "ready"' .session)" ]; }
	wait_for 60 probe_listening || { err "the probe's observation build named no control address in 60 s"; return 1; }
	wait_for 120 probe_ready || err "the probe's observation build wrote no ready line in 120 s"
	CTL[probe-obs]=$(probe_line '.event == "listening" and .server == "control"' .addr)
	ADDR[probe-obs]=$(probe_line '.event == "listening" and .server == "metrics"' .addr)
	pctl() {
		local name=$1 method=$2 route=$3 body=${4:-} before
		n=$((n + 1))
		before=$(stat -c %s "$OUT/$d/processes/probe-obs/stdout")
		if [ -n "$body" ]; then
			ctl "$d/$(printf %02d "$n")-$name.http" "$method" "${CTL[probe-obs]}" "$route" "$body"
		else
			ctl "$d/$(printf %02d "$n")-$name.http" "$method" "${CTL[probe-obs]}" "$route"
		fi
		sleep "${PROBE_SETTLE:-1}"
		CAP_NOTE="the probe's stdout lines from byte $before, written while and after this control ran" \
			cap "$d/$(printf %02d "$n")-$name.lines" tail -c "+$((before + 1))" "$OUT/$d/processes/probe-obs/stdout"
	}
	pctl clock-get GET /test/clock
	pctl clock-advance-15s POST /test/clock '{"advance":"15s"}'
	pctl sends-pause POST /test/sends '{"paused":true}'
	pctl clock-advance-15s-paused POST /test/clock '{"advance":"15s"}'
	pctl sends-resume POST /test/sends '{"paused":false}'
	pctl holds-direct POST /test/holds '{"paths":["direct"]}'
	PROBE_SETTLE=3 pctl clock-advance-15s-held-direct POST /test/clock '{"advance":"15s"}'
	pctl holds-release-direct POST /test/holds/release '{"paths":["direct"]}'
	pctl holds-both POST /test/holds '{"paths":["direct","role"]}'
	PROBE_SETTLE=3 pctl clock-advance-15s-held-both POST /test/clock '{"advance":"15s"}'
	pctl holds-release-both POST /test/holds/release '{"paths":["direct","role"]}'
	pctl holds-next-direct POST /test/holds/next '{"path":"direct","age":"58s"}'
	PROBE_SETTLE=3 pctl clock-advance-15s-next POST /test/clock '{"advance":"15s"}'
	pctl clock-get-armed GET /test/clock
	at=$(body_of "$d/$(printf %02d "$n")-clock-get-armed.http" | jq -r '.now // empty')
	PROBE_SETTLE=3 pctl clock-advance-45s-to-age POST /test/clock '{"advance":"45s"}'
	pctl role-release POST /test/role '{"claim":false}'
	PROBE_SETTLE=3 pctl clock-advance-15s-released POST /test/clock '{"advance":"15s"}'
	pctl role-claim POST /test/role '{"claim":true}'
	PROBE_SETTLE=3 pctl clock-advance-15s-claimed POST /test/clock '{"advance":"15s"}'
	pctl clock-set-forward POST /test/clock "$(jq -nc --arg at "${at:-}" 'if $at == "" then {advance: "1s"} else {set: (($at | sub("\\.[0-9]+Z$"; "Z") | fromdate) + 120 | todate)} end')"
	pctl clock-advance-bad POST /test/clock '{"advance":"-1s"}'
	if [ -n "${ADDR[probe-obs]}" ]; then
		cap "$d/probe-obs-metrics.prom" curl -sS -m 30 "http://${ADDR[probe-obs]}/metrics"
		cap metrics/end/probe-obs.prom curl -sS -m 30 "http://${ADDR[probe-obs]}/metrics"
	fi
	stop_program probe-obs

	# The normal build, started with the observation build's setting.
	start_program "$d" probe-normal envoy-probe "$NORMAL_PROBE" "${settings[@]}" ENVOY_PROBE_CONTROL_ADDR=127.0.0.1:0
	exited() { ! running probe-normal; }
	if wait_for 30 exited; then
		exited_program probe-normal
	else
		err "the probe's normal build with ENVOY_PROBE_CONTROL_ADDR still ran after 30 s"
		stop_program probe-normal
	fi
}

# binding-never-relayed/: the plant's state table on machine-3 (old holder m3a, replacement m3b)
# with machine-5's m5a the third earlier replica, then the same registration timing without arming
# on machine-4 (m4a, m4b).
head_never_relayed() {
	local d=binding-never-relayed p planted=() ids rep_start inst sid
	start_listener "$d" m3a machine-3 "${LPORT[m3a]}" "$TAGGED_LISTENER" 1 1 || return 1
	start_listener "$d" m5a machine-5 "${LPORT[m5a]}" "$TAGGED_LISTENER" 1 1 || return 1
	# Every earlier process has an ordinary relayed session (U1).
	session_start "$d" ref3 cap-ref-3 m3a
	say ref3 register
	say ref3 send 1 ref3-before
	session_start "$d" ref5 cap-ref-5 m5a
	say ref5 register
	say ref5 send 1 ref5-before
	frames_at_least ref3 1 30
	frames_at_least ref5 1 30
	binding_read "$d/binding-reads" u1-before-the-replacement machine-3
	# U1: fresh planted ids, minted now.
	for p in 1 2 3; do
		planted+=("cap-planted-$(od -An -N6 -tx1 /dev/urandom | tr -d ' \n')")
	done
	ids=$(printf '%s\n' "${planted[@]}" | jq -Rsc 'split("\n") | map(select(length > 0))')
	cap "$d/u1-planted.json" jq -n --argjson ids "$ids" '{planted: $ids, earlier: ["m3a", "m5a"], replacement: "m3b"}'
	# U2: arm every live earlier process for the exact planted set.
	for inst in m3a m5a; do
		ctl "$d/u2-arm-$inst.http" POST "${CTL[$inst]}" /test/gates/relay-before-first-start "$(jq -nc --argjson ids "$ids" '{session_ids: $ids}')"
		[ "$(status_of "$d/u2-arm-$inst.http")" = 201 ] || err "U2: the arm of $inst answered $(status_of "$d/u2-arm-$inst.http")"
	done
	# U3: the unarmed replacement; the planted ids register only there while m3a holds the binding.
	rep_start=$SECONDS
	start_listener "$d" m3b machine-3 "${LPORT[m3b]}" "$TAGGED_LISTENER" 1 1 || return 1
	ctl "$d/u3-replacement-gate.http" GET "${CTL[m3b]}" /test/gates/relay-before-first-start
	for sid in "${planted[@]}"; do
		register_raw "$d/u3-register-$sid.http" m3b "$sid" "$sid-epoch"
	done
	engaged() {
		curl -sS -m 5 "http://${CTL[m3a]}/test/gates/relay-before-first-start" 2>/dev/null |
			jq -e --argjson ids "$ids" '[.holds[] | select(.engaged) | .session_id] as $e | all($ids[]; . as $i | $e | index($i))' >/dev/null
	}
	local k=0
	until engaged; do
		k=$((k + 1))
		ctl "$d/u3-report-m3a-poll-$k.http" GET "${CTL[m3a]}" /test/gates/relay-before-first-start
		[ $((SECONDS - rep_start)) -lt 45 ] || { err "U7: the old holder's engaged reports did not all exist within 45 s of the replacement's start"; break; }
		sleep 1
	done
	ctl "$d/u3-report-m3a.http" GET "${CTL[m3a]}" /test/gates/relay-before-first-start
	ctl "$d/u3-report-m5a.http" GET "${CTL[m5a]}" /test/gates/relay-before-first-start
	# U4: registry reads at the old holder.
	for sid in "${planted[@]}"; do
		get "$d/u4-registry-$sid.http" "http://${ADDR[m3a]}/v1/registry/$sid"
	done
	# U5: a planted session's heartbeat and a new epoch, at the replacement.
	register_raw "$d/u5-heartbeat-${planted[0]}.http" m3b "${planted[0]}" "${planted[0]}-epoch"
	register_raw "$d/u5-new-epoch-${planted[0]}.http" m3b "${planted[0]}" "${planted[0]}-epoch-2"
	# U6: the reference session on the old holder works while the holds are active.
	say ref3 send 1 ref3-during-holds
	frames_at_least ref3 2 30
	# U7: setup progress before the old holder's SIGTERM.
	ctl "$d/u7-report-m3a.http" GET "${CTL[m3a]}" /test/gates/relay-before-first-start
	ctl "$d/u7-events-m3a.http" GET "${CTL[m3a]}" '/test/events?after=0'
	binding_read "$d/binding-reads" u7-before-the-old-holders-sigterm machine-3
	cap "$d/u7-setup-seconds.txt" echo "$((SECONDS - rep_start))"
	# U17: the kill fence, then the old holder's SIGTERM (U8).
	scrape "$d/u17-m3a-before-sigterm.prom" m3a
	stop_program m3a
	# The replacement binds and starts the planted relays.
	planted_starts() {
		local s
		for s in "${planted[@]}"; do
			relay_records m3b ".event == \"relay_start\" and .session_id == \"$s\"" | grep -q . || return 1
		done
	}
	wait_for 90 planted_starts || err "U11: m3b did not start every planted relay within 90 s"
	for sid in "${planted[@]}"; do
		natscli "$d/u11-consumer-info-s-$sid.json" consumer info ENVOY_NOTIFICATIONS "s-$sid" --json
	done
	binding_read "$d/binding-reads" u11-after-the-replacements-bind machine-3
	# U13: the old holder has exited and the third earlier replica still runs.
	ctl "$d/u13-report-m5a.http" GET "${CTL[m5a]}" /test/gates/relay-before-first-start
	say ref5 send 1 ref5-after-old-exit
	frames_at_least ref5 2 30
	ctl "$d/u13-events-m5a.http" GET "${CTL[m5a]}" '/test/events?after=0'
	# The final cut, then the discard and the orderly SIGTERM of every remaining listener with the
	# holds still denying (U13, U14, U8).
	scrape "$d/u13-m5a-final-cut.prom" m5a
	scrape "$d/u13-m3b-final-cut.prom" m3b
	ctl "$d/u8-discard-m5a.http" POST "${CTL[m5a]}" /test/gates/relay-before-first-start/discard
	ctl "$d/u8-report-m5a-after-discard.http" GET "${CTL[m5a]}" /test/gates/relay-before-first-start
	session_end ref3
	session_end ref5
	stop_program m5a
	stop_program m3b
	CAP_NOTE="m5a's gate audit line from its whole log" cap "$d/u8-m5a-gate-discarded.txt" bash -c 'cat "$1" "$2" | grep -F "\"msg\":\"observation gate discarded\""' \
		_ "$OUT/$d/processes/m5a/stdout" "$OUT/$d/processes/m5a/stderr"
	CAP_NOTE="m3a's gate audit line from its whole log" cap "$d/u8-m3a-gate-discarded.txt" bash -c 'cat "$1" "$2" | grep -F "\"msg\":\"observation gate discarded\""' \
		_ "$OUT/$d/processes/m3a/stdout" "$OUT/$d/processes/m3a/stderr"

	# The same registration timing without arming once: the old holder's empty relays.
	local fresh=()
	start_listener "$d/unarmed" m4a machine-4 "${LPORT[m4a]}" "$TAGGED_LISTENER" 1 1 || return 1
	session_start "$d/unarmed" ref4 cap-ref-4 m4a
	say ref4 register
	say ref4 send 1 ref4-before
	frames_at_least ref4 1 30
	for p in 1 2 3; do
		fresh+=("cap-unarmed-$(od -An -N6 -tx1 /dev/urandom | tr -d ' \n')")
	done
	cap "$d/unarmed/fresh.json" jq -n '{fresh: $ARGS.positional, old: "m4a", replacement: "m4b", armed: false}' --args "${fresh[@]}"
	start_listener "$d/unarmed" m4b machine-4 "${LPORT[m4b]}" "$TAGGED_LISTENER" 1 1 || return 1
	for sid in "${fresh[@]}"; do
		register_raw "$d/unarmed/register-$sid.http" m4b "$sid" "$sid-epoch"
	done
	old_starts() {
		local s
		for s in "${fresh[@]}"; do
			relay_records m4a ".event == \"relay_start\" and .session_id == \"$s\"" | grep -q . || return 1
		done
	}
	wait_for 45 old_starts || err "unarmed: m4a did not start the fresh sessions' relays within 45 s"
	ctl "$d/unarmed/report-m4a.http" GET "${CTL[m4a]}" /test/gates/relay-before-first-start
	scrape "$d/unarmed/m4a-before-sigterm.prom" m4a
	session_end ref4
	stop_program m4a
	sleep 5
	stop_program m4b
}

# The final cut: every remaining program's /metrics, then the orderly SIGTERM of each; each
# server's /connz with auth=true; the servers stop and their logs are complete.
head_final_cut() {
	local inst n
	for inst in "${PROCS[@]}"; do
		running "$inst" || continue
		[ -n "${ADDR[$inst]:-}" ] && scrape "metrics/end/$inst.prom" "$inst"
	done
	for n in 0 1 2; do
		cap "servers/connz-final-server-$n.json" curl -sS -m 30 "http://127.0.0.1:${MON[n]}/connz?subs=1&auth=true&state=all&limit=1024"
	done
	for inst in "${PROCS[@]}"; do
		running "$inst" && stop_program "$inst"
	done
	api_maps api
}

# ---- the baseline case ----

baseline_case() {
	local d commit listener dispatch_bin sid=cap-base-a
	record_env
	build_tools
	commit=$(printf '%s' "${RUN_FILE_B64:-}" | base64 -d 2>/dev/null | yq -r '.builds[] | select(.program == "listener") | .commit' 2>/dev/null)
	cap env/baseline-commit.txt echo "$commit"
	listener=$(driver_build listener)
	dispatch_bin=$(driver_build dispatch)
	# The probe at the baseline commit: absent where the commit has no cmd/envoy-probe.
	if [ -n "$commit" ] && git -C "$SRC" cat-file -e "$commit:packages/envoy/cmd/envoy-probe/main.go" 2>/dev/null; then
		cap probe/present.txt git -C "$SRC" ls-tree "$commit" packages/envoy/cmd/envoy-probe
	else
		CAP_NOTE="the baseline commit holds no cmd/envoy-probe: the probe is absent, and no probe capture runs" \
			cap probe/absent.txt git -C "$SRC" ls-tree "${commit:-HEAD}" packages/envoy/cmd/envoy-probe
	fi
	cap probe/cmd-listing.txt git -C "$SRC" ls-tree --name-only "${commit:-HEAD}" packages/envoy/cmd/

	SPEC_OPEN=(capture-baseline-listener capture-baseline-dispatch)
	SPEC_SESSIONS=("$sid" cap-base-holder)
	cluster_start || return 1
	# A build before the delivery change takes no relay log setting; an instance id or inbox prefix
	# it does not read leaves it as it is, and the open users admit any prefix.
	start_program . bl0a listener "$listener" ENVOY_MACHINE_ID=machine-0 ENVOY_INSTANCE_ID=bl0a ENVOY_INBOX_PREFIX=_INBOX.bl0a \
		NATS_URLS="$(nats_urls capture-baseline-listener)" ENVOY_NATS_REPLICAS=3 ENVOY_API_TOKEN="$TOKEN" \
		ENVOY_LISTEN_HOST=127.0.0.1 PORT=18402 ENVOY_PROFILE_PORT=0
	ADDR[bl0a]=127.0.0.1:18402
	base_ready() {
		running bl0a || return 1
		local code
		code=$(curl -sS -m 5 -o /dev/null -w '%{http_code}' -H @"$AUTH" "http://${ADDR[bl0a]}/healthz" 2>/dev/null)
		[ "$code" = 200 ]
	}
	wait_for 120 base_ready || err "the baseline listener did not answer /healthz 200 within 120 s"
	if [ -n "${LEGION_TEST_PG_DSN:-}" ]; then
		start_program . bdispatch dispatch "$dispatch_bin" DATABASE_URL="$LEGION_TEST_PG_DSN" \
			DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_PORT=18411 NATS_URLS="$(nats_urls capture-baseline-dispatch)" DISPATCH_NATS_INBOX_PREFIX=_INBOX.bdispatch \
			ENVOY_NATS_REPLICAS=3 DISPATCH_AGENT_TOKEN="$TOKEN" DISPATCH_IDENTITY=header:X-Dispatch-User \
			DISPATCH_IDENTITY_HEADER_TRUSTED=1 DISPATCH_SIGNING_KEY=capture-signing-key \
			DISPATCH_PROJECT_OWNER_FALLBACK=capture-person@example.invalid ENVOY_URL="http://${ADDR[bl0a]}" ENVOY_TOKEN="$TOKEN"
		ADDR[bdispatch]=127.0.0.1:18411
		bd_ready() { running bdispatch && [ "$(curl -sS -m 5 -o /dev/null -w '%{http_code}' "http://${ADDR[bdispatch]}/healthz" 2>/dev/null)" = 200 ]; }
		wait_for 120 bd_ready || err "the baseline Dispatch did not answer /healthz 200 within 120 s"
	else
		err "LEGION_TEST_PG_DSN is unset: the baseline Dispatch is not started"
	fi
	scrape metrics/bl0a-start.prom bl0a
	[ -n "${ADDR[bdispatch]:-}" ] && scrape metrics/bdispatch-start.prom bdispatch

	# The routes the head capture uses, each asked once: 404 is a route the build does not serve.
	d=routes
	for route in /readyz /healthz /metrics /v1 /v1/sessions "/v1/registry/$sid" /test/holds /test/clock /test/gates/relay-before-first-start; do
		get "$d/GET$(tr '/' '_' <<<"$route").http" "http://${ADDR[bl0a]}$route"
	done

	# Traffic, so the program's counters move as far as they exist: one session, two direct sends,
	# a role claim and role sends.
	session_start metrics base-a "$sid" bl0a
	say base-a register
	say base-a send 2 baseline
	frames_at_least base-a 2 30
	session_start role-send holder cap-base-holder bl0a
	say holder register
	post role-send/role-set.http "http://${ADDR[bl0a]}/v1/roles/set" '{"session_id":"cap-base-holder","role":"capture-role","client_instance_id":"cap-base-holder-instance"}'
	post role-send/publish-role-1.http "http://${ADDR[bl0a]}/v1/messages/publish" \
		'{"topic":"notifications.role.capture-role","source_session":"cap-role-sender","message":"capture role send 1"}'
	sleep 3
	session_end holder
	session_end base-a
	scrape metrics/bl0a-end.prom bl0a
	[ -n "${ADDR[bdispatch]:-}" ] && scrape metrics/bdispatch-end.prom bdispatch
	for inst in "${PROCS[@]}"; do
		running "$inst" && stop_program "$inst"
	done
	CAP_NOTE="the baseline listener's role-send caller lines; exit 1 with no line is the line's absence in the whole log processes/bl0a keeps" \
		cap role-send/listener-role-send.txt bash -c 'cat "$1" "$2" | grep -F "\"msg\":\"listener role send caller\""' _ "$OUT/processes/bl0a/stdout" "$OUT/processes/bl0a/stderr"
	jq -n --arg commit "$commit" '{baseline_commit: $commit, probe: "see probe/", relay_log: "not set: a build before the delivery change"}' >"$OUT/routes/build.json"
	record routes/build.json "$(stamp)" "$(stamp)" 0 "the baseline's build facts"
}

# ---- the contract case ----

# PG_BIN and PG_DIR are the contract case's own Postgres (contract_postgres), which finish stops.
PG_BIN='' PG_DIR=''
# PG_PORT is its port, which only names its socket file: it listens on no TCP address. It is not
# side A's attempt Postgres's 55433, so the J test's templates name a server of their own.
PG_PORT=55434

# contract_postgres starts the contract case's private Postgres and exports its DSN as
# DISPATCH_TEST_DATABASE_URL, which the J test's Dispatch processes use. Side A's attempt
# Postgres (postgres.go) starts with the server's defaults, 100 connections, which the J test
# refuses (testlimits: it needs 183 or more, and from 1023, as every CI lane's server allows,
# PoolBudget gives no budget). So this one is made by initdb under $WORK/postgres, listens on its
# Unix socket only, preloads pg_textsearch, as side A's does, and starts with CI's own settings,
# the line .github/scripts/postgres-service-settings.sh --command prints (max_connections=1030
# among them). pgvector is installed as side A's postgres.go installs it. postgres/ keeps the
# command line, the settings the server reads back and, at the case's end, its whole log.
contract_postgres() {
	local ctl dir settings
	ctl=$(command -v pg_ctl || find /usr/lib/postgresql -path '*/bin/pg_ctl' 2>/dev/null | sort -V | tail -n1)
	if [ ! -x "$ctl" ]; then
		err "pg_ctl is not installed: the contract case has no Postgres of its own"
		return 1
	fi
	dir=$WORK/postgres
	# A Unix socket's path holds at most 107 bytes.
	if [ "${#dir}" -gt 90 ]; then
		dir=$(mktemp -d /tmp/capture-pg.XXXXXX)
	fi
	mkdir -p "$dir"
	cap postgres/initdb.txt "$(dirname "$ctl")/initdb" -D "$dir/data" -U postgres --auth=trust --encoding=UTF8 --locale=C.UTF-8 --no-sync || {
		err "initdb of the contract case's Postgres failed: postgres/initdb.txt"
		return 1
	}
	cap postgres/ci-settings.txt bash "$(git -C "$SRC" rev-parse --show-toplevel)/.github/scripts/postgres-service-settings.sh" --command || {
		err "postgres-service-settings.sh --command failed: postgres/ci-settings.txt"
		return 1
	}
	settings=$(cat "$OUT/postgres/ci-settings.txt")
	PG_BIN=$(dirname "$ctl") PG_DIR=$dir
	cap postgres/pg_ctl-start.txt "$ctl" -D "$dir/data" -l "$dir/server.log" -w -t 120 \
		-o "-k $dir -c listen_addresses= -p $PG_PORT -c shared_preload_libraries=pg_textsearch ${settings#postgres }" start || {
		err "the contract case's Postgres did not start: postgres/pg_ctl-start.txt and postgres/server.log"
		return 1
	}
	cap postgres/vector.txt "$PG_BIN/psql" -h "$dir" -p "$PG_PORT" -U postgres -d postgres -v ON_ERROR_STOP=1 \
		-c 'CREATE EXTENSION IF NOT EXISTS vector' || {
		err "pgvector did not install in the contract case's Postgres: postgres/vector.txt"
		return 1
	}
	cap postgres/settings-read-back.txt "$PG_BIN/psql" -h "$dir" -p "$PG_PORT" -U postgres -d postgres -XA -v ON_ERROR_STOP=1 \
		-c "select name, setting from pg_settings where name in ('max_connections', 'superuser_reserved_connections', 'fsync', 'full_page_writes', 'synchronous_commit', 'max_prepared_transactions', 'pg_textsearch.compress_segments', 'shared_preload_libraries', 'listen_addresses', 'unix_socket_directories', 'port', 'shared_memory_size') order by name" \
		-c 'select version()' -c "select extname, extversion from pg_extension order by extname"
	DISPATCH_TEST_DATABASE_URL="postgres://postgres@localhost:$PG_PORT/postgres?host=$(jq -rn --arg d "$dir" '$d | @uri')&sslmode=disable"
	export DISPATCH_TEST_DATABASE_URL
	printf '%s\n' "$DISPATCH_TEST_DATABASE_URL" >"$OUT/postgres/dsn.txt"
	record postgres/dsn.txt "$(stamp)" "$(stamp)" 0 "the DSN given to the J test as DISPATCH_TEST_DATABASE_URL"
}

# contract_postgres_stop stops the contract case's Postgres and keeps its whole log.
contract_postgres_stop() {
	[ -n "$PG_BIN" ] || return 0
	cap postgres/pg_ctl-stop.txt "$PG_BIN/pg_ctl" -D "$PG_DIR/data" -m fast -w -t 60 stop ||
		err "the contract case's Postgres did not stop: postgres/pg_ctl-stop.txt"
	CAP_NOTE="the contract case's Postgres's whole log, written by pg_ctl -l" cap postgres/server.log cat "$PG_DIR/server.log"
	PG_BIN=
}

contract_case() {
	local pkg
	record_env
	cap provenance/git-head.txt git -C "$SRC" rev-parse HEAD
	cap provenance/nats-server-binary.txt nats-server --version
	cap provenance/nats-server-module.txt bash -c 'cd "$1" && go list -m -json github.com/nats-io/nats-server/v2' _ "$SRC"
	cap provenance/testdata-status-before.txt git -C "$SRC" status --porcelain -- internal/bus/testdata internal/testnats/testdata loadtest/envoyload/testdata
	# go_test <path> <test> <command...>: one go test command in packages/envoy, its whole output
	# kept, and an error unless go test's own line says the named test passed: a -run that matches
	# nothing exits 0 and passes nothing.
	go_test() {
		local rel=$1 test=$2
		shift 2
		cap "$rel" bash -c 'cd "$1" && shift && exec "$@"' _ "$SRC" "$@"
		grep -q -- "^--- PASS: $test " "$OUT/$rel" || err "$test did not pass: $rel"
	}
	# The J test's Dispatch processes run against the case's own Postgres, which finish stops.
	unset DISPATCH_TEST_DATABASE_URL
	contract_postgres
	go_test go-test/jetstream-request-observations.txt TestJetStreamRequestObservationsKeepTheirSourcesAndCuts env ENVOY_API_PROOF_DIR="$OUT" \
		go test -count=1 -v -run '^TestJetStreamRequestObservationsKeepTheirSourcesAndCuts$' ./cmd/dispatch
	[ -s "$OUT/api-proof.jsonl" ] || err "the J1 to J10 test wrote no api-proof.jsonl"
	go_test go-test/api-observation-catalogue.txt TestCaptureAPIObservationCatalogue env ENVOY_API_PROOF_DIR="$OUT" \
		go test -count=1 -v -run '^TestCaptureAPIObservationCatalogue$' ./internal/bus -capture
	[ -s "$OUT/catalogue.json" ] || err "the catalogue capture wrote no catalogue.json"
	go_test go-test/consumer-names-pages.txt TestCaptureConsumerNamesPages go test -count=1 -v -run '^TestCaptureConsumerNamesPages$' ./internal/bus -capture
	go_test go-test/direct-get-responses.txt TestCaptureDirectGetResponses go test -count=1 -v -run '^TestCaptureDirectGetResponses$' ./internal/bus -capture
	go_test go-test/permission-violation-lines.txt TestCaptureThePermissionViolationLines \
		go test -count=1 -v -run '^TestCaptureThePermissionViolationLines$' ./internal/testnats -capture
	go_test go-test/consumer-contract-shapes.txt TestCaptureConsumerContractShapes env ENVOY_CONTRACT_CAPTURE_DIR="$OUT" \
		go test -count=1 -v -timeout 60m -run '^TestCaptureConsumerContractShapes$' ./loadtest/envoyload -capture
	cap provenance/testdata-status-after.txt git -C "$SRC" status --porcelain -- internal/bus/testdata internal/testnats/testdata loadtest/envoyload/testdata
	cap provenance/testdata-diff-stat.txt git -C "$SRC" diff --stat -- internal/bus/testdata internal/testnats/testdata
	# Each testdata file the producer's helpers wrote, copied whole (ls-files names them from
	# packages/envoy).
	while IFS= read -r pkg; do
		[ -n "$pkg" ] || continue
		mkdir -p "$OUT/testdata-written/$(dirname "$pkg")"
		cap "testdata-written/$pkg" cat "$SRC/$pkg"
	done < <(git -C "$SRC" ls-files -m -o --exclude-standard -- internal/bus/testdata internal/testnats/testdata)
	cap provenance.json jq -n --arg head "$(cat "$OUT/provenance/git-head.txt")" --arg binary "$(cat "$OUT/provenance/nats-server-binary.txt")" \
		--slurpfile module "$OUT/provenance/nats-server-module.txt" --arg at "$(stamp)" \
		'{source_head: $head, captured_at: $at,
		  nats_server: {cluster_binary: $binary, compiled_catalogue_module: $module[0].Version,
		    note: "the wire and denial shapes are the cluster binary'"'"'s; the code and status catalogue the bank compiles is the module'"'"'s, kept apart"}}'
}

# ---- the end of every case ----

# FIXTURES are the directories each case archives one by one, as its run file names them.
declare -A FIXTURES=(
	[head]="env tools cluster servers processes listener-control probe-control binding-never-relayed listener-relay-events binding-reads relay-frames relay-acks api metrics role-send recipient-row-observed binding-read-settled metric-clock"
	[baseline]="env tools cluster servers processes metrics routes probe role-send"
	[contract]="env provenance go-test postgres"
)

finish() {
	local rc=$? inst n f status=complete name fd
	set +x
	trap - EXIT
	[ "$rc" = 0 ] || err "the case ended with exit $rc"
	for name in "${!SESS_FD[@]}"; do
		fd=${SESS_FD[$name]}
		{ printf 'quit\n' >&"$fd"; } 2>/dev/null
		exec {fd}>&-
	done
	for f in "${!BG_PID[@]}"; do
		case $f in servers/*) continue ;; esac
		bg_stop "$f" "ended with SIGTERM at the case's end"
	done
	for inst in "${PROCS[@]}"; do
		if running "$inst"; then
			err "$inst still ran at the case's end; it is stopped now"
			stop_program "$inst"
		elif [ -n "${PID[$inst]:-}" ]; then
			exited_program "$inst"
		fi
	done
	for n in "${!SERVER_PID[@]}"; do
		kill -TERM "${SERVER_PID[$n]}" 2>/dev/null
		bg_wait "servers/server-$n.stdout" "nats-server ended with SIGTERM at the case's end; its log is servers/server-$n.log"
		if [ -f "$OUT/servers/server-$n.log" ]; then
			jq -n --argjson entry "$(stream_entry "$OUT/servers/server-$n.log")" '$entry + {server: "nats-\($n)"}' --argjson n "$n" \
				>"$OUT/servers/server-$n.log.manifest.json"
			record "servers/server-$n.log" "$(stamp)" "$(stamp)" 0 "the server's whole log, written by nats-server -l"
		fi
	done
	contract_postgres_stop
	[ -s "$ERRORS" ] && status=failed
	jq -n --arg case "$CASE" --arg status "$status" --arg at "$(stamp)" --rawfile errors "$ERRORS" \
		'{case: $case, status: $status, ended_at: $at, errors: ($errors | split("\n") | map(select(length > 0)))}' >"$OUT/status.json"
	for f in ${FIXTURES[$CASE]}; do
		[ -d "$OUT/$f" ] && tar -C "$OUT" -czf "$RUN/$CASE-$f.tgz" "$f"
	done
	tar -C "$RUN" -czf "$RUN/$CASE.tgz" "$CASE"
	cat "$OUT/commands.stdout"
	cat "$OUT/commands.stderr" >&2
	echo "capture.sh $CASE: $status, $(grep -c . "$ERRORS") errors (errors.txt)"
	[ "$status" = complete ]
	exit $?
}

{
	cat "${BASH_SOURCE[0]}"
	printf '\n# ran as: bash %s\n' "$(quote "${BASH_SOURCE[0]}" "$CASE" "$RUN")"
} >"$OUT/commands.sh"
: >"$OUT/commands.stdout"
: >"$OUT/commands.stderr"
exec {TRACE}>>"$OUT/commands.trace"
BASH_XTRACEFD=$TRACE
PS4='+ $(date -u +%FT%T.%NZ) ${LINENO}: '
trap finish EXIT
trap 'err "the case received a termination signal"; exit 143' TERM INT
set -x
"${CASE}_case" >>"$OUT/commands.stdout" 2>>"$OUT/commands.stderr" || err "the $CASE case ended early with exit $?"
