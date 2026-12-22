#!/usr/bin/env bash
# On demand, never in CI: it captures the fixtures the daemon's tests read, from a real API server on
# a kind cluster of its own. Run it by hand as scripts/e2e/README.md's "On-demand proofs" says.
# Kubernetes' answers to the writes of the gateway-class mark, captured from a real API server on a
# throwaway kind cluster. Legion's daemon writes the pod-template label
# `legion.dev/gateway-class: high` and its counter annotation `legion.dev/gateway-class-seq` on an
# Agent Sandbox Sandbox with JSON patches that test the Sandbox's uid and the counter it read (or
# its resourceVersion), and it branches on what the API server answers. The daemon's mark-write
# tests read these answers, so they hold the daemon to what a real API server sends, not to what a
# test's author expects it to send.
#
# On lib/kind-sandbox.sh's cluster, with Agent Sandbox v1.0.3 and no gVisor, it creates the Sandbox
# of packages/daemon/internal/runtime/sandbox/testdata/patch-answers/root-marked-sandbox.json in the
# legion namespace: the golden `root` manifest, marked `high` at counter "1" and Suspended, so no
# pod runs. Then it captures these answers, each one request that curl sends through
# `kubectl proxy`:
#   stored-template              a GET of the Sandbox after its create: the Sandbox as the API
#                                server stores it
#   test-failed-seq              a JSON patch whose first op tests the counter annotation at a
#                                stale "0"
#   test-failed-uid              a JSON patch whose first op tests /metadata/uid at another uid
#   test-failed-resourceversion  a JSON patch whose first op tests /metadata/resourceVersion at an
#                                earlier version of the Sandbox
#   admission-denied             a patch that takes the label off, which a
#                                ValidatingAdmissionPolicy and its binding deny
#   forbidden                    a patch sent as the ServiceAccount legion/no-grant, which no grant
#                                lets patch a Sandbox, so RBAC refuses it
#   not-found                    a patch of a Sandbox name the API server does not hold
#   already-exists               a create of the Sandbox again, whose name the API server holds
#   too-many-requests            a GET that API Priority and Fairness rejects
# Before each refused write it checks that the write's preconditions hold (the Sandbox is the one
# it created, its counter reads "1"), and after it that the Sandbox is unchanged. Each check prints
# `== <name>`, what it observed and `ok <name> (<s>s)`; the first that fails ends the run non-zero,
# naming it, and a capture answered with another status than its own names that status and the
# body.
#
# Each answer is SANDBOX_PATCH_ANSWERS_EVIDENCE_DIR/<name>.json:
#   {"code": <the HTTP status>, "headers": {<Retry-After and Content-Type, where sent>},
#    "body": <the body parsed as JSON, or the string sent where it is no JSON>}
# The directory also gets root-marked-sandbox.json, versions.txt (kind, the node's kubelet, the API
# server and Agent Sandbox) and the run's transcript. SANDBOX_PATCH_ANSWERS_EVIDENCE_DIR must be
# set, since the run is a capture whose files a person commits.
#
# e2e.yaml runs it on a GitHub-hosted runner, on
#   gh workflow run e2e.yaml -R cybermonklabs/legion --ref <branch> -f script=sandbox-patch-answers-kind
# and .github/e2e-scripts.json marks it dispatch_only: a person runs it when the answers must be
# refreshed, and a label run or the nightly would prove nothing by it. Take its evidence with
# `gh run download <run> -R cybermonklabs/legion`, copy the input and the answers over
# packages/daemon/internal/runtime/sandbox/testdata/patch-answers/, and name the run in that
# directory's README.md, which is where the answers are committed. Or run it from a checkout on an
# amd64 (x86_64) Linux host, which kind's binary needs, with docker, kubectl, jq and curl 7.68 or
# later, as
#   SANDBOX_PATCH_ANSWERS_EVIDENCE_DIR=<dir> bash scripts/e2e/sandbox-patch-answers-kind.sh
# It always installs kind v0.33.0 by sha256 and makes the cluster on kindest/node:v1.37.0 as
# .github/ci-images.yaml copies it by digest (lib/kind-sandbox.sh's kind_sandbox_install_kind), so
# the answers come from the versions that README names, whatever kind the host carries. Every
# kubectl call names the cluster's kubeconfig and context, so the caller's kubeconfig is never
# read, and the cluster and every `kubectl proxy` of the run go on any exit.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
evidence=${SANDBOX_PATCH_ANSWERS_EVIDENCE_DIR:-}
if [ -z "$evidence" ]; then
  echo "FAIL setup: SANDBOX_PATCH_ANSWERS_EVIDENCE_DIR is unset; set it to the directory the answers go to" >&2
  exit 1
