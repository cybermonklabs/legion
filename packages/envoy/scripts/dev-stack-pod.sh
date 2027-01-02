#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../../.." && pwd)"
IMAGE="ghcr.io/cybermonklabs/legion/ci@sha256:048540b656e8e83a6928b2db38410ab1662b3ea1932c9f235363ae14c2f551de"
POD_FILES=(packages/envoy/scripts scripts/e2e/lib packages/dispatch/e2e/acceptance/dispatch-lines.jq
  packages/dispatch/e2e/preview/postgres.sh packages/dispatch/web/dist)

usage() {
  cat <<'EOF'
Usage: dev-stack-pod.sh up <name> [--minutes <n>] [--binaries <dir>]
       dev-stack-pod.sh down <name>
       dev-stack-pod.sh list

up builds Dispatch, the Envoy listener, the secrets broker, the sign-in issuer and NATS from this
checkout, uncommitted changes included, and runs them with an empty Postgres in one pod
(dev-stack.sh). With --binaries it builds none of them (below). It builds the web app only when its
sources changed after its last build. It prints the addresses and tokens. The addresses are on
127.0.0.1 of this machine, through a kubectl port-forward that runs until the stack ends. For a
stack that already runs, up only connects again: to run a new build, run down first.

With --binaries, up builds only the web app, and copies the other programs into the pod from <dir>,
whole and following symbolic links. <dir> must hold them as dev-stack.sh --build-only <dir> writes
them. So a machine that cannot run go build, such as an agent pod, can start a stack: build the
programs for Linux on the pod's CPU architecture, such as in a build Job, at this checkout's commit.
The stack then runs what that build made. To start a new stack, <dir> must hold an executable
dispatch. The pod's dev-stack.sh names each other program that <dir> lacks.

The stack is one Job, dev-<name>. A name has at most 50 lower-case letters, digits and hyphens.
Kubernetes stops and deletes the stack <n> minutes after its start (240 unless given), also when
nothing of yours runs any more. down deletes it now. list prints each stack of the namespace, its
owner and when it ends.

up and down refuse a stack of another owner. The owner is the name of this machine, or
DEV_STACK_OWNER if that is set. Whoever may read pod logs in the namespace can read the stack's
tokens, so put nothing private into a stack.

DEV_STACK_NAMESPACE is the namespace of the Jobs. DEV_STACK_CONTEXT, if set, is the kubectl context
of their cluster. The commands need kubectl. up also needs bun and curl, and go unless --binaries
is given. list also needs jq.
EOF
}

refuse() {
  echo "dev-stack-pod: $*" >&2
  exit 2
}

kube() { "${KUBE[@]}" "$@"; }

create() {
  kube create -o 'jsonpath={.metadata.uid}' -f - <<EOF
apiVersion: batch/v1
kind: Job
metadata:
  name: $JOB
  labels: {app.kubernetes.io/part-of: dev-stack, dev-stack-owner: "$OWNER"}
spec:
  activeDeadlineSeconds: $((MINUTES * 60))
  ttlSecondsAfterFinished: 60
  backoffLimit: 0
  template:
    metadata:
      annotations: {cluster-autoscaler.kubernetes.io/safe-to-evict: "false"}
    spec:
      restartPolicy: Never
      affinity:
        podAntiAffinity:
          preferredDuringSchedulingIgnoredDuringExecution:
          - weight: 100
            podAffinityTerm:
              topologyKey: kubernetes.io/hostname
              labelSelector: {matchLabels: {app.kubernetes.io/part-of: dispatch-loadtest}}
      automountServiceAccountToken: false
      enableServiceLinks: false
      securityContext: {runAsNonRoot: true, runAsUser: 1001, runAsGroup: 1001, fsGroup: 1001, seccompProfile: {type: RuntimeDefault}}
      volumes:
      - {name: work, emptyDir: {}}
      - {name: shm, emptyDir: {medium: Memory}}
      containers:
      - name: stack
        image: $IMAGE
        workingDir: /work
        env:
        - {name: HOME, value: /work}
        - {name: TMPDIR, value: /work}
        command: [bash, -euc]
        args:
        - |
          until [ -f copied ]; do sleep 1; done
          mkdir pg logs
          port=\$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')
          . packages/dispatch/e2e/preview/postgres.sh
          preview_postgres /usr/lib/postgresql/18/bin /work/pg "\$port" /work/logs
          echo "  export DISPATCH_DATABASE_URL=\$DATABASE_URL"
          exec bash packages/envoy/scripts/dev-stack.sh --binaries bin
        volumeMounts:
        - {name: work, mountPath: /work}
        - {name: shm, mountPath: /dev/shm}
        securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: [ALL]}}
        resources:
          requests: {cpu: "1", memory: 2Gi, ephemeral-storage: 4Gi}
          limits: {cpu: "1", memory: 2Gi, ephemeral-storage: 4Gi}
