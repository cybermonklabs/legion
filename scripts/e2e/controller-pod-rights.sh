#!/usr/bin/env bash
# A project's controller pod rights, proved on a throwaway kind cluster with real pod tokens. Each
# Legion project's pods run as one ServiceAccount, legion/legion-<key>-worker, which the controller
# pod legion-<key>-controller shares with the project's issue pods. A Role gives that account the
# exec into pods and the delete of Agent Sandbox Sandboxes in the legion namespace, and two
# ValidatingAdmissionPolicies admit those requests only from the controller pod, and only against
# a pod or a Sandbox of its own project. A policy tells the pods of one account apart by the user
# extra authentication.kubernetes.io/pod-name, which the API server takes from a pod's own bound
# token, so the proof sends every request with a pod's own token, never with impersonation.
#
# The grants are copies, in testdata/controller-pod-rights/, of what the deployment renders: the
# ClusterRole and ClusterRoleBinding prod-read (the pod read every worker account holds, which
# `kubectl exec` needs for its GET of the pod), the Role and RoleBinding legion-infra-controller,
# and the two policies with their bindings. Each file's first line names its source. The run applies
# the files the list testdata/controller-pod-rights/manifests names, in its order, or the list the
# file CONTROLLER_POD_RIGHTS_MANIFESTS names: a list that drops the fence or the Role is a negative
# control, and its run must fail.
#
# On lib/kind-sandbox.sh's cluster at Kubernetes 1.36 (kindest/node v1.36.4, as .github/ci-images.yaml
# copies it by digest, in place of the lib's 1.37 default), with Agent Sandbox v1.0.3 and no gVisor:
#   accounts   ServiceAccounts legion-infra-worker, legion-bet-worker and legion-sentinel-worker;
#              the sentinel account gets a Role of the harness's own, to read pods, exec and delete
#              Sandboxes, so that only a policy can refuse it
#   manifests  the listed copies, applied
#   pods       legion-infra-controller and legion-infra-infra-1 as legion-infra-worker,
#              legion-bet-bet-1 as legion-bet-worker and legion-sentinel-probe as
#              legion-sentinel-worker: busybox with kubectl v1.36.4 (pinned by sha256) mounted from
#              the node, each on the default projected token
#   sandboxes  legion-infra-infra-2 and legion-bet-bet-2, Suspended, so no pod runs for them
#   fence      where the list holds the policies: each policy's status names its generation's type
#              check, and the sentinel pod's exec into legion-infra-infra-1 and its dry-run delete of
#              legion-infra-infra-2 are each refused by name by its policy, which shows the API
#              server enforces both; where it does not, that no such policy exists
# Then the assertions, each a kubectl in one pod, run by `kubectl exec` into that pod as the
# cluster's admin, so the request inside carries that pod's own token:
#   whoami-controller, whoami-issue  `kubectl auth whoami` names legion-infra-worker with the pod
#                                    name extra of the pod it runs in
#   a1  legion-infra-controller execs into legion-infra-infra-1: served
#   a2  legion-infra-controller deletes Sandbox legion-infra-infra-2 (--dry-run=server): served
#   b1  legion-infra-controller execs into legion-bet-bet-1: refused by
#       ValidatingAdmissionPolicy 'legion-controller-pod-exec'
#   b2  legion-infra-controller deletes Sandbox legion-bet-bet-2: refused by
#       ValidatingAdmissionPolicy 'legion-controller-pod-sandbox-deletes'
#   c1  legion-infra-infra-1 execs into legion-infra-controller: refused by
#       ValidatingAdmissionPolicy 'legion-controller-pod-exec'
#   c2  legion-infra-infra-1 deletes Sandbox legion-infra-infra-2: refused by
#       ValidatingAdmissionPolicy 'legion-controller-pod-sandbox-deletes'
# Each prints one `PASS <id>: ...` or `FAIL <id>: ...` line. A served row passes only on an exit 0
# whose output holds the line its target prints (the exec) or kubectl's dry-run line (the delete);
# a refused row only on a non-zero exit whose output names its policy, so an RBAC refusal fails it.
# A kubectl that printed no exit status ran nothing, and its row fails. Every row runs; the run
# fails when any row fails or when it holds another count of rows than eight.
#
# Evidence in CONTROLLER_POD_RIGHTS_EVIDENCE_DIR, which must be set: the transcript, the list and
# each applied file's sha256 (manifests.txt), versions.txt, assertions.txt, each row's whole
# kubectl output (<id>.out), and on a failure what the cluster held.
#
# e2e.yaml runs it on a GitHub-hosted runner, on
#   gh workflow run e2e.yaml -R cybermonklabs/legion --ref <branch> -f script=controller-pod-rights
# Or run it from a checkout on an amd64 (x86_64) Linux host, which kind's binary needs, with docker,
# kubectl, jq and curl, as
#   CONTROLLER_POD_RIGHTS_EVIDENCE_DIR=<dir> bash scripts/e2e/controller-pod-rights.sh
# Every kubectl call of the host names the cluster's kubeconfig and context, so the caller's
# kubeconfig is never read, and the cluster goes on any exit.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
evidence=${CONTROLLER_POD_RIGHTS_EVIDENCE_DIR:-}
if [ -z "$evidence" ]; then
  echo "FAIL setup: CONTROLLER_POD_RIGHTS_EVIDENCE_DIR is unset; set it to the directory the evidence goes to" >&2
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

