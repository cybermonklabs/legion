#!/usr/bin/env bash
# packages/envoy/scripts/selection-ttl-cutoff.test.sh
#
# Verdict test for selection-ttl-cutoff.sh, behind a fake kubectl, a fake curl and a fake gh that
# answer from a case directory and record every call, so it reads no cluster, no hub and no GitHub.
# The fake kubectl's port-forward names a local port of its own for each pod and each read, and the
# fake curl answers that port's /connz, /routez and /leafz from the pod's answers, those of the read
# it is (answers/<pod>.read<n>/) before the pod's own (answers/<pod>/), each shaped as nats-server
# 2.15's monitoring port writes it.
#
# The clean hub, three servers whose writers (a listener, the webhook listener, an edge listener's
# renewal probe, the held operator and two more listeners, one on the second page of its server's
# list) each name selection-ttl and a build at or after the TTL commit, beside non-writers on older
# builds that name no word (Dispatch, the daemon, the measurement job, a session, the auth service's
# static user and the members' no-auth user), is the one hub that passes, at either read. Each other
# case changes one thing of it and fails or is UNKNOWN for that alone: a writer whose name lacks the
# word, one that names no build, one of an older build, a server that does not answer (its kubectl
# error's credential masked), a leaf node, a route to a server outside the StatefulSet, a page its
# list moved under, two reads that list different writers, a connection of a kind the writer list
# does not classify and one of an nkey no auth.conf user has; and at the final read, a writer opened
# before the switch, a read less than an hour after it, and a static auth.conf user that can write
# the bucket's keys, each shape of allow list that can and four that cannot, which the pre-switch
# read names and passes. A usage error reads nothing. The summary counts cases.
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
readonly script="$here/selection-ttl-cutoff.sh"
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT
passed=0
failed=0

# fake <path>: writes a fake command from its body on stdin, run by this bash.
fake() {
  {
    printf '#!%s\n' "$BASH"
    cat
  } >"$1"
  chmod +x "$1"
}

fail() {
  echo "FAIL: $case_name: $*" >&2
  case_failed=1
}

# --- the fakes ------------------------------------------------------------------------------------
mkdir -p "$root/bin"
fake "$root/bin/kubectl" <<'EOF'
# A fake kubectl: `get statefulset` answers $FAKE/statefulset.json; `port-forward ... pod/<pod>
# :8222` fails with $FAKE/forward-fails/<pod> as its error when that file exists, and otherwise
# names a local port of its own, records which pod and which of its reads (its first or second
# port-forward) the port is in $FAKE/ports/<port>, and runs until it is killed.
set -u
printf 'kubectl %s\n' "$*" >>"$FAKE/calls"
namespace=""
args=()
while [ "$#" -gt 0 ]; do
  case "$1" in
    --context) shift 2 ;;
    --request-timeout=*) shift ;;
    -n) namespace=$2; shift 2 ;;
    *) args+=("$1"); shift ;;
  esac