EOF
}

# find_own sets JOB_UID to the uid of the Job of this name, or to nothing when there is none.
find_own() {
  local found owner
  found="$(kube get job "$JOB" --ignore-not-found -o 'jsonpath={.metadata.uid} {.metadata.labels.dev-stack-owner}')"
  JOB_UID="${found%% *}"
  owner="${found#* }"
  [ -z "$JOB_UID" ] || [ "$owner" = "$OWNER" ] ||
    refuse "$JOB is a stack of ${owner:-an unknown owner}, not of $OWNER: take another name"
}

# remove deletes the Job that has JOB_UID, and no other Job that took its name since.
remove() {
  kube delete --raw "/apis/batch/v1/namespaces/$DEV_STACK_NAMESPACE/jobs/$JOB" -f - >/dev/null <<EOF
{"kind": "DeleteOptions", "apiVersion": "v1", "propagationPolicy": "Background", "preconditions": {"uid": "$JOB_UID"}}
EOF
  echo "dev-stack-pod: deleted $JOB" >&2
}

await_pod() {
  local refusal
  until POD="$(kube get pods -l "batch.kubernetes.io/controller-uid=$JOB_UID" -o name)" && [ -n "$POD" ]; do
    [ "$(kube get job "$JOB" --ignore-not-found -o 'jsonpath={.metadata.uid}{.status.conditions[*].type}')" = "$JOB_UID" ] ||
      refuse "$JOB has ended"
    refusal="$(kube get events --field-selector "involvedObject.uid=$JOB_UID,reason=FailedCreate" -o 'jsonpath={.items[*].message}')"
    case "$refusal" in
      '') sleep 1 ;;
      *'exceeded quota'*) refuse "the quota of namespace $DEV_STACK_NAMESPACE is full, so $JOB cannot start: wait for a stack to end (list), or set DEV_STACK_NAMESPACE to another namespace" ;;
      *) refuse "$JOB got no pod: $refusal" ;;
    esac
  done
}

web_is_built() {
  local page=packages/dispatch/web/dist/index.html
  [ -f "$page" ] && [ -z "$(find bun.lock packages/{contracts,design,proof-editor,dispatch/web} \
    \( -name node_modules -o -name dist \) -prune -o -newer "$page" -print -quit)" ]
}

build_web() (
  cd "$REPO_ROOT"
  if web_is_built; then exit 0; fi
  bun install --frozen-lockfile --ignore-scripts
  cd packages/dispatch
  bun run build:contracts
  bun run build:web
) >&2

build_and_copy() {
  local web failed=""
  build_web &
  web=$!
  if [ -n "$BINARIES" ]; then
    ln -s "$BINARIES" "$BUILD_DIR/bin" || failed=1
  else
    GOFLAGS=-ldflags=-w bash "$SCRIPT_DIR/dev-stack.sh" --build-only "$BUILD_DIR/bin" || failed=1
  fi
  wait "$web" || failed=1
  [ -z "$failed" ] || refuse "the build failed"
  kube wait --for=condition=Ready "$POD" --timeout=10m >&2
  tar -c -C "$REPO_ROOT" "${POD_FILES[@]}" | gzip -1 | kube exec -i "$POD" -- tar -xz -C /work
  tar -ch -C "$BUILD_DIR" bin | gzip -1 | kube exec -i "$POD" -- tar -xz -C /work
  kube exec "$POD" -- touch /work/copied
}

# answers asks with the stack's own token, so that no other server on the same port passes for it.
answers() {
  printf 'Authorization: Bearer %s' "$TOKEN" | curl -sf "$@" -H @- "$DISPATCH/api/v2/me" >/dev/null
}