fi
mkdir -p "$evidence"
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
# shellcheck source-path=SCRIPTDIR source=lib/kind-sandbox.sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"

fixture=$root/packages/daemon/internal/runtime/sandbox/testdata/patch-answers/root-marked-sandbox.json
sandboxes=/apis/agents.x-k8s.io/v1beta1/namespaces/legion/sandboxes
# The mark's two keys as a JSON patch's paths, where RFC 6901 writes the `/` of a key as `~1`.
class_path=/spec/podTemplate/metadata/labels/legion.dev~1gateway-class
seq_path=/spec/podTemplate/metadata/annotations/legion.dev~1gateway-class-seq
# The uid test-failed-uid tests: no Sandbox's, so the answer is the same on every run.
other_uid=00000000-0000-0000-0000-000000000000
policy=legion-patch-answers-gateway-class
apf_level=legion-patch-answers-reject

cluster=legion-patch-answers-$$
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-patch-answers.$$.XXXXXXXX")
mkdir "$work/answers"
proxies=()
check=setup
started=$SECONDS
check_started=$SECONDS

begin() { check=$1; check_started=$SECONDS; echo "== $check"; }
note() { echo "   $*"; }
pass() { echo "ok $check ($((SECONDS - check_started))s)"; }
fail() { echo "FAIL $check: $*" >&2; exit 1; }

# cleanup stops each kubectl proxy, tears the run down and prints its last line through
# lib/run-verdict.sh: PASS only for a run that reached run_end, the script's last statement.
cleanup() {
  local status=$? pid
  for pid in "${proxies[@]}"; do
    kill "$pid" 2>/dev/null || true
  done
  kind_sandbox_teardown "$(run_status "$status")" "$evidence"
  rm -rf "$work"
  run_verdict "$status" \
    "sandbox patch answers kind e2e: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "sandbox patch answers kind e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}
trap cleanup EXIT

# proxy NAME [KUBECTL FLAG…] starts `kubectl proxy`, with kind_k's kubeconfig and context and each
# FLAG, on a port of 127.0.0.1 the kernel picks, and sets port to it. kubectl is started itself
# rather than through kind_k: a function sent to the background runs in a subshell, and the EXIT
# trap's kill of that subshell would leave its kubectl serving.
proxy() {
  local name=$1 log=$work/proxy-$1.log pid
  shift
  kubectl --kubeconfig "$kind_kubeconfig" --context "$kind_context" "$@" proxy --address=127.0.0.1 --port=0 >"$log" 2>&1 &
  pid=$!
  proxies+=("$pid")
  port=
  for _ in $(seq 1 60); do
    port=$(sed -n 's/^Starting to serve on .*:\([0-9][0-9]*\)$/\1/p' "$log")
    [ -z "$port" ] || break
    kill -0 "$pid" 2>/dev/null || fail "kubectl proxy $name exited: $(cat "$log")"
    sleep 0.5
  done
  [ -n "$port" ] || fail "kubectl proxy $name named no port within 30s: $(cat "$log")"
  note "kubectl proxy $name${*:+ ($*)} serves on 127.0.0.1:$port"
}

