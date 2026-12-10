#!/usr/bin/env bash
# packages/envoy/scripts/selection-ttl-cutoff.sh pre-switch|final --context <kube-context>
#   --namespace <namespace> --statefulset <name> --ttl-commit <commit> --auth-conf <file>
#   [--switched-at <YYYY-MM-DDTHH:MM:SSZ>]
#
# The read of the writer cutoff of the session consumers' selection bucket, envoy_session_consumers:
# whether every connection of the clustered hub that may write a key of the bucket runs the build
# that writes each record with a Nats-TTL (the TTL commit, --ttl-commit, or a later one), so that no
# record without a TTL is written from then on. The auth service enforces the cutoff once its
# BROKER_NATS_REQUIRE_SELECTION_TTL is on, refusing such a connection whose client name lacks the
# word selection-ttl (cmd/cipherd/README.md, "The NATS auth service's client-name words"); this read
# confirms it from what every hub server says is connected. It has two modes, made in this order:
#
#   pre-switch  after the TTL build is deployed everywhere, before the setting is turned on. It names
#               each static user of the hub's auth.conf whose publish allow list can write the
#               bucket's keys, and what is connected as it, for the static-writer decision; a static
#               user skips the auth service, so the setting never reaches it.
#   final       at least one hour after the setting was turned on (--switched-at): the hour bounds
#               how long a user the auth service answered before the switch keeps its grant, since
#               a service's user expires with its platform token, within an hour, and the operator's
#               within 10 minutes (internal/cipher/natscallout).
#
# The read, made twice in a row, one whole read after the other: for each pod of the StatefulSet
# --namespace/--statefulset names (<name>-<ordinal>, as each hub server names itself), a kubectl
# port-forward to its monitoring port, 8222, and over it /connz?auth=true&state=open read page by
# page to its last, each next page asked from the last connection of the page before (offset +
# count - 1) so that a connection closing below a page read shifts the next page and shows, then
# /routez and /leafz. Port 8222 answers with no authentication; the read holds no NATS identity and
# reads no credential.
#
# Each connection is classed by the user the server authorized it as (authorized_user, which
# natscallout's TestTheHubReportsTheCalloutsUserAsTheConnectionsAuthorizedUser pins on a real
# nats-server): a user the auth service answered, <kind>/<id>, is a writer when
# lib/selection-ttl-cutoff-writer-kinds.json marks its kind (session for a session's token) true,
# the list natscallout's TestTheCutoffReadCountsEveryCalloutKindWhoseGrantWritesTheSelectionBucket
# holds to the grants the auth service admits in every phase of the writer hold; a static nkey user
# is mapped by its key to its user in --auth-conf, the hub's auth.conf as infra/core renders it
# (lib/legacy-subjects-gate-publishers.jq, auth_conf), and is a writer when its publish allow list
# can match a key subject $KV.envoy_session_consumers.<key> by NATS's wildcard rules, or is
# missing, empty or holds a blank entry, which allows every subject. Its deny list is not read, as
# the auth service's rule reads none: a user it would read as allowed and denied is a writer here.
#
# It passes only when all of these hold:
#   - the StatefulSet is settled (its replicas and revisions agree between its spec and status),
#     and every one of its pods answered every page of both reads;
#   - every route of every server (/routez) is to one of those pods, by the name and the id that
#     pod answered with, and no server has a leaf node (/leafz) or lists a connection that is not a
#     client's;
#   - the two reads agree: each pod answered as the same server id, and the same writer
#     connections (server id and client id) are open at both;
#   - every connection is classed: one whose user is no user of the auth.conf given, of a kind the
#     list does not classify, or that shows no user is UNKNOWN;
#   - at least one writer connection is open, and each writer connection's client name holds
#     selection-ttl as a word after its first and exactly one legion@<commit> build there, read as
#     the auth service reads a name's words (natscallout's namesWord), whatever the order of the
#     words after the first; a build's commit passes when GitHub's compare of --ttl-commit with it
#     reads ahead or identical, behind by 0, as legacy-subjects-gate.sh judges a build;
#   - final alone: the read began at least an hour after --switched-at, every writer connection
#     opened (its start) after --switched-at, and no user of --auth-conf can write the bucket's
#     keys, each that can named.
#
# It prints one line per finding, `FAIL: `, `UNKNOWN: `, `STATIC WRITER: ` (pre-switch's list of
# static writers, which alone fails nothing) or `PASS: `, and last the verdict alone,
# `selection-ttl-cutoff: PASS` (exit 0), `selection-ttl-cutoff: FAIL` (exit 1) when any condition
# fails, or `selection-ttl-cutoff: UNKNOWN` (exit 2) when nothing failed and something could not be
# read or judged. A usage error exits 2 too, reads nothing and prints the usage. No line prints a
# credential: a text the cluster or a server answers is printed with any URL's user information
# masked and its control characters escaped (lib/legacy-subjects-gate-forms.jq, printable).
#
# It needs bash 4, kubectl (signed in to --context with get of the StatefulSet and create of
# pods/portforward in --namespace), jq, curl and date; and gh, signed in with read access to
# cybermonklabs/legion, to judge each build a writer names (without it each build is UNKNOWN).
set -euo pipefail