testdata=$root/scripts/e2e/testdata/controller-pod-rights
list=${CONTROLLER_POD_RIGHTS_MANIFESTS:-$testdata/manifests}
node_image=ghcr.io/cybermonklabs/legion/ci@sha256:099e049362a1526b2db71494e1947aae99bd16290d7c895f2b7ea312e3cbfaed
kubectl_url=https://dl.k8s.io/release/v1.36.4/bin/linux/amd64/kubectl
kubectl_sha256=8b8f088da2dab964f853b38464033b1be15ede2839eca751482357c45abdd05a

controller=legion-infra-controller
issue=legion-infra-infra-1
other_pod=legion-bet-bet-1
sentinel=legion-sentinel-probe
own_sandbox=legion-infra-infra-2
other_sandbox=legion-bet-bet-2
exec_policy=legion-controller-pod-exec
delete_policy=legion-controller-pod-sandbox-deletes
# The command an exec runs in its target: busybox's hostname is the pod's name, so a served exec
# prints `reached <target>`, which no refusal holds.
# shellcheck disable=SC2016 # the target pod's shell expands it, not this one
reach=(sh -c 'echo "reached $(hostname)"')

cluster=legion-controller-rights-$$
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-controller-rights.$$.XXXXXXXX")
check=setup
started=$SECONDS
check_started=$SECONDS
results=()

begin() { check=$1; check_started=$SECONDS; echo "== $check"; }
note() { echo "   $*"; }
pass() { echo "ok $check ($((SECONDS - check_started))s)"; }
fail() { echo "FAIL $check: $*" >&2; exit 1; }

cleanup() {
  local status=$?
  kind_sandbox_teardown "$(run_status "$status")" "$evidence"
  rm -rf "$work"
  run_verdict "$status" \
    "controller pod rights kind e2e: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "controller pod rights kind e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}
trap cleanup EXIT

# in_pod POD FILE ARG… runs the kubectl the node holds at /opt/kubectl/kubectl in POD with each ARG,
# so its request carries POD's own projected token, and writes to FILE what it printed, then the
# line `inner-exit=<its status>`. The `kubectl exec` that reaches POD is the harness's, as the
# cluster's admin: its own failure leaves FILE without that line.
in_pod() {
  local pod=$1 file=$2
  shift 2
  kind_k -n legion exec "$pod" -- sh -c '"$@" 2>&1; echo "inner-exit=$?"' sh /opt/kubectl/kubectl "$@" >"$file" 2>&1 || true
}

# inner_exit FILE prints the status in_pod wrote to FILE, or nothing where the kubectl in the pod
# never ran.
inner_exit() { sed -n 's/^inner-exit=\([0-9][0-9]*\)$/\1/p' "$1"; }

# flat FILE prints FILE's lines but the status line, joined by blanks, for one verdict line.
flat() { grep -v '^inner-exit=' "$1" | tr '\n' ' ' || true; }

# record VERDICT ID TEXT prints one assertion line and keeps it for assertions.txt.
record() {
  results+=("$1 $2: $3")
  echo "$1 $2: $3"
}

