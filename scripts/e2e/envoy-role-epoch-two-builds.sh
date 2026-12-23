#!/usr/bin/env bash
# The live proof that the holder epoch of a role claim never goes down or repeats while two
# listener builds write one role bucket, as a rolling release runs them.
# Two real `envoy-listener` binaries serve one NATS
# (internal/testnats/cmd/natsd): the one built from the commit `--base-commit` names, a build
# before the holder epoch, and the one built from this checkout. This checkout's fixturebuckets
# (internal/testnats/cmd/fixturebuckets) provisions that NATS with the buckets a listener copies
# before either listener starts, as envoy-infra provisions them before a release.
#
#   bash scripts/e2e/envoy-role-epoch-two-builds.sh --base-commit <rev>
#
# --base-commit is required and names the commit the base build is built from: the merge base
# of the branch with main for a change under review. Its packages/envoy is taken with
# `git archive <rev> packages/envoy` into the run's own directory, as
# packages/pi-envoy/scripts/smoke-role-takeover.sh takes a base listener, so the checkout is
# never touched; the repository must hold that commit (a full clone, not a shallow one). It
# needs go, git, tar, curl and jq, and no Postgres, no Docker and no secret: the listeners' API
# token is one the run mints. Everything the run makes (the base tree, the binaries, the NATS
# store, the logs) is under one `mktemp -d` directory under ${TMPDIR:-/tmp}, removed on exit; a
# failed run prints the last lines of each process's log first.
#
# The base build is one of two kinds, and the run prints which it was given. A base commit that
# carries f3f6e061, the commit after which a role claim's write keeps each field of the record its
# build does not know, gives a base build that writes back the holder_epoch the head bound to a
# claim (the merge base with main); one that does not carry it gives a base build that drops it
# (legion-envoy-v35.111.0). The repository must hold f3f6e061 too, so the run can tell.
#
# Each process serves on a port the kernel chose (docs/testing.md): natsd binds `-p -1` on a
# loopback address it claims for itself (127.0.0.1 off Linux) and the run reads the address and
# port it logs (report_address, lib/rig.sh), and each listener binds PORT=0 on 127.0.0.1 and the
# run reads its "envoy-listener listening" line. Both listeners run with a 30m live window and a
# 1h role claim reap interval, so no reaper frees a claim this proof is still reading.
#
# In each of the two orders of the builds, head then base and base then head, the run drives
# these steps on a role and sessions of that order's own, each step through one named build
# (FIRST is the order's first build, SECOND the other):
#
#   the claim                   POST /v1/roles/set of session one, process one, through FIRST
#   10 registrations            POST /v1/interests/subscribe of that holder, which renews its
#                               claim, through FIRST and SECOND in turn: 5 through each
#   the hand-back               POST /v1/interests/unsubscribe of the role's topic naming no
#                               process, which marks the claim handed back, through SECOND
#   another process's claim     POST /v1/roles/set of session one, process two, through FIRST
#   another session's claim     POST /v1/roles/set of session two, through SECOND
#   the release                 POST /v1/interests/unsubscribe naming session two's process,
#                               which deletes the claim, through SECOND
#   the claim again             POST /v1/roles/set of session two, through FIRST
#
# After each step it reads the claim's last record from the role bucket's stream and
# GET /v1/roles/<role> of both builds until all three name the holder the step left, at the
# record's revision (or, after the release, a delete marker and no holder). The head's answer
# shows the epoch (`holder_epoch`); the base build's cannot, so the epoch the base build read
# and wrote back is read from the raw record: the `<epoch>-` prefix of its `grant_id`, else its
# `holder_epoch` field while `holder_epoch_grant_id` equals `grant_id`, and a delete marker's
# `Envoy-Holder-Epoch` header. The raw reads are a
# small Go program this script writes into its run directory and builds with `go build` from the
# head's module (packages/envoy, the NATS client it already depends on), so no `nats` CLI is
# needed: `rolerecord <url> record <role>` prints the subject's last message, `dump` copies
# every standing record and `restore` puts such a copy back.
#
# It passes when each build's answer names the holder each step left; on the head's answer a
# claim the head granted carries an epoch that each change of holder raised and that no other
# step changed, lowered or repeated (the base build's registrations and hand-back included); a
# claim the base build granted carries no epoch, even where it replaced a claim that carried one,
# until the head's renewal binds one; with a base that drops the claim fields it does not know,
# an epoch the base build's renewal dropped comes back higher at the head's next renewal, and with
# a base that keeps them, the epoch is unchanged after the base build's renewal; the head's
# release leaves Envoy-Holder-Epoch with the released record's floor (the highest of its epoch and
# raw holder_epoch, where non-zero) while the base build's release leaves none; and no epoch is
# lower than an epoch the head's answer gave before it.
#
# It ends with a restore. Midway through the second order it copies the bucket's records; after
# both orders it stops both listeners, puts the bucket back to that copy (whose epochs are below
# epochs given after it), runs the head's `envoy-listener raise-holder-epochs` with the head
# listener's own environment, checks its line and its exit status, starts the head listener
# again, and checks that each standing claim's epoch is above every epoch seen before.
#
# A failed check prints what it expected and what it saw, and the run's last line is FAIL; a run
# that passed every step prints PASS with its time and exits 0 (lib/run-verdict.sh).
#
# Negative control: run it with a base that drops the claim fields it does not know, on a copy of
# the head that keeps the epoch of a grant in a field of its own in the claim record. The base
# build's renewal drops the field, and the check of that renewal, the second registration of the
# first order, fails.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
started=$SECONDS
check=setup

