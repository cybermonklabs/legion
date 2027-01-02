# shellcheck shell=bash

kind_bin=${LEGION_E2E_KIND:-kind}
kind_cluster=
kind_context=
kind_kubeconfig=
kind_node_image=

kind_release_url=https://github.com/kubernetes-sigs/kind/releases/download/v0.33.0/kind-linux-amd64
kind_release_sha256=aee6151561422756b764a4ae28e7f44cda5af5a9eead3cc9985112b1de8d8e0d

kind_k() { kubectl --kubeconfig "$kind_kubeconfig" --context "$kind_context" "$@"; }

kind_bounded=
kind_launch=
kind_reaped=
kind_output=
kind_captured=

kind_wait() {
  local pid=$1 status again
  while :; do
    status=0
    wait "$pid" || status=$?
    if [ "$status" -le 128 ] || ! kill -0 "$pid" 2>/dev/null; then break; fi
  done
  if [ "$status" -gt 128 ]; then
    again=0
    wait "$pid" 2>/dev/null || again=$?
    [ "$again" -eq 127 ] || status=$again
  fi
  return "$status"
}

kind_group_runs() {
  local stat line state pgrp
  kill -0 -- "-$1" 2>/dev/null || return 1
  for stat in /proc/[0-9]*/stat; do
    { read -r line <"$stat"; } 2>/dev/null || continue
    line=${line##*) }
    state=${line%% *}
    line=${line#* }
    line=${line#* }
    pgrp=${line%% *}
    if [[ $pgrp == "$1" && $state != Z ]]; then return 0; fi
  done
  return 1
}

kind_end_group() {
  local group=$1 tries=0
  while kind_group_runs "$group"; do
    if [ "$tries" -ge 50 ]; then
      printf 'process group %s still runs 5s after KILL\n' "$group" >&2
      return 1
    fi
    kill -KILL -- "-$group" 2>/dev/null || true
    tries=$((tries + 1))
    sleep 0.1
  done
}

kind_stop() {
  local pid=$kind_bounded output=$kind_output
  if [[ -z $pid && -n $kind_launch && ${!:-none} != "$kind_launch" ]]; then pid=$!; fi
  if [[ -n $pid && -z $kind_reaped ]]; then
    kill -TERM "$pid" 2>/dev/null || true
    kind_wait "$pid" || true
    kind_reaped=1
  fi
  if [[ -n $pid ]]; then kind_end_group "$pid" || true; fi
  kind_bounded=
  kind_launch=
  kind_reaped=
  kind_output=
  [ -z "$output" ] || rm -f -- "$output"
}

kind_deadline() {
  local limit=$1 started=$SECONDS status=0 int='' term=''
  shift
  if [ "$BASHPID" != "$$" ] || [ -z "$(trap -p INT)" ]; then
    trap "trap '' INT TERM; kind_stop; exit 130" INT
    int=1
  fi
  if [ "$BASHPID" != "$$" ] || [ -z "$(trap -p TERM)" ]; then
    trap "trap '' INT TERM; kind_stop; exit 143" TERM
    term=1
  fi
  kind_launch=${!:-none}
  timeout -k 10 --verbose -- "$limit" "$@" <&0 &
  kind_bounded=$!
  kind_launch=
  kind_wait "$kind_bounded" || status=$?
  kind_reaped=1
  if [[ $status == 124 || $status == 137 ]]; then kind_end_group "$kind_bounded" || true; fi
  kind_bounded=
  kind_reaped=
  if [ -n "$int" ]; then trap - INT; fi
  if [ -n "$term" ]; then trap - TERM; fi
  if [ "$status" -eq 124 ] || { [ "$status" -eq 137 ] && [ $((SECONDS - started)) -ge "$limit" ]; }; then
    printf '%s did not finish within %ss\n' "$*" "$limit" >&2
  fi
  return "$status"
}

kind_capture() {
  local streams=out text='' status=0
  case $1 in --stderr|--both) streams=${1#--}; shift ;; esac
  kind_captured=
  kind_output=$(mktemp "${TMPDIR:-/tmp}/kind-capture.XXXXXXXX") || return 1
  case $streams in
    out) kind_deadline "$@" >"$kind_output" || status=$? ;;
    stderr) kind_deadline "$@" 2>"$kind_output" >/dev/null || status=$? ;;
    both) kind_deadline "$@" >"$kind_output" 2>&1 || status=$? ;;
  esac
  IFS= read -r -d '' text <"$kind_output" || true
  rm -f -- "$kind_output"
  kind_output=
  kind_captured=${text%"${text##*[!$'\n']}"}
  return "$status"
}

kind_k_within() {
  local limit=$1
  shift
  kind_deadline "$limit" kubectl --kubeconfig "$kind_kubeconfig" --context "$kind_context" "$@"
}

kind_install() {
  kind_deadline 600 curl -fsSLo "$1/kind" "$kind_release_url"
  echo "$kind_release_sha256  $1/kind" | sha256sum -c -
  chmod +x "$1/kind"
  kind_bin=$1/kind
  # shellcheck disable=SC2034 # the sourcing script passes it to kind create cluster
  kind_node_image=ghcr.io/cybermonklabs/legion/ci@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5
}

kind_await_image() {
  local node=$1 image=$2
  for _ in $(seq 1 30); do
    if kind_deadline 10 docker exec "$node" crictl inspecti "$image" >/dev/null 2>&1; then return 0; fi
    sleep 1
  done
  return 1
}

kind_teardown() {
  local status=$1 evidence=$2
  kind_stop
  [ -n "$kind_cluster" ] || return 0
  local kept=0
  if kind_capture --both 60 "$kind_bin" get clusters; then
    grep -qx "$kind_cluster" <<<"$kind_captured" || return "$kept"
  else
    echo "could not list kind clusters (${kind_captured##*$'\n'}), so kind cluster $kind_cluster is deleted all the same" >&2
  fi
  if [ "$status" -ne 0 ]; then
    {
      kind_k_within 120 get pods -A -o wide
      kind_k_within 120 get persistentvolumeclaims -A -o yaml
      kind_k_within 120 get events -A --sort-by=.lastTimestamp
    } >"$evidence/cluster-at-failure.txt" 2>&1 || true
    echo "the cluster's pods, volume claims and events at the failure: $evidence/cluster-at-failure.txt" >&2
  fi
  if ! kind_capture --stderr 600 "$kind_bin" delete cluster --name "$kind_cluster" --kubeconfig "$kind_kubeconfig"; then
    echo "could not delete kind cluster $kind_cluster (${kind_captured##*$'\n'}); delete it with: $kind_bin delete cluster --name $kind_cluster" >&2
    kept=1
  elif ! kind_capture --both 60 "$kind_bin" get clusters; then
    echo "could not list kind clusters after deleting kind cluster $kind_cluster (${kind_captured##*$'\n'}), so it may remain; delete it with: $kind_bin delete cluster --name $kind_cluster" >&2
    kept=1
  elif grep -Fqx -- "$kind_cluster" <<<"$kind_captured"; then
    echo "kind still lists kind cluster $kind_cluster after its delete; delete it with: $kind_bin delete cluster --name $kind_cluster" >&2
    kept=1
  fi
  return "$kept"
}