usage() {
  [ -z "${1:-}" ] || echo "selection-ttl-cutoff.sh: $1" >&2
  echo "usage: selection-ttl-cutoff.sh pre-switch|final --context <kube-context> --namespace <namespace> --statefulset <name> --ttl-commit <commit> --auth-conf <file> [--switched-at <time>]" >&2
  echo "  pre-switch is the read before BROKER_NATS_REQUIRE_SELECTION_TTL is turned on, final the read at least an hour after" >&2
  echo "  <kube-context> is the kubectl context of the cluster the hub runs in" >&2
  echo "  <namespace> and <name> name the hub's StatefulSet, whose pods are its servers" >&2
  echo "  <commit> is the full commit of the build that writes every record of envoy_session_consumers with a Nats-TTL" >&2
  echo "  <file> is the hub's auth.conf, as the StatefulSet's pods mount it" >&2
  echo "  <time> (final alone) is when the setting was turned on, in UTC: YYYY-MM-DDTHH:MM:SSZ" >&2
  exit 2
}

mode=""
case "${1:-}" in
  pre-switch | final) mode=$1; shift ;;
  *) usage "the first argument is the read's mode, pre-switch or final" ;;
esac
context=""
namespace=""
statefulset=""
ttl_commit=""
auth_conf=""
switched_at=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    --context) [ "$#" -ge 2 ] || usage "--context takes a value"; context=$2; shift 2 ;;
    --namespace) [ "$#" -ge 2 ] || usage "--namespace takes a value"; namespace=$2; shift 2 ;;
    --statefulset) [ "$#" -ge 2 ] || usage "--statefulset takes a value"; statefulset=$2; shift 2 ;;
    --ttl-commit) [ "$#" -ge 2 ] || usage "--ttl-commit takes a value"; ttl_commit=$2; shift 2 ;;
    --auth-conf) [ "$#" -ge 2 ] || usage "--auth-conf takes a value"; auth_conf=$2; shift 2 ;;
    --switched-at) [ "$#" -ge 2 ] || usage "--switched-at takes a value"; switched_at=$2; shift 2 ;;
    *) usage "unknown argument $1" ;;
  esac
done
[ -n "$context" ] || usage "--context <kube-context> is required: the read reads no cluster it was not named"
[[ $namespace =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ ]] || usage "--namespace '$namespace' is not a Kubernetes namespace name"
[[ $statefulset =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ ]] || usage "--statefulset '$statefulset' is not a Kubernetes object name"
[[ $ttl_commit =~ ^[0-9a-f]{40}$ ]] ||
  usage "--ttl-commit '$ttl_commit' is not a full commit id (40 lowercase hex digits): GitHub's compare resolves any ref, so a branch would compare as wherever it points now"
[ -n "$auth_conf" ] || usage "--auth-conf <file> is required: the hub's static users skip the auth service, and the read classes them from it"
[ -f "$auth_conf" ] && [ -r "$auth_conf" ] || usage "--auth-conf $auth_conf is no file the read can read"
switched_epoch=null
if [ "$mode" = final ]; then
  [[ $switched_at =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ ]] ||
    usage "final takes --switched-at <time>, when BROKER_NATS_REQUIRE_SELECTION_TTL was turned on, as YYYY-MM-DDTHH:MM:SSZ"