run_step() {
  check=$1
  echo "== $check"
}
note() { echo "   $*"; }
fail() {
  echo "FAIL $check: $*" >&2
  exit 1
}
usage() {
  sed -n '2,/^set -euo pipefail$/{/^set -euo/d;s/^# \{0,1\}//;p}' "$0"
}

base_commit=''
while [ $# -gt 0 ]; do
  case "$1" in
    --base-commit)
      [ $# -ge 2 ] || fail "--base-commit takes the commit the base build is built from"
      base_commit=$2
      shift 2
      ;;
    --base-commit=*)
      base_commit=${1#--base-commit=}
      shift
      ;;
    -h | --help)
      usage
      exit 0
      ;;
    *) fail "unknown argument '$1': this script takes --base-commit <rev> alone" ;;
  esac
done

# What lib/rig.sh reads of its caller: start_process and await_start log under $evidence/logs,
# and a timed-out until_true runs timeout_hook, which prints what the last poll saw.
work=''
evidence=''
timeout_hook=show_disagreement
# shellcheck source-path=SCRIPTDIR source=lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"

natsd_pid=''
base_pid=''
head_pid=''
head_restored_pid=''

# cleanup stops what the run started, prints the last lines of each log for a run that did not
# pass, removes the run directory and prints the run's last line (run_verdict).
cleanup() {
  local rc=$1 log
  trap - EXIT INT TERM
  set +e
  stop_pid "$head_restored_pid"
  stop_pid "$head_pid"
  stop_pid "$base_pid"
  stop_pid "$natsd_pid"
  if [ -n "$work" ]; then
    stop_marked_processes "$work" || true
    if ! run_passed "$rc"; then
      for log in "$work"/logs/*.log; do
        [ -s "$log" ] || continue
        echo "---- the last lines of ${log##*/}" >&2
        tail -n 40 "$log" >&2
      done
    fi
    rm -rf "$work"
  fi
  run_verdict "$rc" \
    "envoy role epoch two builds e2e: PASS in $((SECONDS - started))s" \
    "envoy role epoch two builds e2e: FAIL at $check after $((SECONDS - started))s"
}
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM

run_step prerequisites
[ -n "$base_commit" ] ||
  fail "--base-commit is required: it names the commit the base build is built from (the merge base with main)"
for tool in go git tar curl jq; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
base_sha=$(git -C "$root" rev-parse --verify "$base_commit^{commit}" 2>/dev/null) ||
  fail "--base-commit '$base_commit' names no commit of this repository (a shallow clone holds none but its head)"
note "base commit $base_sha"
# keeps_commit is the commit after which a role claim's write keeps each field of the record that
# its build does not know. A base build that carries it writes back the holder_epoch the head
# bound, on its renewal and hand-back and on a claim it grants over that record alike; one that
# does not carry it drops the field. base_keeps says which kind the base build is.
keeps_commit=f3f6e061f920ef824361ed5f8a89dcd0a8d0f435
git -C "$root" rev-parse --verify --quiet "$keeps_commit^{commit}" >/dev/null ||
  fail "this repository holds no commit $keeps_commit, the commit after which a role claim's write keeps the fields its build does not know, so the run cannot tell which kind the base build is"
ancestry=0
git -C "$root" merge-base --is-ancestor "$keeps_commit" "$base_sha" || ancestry=$?
case $ancestry in
  0)
    base_keeps=true
    note "the base build keeps claim fields it does not know (it carries $keeps_commit)"
    ;;
  1)
    base_keeps=false
    note "the base build drops claim fields it does not know (it does not carry $keeps_commit)"
    ;;
  *) fail "git merge-base --is-ancestor $keeps_commit $base_sha failed with exit $ancestry" ;;
esac

run_step build
work=$(mktemp -d "${TMPDIR:-/tmp}/envoy-role-epoch-two-builds.XXXXXXXX")
evidence=$work
# Every program the run starts carries its mark (run_marks, lib/process-tree.sh); each start that
# clears its environment (`env -i`) names it itself.
export LEGION_E2E_RUN=$work
mkdir -p "$work/bin" "$work/base" "$work/logs" "$work/answers" "$work/rolerecord" "$work/sessions"
note "run directory $work"
git -C "$root" archive "$base_sha" packages/envoy | tar -x -C "$work/base" ||
  fail "git archive $base_sha packages/envoy failed"
# The base tree builds as its own module: a go.work above a TMPDIR inside the checkout would
# otherwise take it for a directory outside the workspace's modules.
GOWORK=off go -C "$work/base/packages/envoy" build -o "$work/bin/envoy-listener-base" ./cmd/listener ||
  fail "the base build's ./cmd/listener did not build"
go -C "$root/packages/envoy" build -o "$work/bin/envoy-listener-head" ./cmd/listener ||
  fail "this checkout's ./cmd/listener did not build"