# header FILE NAME prints the value of the header NAME, in any case, of the last answer in FILE, a
# curl -D file, or nothing where that answer has none.
header() {
  awk -v want="${2,,}" '
    { sub(/\r$/, "") }
    /^HTTP\// { value = "" }
    { at = index($0, ":") }
    at > 1 && tolower(substr($0, 1, at - 1)) == want { value = substr($0, at + 1); sub(/^[ \t]+/, "", value) }
    END { print value }' "$1"
}

# answer NAME CODE HEADERS BODY writes $work/answers/NAME.json: the answer whose status is CODE,
# whose headers are those of the last answer in HEADERS, a curl -D file, and whose body is the file
# BODY, as {"code", "headers" (Retry-After and Content-Type, where sent), "body" (parsed as JSON,
# or the string sent where it is no JSON)}.
answer() {
  jq -n --argjson code "$2" --rawfile headers "$3" --rawfile body "$4" '
    ($headers | gsub("\r"; "") | split("\n\n") | map(select(test("\\S"))) | last // "" | split("\n")[1:]) as $lines
    | def sent($name): [$lines[] | select(ascii_downcase | startswith(($name | ascii_downcase) + ":")) | sub("^[^:]*:[ \t]*"; "")] | last;
    {code: $code,
     headers: ([("Retry-After", "Content-Type") as $name | sent($name) | select(. != null) | {($name): .}] | add // {}),
     body: (try ($body | fromjson) catch $body)}' >"$work/answers/$1.json"
}

# send NAME BASE METHOD PATH [CONTENT-TYPE FILE] sends one request to BASE, a proxy's address,
# with the file FILE as its body, writes its answer as answer does and sets code to its status.
send() {
  local name=$1 base=$2 method=$3 path=$4 type=${5:-} data=${6:-} args
  args=(-sS -X "$method" -D "$work/answers/$name.headers" -o "$work/answers/$name.body" -w '%{http_code}')
  [ -z "$type" ] || args+=(-H "Content-Type: $type" --data-binary "@$data")
  : >"$work/answers/$name.headers"
  : >"$work/answers/$name.body"
  code=$(curl "${args[@]}" "$base$path") || fail "$method $path: curl exited $?"
  [[ $code =~ ^[1-5][0-9][0-9]$ ]] || fail "$method $path: curl read no status ($code)"
  answer "$name" "$code" "$work/answers/$name.headers" "$work/answers/$name.body"
}

# capture NAME WANT BASE METHOD PATH [CONTENT-TYPE FILE] sends the request as send does and keeps
# its answer as NAME.json of the evidence directory; it fails, naming the status and the body,
# unless the status is WANT.
capture() {
  local name=$1 want=$2
  shift 2
  send "$name" "$@"
  [ "$code" = "$want" ] || fail "$2 $3 answered $code, want $want: $(cat "$work/answers/$name.body")"
  cp "$work/answers/$name.json" "$evidence/$name.json"
  note "$2 $3 → $code, headers $(jq -c .headers "$evidence/$name.json"), body $(jq -c '.body | if type == "object" and .kind == "Status" then {reason, message} elif type == "object" then {kind, name: .metadata.name, uid: .metadata.uid} else . end' "$evidence/$name.json")"
}

# read_sandbox FILE writes the Sandbox as the API server holds it now to FILE, read through the
# admin proxy.
read_sandbox() {
  curl -fsS -o "$1" "$admin$sandboxes/$name" || fail "GET $sandboxes/$name: curl exited $?"
}

# marked FILE fails unless the Sandbox read into FILE is the one the run created (its uid), marked
# `high` at counter "1", which a refused write's own tests rely on, and sets now_version to its
# resourceVersion.
marked() {
  local got now_uid now_class now_seq
  got=$(jq -r '[.metadata.uid, (.spec.podTemplate.metadata.labels["legion.dev/gateway-class"] // "none"), (.spec.podTemplate.metadata.annotations["legion.dev/gateway-class-seq"] // "none"), .metadata.resourceVersion] | join(" ")' "$1") ||
    fail "the Sandbox read into $1 is no JSON: $(cat "$1")"
  read -r now_uid now_class now_seq now_version <<<"$got"
  if [ "$now_uid" != "$uid" ] || [ "$now_class" != high ] || [ "$now_seq" != 1 ]; then
    fail "the Sandbox is not the one the run created, marked high at counter 1: uid $now_uid (the run's $uid), label $now_class, counter $now_seq"
  fi
  note "the Sandbox: uid $now_uid, resourceVersion $now_version, label $now_class, counter $now_seq"
}

# unchanged BEFORE fails unless the Sandbox read now has the uid, generation and spec of BEFORE, a
# read made before a refused write, so the refusal changed nothing. A write of the Sandbox's status
# by Agent Sandbox's controller moves its resourceVersion and none of the three.
unchanged() {
  local state='{uid: .metadata.uid, generation: .metadata.generation, label: .spec.podTemplate.metadata.labels["legion.dev/gateway-class"], counter: .spec.podTemplate.metadata.annotations["legion.dev/gateway-class-seq"]}'
  read_sandbox "$work/after.json"
  jq -e --slurpfile before "$1" '[$before[0], .] | map({uid: .metadata.uid, generation: .metadata.generation, spec}) | .[0] == .[1]' "$work/after.json" >/dev/null ||
    fail "the refused write changed the Sandbox: it was $(jq -c "$state" "$1"), it is $(jq -c "$state" "$work/after.json")"
  note "the Sandbox is unchanged: $(jq -c "$state" "$work/after.json")"
}

# level_manifest SHARES prints the PriorityLevelConfiguration the requests of legion/apf-limited go
# to: Limited, rejecting what it cannot seat rather than queueing it, with SHARES nominal concurrency
# shares, none lent and none borrowed. flowcontrol v1 takes zero shares: such a level has no seat
# of its own.
level_manifest() {
  cat <<EOF
apiVersion: flowcontrol.apiserver.k8s.io/v1
kind: PriorityLevelConfiguration
metadata:
  name: $apf_level
spec:
  type: Limited
  limited:
    nominalConcurrencyShares: $1
    lendablePercent: 0
    borrowingLimitPercent: 0
    limitResponse:
      type: Reject
EOF
}

# burst URL N sends N GETs of URL at once, as the parallel transfers of one curl, each on a
# connection of its own, and sets refused to the first one answered 429, the path of its headers
# and body without their .headers and .body, or to nothing. $work/burst/codes holds a line
# "<n> <status>" for each GET.
burst() {
  local url=$1 n=$2 at args=()
  rm -rf "$work/burst"
  mkdir "$work/burst"
  for at in $(seq 1 "$n"); do
    [ "$at" -eq 1 ] || args+=(--next)
    args+=(-sS -D "$work/burst/$at.headers" -o "$work/burst/$at.body" -w "$at %{http_code}\n" "$url")
  done
  curl --parallel --parallel-immediate --parallel-max "$n" "${args[@]}" >"$work/burst/codes" ||
    note "curl exited $? on the burst"
  at=$(awk '$2 == 429 { print $1; exit }' "$work/burst/codes")
  refused=${at:+$work/burst/$at}
}

begin prerequisites
[ "$(uname -m)" = x86_64 ] || fail "the capture runs on amd64 (x86_64) only, since the kind binary it installs is amd64; this host is $(uname -m)"
for tool in docker kubectl curl jq sha256sum; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
[[ $(curl --help all 2>/dev/null) == *--parallel-immediate* ]] ||
  fail "this curl has no --parallel-immediate, which too-many-requests sends its GETs with; install curl 7.68 or later"
kind_sandbox_install_kind "$work"
note "kind $("$kind_bin" version), node image $kind_node_image"
name=$(jq -r .metadata.name "$fixture")
[ "$(jq -r .spec.operatingMode "$fixture")" = Suspended ] || fail "$fixture is not Suspended, and the capture starts no pod"
cp "$fixture" "$evidence/root-marked-sandbox.json"
note "the input: $fixture, Sandbox $name"
pass

begin cluster
kind_sandbox_create "$cluster" "$work"
pass

begin agent-sandbox
kind_sandbox_install_agent_sandbox "$work"
agent_sandbox_version=${kind_agent_sandbox_url%/*}
agent_sandbox_version=${agent_sandbox_version##*/}
kubelet=$(kind_k get node "$kind_node" -o jsonpath='{.status.nodeInfo.kubeletVersion}')
server=$(kind_k get --raw /version | jq -r .gitVersion)
controller=$(kind_k -n agent-sandbox-system get deployment agent-sandbox-controller -o jsonpath='{.spec.template.spec.containers[*].image}')
cat >"$evidence/versions.txt" <<EOF
kind: $("$kind_bin" version)
node image: $kind_node_image
kubelet: $kubelet
api server: $server
agent sandbox: $agent_sandbox_version ($kind_agent_sandbox_url, sha256 $kind_agent_sandbox_sha256), controller image $controller
EOF
note "kubelet $kubelet, API server $server, Agent Sandbox $agent_sandbox_version (controller $controller)"
pass

begin create
# no-grant has no grant at all; apf-limited gets its grant to read Sandboxes in too-many-requests.
kind_k -n legion create serviceaccount no-grant
kind_k -n legion create serviceaccount apf-limited
proxy admin
admin=http://127.0.0.1:$port
send create "$admin" POST "$sandboxes" application/json "$fixture"
[ "$code" = 201 ] || fail "POST $sandboxes answered $code, want 201: $(cat "$work/answers/create.body")"
uid=$(jq -r .body.metadata.uid "$work/answers/create.json")
note "POST $sandboxes → 201: Sandbox $name, uid $uid, resourceVersion $(jq -r .body.metadata.resourceVersion "$work/answers/create.json")"
pass

begin stored-template
capture stored-template 200 "$admin" GET "$sandboxes/$name"
jq .body "$evidence/stored-template.json" >"$work/stored.json"
marked "$work/stored.json"
[ "$(jq -r .spec.operatingMode "$work/stored.json")" = Suspended ] || fail "the stored Sandbox is not Suspended"
pass

begin test-failed-seq
read_sandbox "$work/before.json"
marked "$work/before.json"
jq -n --arg seq "$seq_path" '[{op: "test", path: $seq, value: "0"}, {op: "replace", path: $seq, value: "2"}]' >"$work/patch.json"
note "sent: $(jq -c . "$work/patch.json")"
capture test-failed-seq 422 "$admin" PATCH "$sandboxes/$name" application/json-patch+json "$work/patch.json"
unchanged "$work/before.json"
pass

begin test-failed-uid
read_sandbox "$work/before.json"
marked "$work/before.json"
[ "$other_uid" != "$uid" ] || fail "the Sandbox's own uid is $other_uid, the uid the test names as another"
jq -n --arg uid "$other_uid" --arg seq "$seq_path" '[{op: "test", path: "/metadata/uid", value: $uid}, {op: "replace", path: $seq, value: "2"}]' >"$work/patch.json"
note "sent: $(jq -c . "$work/patch.json")"
capture test-failed-uid 422 "$admin" PATCH "$sandboxes/$name" application/json-patch+json "$work/patch.json"
unchanged "$work/before.json"
pass

begin test-failed-resourceversion
# An earlier version of the Sandbox: the one read before a write of the Sandbox's own metadata,
# which moves its resourceVersion and leaves its spec, its template and its generation as they were.
read_sandbox "$work/before.json"
marked "$work/before.json"
stale=$now_version
curl -fsS -o /dev/null -X PATCH -H 'Content-Type: application/merge-patch+json' \
  --data-binary '{"metadata":{"annotations":{"legion.dev/patch-answers":"moved"}}}' "$admin$sandboxes/$name" ||
  fail "the merge patch of the Sandbox's metadata failed: curl exited $?"
read_sandbox "$work/before.json"
marked "$work/before.json"
[ "$now_version" != "$stale" ] || fail "the Sandbox's resourceVersion stayed $stale after a write of its metadata"
jq -n --arg version "$stale" --arg seq "$seq_path" '[{op: "test", path: "/metadata/resourceVersion", value: $version}, {op: "replace", path: $seq, value: "2"}]' >"$work/patch.json"
note "sent: $(jq -c . "$work/patch.json")"
capture test-failed-resourceversion 422 "$admin" PATCH "$sandboxes/$name" application/json-patch+json "$work/patch.json"
unchanged "$work/before.json"
pass

begin admission-denied
read_sandbox "$work/before.json"
marked "$work/before.json"
# The mark taken off, the label and the counter in one patch that tests the uid and the counter:
# its tests hold on this Sandbox (marked checked them), so only admission can refuse it.
# admission-denied, forbidden and not-found send it.
jq -n --arg uid "$uid" --arg class "$class_path" --arg seq "$seq_path" \
  '[{op: "test", path: "/metadata/uid", value: $uid}, {op: "test", path: $seq, value: "1"}, {op: "remove", path: $class}, {op: "remove", path: $seq}]' >"$work/remove.json"
note "sent: $(jq -c . "$work/remove.json")"
kind_k create -f - <<EOF
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicy
metadata:
  name: $policy
spec:
  failurePolicy: Fail
  matchConstraints:
    resourceRules:
      - apiGroups: [agents.x-k8s.io]
        apiVersions: ["*"]
        operations: [UPDATE]
        resources: [sandboxes]
  variables:
    - name: before
      expression: "has(oldObject.spec.podTemplate) && has(oldObject.spec.podTemplate.metadata) && has(oldObject.spec.podTemplate.metadata.labels) && 'legion.dev/gateway-class' in oldObject.spec.podTemplate.metadata.labels ? oldObject.spec.podTemplate.metadata.labels['legion.dev/gateway-class'] : ''"
    - name: after
      expression: "has(object.spec.podTemplate) && has(object.spec.podTemplate.metadata) && has(object.spec.podTemplate.metadata.labels) && 'legion.dev/gateway-class' in object.spec.podTemplate.metadata.labels ? object.spec.podTemplate.metadata.labels['legion.dev/gateway-class'] : ''"
  validations:
    - expression: variables.after == variables.before
      message: the pod template's legion.dev/gateway-class label may not change
---
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicyBinding
metadata:
  name: $policy
spec:
  policyName: $policy
  validationActions: [Deny]
  matchResources:
    namespaceSelector:
      matchLabels:
        kubernetes.io/metadata.name: legion
EOF
# In force once a dry run of the removal is refused: a dry run goes through admission and stores
# nothing, so a try the policy does not refuse yet leaves the Sandbox as it was.
for try in $(seq 1 60); do
  send admission-probe "$admin" PATCH "$sandboxes/$name?dryRun=All" application/json-patch+json "$work/remove.json"
  [ "$code" = 200 ] || break
  sleep 1
done
[ "$code" != 200 ] || fail "the policy refused no dry run of the removal within 60 tries"
# shellcheck disable=SC2016 # a jq program: $policy is jq's --arg
denied='.body | type == "object" and ((.message // "") | contains("ValidatingAdmissionPolicy") and contains($policy))'
jq -e --arg policy "$policy" "$denied" "$work/answers/admission-probe.json" >/dev/null ||
  fail "a dry run of the removal answered $code, not the policy's refusal: $(cat "$work/answers/admission-probe.body")"
note "the policy is in force: the dry run of try $try answered $code"
capture admission-denied 422 "$admin" PATCH "$sandboxes/$name" application/json-patch+json "$work/remove.json"
jq -e --arg policy "$policy" "$denied" "$evidence/admission-denied.json" >/dev/null ||
  fail "the removal answered 422, and its message names no ValidatingAdmissionPolicy $policy: $(cat "$work/answers/admission-denied.body")"
unchanged "$work/before.json"
kind_k delete validatingadmissionpolicybinding "$policy"
kind_k delete validatingadmissionpolicy "$policy"
pass

begin forbidden
read_sandbox "$work/before.json"
marked "$work/before.json"
can=$(kind_k auth can-i patch sandboxes.agents.x-k8s.io -n legion --as=system:serviceaccount:legion:no-grant) || true
[ "$can" = no ] || fail "kubectl auth can-i patch sandboxes as legion/no-grant answers $can, want no"
note "kubectl auth can-i patch sandboxes.agents.x-k8s.io -n legion --as=system:serviceaccount:legion:no-grant → $can"
# As the account through a kubectl proxy of its own that impersonates it (kubectl's --as): the
# API server takes the impersonation from the run's admin and authorizes the request as
# system:serviceaccount:legion:no-grant, with a ServiceAccount's groups, as it would the account's
# own token. A token from `kubectl create token` would need a request outside the proxies, whose
# own credential is the admin's client certificate, so --as keeps every request on the one path.
proxy no-grant --as=system:serviceaccount:legion:no-grant
capture forbidden 403 "http://127.0.0.1:$port" PATCH "$sandboxes/$name" application/json-patch+json "$work/remove.json"
unchanged "$work/before.json"
pass

begin not-found
missing=$name-absent
send not-found-read "$admin" GET "$sandboxes/$missing"
[ "$code" = 404 ] || fail "GET $sandboxes/$missing answered $code, want 404: $(cat "$work/answers/not-found-read.body")"
note "GET $sandboxes/$missing → $code"
capture not-found 404 "$admin" PATCH "$sandboxes/$missing" application/json-patch+json "$work/remove.json"
pass

begin already-exists
read_sandbox "$work/before.json"
marked "$work/before.json"
capture already-exists 409 "$admin" POST "$sandboxes" application/json "$fixture"
[ "$(jq -r .body.reason "$evidence/already-exists.json")" = AlreadyExists ] ||
  fail "the create answered 409 for another reason than AlreadyExists: $(cat "$work/answers/already-exists.body")"
unchanged "$work/before.json"
pass

begin too-many-requests
# legion/apf-limited may read Sandboxes, so RBAC does not refuse the GETs that APF seats. The grant
# is read before the FlowSchema exists: `kubectl auth can-i --as` asks as the account, and the
# schema would send that question to the level too.
kind_k create -f - <<'EOF'
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: apf-limited
  namespace: legion
rules:
  - apiGroups: [agents.x-k8s.io]
    resources: [sandboxes]
    verbs: [get]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: apf-limited
  namespace: legion
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: apf-limited
subjects:
  - kind: ServiceAccount
    name: apf-limited
    namespace: legion
EOF
for _ in $(seq 1 30); do
  can=$(kind_k auth can-i get sandboxes.agents.x-k8s.io -n legion --as=system:serviceaccount:legion:apf-limited) || true
  [ "$can" != yes ] || break
  sleep 1
done
[ "$can" = yes ] || fail "kubectl auth can-i get sandboxes as legion/apf-limited answers $can within 30s, want yes"
note "kubectl auth can-i get sandboxes.agents.x-k8s.io -n legion --as=system:serviceaccount:legion:apf-limited → $can"
# The account's requests go to a level that seats none of them, by a FlowSchema whose
# matchingPrecedence, 50, comes before every default schema that takes a ServiceAccount's
# (service-accounts' is 9000).
shares=0
if ! made=$(level_manifest 0 | kind_k create -f - 2>&1); then
  note "the API server refuses a level of zero shares ($made); the level takes one"
  shares=1
  level_manifest 1 | kind_k create -f -
fi
kind_k create -f - <<EOF
apiVersion: flowcontrol.apiserver.k8s.io/v1
kind: FlowSchema
metadata:
  name: $apf_level
spec:
  priorityLevelConfiguration:
    name: $apf_level
  matchingPrecedence: 50
  rules:
    - subjects:
        - kind: ServiceAccount
          serviceAccount:
            name: apf-limited
            namespace: legion
      resourceRules:
        - verbs: ["*"]
          apiGroups: ["*"]
          resources: ["*"]
          namespaces: ["*"]
          clusterScope: true
EOF
schema_uid=$(kind_k get flowschema "$apf_level" -o jsonpath='{.metadata.uid}')
level_uid=$(kind_k get prioritylevelconfiguration "$apf_level" -o jsonpath='{.metadata.uid}')
proxy apf-limited --as=system:serviceaccount:legion:apf-limited
limited=http://127.0.0.1:$port
# In force once APF puts a GET as the account in the schema, which every answer it classifies
# names in X-Kubernetes-PF-FlowSchema-UID, and RBAC lets it read (200) or APF refuses it (429).
in_force() { [ "$schema" = "$schema_uid" ] && { [ "$code" = 200 ] || [ "$code" = 429 ]; }; }
for try in $(seq 1 60); do
  send apf-probe "$limited" GET "$sandboxes/$name"
  schema=$(header "$work/answers/apf-probe.headers" X-Kubernetes-PF-FlowSchema-UID)
  if in_force; then break; fi
  sleep 1
done
in_force ||
  fail "no GET as legion/apf-limited within 60 tries was the schema's and answered 200 or 429: the last answered $code, schema ${schema:-none}: $(cat "$work/answers/apf-probe.body")"
note "the schema is in force: GET $try as legion/apf-limited answered $code at $shares shares"
refused=
[ "$code" != 429 ] || refused=$work/answers/apf-probe
# APF may seat a request wider than its level's limit while the level runs none, so a lone GET at
# zero shares can pass; GETs sent at once meet one running. Where zero shares refuse none of ten
# bursts, the level takes one share and ten more bursts are sent.
round=0
while [ -z "$refused" ]; do
  round=$((round + 1))
  [ "$round" -le 20 ] || fail "no GET of twenty bursts of 100 as legion/apf-limited was answered 429"
  if [ "$round" -eq 11 ] && [ "$shares" = 0 ]; then
    kind_k patch prioritylevelconfiguration "$apf_level" --type=merge -p '{"spec":{"limited":{"nominalConcurrencyShares":1}}}'
    shares=1
    sleep 2
  fi
  burst "$limited$sandboxes/$name" 100
  note "burst $round at $shares shares: $(cut -d' ' -f2 "$work/burst/codes" | sort | uniq -c | awk '{ printf "%s answered %s; ", $1, $2 }')"
done
[ "$(header "$refused.headers" X-Kubernetes-PF-PriorityLevel-UID)" = "$level_uid" ] ||
  fail "the 429 names priority level $(header "$refused.headers" X-Kubernetes-PF-PriorityLevel-UID), not $apf_level ($level_uid)"
[ -n "$(header "$refused.headers" Retry-After)" ] || fail "the 429 carries no Retry-After: $(cat "$refused.headers")"
answer too-many-requests 429 "$refused.headers" "$refused.body"
cp "$work/answers/too-many-requests.json" "$evidence/too-many-requests.json"
note "GET $sandboxes/$name as legion/apf-limited → 429 at $shares shares, headers $(jq -c .headers "$evidence/too-many-requests.json"), body $(jq -c .body "$evidence/too-many-requests.json")"
kind_k delete flowschema "$apf_level"
kind_k delete prioritylevelconfiguration "$apf_level"
kind_k -n legion delete rolebinding,role apf-limited
pass

begin suspended
read_sandbox "$work/end.json"
marked "$work/end.json"
[ "$(jq -r .spec.operatingMode "$work/end.json")" = Suspended ] || fail "the Sandbox is no longer Suspended"
pods=$(kind_k -n legion get pods -o name)
[ -z "$pods" ] || fail "the legion namespace holds $(tr '\n' ' ' <<<"$pods")"
note "the Sandbox is still Suspended, and the legion namespace holds no pod"
pass
run_end