else
  [ -z "$switched_at" ] || usage "pre-switch takes no --switched-at: it has no connection-time condition"
fi
for tool in kubectl jq curl date; do
  command -v "$tool" >/dev/null 2>&1 || usage "$tool is required and is not on PATH"
done
if [ "$mode" = final ]; then
  switched_epoch=$(jq -rn --arg t "$switched_at" '$t | fromdateiso8601' 2>/dev/null) || usage "--switched-at $switched_at is no time"
fi

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
readonly here mode context namespace statefulset ttl_commit auth_conf switched_at switched_epoch
readonly judge="$here/lib/selection-ttl-cutoff-judge.jq"
readonly writer_kinds="$here/lib/selection-ttl-cutoff-writer-kinds.json"
# Each hub server's monitoring port (infra/gcp's clustered hub, http_port).
readonly monitor_port=8222
# nats-server's own default /connz page (DefaultConnListSize), and the most pages one server's list
# is read in.
readonly page_limit=1024
readonly max_pages=64
# How long a port-forward has to name its local port.
readonly forward_wait=20
# The builds GitHub is asked about in one read: one per release and image in use.
readonly max_builds=40

work=$(mktemp -d)
readonly work
fwd_pid=""

# first_line prints the first line of a file that is not blank, or nothing.
first_line() {
  awk 'NF {print; exit}' "$1"
}

# stop_forward ends the running port-forward, if any.
stop_forward() {
  [ -n "$fwd_pid" ] || return 0
  kill "$fwd_pid" 2>/dev/null || true
  wait "$fwd_pid" 2>/dev/null || true
  fwd_pid=""
}

# shellcheck disable=SC2329 # cleanup runs through the EXIT trap below
cleanup() {
  stop_forward
  rm -rf "$work"
}
trap cleanup EXIT

# forward POD starts a kubectl port-forward from a local port of 127.0.0.1 to POD's monitoring port
# and sets fwd_port to the local port once kubectl names it, or fwd_error to why it did not.
forward() {
  local pod=$1 deadline
  fwd_port=""
  fwd_error=""
  : >"$work/forward.out"
  : >"$work/forward.err"
  kubectl --context "$context" -n "$namespace" port-forward --address 127.0.0.1 "pod/$pod" ":$monitor_port" \
    >"$work/forward.out" 2>"$work/forward.err" </dev/null &
  fwd_pid=$!
  deadline=$((SECONDS + forward_wait))
  while :; do
    fwd_port=$(sed -n '/^Forwarding from 127\.0\.0\.1:[0-9][0-9]* -> /{s/^Forwarding from 127\.0\.0\.1:\([0-9][0-9]*\) -> .*$/\1/p;q;}' "$work/forward.out")
    [ -z "$fwd_port" ] || return 0
    if ! kill -0 "$fwd_pid" 2>/dev/null; then
      wait "$fwd_pid" 2>/dev/null || true
      fwd_pid=""
      fwd_error="kubectl port-forward to its port $monitor_port ended before it forwarded: $(first_line "$work/forward.err")"
      return 0
    fi
    if [ "$SECONDS" -ge "$deadline" ]; then
      stop_forward
      fwd_error="kubectl port-forward to its port $monitor_port named no local port within $forward_wait s: $(first_line "$work/forward.err")"
      return 0
    fi
    sleep 0.2
  done
}

# fetch PATH FILE reads PATH of the forwarded monitoring port into FILE, and sets fetch_error to why
# it is no JSON object read whole, or "".
fetch() {
  local status=""
  fetch_error=""
  if status=$(curl -sS --max-time 15 -o "$2" -w '%{http_code}' "http://127.0.0.1:$fwd_port$1" 2>"$work/curl.err") && [ "$status" = 200 ]; then
    jq -e 'type == "object"' "$2" >/dev/null 2>&1 || fetch_error="its ${1%%\?*} answered no JSON object"
  else
    fetch_error="its ${1%%\?*} could not be read: ${status:+HTTP $status }$(first_line "$work/curl.err")"
  fi
}