go -C "$root/packages/envoy" build -o "$work/bin/natsd" ./internal/testnats/cmd/natsd ||
  fail "this checkout's ./internal/testnats/cmd/natsd did not build"
go -C "$root/packages/envoy" build -o "$work/bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets ||
  fail "this checkout's ./internal/testnats/cmd/fixturebuckets did not build"

# rolerecord reads and writes the envoy_roles bucket as it is stored, with the NATS client the
# head's module already depends on. Only the bucket's public layout is read: the stream KV_<bucket>
# and the subject $KV.<bucket>.<key>, whose last message is a record or a delete marker
# (KV-Operation DEL or PURGE), which may carry Envoy-Holder-Epoch.
cat >"$work/rolerecord/main.go" <<'GO'
// Command rolerecord is envoy-role-epoch-two-builds.sh's read and write of the envoy_roles bucket:
//
//	rolerecord NATS_URL record ROLE   prints the last message of ROLE's subject as one JSON object
//	rolerecord NATS_URL dump FILE     copies every standing record of the bucket to FILE
//	rolerecord NATS_URL restore FILE  puts the bucket back to FILE's copy
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
)

const bucket = "envoy_roles"

func main() {
	if len(os.Args) != 4 {
		fail("usage: rolerecord NATS_URL record ROLE | dump FILE | restore FILE")
	}
	nc, err := nats.Connect(os.Args[1], nats.Timeout(5*time.Second), nats.MaxReconnects(0))
	if err != nil {
		fail("connect to %s: %v", os.Args[1], err)
	}
	defer nc.Close()
	js, err := nc.JetStream(nats.MaxWait(10 * time.Second))
	if err != nil {
		fail("open JetStream: %v", err)
	}
	switch os.Args[2] {
	case "record":
		record(js, os.Args[3])
	case "dump":
		dump(js, os.Args[3])
	case "restore":
		restore(js, os.Args[3])
	default:
		fail("unknown command %q", os.Args[2])
	}
}

// record prints the last message stored for role: op NONE where the subject holds none, PUT with
// the record for a claim, DEL or PURGE for a marker, each with its revision and the
// Envoy-Holder-Epoch header it carries.
func record(js nats.JetStreamContext, role string) {
	out := struct {
		Op          string          `json:"op"`
		Revision    uint64          `json:"revision,omitempty"`
		MarkerEpoch string          `json:"marker_epoch,omitempty"`
		Record      json.RawMessage `json:"record,omitempty"`
	}{Op: "NONE"}
	msg, err := js.GetLastMsg("KV_"+bucket, "$KV."+bucket+"."+role)
	switch {
	case errors.Is(err, nats.ErrMsgNotFound):
	case err != nil:
		fail("read the last message of %s: %v", role, err)
	default:
		out.Revision = msg.Sequence
		out.Op = msg.Header.Get("KV-Operation")
		if out.Op == "" {
			out.Op = "PUT"
		}
		out.MarkerEpoch = msg.Header.Get("Envoy-Holder-Epoch")
		if out.Op == "PUT" {
			if !json.Valid(msg.Data) {
				fail("the record of %s at revision %d is no JSON: %q", role, msg.Sequence, msg.Data)
			}
			out.Record = msg.Data
		}
	}
	data, err := json.Marshal(out)
	if err != nil {
		fail("encode the record of %s: %v", role, err)
	}
	fmt.Println(string(data))
}

// dump writes every standing record of the bucket to file, as a JSON object of key to value.
func dump(js nats.JetStreamContext, file string) {
	kv := bind(js)
	records := map[string]string{}
	for _, key := range keys(kv) {
		entry, err := kv.Get(key)
		if err != nil {
			fail("read %s: %v", key, err)
		}
		records[key] = string(entry.Value())
	}
	data, err := json.Marshal(records)
	if err != nil {
		fail("encode the copy: %v", err)
	}
	if err := os.WriteFile(file, data, 0o600); err != nil {
		fail("write the copy: %v", err)
	}
	fmt.Printf("copied %d\n", len(records))
}

// restore puts the bucket back to file's copy: every key the copy does not hold is deleted, and
// every record it holds is put back as it was.
func restore(js nats.JetStreamContext, file string) {
	data, err := os.ReadFile(file)
	if err != nil {
		fail("read the copy: %v", err)
	}
	var records map[string]string
	if err := json.Unmarshal(data, &records); err != nil {
		fail("decode the copy: %v", err)
	}
	kv := bind(js)
	deleted := 0
	for _, key := range keys(kv) {
		if _, kept := records[key]; !kept {
			if err := kv.Delete(key); err != nil {
				fail("delete %s: %v", key, err)
			}
			deleted++
		}
	}
	for _, key := range slices.Sorted(maps.Keys(records)) {
		if _, err := kv.Put(key, []byte(records[key])); err != nil {
			fail("put %s back: %v", key, err)
		}
	}
	fmt.Printf("restored %d; deleted %d\n", len(records), deleted)
}

func bind(js nats.JetStreamContext) nats.KeyValue {
	kv, err := js.KeyValue(bucket)
	if err != nil {
		fail("open the %s bucket: %v", bucket, err)
	}
	return kv
}

