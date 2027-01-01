#!/usr/bin/env bash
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
export LEGION_E2E_RUN=$work
mkdir -p "$work/bin" "$work/base" "$work/logs" "$work/answers" "$work/rolerecord" "$work/sessions"
note "run directory $work"
base_modules=$(git -C "$root" ls-tree --name-only "$base_sha" -- go.mod go.sum) || fail "could not list the root of $base_sha"
# shellcheck disable=SC2086 # one path a word
git -C "$root" archive "$base_sha" packages/envoy $base_modules | tar -x -C "$work/base" ||
  fail "git archive $base_sha packages/envoy failed"
GOWORK=off go -C "$work/base/packages/envoy" build -o "$work/bin/envoy-listener-base" ./cmd/listener ||
  fail "the base build's ./cmd/listener did not build"
go -C "$root/packages/envoy" build -o "$work/bin/envoy-listener-head" ./cmd/listener ||
  fail "this checkout's ./cmd/listener did not build"
go -C "$root/packages/envoy" build $("$root/packages/envoy/scripts/nats-server-stamp.sh") -o "$work/bin/natsd" ./internal/testnats/cmd/natsd ||
  fail "this checkout's ./internal/testnats/cmd/natsd did not build"
go -C "$root/packages/envoy" build $("$root/packages/envoy/scripts/nats-server-stamp.sh") -o "$work/bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets ||
  fail "this checkout's ./internal/testnats/cmd/fixturebuckets did not build"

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
provision_fixture_buckets "$work/bin/fixturebuckets" "$nats_url" "$work/logs/fixturebuckets.log"

(
  umask 077
  od -An -N24 -tx1 /dev/urandom | tr -d ' \n' >"$work/envoy-token"
  printf 'Authorization: Bearer %s\n' "$(cat "$work/envoy-token")" >"$work/auth-header"
)

listener_url=''
build_up() {
  local port
  port=$(report_port "$work/logs/$1.log" '"msg":"envoy-listener listening".*"addr":"127\.0\.0\.1:') || return 1
  curl -fsS --max-time 3 -H "@$work/auth-header" "http://127.0.0.1:$port/v1/sessions" >/dev/null || return 1
  listener_url=http://127.0.0.1:$port
}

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

start_build base "$work/bin/envoy-listener-base" base
base_url=$listener_url
start_build head "$work/bin/envoy-listener-head" head
head_url=$listener_url

answer_count=0
api_status=''
answer=''

build_api() {
  local url=$head_url body=${4:-}
  [ "$1" != base ] || url=$base_url
  local -a args=(-sS --max-time 20 -o "$work/answers/$((answer_count += 1)).json" -w '%{http_code}' -X "$2" -H "@$work/auth-header")
  answer=$work/answers/$answer_count.json
  [ -z "$body" ] || args+=(-H 'content-type: application/json' --data "$body")
  api_status=$(curl "${args[@]}" "$url$3" 2>>"$work/logs/curl.log") || api_status=000
}

answered_200() {
  [ "$api_status" = 200 ] ||
    fail "expected 200 from the $1 build's $2, saw $api_status: $(head -c 400 "$answer")"
}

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

show_disagreement() {
  echo "   saw the record: ${saw_raw:-not read}" >&2
  echo "   saw ${saw_head:-no answer of the head build}" >&2
  echo "   saw ${saw_base:-no answer of the base build}" >&2
}

max_seen=0 cur_epoch=0 cur_floor=0 cur_grant='' last_revision=0 last_grant='' dropped=0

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

register() {
  local build=$1 body
  body=$(jq -cn --arg s "$2" --arg p "$3" --arg d "$work/sessions" --arg t "epoch two builds $2" --args \
    '{session_id:$s,client_instance_id:$p,dir:$d,title:$t,self_subscribed:true,driving:true,
      topics:$ARGS.positional,delivery:{consumer:true}}' "${@:4}")
  build_api "$build" POST /v1/interests/subscribe "$body"
  answered_200 "$build" "POST /v1/interests/subscribe of $2 ($3)"
}

claim() {
  build_api "$1" POST /v1/roles/set "$(jq -cn --arg s "$2" --arg r "$role" --arg p "$3" \
    '{session_id:$s,role:$r,client_instance_id:$p}')"
  answered_200 "$1" "POST /v1/roles/set of $role by $2 ($3)"
  exp_holder=$2
  exp_process=$3
  exp_handed_back=false
}

hand_back() {
  build_api "$1" POST /v1/interests/unsubscribe "$(jq -cn --arg s "$2" --arg t "notifications.role.$role" \
    '{session_id:$s,topics:[$t]}')"
  answered_200 "$1" "POST /v1/interests/unsubscribe of $2's role topic naming no process"
  exp_handed_back=true
}

release_role() {
  build_api "$1" POST /v1/interests/unsubscribe "$(jq -cn --arg s "$2" --arg t "notifications.role.$role" --arg p "$3" \
    '{session_id:$s,topics:[$t],client_instance_id:$p}')"
  answered_200 "$1" "POST /v1/interests/unsubscribe of $2's role topic naming its process $3"
  exp_holder=''
  exp_process=''
  exp_handed_back=false
}

copy_count=0

take_copy() {
  local said
  said=$("$work/bin/rolerecord" "$nats_url" dump "$work/roles-copy.json") || fail "could not copy the role bucket"
  [[ $said =~ ^copied\ [0-9]+$ ]] || fail "expected rolerecord dump to say 'copied <n>', saw '$said'"
  copy_count=${said#copied }
  note "copied the role bucket's $copy_count standing records, the highest epoch seen so far $max_seen"
}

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
