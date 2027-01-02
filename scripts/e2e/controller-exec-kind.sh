#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/controller-rig.sh
. "$root/scripts/e2e/lib/controller-rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/kind-sandbox.sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"

note() { printf '%s\n' "$*"; }
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }

work=$(mktemp -d)
cleanup() {
  local status=$?
  trap '' INT TERM
  if ! kind_sandbox_teardown "$status" "$work" && [ "$status" -eq 0 ]; then status=1; fi
  if [ "$status" -eq 0 ]; then
    rm -rf -- "$work" || { echo "could not remove the work directory $work" >&2; status=1; }
  else
    note "Evidence: $work"
  fi
  exit "$status"
}
trap cleanup EXIT
controller_rig_unset_session
kind_sandbox_install_kind "$work"
kind_sandbox_create "legion-controller-exec-$$" "$work"

if [ "${LEGION_E2E_LEGION_BINARY:-}" ]; then
  cp -- "$LEGION_E2E_LEGION_BINARY" "$work/legion"
else
  CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go -C "$root/packages/daemon" build -o "$work/legion" ./cmd/legion
fi

k() { kind_k -n legion "$@"; }
controller_user=system:serviceaccount:legion:controller
k create serviceaccount controller
awk '
  /^  ```yaml$/ { collecting = 1; policy = ""; found = 0; next }
  /^  ```$/ { if (collecting && found) printf "%s", policy; collecting = 0; next }
  collecting {
    if ($0 ~ /name: legion-controller-<PROJECT>-exec/) found = 1
    sub(/^  /, "")
    policy = policy $0 "\n"
  }
' "$root/docs/site/src/content/docs/legion/running-legion.md" |
  sed -e 's/<PROJECT>/example/g' -e 's/<NAMESPACE>/legion/g' -e 's/<CONTROLLER_ACCOUNT>/controller/g' |
  k apply -f -
for pod in issue foreign; do
  project=example
  if [ "$pod" = foreign ]; then project=other; fi
  k run "$pod" --labels="legion.dev/project=$project" --image="$kind_busybox" --restart=Never --overrides='{"spec":{"automountServiceAccountToken":false}}' --command -- sleep 600
done
k run controller --env=LEGION_PROJECT=example --image="$kind_busybox" --restart=Never --overrides='{"spec":{"serviceAccountName":"controller","automountServiceAccountToken":true}}' --command -- sleep 600
k wait --for=condition=Ready pod/controller pod/issue pod/foreign --timeout=180s
k cp "$work/legion" controller:/tmp/legion

if k --as="$controller_user" auth can-i list pods --quiet; then
  fail 'controller can list pods'
fi
if refusal=$(k --as="$controller_user" exec foreign -c foreign -- true 2>&1); then
  fail 'Kubernetes admission allowed exec into a pod of another project'
fi
[[ $refusal == *'Forbidden'* && $refusal == *'may exec only into pods labelled legion.dev/project=example'* ]] || fail "$refusal"
note "Kubernetes admission control: $refusal"

client() { k exec -i controller -- /tmp/legion controller exec --namespace legion --pod "$@"; }
status=0
output=$(printf 'from stdin\n' | client issue --container issue -- sh -c 'cat; echo from-stderr >&2; exit 42' 2>"$work/stderr") || status=$?
[[ $status == 42 && $output == 'from stdin' ]] || fail "stream returned $status and wrote $output; stderr: $(cat "$work/stderr")"
stderr=$(cat "$work/stderr")
[[ $stderr == $'from-stderr\ncommand terminated with exit code 42' ]] || fail "unexpected stderr: $stderr"
note 'stdin reached stdout, stderr remained separate, and exit status was 42'

if refusal=$(client foreign --container foreign -- true 2>&1); then
  fail 'Legion exec reached a forbidden pod'
fi
[[ $refusal == *'is forbidden'* && $refusal == *'may exec only into pods labelled legion.dev/project=example'* ]] || fail "$refusal"
note "foreign pod control: $refusal"

k exec controller -- timeout 15 sh -ec '
  /tmp/legion controller exec --namespace legion --pod issue --container issue -- \
    sh -c "echo started; sleep 60" >/tmp/exec-started &
  pid=$!
  for i in $(seq 1 100); do
    if grep -qx started /tmp/exec-started; then
      kill -TERM "$pid"
      status=0
      wait "$pid" || status=$?
      [ "$status" = 143 ]
      exit
    fi
    sleep 0.1
  done
  kill -TERM "$pid" 2>/dev/null || true
  wait "$pid" || true
  exit 1
'
note 'SIGTERM cancelled the active stream and returned exit status 143'

k run controller-no-token --env=LEGION_PROJECT=example --image="$kind_busybox" --restart=Never --overrides='{"spec":{"serviceAccountName":"controller","automountServiceAccountToken":false}}' --command -- sleep 600
k wait --for=condition=Ready pod/controller-no-token --timeout=180s
k cp "$work/legion" controller-no-token:/tmp/legion
if refusal=$(k exec controller-no-token -- /tmp/legion controller exec --namespace legion --pod issue --container issue -- true 2>&1); then
  fail 'Legion exec succeeded without the controller ServiceAccount token'
fi
[[ $refusal == *"load the pod's Kubernetes credentials"* && $refusal == *'/serviceaccount/token'* ]] || fail "$refusal"
note "missing-token control: $refusal"

k delete validatingadmissionpolicybinding legion-controller-example-exec
for ((attempt = 0; attempt < 30; attempt++)); do
  if output=$(k --request-timeout=2s --as="$controller_user" exec foreign -c foreign -- echo without-admission 2>&1); then
    [ "$output" = without-admission ] || fail "unexpected command output: $output"
    note 'the same Kubernetes identity could exec into the foreign pod after the admission binding was removed'
    break
  fi
  sleep 0.2
done
[ "$attempt" -lt 30 ] || fail "foreign exec stayed forbidden without the admission binding: $output"
