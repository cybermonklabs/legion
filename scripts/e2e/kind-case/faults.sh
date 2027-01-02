#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat <<'EOF'
faults.sh: faults of an issue's pod and of its node in a kind cluster, each made from outside the pod

  faults.sh sandbox|sandbox-paused|launcher-lock on|off POD
  faults.sh create-refused|old-pod-stays on|off POD
  faults.sh silent-node|silent-node-restart on [SECONDS]
  faults.sh silent-node|silent-node-restart off
  faults.sh node

"on" prints one line of JSON with the time once the fault is seen to act, and fails where it does not.
"node" prints what Kubernetes and the node itself say of the node now.

KIND_CASE_NODE is the container of the kind node. AGENT_STAGING_NAMESPACE is the namespace of the pods
(legion), and AGENT_STAGING_CONTEXT the context of kubectl. The guide is
scripts/e2e/docs/kind-case/faults.md.
EOF
}

fail() {
  printf 'faults.sh: %s\n' "$*" >&2
  exit 1
}

namespace=${AGENT_STAGING_NAMESPACE:-legion}
runsc_root=/run/containerd/runsc/k8s.io
unit=kind-fault-kubelet
quota=kind-fault-no-pods
finalizer=kind-fault/stays
order=/tmp/launcher-lock

k() { kubectl ${AGENT_STAGING_CONTEXT:+--context "$AGENT_STAGING_CONTEXT"} --request-timeout=20s -n "$namespace" "$@"; }
on_node() { timeout 60 docker exec "$KIND_CASE_NODE" "$@"; }

acts() {
  local pod='{}'
  [ -z "${POD:-}" ] || pod=$(k get pod "$POD" -o json)
  jq -cn --arg fault "$fault" --argjson at "$at" --argjson pod "$pod" --arg node "$KIND_CASE_NODE" "$@" \
    '{fault: $fault, at: $at, node: $node} +
      (if $pod.metadata then {pod: $pod.metadata.name, uid: $pod.metadata.uid, node: $pod.spec.nodeName} else {} end) +
      ($ARGS.named | del(.fault, .at, .pod, .node))'
}

sandbox_of() {
  local found
  found=$(on_node crictl pods --namespace "^$namespace\$" --name "^$1\$" --state ready -q)
  [[ $found =~ ^[0-9a-f]+$ ]] || fail "the node runs no sandbox, or more than one, of the pod $1"
  printf '%s\n' "$found"
}

process_of() {
  local found
  found=$(on_node ps -eww -o pid=,args= | awk -v id="$1" '$2 ~ /^runsc-sandbox/ && index($0, id) { print $1 }')
  [[ $found =~ ^[0-9]+$ ]] || fail "the node has no process, or more than one, of the sandbox $1"
  printf '%s\n' "$found"
}

state_of() { on_node sh -c 'sed "s/.*) //; s/ .*//" "/proc/$1/stat"' sh "$1"; }

kubelet() { on_node systemctl show kubelet.service -p MainPID --value; }

silence() {
  local seconds=$1 stop=$2 go=$3
  [[ $seconds =~ ^[0-9]+$ ]] || fail "the number of seconds is '$seconds'"
  on_node systemd-run --quiet --collect --unit="$unit" sh -c "$stop; sleep $seconds; $go"
}

node_says() {
  local node lease pid
  node=$(k get node "$KIND_CASE_NODE" -o json)
  lease=$(k -n kube-node-lease get lease "$KIND_CASE_NODE" -o json)
  pid=$(kubelet)
  jq -cn --argjson node "$node" --argjson lease "$lease" --argjson at "$(date +%s)" \
    --arg kubelet "$([ "$pid" = 0 ] && echo stopped || state_of "$pid")" '
    def seconds: sub("\\.[0-9]+Z$"; "Z") | fromdate;
    ($node.status.conditions[] | select(.type == "Ready")) as $ready
    | {at: $at, ready: $ready.status, since: ($ready.lastTransitionTime | seconds), reason: $ready.reason,
       renewed: ($lease.spec.renewTime | seconds), kubelet: $kubelet}'
}

[ "$#" -gt 0 ] || { usage >&2; exit 2; }
case $1 in -h | --help) usage; exit 0 ;; esac
: "${KIND_CASE_NODE:?is the container of the kind node}"
for tool in docker kubectl jq; do command -v "$tool" >/dev/null || fail "$tool is not on PATH"; done