up() {
  local log phase exports ports forward
  find_own
  if [ -z "$JOB_UID" ]; then
    if [ -n "$BINARIES" ]; then
      case "$BINARIES" in /*) ;; *) BINARIES="./$BINARIES" ;; esac
      [ -f "$BINARIES/dispatch" ] && [ -x "$BINARIES/dispatch" ] ||
        refuse "--binaries needs an executable dispatch in '$BINARIES'"
      BINARIES="$(CDPATH='' cd -P -- "$BINARIES" && pwd -P)"
    fi
    JOB_UID="$(create)"
    trap remove EXIT
    await_pod
    BUILD_DIR="$(mktemp -d)"
    trap 'rm -rf "$BUILD_DIR" || :; kube logs --tail=40 "$POD" >&2 || :; remove' EXIT
    build_and_copy
  else
    await_pod
    echo "dev-stack-pod: $JOB already runs; connecting to it. For a new build, run down first." >&2
  fi
  until log="$(kube logs "$POD")" && grep -q 'Press Ctrl-C' <<<"$log"; do
    phase="$(kube get "$POD" -o 'jsonpath={.status.phase}')"
    case "$phase" in
      Succeeded | Failed) refuse "$JOB stopped before it was ready" ;;
      *) sleep 2 ;;
    esac
  done
  exports="$(grep -E '^  export (DISPATCH_URL|DISPATCH_TOKEN|ENVOY_URL|ENVOY_TOKEN|AGENT_SECRETS_URL|DEV_STACK_ISSUER_URL|DISPATCH_DATABASE_URL)=' <<<"$log")"
  exports="${exports/dispatch_preview/$(grep -om1 'dev_stack_dispatch_[a-z0-9]*' <<<"$log")}"
  ports="$(grep -o '127\.0\.0\.1:[0-9]*' <<<"$exports" | cut -d: -f2)"
  DISPATCH="$(sed -n 's/^  export DISPATCH_URL=//p' <<<"$exports")"
  TOKEN="$(sed -n 's/^  export DISPATCH_TOKEN=//p' <<<"$exports")"
  if ! answers --max-time 5; then
    # shellcheck disable=SC2016 # the inner bash expands its own words
    setsid bash -c 'for fd in /proc/$$/fd/*; do
      [ "${fd##*/}" -le 2 ] || eval "exec ${fd##*/}>&-"
    done
    while "${@:2}" get "$0"; do
      "${@:2}" port-forward "$0" $1 &
      "${@:2}" wait --for=delete "$0" --timeout=-1s &
      wait -n
      kill $(jobs -p)
      sleep 1
    done' "$POD" "${ports//$'\n'/ }" "${KUBE[@]}" >/dev/null 2>&1 </dev/null &
    forward=$!
    answers --retry 30 --retry-delay 1 --retry-all-errors || {
      kill -- "-$forward" 2>/dev/null || :
      refuse "$DISPATCH does not answer as $JOB: another program of this machine may have that port"
    }
  fi
  trap - EXIT
  [ -z "${BUILD_DIR:-}" ] || rm -rf "$BUILD_DIR"
  printf '%s\n' "$exports"
  echo "  sign in: $DISPATCH/auth/_dev/signin?login=ada@example.com"
}

COMMAND="${1:-}"
case "$COMMAND" in
  up | down | list) shift ;;
  --help | -h) usage; exit 0 ;;
  *) usage >&2; exit 2 ;;
esac
[ -n "${DEV_STACK_NAMESPACE:-}" ] || refuse "set DEV_STACK_NAMESPACE to the namespace of the stacks"
KUBE=(kubectl ${DEV_STACK_CONTEXT:+--context="$DEV_STACK_CONTEXT"} -n "$DEV_STACK_NAMESPACE")
MINUTES=""
BINARIES=""
if [ "$COMMAND" != list ]; then
  LC_ALL=C
  [[ "${1:-}" =~ ^[a-z0-9]([-a-z0-9]{0,48}[a-z0-9])?$ ]] ||
    refuse "$COMMAND needs the name of the stack: at most 50 lower-case letters, digits and hyphens, with no hyphen at an end"
  OWNER="${DEV_STACK_OWNER:-$(hostname)}"
  [[ "$OWNER" =~ ^[A-Za-z0-9]([-._A-Za-z0-9]{0,61}[A-Za-z0-9])?$ ]] ||
    refuse "'$OWNER' cannot be the owner of a stack: set DEV_STACK_OWNER to at most 63 letters, digits, dots, hyphens and underscores"
  JOB="dev-$1"
  shift
fi
while [ "$COMMAND" = up ] && [ "$#" -gt 0 ]; do
  case "$1" in
    --minutes)
      [ -z "$MINUTES" ] || refuse "--minutes is given twice"
      MINUTES="${2:-}"
      [[ "$MINUTES" =~ ^[1-9][0-9]{0,4}$ ]] || refuse "--minutes needs a whole number from 1 to 99999, not '$MINUTES'"
      ;;
    --binaries)
      [ -z "$BINARIES" ] || refuse "--binaries is given twice"
      BINARIES="${2:-}"
      [[ -n "$BINARIES" && "$BINARIES" != --* ]] ||
        refuse "--binaries needs a directory path (use ./ before a name beginning with --)"
      ;;
    *) break ;;
  esac
  shift 2
done
[ "$#" -eq 0 ] || refuse "unexpected argument $1"
MINUTES="${MINUTES:-240}"

case "$COMMAND" in
  up) up ;;
  down)
    find_own
    [ -n "$JOB_UID" ] || refuse "no stack $JOB in namespace $DEV_STACK_NAMESPACE"
    remove
    ;;
  list)
    kube get jobs -l app.kubernetes.io/part-of=dev-stack -o json | jq -r '.items[] | select(.status.startTime)
      | "\(.metadata.name | ltrimstr("dev-"))\towner \(.metadata.labels["dev-stack-owner"])\tends \((.status.startTime | fromdate) + .spec.activeDeadlineSeconds | todate)"'
    ;;
esac