done
set -- "${args[@]}"
[ "$namespace" = hub-ns ] || { echo "fake kubectl: the namespace is '$namespace', not hub-ns" >&2; exit 99; }
case "$1" in
  get)
    [ "$*" = "get statefulset hub -o json" ] || { echo "fake kubectl: no answer for: $*" >&2; exit 99; }
    cat "$FAKE/statefulset.json" ;;
  port-forward)
    pod=""
    for arg in "$@"; do
      case "$arg" in pod/*) pod=${arg#pod/} ;; esac
    done
    [ "${*: -1}" = ":8222" ] || { echo "fake kubectl: the port-forward is not to port 8222: $*" >&2; exit 99; }
    if [ -f "$FAKE/forward-fails/$pod" ]; then
      cat "$FAKE/forward-fails/$pod" >&2
      exit 1
    fi
    mkdir -p "$FAKE/forwards" "$FAKE/ports"
    echo "$pod" >>"$FAKE/forwards/$pod"
    echo "$pod" >>"$FAKE/forwards/all"
    reads=$(wc -l <"$FAKE/forwards/$pod")
    port=$((20000 + $(wc -l <"$FAKE/forwards/all")))
    printf '%s %s\n' "$pod" "$((reads))" >"$FAKE/ports/$port"
    printf 'Forwarding from 127.0.0.1:%s -> 8222\nForwarding from [::1]:%s -> 8222\n' "$port" "$port"
    exec sleep 60 ;;
  *) echo "fake kubectl: no answer for: $*" >&2; exit 99 ;;
esac
EOF
fake "$root/bin/curl" <<'EOF'
# A fake curl for `curl -sS --max-time N -o FILE -w '%{http_code}' http://127.0.0.1:<port>/<path>`,
# answering a port a fake port-forward named from its pod's answers: /connz?...&offset=<n>&... from
# connz-<n>.json, refused (400) without auth=true and state=open, /routez from routez.json and
# /leafz from leafz.json, in answers/<pod>.read<read>/ before answers/<pod>/.
set -u
out=""
url=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    -o) out=$2; shift 2 ;;
    -w | --max-time) shift 2 ;;
    -*) shift ;;
    *) url=$1; shift ;;
  esac
done
printf 'curl %s\n' "$url" >>"$FAKE/calls"
rest=${url#http://127.0.0.1:}
port=${rest%%/*}
path=/${rest#*/}
[ -f "$FAKE/ports/$port" ] || { echo "curl: (7) Failed to connect to 127.0.0.1 port $port: Connection refused" >&2; exit 7; }
read -r pod reads <"$FAKE/ports/$port"
case "${path%%\?*}" in
  /connz)
    case "$path" in *[?\&]auth=true*) ;; *) printf 400; exit 0 ;; esac
    case "$path" in *[?\&]state=open*) ;; *) printf 400; exit 0 ;; esac
    offset=${path#*[?&]offset=}
    offset=${offset%%&*}
    file="connz-$offset.json" ;;
  /routez) file=routez.json ;;
  /leafz) file=leafz.json ;;
  *) printf 404; exit 0 ;;
esac
for dir in "$FAKE/answers/$pod.read$reads" "$FAKE/answers/$pod"; do
  if [ -f "$dir/$file" ]; then
    cp "$dir/$file" "$out"
    printf 200
    exit 0
  fi
done
echo "curl: (52) Empty reply from server" >&2
exit 52
EOF
fake "$root/bin/gh" <<'EOF'
# A fake gh for `gh api repos/cybermonklabs/legion/compare/<base>...<head> --jq <filter>`, answering
# from $FAKE/compare/<head> and recording the call in $FAKE/calls.
set -u
printf 'gh %s\n' "$*" >>"$FAKE/calls"
[ "$1" = api ] && [ "$3" = --jq ] || { echo "fake gh: no answer for: $*" >&2; exit 99; }
head=${2##*...}
if [ -f "$FAKE/compare/$head" ]; then jq -c "$4" "$FAKE/compare/$head"
else echo "gh: Not Found (HTTP 404)" >&2; exit 1
fi
EOF

# --- the clean hub ----------------------------------------------------------------------------------
readonly ttl=cccccccccccccccccccccccccccccccccccccccc
readonly newer=dddddddddddddddddddddddddddddddddddddddd
readonly older=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
now=$(date -u +%s)
readonly now
# The setting went on two hours ago, and every connection opened ten minutes ago.
readonly switched=$((now - 7200))
readonly opened=$((now - 600))
switched_text=$(jq -rn --argjson t "$switched" '$t | todate')
readonly switched_text

# at is the @ that ends a URL's userinfo, joined at run time so no line of this file holds a URL
# with a user and a password in it.
readonly at=@

# nkey N is the public key of the auth.conf's Nth user.
nkey() { printf 'U%055d' "$1"; }

# conn CID NAME USER [START] prints one connection of /connz?auth=true, opened at START (opened).
conn() {
  jq -cn --argjson cid "$1" --arg name "$2" --arg user "$3" --argjson start "${4:-$opened}" \
    '{cid: $cid, kind: "Client", type: "nats", ip: "10.0.0.\($cid)", port: 40000,
      start: ($start | todate | sub("Z$"; ".123456789Z")), name: $name, lang: "go", version: "1.55.0",
      authorized_user: $user}'
}