# served ID POD WANT WHAT ARG… runs kubectl ARG… in POD and records PASS when it exited 0 and
# printed the line WANT.
served() {
  local id=$1 pod=$2 want=$3 what=$4 out code
  shift 4
  out=$evidence/$id.out
  in_pod "$pod" "$out" "$@"
  code=$(inner_exit "$out")
  if [ -z "$code" ]; then
    record FAIL "$id" "$what: the kubectl in $pod ran nothing: $(flat "$out")"
  elif [ "$code" -eq 0 ] && grep -qxF -- "$want" "$out"; then
    record PASS "$id" "$what: served as $pod's token, printing \"$want\""
  else
    record FAIL "$id" "$what: not served as $pod's token, exit $code: $(flat "$out")"
  fi
}

# refused ID POD POLICY WHAT ARG… runs kubectl ARG… in POD and records PASS when it exited non-zero
# and its output names ValidatingAdmissionPolicy 'POLICY'.
refused() {
  local id=$1 pod=$2 policy=$3 what=$4 out code
  shift 4
  out=$evidence/$id.out
  in_pod "$pod" "$out" "$@"
  code=$(inner_exit "$out")
  if [ -z "$code" ]; then
    record FAIL "$id" "$what: the kubectl in $pod ran nothing: $(flat "$out")"
  elif [ "$code" -ne 0 ] && grep -qF -- "ValidatingAdmissionPolicy '$policy'" "$out"; then
    record PASS "$id" "$what: refused as $pod's token, exit $code: $(flat "$out")"
  else
    record FAIL "$id" "$what: exit $code as $pod's token, and no refusal by ValidatingAdmissionPolicy '$policy': $(flat "$out")"
  fi
}

# whoami ID POD records PASS when `kubectl auth whoami` in POD names legion-infra-worker with the
# pod name extra POD alone, and keeps its answer as whoami-POD.json.
whoami() {
  local id=$1 pod=$2 out code json user names
  out=$evidence/$id.out
  in_pod "$pod" "$out" auth whoami -o json
  code=$(inner_exit "$out")
  json=$(sed -n '/^{/,/^}/p' "$out")
  printf '%s\n' "$json" >"$evidence/whoami-$pod.json"
  user=$(jq -r '.status.userInfo.username // ""' <<<"$json" 2>/dev/null || true)
  names=$(jq -c '.status.userInfo.extra["authentication.kubernetes.io/pod-name"] // null' <<<"$json" 2>/dev/null || true)
  note "$pod: $(jq -c '.status.userInfo' <<<"$json" 2>/dev/null || flat "$out")"
  if [ -z "$code" ]; then
    record FAIL "$id" "kubectl auth whoami in $pod ran nothing: $(flat "$out")"
  elif [ "$code" -eq 0 ] && [ "$user" = system:serviceaccount:legion:legion-infra-worker ] && [ "$names" = "[\"$pod\"]" ]; then
    record PASS "$id" "$pod's token is $user with authentication.kubernetes.io/pod-name $names"
  else
    record FAIL "$id" "$pod's token: exit $code, user '$user', authentication.kubernetes.io/pod-name $names"
  fi
}

# pod NAME ACCOUNT starts busybox as NAME on ACCOUNT's default projected token, with the node's
# /opt/kubectl mounted at that path.
pod() {
  kind_k apply -f - <<EOF
apiVersion: v1
kind: Pod
metadata:
  name: $1
  namespace: legion
spec:
  serviceAccountName: $2
  terminationGracePeriodSeconds: 0
  containers:
    - name: main
      image: $kind_busybox
      command: ["sleep", "86400"]
      env:
        - name: HOME
          value: /tmp
      volumeMounts:
        - name: kubectl
          mountPath: /opt/kubectl
          readOnly: true
  volumes:
    - name: kubectl
      hostPath:
        path: /opt/kubectl
        type: Directory
EOF
}

# sandbox NAME creates the Suspended Sandbox NAME, for which the controller starts no pod.
sandbox() {
  kind_k apply -f - <<EOF
apiVersion: agents.x-k8s.io/v1beta1
kind: Sandbox
metadata:
  name: $1
  namespace: legion
spec:
  operatingMode: Suspended
  podTemplate:
    spec:
      containers:
        - name: main
          image: $kind_busybox
EOF
}