# read_pod READ POD reads POD's server once (its /connz to the last page, /routez and /leafz) and
# writes what it read as one JSON line to read-READ.jsonl: {pod, connz: [page...], routez, leafz},
# each page cut to what the judgement reads, or {pod, error}.
read_pod() {
  local n=$1 pod=$2 dir="$work/read-$1/$2" error="" offset=0 page=0 info total got
  mkdir -p "$dir"
  : >"$dir/connz.jsonl"
  forward "$pod"
  if [ -n "$fwd_error" ]; then
    error=$fwd_error
  else
    while :; do
      page=$((page + 1))
      if [ "$page" -gt "$max_pages" ]; then
        error="its /connz runs past $max_pages pages of $page_limit"
        break
      fi
      fetch "/connz?auth=true&state=open&offset=$offset&limit=$page_limit" "$dir/page.json"
      if [ -n "$fetch_error" ]; then
        error="$fetch_error (offset $offset)"
        break
      fi
      if ! info=$(jq -r 'if (.total | type) == "number" and (.offset | type) == "number" and (.connections | type) == "array"
          and all(.connections[]; type == "object") then "\(.total) \(.connections | length)" else error("no page") end' "$dir/page.json" 2>/dev/null); then
        error="its /connz at offset $offset answered no page of connections"
        break
      fi
      jq -c '{server_id, total, offset, connections: [.connections[] | {cid, kind, name, start, authorized_user}]}' "$dir/page.json" >>"$dir/connz.jsonl"
      total=${info% *}
      got=${info#* }
      [ "$((offset + got))" -lt "$total" ] || break
      if [ "$got" -lt 2 ]; then
        error="its /connz at offset $offset listed $got of its $total connections, so no next page can begin at its last"
        break
      fi
      offset=$((offset + got - 1))
    done
    if [ -z "$error" ]; then
      fetch /routez "$dir/routez.json"
      error=$fetch_error
    fi
    if [ -z "$error" ]; then
      fetch /leafz "$dir/leafz.json"
      error=$fetch_error
    fi
    stop_forward
  fi
  if [ -n "$error" ]; then
    jq -cn --arg pod "$pod" --arg error "$error" '{pod: $pod, error: $error}' >>"$work/read-$n.jsonl"
  else
    jq -cn --arg pod "$pod" --slurpfile connz "$dir/connz.jsonl" --slurpfile routez "$dir/routez.json" --slurpfile leafz "$dir/leafz.json" \
      '{pod: $pod, connz: $connz, routez: $routez[0], leafz: $leafz[0]}' >>"$work/read-$n.jsonl"
  fi
}

started_at=$(date -u +%s)

# --- the StatefulSet's pods, the servers that must each answer ----------------------------------
set_error=""
: >"$work/pods"
if kubectl --context "$context" --request-timeout=60s -n "$namespace" get statefulset "$statefulset" -o json >"$work/set.json" 2>"$work/set.err"; then
  if ! jq -r -e '(.spec.replicas // 1) as $want | (.metadata.name // "") as $name
      | if (.status.replicas // -1) != $want or (.status.currentRevision // "") != (.status.updateRevision // "") or $name == "" or $want < 1
        then error("changing") else range(0; $want) | "\($name)-\(.)" end' "$work/set.json" >"$work/pods" 2>/dev/null; then
    set_error="the StatefulSet $namespace/$statefulset is no settled set of servers (its replicas or revisions differ between its spec and its status, or it cannot be read)"
    : >"$work/pods"
  fi
else
  set_error="the StatefulSet $namespace/$statefulset could not be read: $(first_line "$work/set.err")"
fi

# --- the two reads -------------------------------------------------------------------------------
for n in 1 2; do
  : >"$work/read-$n.jsonl"
  while IFS= read -r pod; do
    read_pod "$n" "$pod"
  done <"$work/pods"
done

jq -n --arg mode "$mode" --arg commit "$ttl_commit" --argjson switched "$switched_epoch" --arg switched_text "$switched_at" \
  --argjson started "$started_at" --arg namespace "$namespace" --arg statefulset "$statefulset" \
  --arg set_error "$set_error" --rawfile pods "$work/pods" --rawfile auth "$auth_conf" --slurpfile kinds "$writer_kinds" \
  --slurpfile first "$work/read-1.jsonl" --slurpfile second "$work/read-2.jsonl" '
  {mode: $mode, ttl_commit: $commit, switched_at: $switched, switched_text: $switched_text, started_at: $started,
   namespace: $namespace, statefulset: $statefulset,
   set: {error: (if $set_error == "" then null else $set_error end), pods: ($pods | split("\n") | map(select(length > 0)))},
   auth: $auth, kinds: $kinds[0], reads: [$first, $second], builds: {}}' >"$work/input.json"

# --- each build a writer names, judged by GitHub's compare with the TTL commit --------------------
jq -r -L "$here/lib" --arg stage builds -f "$judge" "$work/input.json" >"$work/builds" 2>/dev/null || : >"$work/builds"
: >"$work/verdicts.jsonl"
builds=$(wc -l <"$work/builds")
while IFS= read -r commit; do
  if [ "$((builds))" -gt "$max_builds" ]; then
    verdict=$(jq -cn --argjson n "$((builds))" --argjson max "$max_builds" '{verdict: "unknown", detail: "the writers name \($n) builds, more than the \($max) this read asks GitHub about"}')
  elif ! command -v gh >/dev/null 2>&1; then
    verdict='{"verdict": "unknown", "detail": "gh is not on PATH, so GitHub was not asked"}'
  elif gh api "repos/cybermonklabs/legion/compare/$ttl_commit...$commit" --jq '{status, behind_by}' >"$work/compare" 2>"$work/compare.err" </dev/null; then
    verdict=$(jq -c -s --arg head "$commit" --arg commit "$ttl_commit" '
      if length == 1 then .[0] else error("not one document") end
      | if (.status == "ahead" or .status == "identical") and .behind_by == 0 then {verdict: "pass", detail: "\($head) is \(.status) of \($commit)"}
        elif .status == "behind" or .status == "diverged" then {verdict: "fail", detail: "\($head) is \(.status) \(if .status == "behind" then "" else "from " end)\($commit) (behind by \(.behind_by))"}
        else {verdict: "unknown", detail: "GitHub compared \($head) with \($commit) as \(.status // "nothing")"} end' "$work/compare" 2>/dev/null) ||
      verdict='{"verdict": "unknown", "detail": "GitHub'"'"'s compare answered no status"}'
  else
    verdict=$(jq -cn --arg head "$commit" --arg error "$(first_line "$work/compare.err")" '{verdict: "unknown", detail: "GitHub could not compare \($head): \($error)"}')
  fi
  jq -cn --arg commit "$commit" --argjson verdict "$verdict" '{key: $commit, value: $verdict}' >>"$work/verdicts.jsonl"
done <"$work/builds"
jq --slurpfile verdicts "$work/verdicts.jsonl" '.builds = ($verdicts | from_entries)' "$work/input.json" >"$work/input.tmp" &&
  mv "$work/input.tmp" "$work/input.json"

# --- the judgement ---------------------------------------------------------------------------------
# A judgement that fails on what it was given is a read that could not be judged: UNKNOWN, with a
# line naming the failure, never a bare jq exit.
if ! jq -L "$here/lib" --arg stage judge -f "$judge" "$work/input.json" >"$work/judgement.json" 2>"$work/judge.err"; then
  echo "UNKNOWN: the judgement could not read what the read read: $(first_line "$work/judge.err" | tr -d '\n' | tr -c '[:print:]' '?')"
  echo "selection-ttl-cutoff: UNKNOWN"
  exit 2
fi
jq -r '.lines[]' "$work/judgement.json"
case "$(jq -r .verdict "$work/judgement.json")" in
  pass) echo "selection-ttl-cutoff: PASS"; exit 0 ;;
  fail) echo "selection-ttl-cutoff: FAIL"; exit 1 ;;
  *) echo "selection-ttl-cutoff: UNKNOWN"; exit 2 ;;
esac