# page FILE SERVER TOTAL OFFSET [CONN...] writes one /connz page of SERVER's list.
page() {
  local file=$1 server=$2 total=$3 offset=$4
  shift 4
  mkdir -p "$(dirname "$file")"
  printf '%s\n' "$@" | jq -s --arg server "$server" --argjson total "$total" --argjson offset "$offset" \
    '{server_id: $server, now: "2026-12-10T00:00:00Z", num_connections: length, total: $total, offset: $offset,
      limit: 1024, connections: .}' >"$file"
}

# routez FILE POD [PEER...] writes POD's /routez, a route to each PEER; leafz FILE POD its /leafz,
# with no leaf node. A server's id is N and its pod's name in capitals without the hyphen.
routez() {
  local file=$1 pod=$2
  shift 2
  mkdir -p "$(dirname "$file")"
  jq -n --arg pod "$pod" 'def id: "N" + (ascii_upcase | gsub("-"; ""));
    {server_id: ($pod | id), server_name: $pod, now: "2026-12-10T00:00:00Z", num_routes: ($ARGS.positional | length),
     routes: [$ARGS.positional | to_entries[] | {rid: (.key + 1), remote_id: (.value | id), remote_name: .value,
       did_solicit: true, is_configured: true, ip: "10.1.0.\(.key + 1)", port: 6222}]}' --args "$@" >"$file"
}
leafz() {
  mkdir -p "$(dirname "$1")"
  jq -n --arg pod "$2" '{server_id: ("N" + ($pod | ascii_upcase | gsub("-"; ""))), now: "2026-12-10T00:00:00Z", leafnodes: 0, leafs: []}' >"$1"
}

# shellcheck disable=SC2016 # jq's $-variables, not the shell's
readonly pyjson='def pyjson: if type == "object" then "{" + (to_entries | sort_by(.key) | map("\(.key | tojson): \(.value | pyjson)") | join(", ")) + "}"
  elif type == "array" then "[" + (map(pyjson) | join(", ")) + "]" else tojson end;'