func keys(kv nats.KeyValue) []string {
	names, err := kv.Keys()
	if errors.Is(err, nats.ErrNoKeysFound) {
		return nil
	}
	if err != nil {
		fail("list the keys of %s: %v", bucket, err)
	}
	return names
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "rolerecord: "+format+"\n", args...)
	os.Exit(1)
}
GO
go -C "$root/packages/envoy" build -o "$work/bin/rolerecord" "$work/rolerecord/main.go" ||
  fail "the bucket reader rolerecord did not build from this checkout's packages/envoy"
note "built the base build's listener from $base_sha, and this checkout's listener, natsd, fixturebuckets and rolerecord"

run_step services
start_process natsd "$work/bin/natsd" -p -1 -store_dir "$work/nats-store"
await_start natsd "$natsd_pid" 60 "natsd to be ready" grep -q 'Server is ready' "$work/logs/natsd.log"
nats_address=$(report_address "$work/logs/natsd.log" 'Listening for client connections on ') ||
  fail "natsd logged no client address; see its log"
nats_url=nats://$nats_address
note "NATS on $nats_url"
# No listener creates a bucket it copies: the run provisions its own server with them before
# either listener starts.
provision_fixture_buckets "$work/bin/fixturebuckets" "$nats_url" "$work/logs/fixturebuckets.log"

(
  umask 077
  od -An -N24 -tx1 /dev/urandom | tr -d ' \n' >"$work/envoy-token"
  printf 'Authorization: Bearer %s\n' "$(cat "$work/envoy-token")" >"$work/auth-header"
)

# build_up NAME succeeds once NAME's log names the port it bound and the listener answers an
# authorised read there, and sets listener_url to it.
listener_url=''
build_up() {
  local port
  port=$(report_port "$work/logs/$1.log" '"msg":"envoy-listener listening".*"addr":"127\.0\.0\.1:') || return 1
  curl -fsS --max-time 3 -H "@$work/auth-header" "http://127.0.0.1:$port/v1/sessions" >/dev/null || return 1
  listener_url=http://127.0.0.1:$port
}

# start_build NAME BINARY MACHINE starts the listener NAME (base, head or head_restored) with this
# run's environment and nothing else, and waits for it to serve, leaving its address in
# listener_url. The settings reach the listener through its environment (start_with_settings), so
# the bearer token is in no process's arguments, which every user of the machine reads.
start_build() {
  local pid=''
  start_with_settings "$1" PATH="$PATH" HOME=/nonexistent TMPDIR="$work" LEGION_E2E_RUN="$work" \
    ENVOY_API_TOKEN="$(cat "$work/envoy-token")" ENVOY_MACHINE_ID="envoy-role-epoch-two-builds-$$-$3" \
    ENVOY_LISTEN_HOST=127.0.0.1 PORT=0 NATS_URLS="$nats_url" \
    ENVOY_SESSION_LIVE_WINDOW=30m ENVOY_SESSION_GONE_HORIZON=1h ENVOY_ROLE_CLAIM_REAP_INTERVAL=1h \
    -- "$2"
  case $1 in
    base) pid=$base_pid ;;
    head) pid=$head_pid ;;
    head_restored) pid=$head_restored_pid ;;
  esac
  await_start "$1" "$pid" 120 "the $1 listener to serve" build_up "$1"
  note "the $1 listener serves $listener_url"
}

# The base build runs first and the head joins it, as in a rolling release.
start_build base "$work/bin/envoy-listener-base" base
base_url=$listener_url
start_build head "$work/bin/envoy-listener-head" head
head_url=$listener_url

# ---- the reads ----------------------------------------------------------------------------------
answer_count=0
api_status=''
answer=''

# build_api BUILD METHOD PATH [BODY] calls that build's listener (base or head), setting
# api_status and leaving the body in $answer.
build_api() {
  local url=$head_url body=${4:-}
  [ "$1" != base ] || url=$base_url
  local -a args=(-sS --max-time 20 -o "$work/answers/$((answer_count += 1)).json" -w '%{http_code}' -X "$2" -H "@$work/auth-header")
  answer=$work/answers/$answer_count.json
  [ -z "$body" ] || args+=(-H 'content-type: application/json' --data "$body")
  api_status=$(curl "${args[@]}" "$url$3" 2>>"$work/logs/curl.log") || api_status=000
}

# answered_200 BUILD WHAT: the call just made answered 200, or the check fails naming what it saw.
answered_200() {
  [ "$api_status" = 200 ] ||
    fail "expected 200 from the $1 build's $2, saw $api_status: $(head -c 400 "$answer")"
}