begin prerequisites
[ "$(uname -m)" = x86_64 ] || fail "kind's binary and kubectl's pinned build are amd64; this host is $(uname -m)"
for tool in docker kubectl jq curl sha256sum; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
[ -r "$list" ] || fail "no manifest list at $list"
manifests=()
while IFS= read -r line; do
  case $line in '' | '#'*) continue ;; esac
  [ -r "$testdata/$line" ] || fail "the list $list names $line, which $testdata does not hold"
  manifests+=("$line")
done <"$list"
[ "${#manifests[@]}" -gt 0 ] || fail "the list $list names no file"
fenced=no
for file in "${manifests[@]}"; do
  [ "$file" != legion-controller-pod-fences.yaml ] || fenced=yes
done
{
  echo "list: $list"
  for file in "${manifests[@]}"; do
    echo "$(sha256sum <"$testdata/$file" | cut -d' ' -f1)  $file  $(sed -n 1p "$testdata/$file")"
  done
} >"$evidence/manifests.txt"
note "the list applies ${manifests[*]}"
pass

begin cluster
kind_sandbox_install_kind "$work"
kind_node_image=$node_image
kind_sandbox_create "$cluster" "$work"
pass

begin agent-sandbox
kind_sandbox_install_agent_sandbox "$work"
pass

begin kubectl
curl -fsSLo "$work/kubectl" "$kubectl_url"
echo "$kubectl_sha256  $work/kubectl" | sha256sum -c -
chmod 755 "$work/kubectl"
docker exec "$kind_node" mkdir -p /opt/kubectl
docker cp "$work/kubectl" "$kind_node:/opt/kubectl/kubectl"
docker exec "$kind_node" chmod 755 /opt/kubectl/kubectl
{
  echo "kind: $("$kind_bin" version)"
  echo "node image: $kind_node_image"
  echo "kubelet: $(kind_k get node "$kind_node" -o jsonpath='{.status.nodeInfo.kubeletVersion}')"
  echo "API server: $(kind_k version -o json | jq -r .serverVersion.gitVersion)"
  echo "kubectl in the pods: $("$work/kubectl" version --client -o json | jq -r .clientVersion.gitVersion)"
  echo "Agent Sandbox: $(kind_k -n agent-sandbox-system get deployment agent-sandbox-controller -o jsonpath='{.spec.template.spec.containers[0].image}')"
} >"$evidence/versions.txt"
note "$(tr '\n' ';' <"$evidence/versions.txt")"
pass

begin accounts
kind_k -n legion create serviceaccount legion-infra-worker
kind_k -n legion create serviceaccount legion-bet-worker
kind_k -n legion create serviceaccount legion-sentinel-worker
kind_k -n legion create role controller-pod-rights-sentinel \
  --verb=get --resource=pods --verb=create,get --resource=pods/exec
kind_k -n legion patch role controller-pod-rights-sentinel --type=json \
  -p '[{"op":"add","path":"/rules/-","value":{"apiGroups":["agents.x-k8s.io"],"resources":["sandboxes"],"verbs":["delete"]}}]'
kind_k -n legion create rolebinding controller-pod-rights-sentinel \
  --role=controller-pod-rights-sentinel --serviceaccount=legion:legion-sentinel-worker
note "the sentinel's Role: $(kind_k -n legion get role controller-pod-rights-sentinel -o jsonpath='{.rules}')"
pass

begin manifests
for file in "${manifests[@]}"; do
  note "$file: $(sed -n 1p "$testdata/$file")"
  kind_k apply -f "$testdata/$file"
done
pass

begin pods
pod "$controller" legion-infra-worker
pod "$issue" legion-infra-worker
pod "$other_pod" legion-bet-worker
pod "$sentinel" legion-sentinel-worker
for name in "$controller" "$issue" "$other_pod" "$sentinel"; do
  kind_k -n legion wait --for=condition=Ready "pod/$name" --timeout=300s
done
kind_k -n legion get pods -o wide
pass

begin sandboxes
sandbox "$own_sandbox"
sandbox "$other_sandbox"
kind_k -n legion get sandboxes.agents.x-k8s.io
pass