# auth_conf NAME=PERMISSIONS... prints the hub's auth.conf as infra/core's Authorization.Render
# writes it behind the auth callout: a user per NAME with the permissions object PERMISSIONS, the
# Nth user's key nkey N, the first the auth service's own (auth_users) and the second the
# no_auth_user.
auth_conf() {
  local n=0 user
  printf '# Rendered by envoy-infra. Public keys only.\nauthorization {\n  users: [\n'
  for user in "$@"; do
    n=$((n + 1))
    printf '    # %s\n    %s\n' "${user%%=*}" "$(jq -rn --arg key "$(nkey "$n")" --argjson p "${user#*=}" "$pyjson"' {nkey: $key, permissions: $p} | pyjson')"
  done
  printf '  ]\n  auth_callout {\n    issuer: "AB2TCXFBYSIN24KFPVJARBN5CHCL4ZCV5SBWSONTZ2WYXS3XTAEK6S3G"\n    auth_users: ["%s"]\n    xkey: "XBVCTZK3PV5Y7TBIVYTDZBP3O2YGHUUL7MMENN4DTZIREJCPGLTAF6EL"\n  }\n}\n' "$(nkey 1)"
  printf '# members: a client presenting no credential becomes this user\nno_auth_user: "%s"\n' "$(nkey 2)"
  printf '%s\n' "# a replica of the auth service that answers nothing is dropped from the callout's queue group within 80 s" 'ping_interval: "20s"' 'ping_max: 2'
}

# shellcheck disable=SC2016 # $SYS begins NATS subjects, not the shell's expansions
readonly clean_users=(
  'auth={"publish": {"allow": ["$SYS._INBOX.>"]}, "subscribe": {"allow": ["$SYS.REQ.USER.AUTH"]}}'
  'members={"publish": {"allow": ["_INBOX.>", "agentstream.*.frames"]}, "subscribe": {"allow": ["notifications.envoy.deliver.*", "agentstream.*.control"]}}'
)

# The clean connections, by cid: the writers 1, 4, 5, 7, 10 and 12, and the non-writers.
c1=$(conn 1 "envoy-listener legion@$ttl selection-ttl" listener/host-a)
c2=$(conn 2 "envoy-dispatch legion@$older" dispatch/example-dispatch)
c3=$(conn 3 "envoy-auth 0123456789ab hold-aware" "$(nkey 1)")
c4=$(conn 4 "envoy-infra hold legion@$ttl selection-ttl" operator/system:serviceaccount:envoy-operator:envoy-operator)
c5=$(conn 5 "envoy-listener legion@$newer selection-ttl privacy-required" webhook-listener/host-w)
c6=$(conn 6 "pi-envoy @sjawhar/pi-envoy@21.0.0" session/ses_a)
c7=$(conn 7 "envoy-listener legion@$newer selection-ttl probe" edge-listener/edge-a)
c8=$(conn 8 "envoy-daemon legion@$older" daemon/system:serviceaccount:legion:daemon)
c9=$(conn 9 "a member's client" "$(nkey 2)")
c10=$(conn 10 "envoy-listener legion@$ttl selection-ttl" listener/host-b)
c11=$(conn 11 "envoy-measure legion@$older" measure/envoy-measure@example-project.iam.gserviceaccount.com)
c12=$(conn 12 "envoy-listener legion@$newer selection-ttl" listener/host-c)

# hub0 DIR [CONN...], hub1 and hub2 write each server's /connz in DIR's answers, its clean
# connections unless others are given; hub2's list takes two pages, the second asked from the last
# connection of the first.
hub0() {
  local dir=$1
  shift
  [ "$#" -gt 0 ] || set -- "$c1" "$c2" "$c3" "$c4"
  page "$dir/answers/hub-0/connz-0.json" NHUB0 "$#" 0 "$@"
}
hub1() {
  local dir=$1
  shift
  [ "$#" -gt 0 ] || set -- "$c5" "$c6" "$c7"
  page "$dir/answers/hub-1/connz-0.json" NHUB1 "$#" 0 "$@"
}
hub2() {
  local dir=$1
  page "$dir/answers/hub-2/connz-0.json" NHUB2 5 0 "$c8" "$c9" "$c10"
  page "$dir/answers/hub-2/connz-2.json" NHUB2 5 2 "$c10" "$c11" "$c12"
}

base="$root/base"
mkdir -p "$base/compare"
jq -n '{metadata: {name: "hub", namespace: "hub-ns"}, spec: {replicas: 3},
  status: {replicas: 3, readyReplicas: 3, currentRevision: "hub-5d8f", updateRevision: "hub-5d8f"}}' >"$base/statefulset.json"
hub0 "$base"
hub1 "$base"
hub2 "$base"
for pod in hub-0 hub-1 hub-2; do
  peers=()
  for peer in hub-0 hub-1 hub-2; do
    [ "$peer" = "$pod" ] || peers+=("$peer")
  done
  routez "$base/answers/$pod/routez.json" "$pod" "${peers[@]}"
  leafz "$base/answers/$pod/leafz.json" "$pod"
done
auth_conf "${clean_users[@]}" >"$base/auth.conf"
echo '{"status":"identical","behind_by":0}' >"$base/compare/$ttl"
echo '{"status":"ahead","behind_by":0}' >"$base/compare/$newer"
echo '{"status":"behind","behind_by":12}' >"$base/compare/$older"

# --- running a case -------------------------------------------------------------------------------
# new_case NAME copies the clean hub into a fresh case directory, sets FAKE to it and names the case.
new_case() {
  case_name=$1
  case_failed=0
  FAKE="$root/case-$((passed + failed))"
  cp -r "$base" "$FAKE"
  : >"$FAKE/calls"
  export FAKE
}