# read_raw ROLE reads ROLE's last record from the role bucket's stream (rolerecord) into raw_op,
# raw_revision, raw_marker_epoch, raw_holder, raw_process, raw_grant, raw_bound (the holder_epoch
# field, 0 where absent), raw_bound_grant (the holder_epoch_grant_id field, empty where absent),
# raw_handed_back, and raw_epoch: the epoch the record carries, from the `<epoch>-` prefix of its
# grant_id, else from holder_epoch only where holder_epoch_grant_id equals grant_id, else 0.
# raw_conflict is set for a record that carries an epoch in both places. saw_raw says what it read.
raw_op='' raw_revision=0 raw_marker_epoch='' raw_holder='' raw_process='' raw_grant='' raw_bound=0
raw_bound_grant='' raw_handed_back=false raw_epoch=0 raw_conflict='' saw_raw=''
read_raw() {
  local line
  if ! "$work/bin/rolerecord" "$nats_url" record "$1" >"$work/raw.json" 2>"$work/raw.err"; then
    saw_raw="no record: $(cat "$work/raw.err")"
    return 1
  fi
  if ! line=$(jq -r '[.op, (.revision // 0 | tostring), (.marker_epoch // ""),
      (.record.holder_session_id // ""), (.record.client_instance_id // ""), (.record.grant_id // ""),
      (.record.holder_epoch // 0 | tostring), (.record.holder_epoch_grant_id // ""),
      (.record.handed_back // false | tostring)] | join("|")' \
    "$work/raw.json"); then
    saw_raw="a record jq cannot read: $(cat "$work/raw.json")"
    return 1
  fi
  IFS='|' read -r raw_op raw_revision raw_marker_epoch raw_holder raw_process raw_grant raw_bound \
    raw_bound_grant raw_handed_back <<<"$line"
  saw_raw="$(cat "$work/raw.json")"
  [[ $raw_revision =~ ^[0-9]+$ && $raw_bound =~ ^[0-9]+$ ]] || return 1
  [ -z "$raw_marker_epoch" ] || [[ $raw_marker_epoch =~ ^[1-9][0-9]*$ ]] || return 1
  raw_epoch=0
  raw_conflict=''
  if [[ $raw_grant =~ ^[1-9][0-9]*-[0-9a-f]{32}$ ]]; then raw_epoch=${raw_grant%%-*}; fi
  if [ "$raw_bound" != 0 ]; then
    if [ "$raw_epoch" != 0 ]; then
      raw_conflict="grant_id $raw_grant and holder_epoch $raw_bound (holder_epoch_grant_id ${raw_bound_grant:-none})"
    elif [ "$raw_bound_grant" = "$raw_grant" ]; then
      raw_epoch=$raw_bound
    fi
  fi
}

# role_answer BUILD ROLE reads GET /v1/roles/<ROLE> of that build into ans_status, ans_holder,
# ans_process, ans_revision, ans_epoch (0 where the answer names none), ans_handed_back and
# ans_reason, and sets saw_<BUILD> to what it answered.
ans_status='' ans_holder='' ans_process='' ans_revision=0 ans_epoch=0 ans_handed_back=false ans_reason=''
saw_head='' saw_base=''
role_answer() {
  local line
  build_api "$1" GET "/v1/roles/$2"
  ans_status=$api_status
  line=$(jq -r '[(.holder // ""), (.client_instance_id // ""), (.claim_revision // 0 | tostring),
      (.holder_epoch // 0 | tostring), (.handed_back // false | tostring), (.reason // "")] | join("|")' \
    "$answer" 2>/dev/null) || line='||0|0|false|'
  IFS='|' read -r ans_holder ans_process ans_revision ans_epoch ans_handed_back ans_reason <<<"$line"
  if [ "$1" = base ]; then
    saw_base="the base build answered $ans_status: $(head -c 400 "$answer")"
  else
    saw_head="the head build answered $ans_status: $(head -c 400 "$answer")"
  fi
  [[ $ans_revision =~ ^[0-9]+$ && $ans_epoch =~ ^[0-9]+$ ]]
}

# ---- what each step must leave --------------------------------------------------------------------
# The role the order drives, and what the step just made must leave: the holder session and
# process (exp_holder empty after a release) and whether the claim is handed back. agree_builds
# are the builds whose answers are read.
role=''
exp_holder='' exp_process='' exp_handed_back=false
agree_builds=(head base)
head_epoch=0 base_epoch=0

expected_text() {
  if [ -z "$exp_holder" ]; then
    printf '%s' "no holder of $role and a delete marker"
  else
    printf '%s' "$exp_holder (process $exp_process) as the holder of $role, handed_back $exp_handed_back"
  fi
}

epoch_text() {
  if [ "$1" = 0 ]; then printf 'none'; else printf '%s' "$1"; fi
}

# agree succeeds once the record and each build's answer name what the step left, every answer
# at the record's revision, and sets head_epoch and base_epoch to what those answers name.
agree() {
  local build
  read_raw "$role" || return 1
  if [ -z "$exp_holder" ]; then
    case $raw_op in DEL | PURGE) ;; *) return 1 ;; esac
  else
    [ "$raw_op" = PUT ] && [ "$raw_holder" = "$exp_holder" ] && [ "$raw_process" = "$exp_process" ] &&
      [ "$raw_handed_back" = "$exp_handed_back" ] || return 1
  fi
  for build in "${agree_builds[@]}"; do
    role_answer "$build" "$role" || return 1
    if [ -z "$exp_holder" ]; then
      [ "$ans_status" = 404 ] && [ "$ans_reason" = unclaimed ] || return 1
    else
      [ "$ans_status" = 200 ] && [ "$ans_holder" = "$exp_holder" ] && [ "$ans_process" = "$exp_process" ] &&
        [ "$ans_revision" = "$raw_revision" ] && [ "$ans_handed_back" = "$exp_handed_back" ] || return 1
    fi
    printf -v "${build}_epoch" '%s' "$ans_epoch"
  done
}

# show_disagreement is the timeout_hook: what the last poll of agree saw.
show_disagreement() {
  echo "   saw the record: ${saw_raw:-not read}" >&2
  echo "   saw ${saw_head:-no answer of the head build}" >&2
  echo "   saw ${saw_base:-no answer of the base build}" >&2
}

# The epochs this run has seen: max_seen is the highest epoch any answer of the head's or any
# record or marker carried so far. The claim the order drives carries cur_epoch (0 for none) and
# epoch floor cur_floor (the highest of its epoch and raw holder_epoch, 0 for none), was granted
# by the cur_grant build, and was written at last_revision with last_grant; dropped is the last
# epoch a base build's write dropped, and stays 0 with a base build that keeps the claim fields
# it does not know (base_keeps true).
max_seen=0 cur_epoch=0 cur_floor=0 cur_grant='' last_revision=0 last_grant='' dropped=0

# after_step BUILD KIND judges the step of KIND (grant, renew, handback, release) just made
# through BUILD, against the record and both answers it left.
after_step() {
  local build=$1 kind=$2 want why seen
  until_true 30 "the record and each build's answer to name $(expected_text)" agree
  [ "$base_epoch" = 0 ] ||
    fail "expected the base build's answer to carry no holder_epoch, saw $base_epoch: --base-commit $base_sha names a build that already has the holder epoch"
  [ -z "$raw_conflict" ] || fail "expected the record to carry its epoch in one place, saw $raw_conflict"
  [ "$raw_revision" -gt "$last_revision" ] ||
    fail "expected the $kind through the $build build to write the record of $role above revision $last_revision, saw revision $raw_revision"
  case $kind in
    release)
      want=''
      if [ "$build" = head ] && [ "$cur_floor" != 0 ]; then want=$cur_floor; fi
      [ "$raw_marker_epoch" = "$want" ] ||
        fail "expected the $build build's delete marker to carry Envoy-Holder-Epoch '$want' (the released record's floor where the head released a record carrying an epoch or raw holder_epoch, else none), saw '$raw_marker_epoch'"
      cur_epoch=0
      cur_floor=0
      cur_grant=''
      ;;
    grant)
      [ "$raw_grant" != "$last_grant" ] || fail "expected the grant to write a grant_id of its own, saw $raw_grant again"
      if [ "$build" = head ]; then
        [ "$raw_epoch" -gt "$max_seen" ] ||
          fail "expected the head's grant to carry an epoch above $max_seen, the highest epoch seen before it, saw $(epoch_text "$raw_epoch") (grant_id $raw_grant, holder_epoch $raw_bound, holder_epoch_grant_id ${raw_bound_grant:-none})"
      elif ! [[ $raw_grant =~ ^[0-9a-f]{32}$ ]] || [ "$raw_epoch" != 0 ]; then
        seen="grant_id $raw_grant, holder_epoch $raw_bound and holder_epoch_grant_id ${raw_bound_grant:-none}"
        if [ "$base_keeps" = true ] && [ "$raw_bound" != 0 ] && [ "$raw_bound" = "$cur_epoch" ]; then
          seen+=", the holder_epoch of the claim it replaced, which the base build kept as a field it does not know, so the new grant repeats that claim's epoch"
        fi
        fail "expected the base build's grant to carry no epoch (a grant_id of 32 hex digits and no matching holder_epoch), saw $seen"
      fi
      cur_grant=$build
      cur_epoch=$raw_epoch
      ;;
    renew | handback)
      [ "$raw_grant" = "$last_grant" ] ||
        fail "expected the $kind through the $build build to carry grant_id $last_grant over, saw $raw_grant"
      want=$cur_epoch
      why=''
      if [ "$cur_grant" = base ] && [ "$build" = base ]; then
        if [ "$base_keeps" = true ]; then
          why=" (the base build keeps the claim fields it does not know, so its write leaves the epoch unchanged)"
        else
          want=0
          why=" (the base build drops the claim fields it does not know)"
        fi
      fi
      if [ "$cur_grant" = base ] && [ "$build" = head ] && [ "$kind" = renew ] && [ "$cur_epoch" = 0 ]; then
        [ "$raw_epoch" -gt "$max_seen" ] ||
          fail "expected the head's renewal to bind an epoch above $max_seen, the highest epoch seen before it, to the base build's grant, saw $(epoch_text "$raw_epoch")"
        [ "$dropped" = 0 ] || note "the epoch $dropped the base build's renewal dropped came back higher, as $raw_epoch"
        want=$raw_epoch
      fi
      [ "$raw_epoch" = "$want" ] ||
        fail "expected the $kind through the $build build to leave the claim of $role carrying epoch $(epoch_text "$want")$why, saw $(epoch_text "$raw_epoch") (grant_id $raw_grant, holder_epoch $raw_bound, holder_epoch_grant_id ${raw_bound_grant:-none})"
      if [ "$cur_epoch" != 0 ] && [ "$want" = 0 ]; then dropped=$cur_epoch; fi
      cur_epoch=$want
      ;;
  esac
  if [ "$kind" != release ]; then
    last_grant=$raw_grant
    cur_floor=$raw_epoch
    if [ "$raw_bound" -gt "$cur_floor" ]; then cur_floor=$raw_bound; fi
  fi
  last_revision=$raw_revision
  [ "$head_epoch" = "$cur_epoch" ] ||
    fail "expected the head's answer to carry holder_epoch $(epoch_text "$cur_epoch"), as the record at revision $raw_revision does, saw $(epoch_text "$head_epoch")"
  [ "$head_epoch" = 0 ] || [ "$head_epoch" -ge "$max_seen" ] ||
    fail "expected no epoch below $max_seen, the highest the head's answer gave before, saw $head_epoch"
  [ "$cur_epoch" -le "$max_seen" ] || max_seen=$cur_epoch
  if [ -n "$raw_marker_epoch" ] && [ "$raw_marker_epoch" -gt "$max_seen" ]; then max_seen=$raw_marker_epoch; fi
  note "record revision $raw_revision: $(expected_text); epoch $(epoch_text "$cur_epoch"), granted by the ${cur_grant:-no} build"
}