fault=$1 order_of=${2:-} POD=''
at=$(date +%s)
case $fault:$order_of in
  node:) node_says; exit 0 ;;
  silent-node:on | silent-node-restart:on) seconds=${3:-120} ;;
  silent-node:off | silent-node-restart:off) ;;
  sandbox:o* | sandbox-paused:o* | launcher-lock:o* | create-refused:o* | old-pod-stays:o*)
    POD=${3:?the name of the pod}
    ;;
  *) usage >&2; exit 2 ;;
esac

case $fault:$order_of in
  sandbox:on)
    id=$(sandbox_of "$POD")
    pid=$(process_of "$id")
    on_node kill -STOP "$pid"
    [ "$(state_of "$pid")" = T ] || fail "the sandbox process $pid did not stop"
    acts --arg sandbox "$id" --argjson pid "$pid"
    ;;
  sandbox:off)
    id=$(sandbox_of "$POD")
    pid=$(process_of "$id")
    on_node kill -CONT "$pid"
    [ "$(state_of "$pid" 2>/dev/null || true)" != T ] || fail "the sandbox process $pid did not go on"
    ;;
  sandbox-paused:on)
    id=$(sandbox_of "$POD")
    on_node timeout 20 runsc "--root=$runsc_root" pause "$id"
    status=$(on_node timeout 20 runsc "--root=$runsc_root" state "$id" | jq -r .status)
    [ "$status" = paused ] || fail "runsc says that the sandbox $id is $status"
    acts --arg sandbox "$id" --arg runsc "$status"
    ;;
  sandbox-paused:off)
    on_node timeout 20 runsc "--root=$runsc_root" resume "$(sandbox_of "$POD")"
    ;;
  launcher-lock:on)
    k exec "$POD" -c roles -- touch "$order"
    held=''
    for _ in $(seq 1 30); do
      if k exec "$POD" -c roles -- test -e "$order-held" 2>/dev/null; then
        held=yes
        break
      fi
      sleep 1
    done
    [ -n "$held" ] || fail "the launcher of $POD took no lock, so it is not built with the fault"
    acts
    ;;
  launcher-lock:off) fail "the launcher never lets the lock go" ;;
  create-refused:on)
    k create quota "$quota" --hard=pods=0 >/dev/null
    k wait --for=jsonpath='{.status.hard.pods}'=0 "resourcequota/$quota" --timeout=60s >/dev/null
    if said=$(k run kind-fault-probe --image=none --restart=Never --dry-run=server 2>&1); then
      fail "Kubernetes still takes a new pod"
    fi
    [[ $said == *"exceeded quota: $quota"* ]] || fail "Kubernetes refused a pod for another reason: $said"
    acts --arg refusal "$said"
    k delete pod "$POD" --wait=false >/dev/null
    ;;
  create-refused:off) k delete resourcequota "$quota" --ignore-not-found >/dev/null ;;
  old-pod-stays:on)
    k patch pod "$POD" --type=json \
      -p "[{\"op\":\"add\",\"path\":\"/metadata/finalizers\",\"value\":[\"$finalizer\"]}]" >/dev/null
    k delete pod "$POD" --wait=false >/dev/null
    [ -n "$(k get pod "$POD" -o jsonpath='{.metadata.deletionTimestamp}')" ] || fail "nobody deletes $POD"
    acts
    ;;
  old-pod-stays:off)
    k patch pod "$POD" --type=json -p '[{"op":"remove","path":"/metadata/finalizers"}]' >/dev/null
    ;;
  silent-node:on)
    silence "$seconds" 'systemctl kill --signal=STOP kubelet.service' 'systemctl kill --signal=CONT kubelet.service'
    sleep 1
    [ "$(state_of "$(kubelet)")" = T ] || fail "the kubelet did not stop"
    acts --argjson seconds "$seconds"
    ;;
  silent-node-restart:on)
    silence "$seconds" 'systemctl stop kubelet.service' 'systemctl start kubelet.service'
    for _ in $(seq 1 30); do
      [ "$(kubelet)" != 0 ] || break
      sleep 1
    done
    [ "$(kubelet)" = 0 ] || fail "the kubelet did not stop"
    acts --argjson seconds "$seconds"
    ;;
  silent-node:off)
    on_node systemctl stop "$unit.service" 2>/dev/null || true
    on_node systemctl kill --signal=CONT kubelet.service
    ;;
  silent-node-restart:off)
    on_node systemctl stop "$unit.service" 2>/dev/null || true
    on_node systemctl start kubelet.service
    ;;
esac