# run_read ARG... runs the read with the fakes first on PATH, keeping its output in $output and its
# exit status in $status; pre_switch and final run it in their mode on the case's hub.
run_read() {
  set +e
  output=$(PATH="$root/bin:$PATH" bash "$script" "$@" 2>&1)
  status=$?
  set -e
}
pre_switch() {
  run_read pre-switch --context example-cluster --namespace hub-ns --statefulset hub --ttl-commit "$ttl" --auth-conf "$FAKE/auth.conf" "$@"
}
final() {
  run_read final --context example-cluster --namespace hub-ns --statefulset hub --ttl-commit "$ttl" --auth-conf "$FAKE/auth.conf" "$@"
}

expect_status() {
  [ "$status" = "$1" ] || fail "exit status $status, want $1; output:"$'\n'"$output"
}

expect_line() {
  grep -qF -- "$1" <<<"$output" || fail "no line holds '$1'; output:"$'\n'"$output"
}

expect_no_line() {
  ! grep -qF -- "$1" <<<"$output" || fail "a line holds '$1', which it must not; output:"$'\n'"$output"
}

expect_last() {
  [ "$(tail -n 1 <<<"$output")" = "$1" ] || fail "the last line is '$(tail -n 1 <<<"$output")', want '$1'"
}

# expect_calls COUNT TEXT requires COUNT of the case's recorded calls to hold TEXT.
expect_calls() {
  local count
  count=$(grep -cF -- "$2" "$FAKE/calls" || true)
  [ "$((count))" = "$1" ] || fail "$((count)) recorded calls hold '$2', want $1; calls:"$'\n'"$(cat "$FAKE/calls")"
}

done_case() {
  if [ "$case_failed" = 0 ]; then
    passed=$((passed + 1))
    echo "ok: $case_name"
  else
    failed=$((failed + 1))
  fi
}

# --- usage ----------------------------------------------------------------------------------------
new_case "a final read without --switched-at is a usage error that reads nothing"
final
expect_status 2
expect_line "final takes --switched-at <time>"
[ ! -s "$FAKE/calls" ] || fail "the refused read called: $(cat "$FAKE/calls")"
done_case

new_case "a pre-switch read given --switched-at is a usage error that reads nothing"
pre_switch --switched-at "$switched_text"
expect_status 2
expect_line "pre-switch takes no --switched-at"
[ ! -s "$FAKE/calls" ] || fail "the refused read called: $(cat "$FAKE/calls")"
done_case

# --- the clean hub ----------------------------------------------------------------------------------
new_case "the clean hub passes the pre-switch read, each server read twice to its last page"
pre_switch
expect_status 0
expect_last "selection-ttl-cutoff: PASS"
expect_line "PASS: both reads of the 3 server(s) of hub-ns/hub (hub-0, hub-1, hub-2) are whole and agree"
expect_line "the 6 writer connection(s) each name selection-ttl and a build at or after $ttl"
expect_no_line "STATIC WRITER"
for pod in hub-0 hub-1 hub-2; do
  expect_calls 2 "port-forward --address 127.0.0.1 pod/$pod :8222"
done
expect_calls 6 "/connz?auth=true&state=open&offset=0&limit=1024"
expect_calls 2 "/connz?auth=true&state=open&offset=2&limit=1024"
expect_calls 6 "/routez"
expect_calls 6 "/leafz"
# GitHub is asked about the writers' builds alone, never the non-writers' older one.
expect_calls 1 "compare/$ttl...$ttl"
expect_calls 1 "compare/$ttl...$newer"
expect_calls 0 "compare/$ttl...$older"
done_case

new_case "the clean hub passes the final read two hours after the switch"
final --switched-at "$switched_text"
expect_status 0
expect_last "selection-ttl-cutoff: PASS"
expect_line "each opened after the switch at $switched_text"
expect_line "no auth.conf user can write the keys of envoy_session_consumers"
done_case

# --- the writers' names -----------------------------------------------------------------------------
new_case "a writer whose name lacks selection-ttl fails"
hub1 "$FAKE" "$(conn 5 "envoy-listener legion@$newer privacy-required" webhook-listener/host-w)" "$c6" "$c7"
pre_switch
expect_status 1
expect_last "selection-ttl-cutoff: FAIL"
expect_line "FAIL: writer hub-1 cid 5 named \"envoy-listener legion@$newer privacy-required\" (webhook-listener/host-w) names no selection-ttl"
done_case