# ---- the steps ------------------------------------------------------------------------------------
# register BUILD SESSION PROCESS TOPIC... is the registration a plugin's heartbeat makes, which
# renews the claims that name that session and process.
register() {
  local build=$1 body
  body=$(jq -cn --arg s "$2" --arg p "$3" --arg d "$work/sessions" --arg t "epoch two builds $2" --args \
    '{session_id:$s,client_instance_id:$p,dir:$d,title:$t,self_subscribed:true,driving:true,
      topics:$ARGS.positional,delivery:{consumer:true}}' "${@:4}")
  build_api "$build" POST /v1/interests/subscribe "$body"
  answered_200 "$build" "POST /v1/interests/subscribe of $2 ($3)"
}

# claim BUILD SESSION PROCESS claims the role outright (last claim wins).
claim() {
  build_api "$1" POST /v1/roles/set "$(jq -cn --arg s "$2" --arg r "$role" --arg p "$3" \
    '{session_id:$s,role:$r,client_instance_id:$p}')"
  answered_200 "$1" "POST /v1/roles/set of $role by $2 ($3)"
  exp_holder=$2
  exp_process=$3
  exp_handed_back=false
}

# hand_back BUILD SESSION hands the role's topic back naming no process, which may not free the
# claim and marks it handed back.
hand_back() {
  build_api "$1" POST /v1/interests/unsubscribe "$(jq -cn --arg s "$2" --arg t "notifications.role.$role" \
    '{session_id:$s,topics:[$t]}')"
  answered_200 "$1" "POST /v1/interests/unsubscribe of $2's role topic naming no process"
  exp_handed_back=true
}