begin fence
if [ "$fenced" = yes ]; then
  for policy in "$exec_policy" "$delete_policy"; do
    deadline=$((SECONDS + 120))
    until kind_k get validatingadmissionpolicy "$policy" -o json |
      jq -e '.status.observedGeneration == .metadata.generation and (.status | has("typeChecking"))' >/dev/null; do
      [ "$SECONDS" -lt "$deadline" ] || fail "$policy's status names no type check of its generation within 120s: $(kind_k get validatingadmissionpolicy "$policy" -o jsonpath='{.status}')"
      sleep 2
    done
    note "$policy: generation $(kind_k get validatingadmissionpolicy "$policy" -o jsonpath='{.metadata.generation}'), typeChecking $(kind_k get validatingadmissionpolicy "$policy" -o jsonpath='{.status.typeChecking}')"
  done
  deadline=$((SECONDS + 120))
  while :; do
    in_pod "$sentinel" "$work/sentinel-exec.out" -n legion exec "$issue" -- true
    in_pod "$sentinel" "$work/sentinel-delete.out" -n legion delete "sandboxes.agents.x-k8s.io/$own_sandbox" --dry-run=server
    if grep -qF "ValidatingAdmissionPolicy '$exec_policy'" "$work/sentinel-exec.out" &&
      grep -qF "ValidatingAdmissionPolicy '$delete_policy'" "$work/sentinel-delete.out"; then
      break
    fi
    [ "$SECONDS" -lt "$deadline" ] || fail "the sentinel pod was not refused by both policies within 120s: exec: $(flat "$work/sentinel-exec.out") delete: $(flat "$work/sentinel-delete.out")"
    sleep 2
  done
  note "the sentinel's exec: $(flat "$work/sentinel-exec.out")"
  note "the sentinel's delete: $(flat "$work/sentinel-delete.out")"
else
  policies=$(kind_k get validatingadmissionpolicies -o name)
  [[ $'\n'$policies$'\n' != *$'\n'validatingadmissionpolicy.admissionregistration.k8s.io/legion-controller-pod-* ]] ||
    fail "the list applies no fence, yet the cluster holds $policies"
  note "the list applies no fence, and the cluster holds no legion-controller-pod-* policy"
fi
pass

begin assertions
whoami whoami-controller "$controller"
whoami whoami-issue "$issue"
served a1 "$controller" "reached $issue" "the controller's exec into its own project's pod $issue" \
  -n legion exec "$issue" -- "${reach[@]}"
served a2 "$controller" "sandbox.agents.x-k8s.io \"$own_sandbox\" deleted from legion namespace (server dry run)" \
  "the controller's delete of its own project's Sandbox $own_sandbox" \
  -n legion delete "sandboxes.agents.x-k8s.io/$own_sandbox" --dry-run=server
refused b1 "$controller" "$exec_policy" "the controller's exec into another project's pod $other_pod" \
  -n legion exec "$other_pod" -- "${reach[@]}"
refused b2 "$controller" "$delete_policy" "the controller's delete of another project's Sandbox $other_sandbox" \
  -n legion delete "sandboxes.agents.x-k8s.io/$other_sandbox" --dry-run=server
refused c1 "$issue" "$exec_policy" "the issue pod's exec into its project's controller pod $controller" \
  -n legion exec "$controller" -- "${reach[@]}"
refused c2 "$issue" "$delete_policy" "the issue pod's delete of its own project's Sandbox $own_sandbox" \
  -n legion delete "sandboxes.agents.x-k8s.io/$own_sandbox" --dry-run=server
printf '%s\n' "${results[@]}" >"$evidence/assertions.txt"
kind_k -n legion get sandboxes.agents.x-k8s.io "$own_sandbox" "$other_sandbox" -o name
failed=0
for line in "${results[@]}"; do
  [[ $line != FAIL* ]] || failed=$((failed + 1))
done
note "${#results[@]} assertions: $((${#results[@]} - failed)) PASS, $failed FAIL"
[ "${#results[@]}" -eq 8 ] || fail "${#results[@]} assertions ran, not 8"
[ "$failed" -eq 0 ] || fail "$failed of ${#results[@]} assertions FAIL"
pass
run_end