new_case "a writer that names no build fails"
hub0 "$FAKE" "$(conn 1 "envoy-listener selection-ttl" listener/host-a)" "$c2" "$c3" "$c4"
pre_switch
expect_status 1
expect_line "FAIL: writer hub-0 cid 1 named \"envoy-listener selection-ttl\" (listener/host-a) names no legion@<commit> build"
done_case

new_case "a writer of a build before the TTL commit fails"
hub0 "$FAKE" "$c1" "$c2" "$c3" "$(conn 4 "envoy-infra hold legion@$older selection-ttl" operator/system:serviceaccount:envoy-operator:envoy-operator)"
pre_switch
expect_status 1
expect_line "FAIL: writer hub-0 cid 4 named \"envoy-infra hold legion@$older selection-ttl\" (operator/system:serviceaccount:envoy-operator:envoy-operator) runs legion@$older: $older is behind $ttl (behind by 12)"
done_case

# --- the servers -----------------------------------------------------------------------------------
new_case "a server that does not answer is UNKNOWN, its error's credential masked"
mkdir -p "$FAKE/forward-fails"
printf 'error: error upgrading connection: dial tcp https://operator:hunter2%sapi.example:443: connect: connection refused\n' "$at" >"$FAKE/forward-fails/hub-1"
pre_switch
expect_status 2
expect_last "selection-ttl-cutoff: UNKNOWN"
expect_line "UNKNOWN: first read: pod hub-1: kubectl port-forward to its port 8222 ended before it forwarded: error: error upgrading connection: dial tcp https://operator:***${at}api.example:443"
expect_line "UNKNOWN: second read: pod hub-1:"
expect_no_line "hunter2"
expect_no_line "FAIL:"
done_case

new_case "a server with a leaf node fails"
jq '.leafnodes = 1 | .leafs = [{name: "outside-hub", account: "$G", ip: "203.0.113.7", port: 7422}]' "$base/answers/hub-0/leafz.json" >"$FAKE/answers/hub-0/leafz.json"
pre_switch
expect_status 1
expect_line "FAIL: first read: server hub-0 has 1 leaf node connection(s) (outside-hub at 203.0.113.7:7422)"
done_case

new_case "a route to a server outside the StatefulSet fails"
routez "$FAKE/answers/hub-1/routez.json" hub-1 hub-0 hub-2 outside-0
pre_switch
expect_status 1
expect_line "FAIL: first read: server hub-1 has a route to server \"outside-0\" (10.1.0.3:6222, id NOUTSIDE0), which is no pod of the StatefulSet hub-ns/hub"
done_case

new_case "a page its list moved under is UNKNOWN"
# A connection below hub-2's first page closed and one opened above it between the two pages: the
# count stays 5, and the page asked from the first page's last connection begins one further on.
page "$FAKE/answers/hub-2/connz-2.json" NHUB2 5 2 "$c11" "$c12" "$(conn 13 "envoy-dispatch legion@$older" dispatch/example-dispatch)"
pre_switch
expect_status 2
expect_line "UNKNOWN: first read: pod hub-2: its /connz page at offset 2 begins with connection 11, not 10, the last of the page before"
done_case

new_case "two reads that list different writers are UNKNOWN"
mkdir -p "$FAKE/answers/hub-0.read2"
page "$FAKE/answers/hub-0.read2/connz-0.json" NHUB0 5 0 "$c1" "$c2" "$c3" "$c4" "$(conn 13 "envoy-listener legion@$ttl selection-ttl" listener/host-d)"
pre_switch
expect_status 2
expect_line "UNKNOWN: the two reads list different writer connections (only at the first: none; only at the second: NHUB0 cid 13)"
expect_no_line "FAIL:"
done_case