# release_role BUILD SESSION PROCESS hands the role's topic back naming the holder's process,
# which frees the claim.
release_role() {
  build_api "$1" POST /v1/interests/unsubscribe "$(jq -cn --arg s "$2" --arg t "notifications.role.$role" --arg p "$3" \
    '{session_id:$s,topics:[$t],client_instance_id:$p}')"
  answered_200 "$1" "POST /v1/interests/unsubscribe of $2's role topic naming its process $3"
  exp_holder=''
  exp_process=''
  exp_handed_back=false
}

copy_count=0

# take_copy copies every standing record of the bucket, for the restore at the end.
take_copy() {
  local said
  said=$("$work/bin/rolerecord" "$nats_url" dump "$work/roles-copy.json") || fail "could not copy the role bucket"
  [[ $said =~ ^copied\ [0-9]+$ ]] || fail "expected rolerecord dump to say 'copied <n>', saw '$said'"
  copy_count=${said#copied }
  note "copied the role bucket's $copy_count standing records, the highest epoch seen so far $max_seen"
}

# run_order N FIRST SECOND drives every step on a role and sessions of the order's own.
run_order() {
  local n=$1 first=$2 second=$3 i build order
  order="order $n ($first then $second)"
  role=epoch-two-builds-$n-$$
  local s1=ses_epoch_two_builds_${n}_one_$$ p1=epoch-two-builds-$n-$$-one-a p2=epoch-two-builds-$n-$$-one-b
  local s2=ses_epoch_two_builds_${n}_two_$$ p3=epoch-two-builds-$n-$$-two
  exp_holder='' exp_process='' exp_handed_back=false
  cur_epoch=0 cur_floor=0 cur_grant='' last_revision=0 last_grant='' dropped=0

  run_step "$order: the claim through the $first build"
  register "$first" "$s1" "$p1" "notifications.agent.$s1"
  claim "$first" "$s1" "$p1"
  after_step "$first" grant

  for i in 1 2 3 4 5; do
    for build in "$first" "$second"; do
      run_step "$order: registration $i of the holder through the $build build"
      register "$build" "$s1" "$p1" "notifications.agent.$s1" "notifications.role.$role"
      after_step "$build" renew
    done
  done
  # The copy the restore puts back: the second order's claim carries the epoch a renewal of the
  # head's bound (its last, where the base build drops the claim fields it does not know; its
  # first, kept by every renewal after it, where the base build keeps them), below the epochs the
  # steps after it give.
  [ "$n" != 2 ] || take_copy

  run_step "$order: the hand-back through the $second build"
  hand_back "$second" "$s1"
  after_step "$second" handback

  run_step "$order: a claim by another process of the session through the $first build"
  claim "$first" "$s1" "$p2"
  after_step "$first" grant

  run_step "$order: a claim by another session through the $second build"
  register "$second" "$s2" "$p3" "notifications.agent.$s2"
  claim "$second" "$s2" "$p3"
  after_step "$second" grant

  run_step "$order: the release through the $second build"
  release_role "$second" "$s2" "$p3"
  after_step "$second" release

  run_step "$order: the claim again through the $first build"
  claim "$first" "$s2" "$p3"
  after_step "$first" grant
}

run_order 1 head base
run_order 2 base head

# ---- the restore -----------------------------------------------------------------------------------
run_step "restore: both listeners stop and the bucket goes back to the copy"
stop_pid "$head_pid"
head_pid=''
stop_pid "$base_pid"
base_pid=''
said=$("$work/bin/rolerecord" "$nats_url" restore "$work/roles-copy.json") || fail "could not put the copy back"
[ "$said" = "restored $copy_count; deleted 0" ] ||
  fail "expected rolerecord restore to say 'restored $copy_count; deleted 0', saw '$said'"
mapfile -t restored_roles < <(jq -r 'keys[]' "$work/roles-copy.json")
[ "${#restored_roles[@]}" -gt 0 ] || fail "expected the copy to hold the standing claims, saw none"
lowered=0
for role in "${restored_roles[@]}"; do
  read_raw "$role" || fail "expected a record of $role after the restore, saw $saw_raw"
  [ -z "$raw_conflict" ] || fail "expected the restored record of $role to carry its epoch in one place, saw $raw_conflict"
  [ "$raw_op" = PUT ] && [ "$(jq -c '.record' "$work/raw.json")" = "$(jq -c --arg r "$role" '.[$r] | fromjson' "$work/roles-copy.json")" ] ||
    fail "expected the record of $role to be the copy's after the restore, saw $saw_raw"
  [ "$raw_epoch" -ge "$max_seen" ] || lowered=$((lowered + 1))
  note "$role restored at revision $raw_revision with epoch $(epoch_text "$raw_epoch")"
done
[ "$lowered" -gt 0 ] ||
  fail "expected the restore to bring back an epoch below $max_seen, the highest seen, which the raise must then pass, saw none"

run_step "restore: the head's raise-holder-epochs"
# The raise runs with the settings start_build gives the head listener, through its environment.
read_exec_env
raise_status=0
(exec_with_env PATH="$PATH" HOME=/nonexistent TMPDIR="$work" LEGION_E2E_RUN="$work" \
  ENVOY_API_TOKEN="$(cat "$work/envoy-token")" ENVOY_MACHINE_ID="envoy-role-epoch-two-builds-$$-head" \
  ENVOY_LISTEN_HOST=127.0.0.1 PORT=0 NATS_URLS="$nats_url" \
  ENVOY_SESSION_LIVE_WINDOW=30m ENVOY_SESSION_GONE_HORIZON=1h ENVOY_ROLE_CLAIM_REAP_INTERVAL=1h \
  -- "$work/bin/envoy-listener-head" raise-holder-epochs) >"$work/raise.out" 2>"$work/logs/raise.log" ||
  raise_status=$?
raise_line=$(cat "$work/raise.out")
want_line="raised ${#restored_roles[@]}; left 0 that a write changed first; left 0 unreadable; failed 0"
[ "$raise_line" = "$want_line" ] && [ "$raise_status" = 0 ] ||
  fail "expected raise-holder-epochs to print '$want_line' and exit 0, saw '$raise_line' and exit $raise_status"
note "$raise_line"

run_step "restore: the head listener serves the restored store"
start_build head_restored "$work/bin/envoy-listener-head" head
head_url=$listener_url
agree_builds=(head)
before_restore=$max_seen
for role in "${restored_roles[@]}"; do
  IFS='|' read -r exp_holder exp_process exp_handed_back <<<"$(jq -r --arg r "$role" \
    '.[$r] | fromjson | [.holder_session_id, (.client_instance_id // ""), (.handed_back // false | tostring)] | join("|")' \
    "$work/roles-copy.json")"
  until_true 30 "the record and the head's answer to name $(expected_text)" agree
  [ -z "$raw_conflict" ] || fail "expected the raised record of $role to carry its epoch in one place, saw $raw_conflict"
  [ "$head_epoch" = "$raw_epoch" ] ||
    fail "expected the head's answer for $role to carry holder_epoch $(epoch_text "$raw_epoch"), as the record at revision $raw_revision does, saw $(epoch_text "$head_epoch")"
  [ "$head_epoch" -gt "$before_restore" ] ||
    fail "expected the raised epoch of $role to be above $before_restore, every epoch seen before the restore, saw $(epoch_text "$head_epoch")"
  [ "$head_epoch" -le "$max_seen" ] || max_seen=$head_epoch
  note "$role: $exp_holder (process $exp_process), epoch $head_epoch, above $before_restore"
done
run_end