# --- the connections' users ---------------------------------------------------------------------------
new_case "a connection of a kind the list does not classify, and one of an nkey no auth.conf user has, are UNKNOWN"
hub1 "$FAKE" "$c5" "$(conn 6 "a new service" newkind/somewhere)" "$c7"
page "$FAKE/answers/hub-2/connz-0.json" NHUB2 5 0 "$c8" "$(conn 9 "a member's client" "$(nkey 9)")" "$c10"
pre_switch
expect_status 2
expect_line "UNKNOWN: connection hub-1 cid 6 named \"a new service\" (newkind/somewhere): it is authorized as newkind/somewhere, of the kind newkind, which lib/selection-ttl-cutoff-writer-kinds.json does not classify"
expect_line "UNKNOWN: connection hub-2 cid 9 named \"a member's client\" ($(nkey 9)): it is authorized as the nkey user $(nkey 9), which is no user of the auth.conf given"
done_case

# --- the final read -----------------------------------------------------------------------------------
new_case "a writer opened before the switch fails the final read, and passes the pre-switch read"
before=$((switched - 60))
hub1 "$FAKE" "$c5" "$c6" "$(conn 7 "envoy-listener legion@$newer selection-ttl probe" edge-listener/edge-a "$before")"
final --switched-at "$switched_text"
expect_status 1
expect_line "FAIL: writer hub-1 cid 7 named \"envoy-listener legion@$newer selection-ttl probe\" (edge-listener/edge-a) opened at $(jq -rn --argjson t "$before" '$t | todate | sub("Z$"; ".123456789Z")'), not after the switch at $switched_text"
pre_switch
expect_status 0
done_case

new_case "a final read less than an hour after the switch fails"
recent=$(jq -rn --argjson t "$((now - 1800))" '$t | todate')
final --switched-at "$recent"
expect_status 1
expect_line "after the switch at $recent, less than the hour a user the auth service answered before it may keep its grant"
expect_no_line "opened at"
done_case

new_case "a static auth.conf user that can write the bucket's keys fails the final read, each by name, and the pre-switch read names it"
# Each shape of a publish allow list that can write a key of the bucket, and four that cannot.
# shellcheck disable=SC2016 # $KV and $JS begin NATS subjects, not the shell's expansions
auth_conf "${clean_users[@]}" \
  'one-key={"publish": {"allow": ["$KV.envoy_session_consumers.s-1"]}}' \
  'every-key={"publish": {"allow": ["$KV.envoy_session_consumers.>"]}}' \
  'any-key={"publish": {"allow": ["$KV.envoy_session_consumers.*"]}}' \
  'any-bucket={"publish": {"allow": ["$KV.*.s-1"]}}' \
  'any-first={"publish": {"allow": ["*.envoy_session_consumers.>"]}}' \
  'every-kv={"publish": {"allow": ["$KV.>"]}}' \
  'everything={"publish": {"allow": [">"]}}' \
  'no-publish-list={"subscribe": {"allow": ["_INBOX.>"]}}' \
  'allowed-and-denied={"publish": {"allow": [">"], "deny": ["$KV.envoy_session_consumers.>"]}}' \
  'bucket-name={"publish": {"allow": ["$KV.envoy_session_consumers"]}}' \
  'other-bucket={"publish": {"allow": ["$KV.envoy_interests.>"]}}' \
  'msg-get={"publish": {"allow": ["$JS.API.STREAM.MSG.GET.KV_envoy_session_consumers"]}}' \
  'js-api={"publish": {"allow": ["$JS.API.>"]}}' >"$FAKE/auth.conf"
final --switched-at "$switched_text"
expect_status 1
for user in one-key every-key any-key any-bucket any-first every-kv everything no-publish-list allowed-and-denied; do
  expect_line "FAIL: auth.conf user $user ("
done
for user in auth members bucket-name other-bucket msg-get js-api; do
  expect_no_line "auth.conf user $user ("
done
expect_line "can write the keys of envoy_session_consumers: a static user skips the auth service"
pre_switch
expect_status 0
expect_last "selection-ttl-cutoff: PASS"
expect_line "STATIC WRITER: auth.conf user every-key ($(nkey 4)) can write the keys of envoy_session_consumers; not connected at either read"
expect_no_line "FAIL:"
done_case

echo "selection-ttl-cutoff.test.sh: $passed cases passed, $failed failed"
[ "$failed" -eq 0 ] && [ "$passed" -gt 0 ]
