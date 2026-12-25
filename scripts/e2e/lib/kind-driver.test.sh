#!/usr/bin/env bash
# shellcheck disable=SC2016,SC2329 # each stand-in expands its own variables; check runs the predicates
# What own-worktree-kind.sh and task-placement-kind.sh give their driver container, read from the
# driver's `docker run`. Docker, kind, kubectl, the downloads and the broker are stand-ins, so each
# script runs from a copy of itself up to that call.
set -euo pipefail

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../../.." && pwd -P)
scratch=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/kind-driver.XXXXXXXX")
scratch=$(cd -- "$scratch" && pwd -P)
trap 'rm -rf -- "$scratch"' EXIT

tree=$scratch/tree
mkdir -p "$tree/scripts/e2e/lib" "$scratch/bin" "$scratch/home" "$scratch/xdg" "$scratch/runner" "$scratch/kit" "$scratch/kubectl" "$scratch/static"
cp "$root/scripts/e2e/own-worktree-kind.sh" "$root/scripts/e2e/task-placement-kind.sh" "$tree/scripts/e2e/"
for helper in kind-sandbox.sh transcript.sh go-tests-passed.sh run-verdict.sh; do
  cp "$root/scripts/e2e/lib/$helper" "$tree/scripts/e2e/lib/"
done
cat >"$tree/scripts/e2e/lib/kind-broker.sh" <<'BASH'
kind_broker_start() { kind_broker_url=https://172.18.0.2:30443 kind_broker_token_file=$2/daemon-token kind_broker_ca_dir=$2/ca; }
kind_broker_logs() { :; }
kind_broker_registrations() { echo 1; }
BASH

revision=$(printf '%040d' 1)
digest=sha256:$(printf '%064d' 7)
tag=legion-task-placement-snapshot:39b3

# The node's containerd lists the loaded image as STUB_REF, the full name Docker gives the tag.
cat >"$scratch/bin/docker" <<'BASH'
#!/usr/bin/env bash
case $1 in
  run)
    prev=
    for arg; do
      if [[ $prev == --name && $arg == *-driver ]]; then
        printf '%s\0' "$@" >"$STUB_LOG/driver-args"
        exit 0
      fi
      prev=$arg
    done
    case "$*" in
      *' -d '*) echo stub-container ;;
      *kmsg*) echo present ;;
    esac
    ;;
  exec)
    case "$*" in
      *'ctr -n k8s.io images ls'*)
        printf 'REF TYPE DIGEST SIZE PLATFORMS LABELS\n'
        printf '%s application/vnd.oci.image.manifest.v1+json %s 7.8 GiB linux/amd64 -\n' "$STUB_REF" "$STUB_DIGEST"
        ;;
      *'ctr -n k8s.io images tag'*) printf '%s\n' "${*: -2}" >>"$STUB_LOG/node-tags" ;;
      *'crictl inspecti'*) echo '{}' ;;
      *'runsc --version'*) echo 'runsc version stub' ;;
    esac
    ;;
  inspect) echo 172.18.0.3 ;;
esac
BASH
cat >"$scratch/bin/kind" <<'BASH'
#!/bin/sh
case "$*" in
  'get kubeconfig'*) echo 'apiVersion: v1' ;;
  'load docker-image'*) echo "$3" >>"$STUB_LOG/kind-loads" ;;
esac
BASH
cat >"$scratch/kubectl/kubectl" <<'BASH'
#!/bin/sh
case "$*" in *'logs gvisor-check'*) echo 'Starting gVisor' ;; esac
BASH
cp "$scratch/kubectl/kubectl" "$scratch/static/kubectl"
ln -s "$scratch/kubectl/kubectl" "$scratch/bin/kubectl"
# Every download is the kind stand-in; the checksum tools are stand-ins too.
cat >"$scratch/bin/curl" <<'BASH'
#!/usr/bin/env bash
while [ "$#" -gt 0 ]; do
  case $1 in -*o) cp "$(dirname "$0")/kind" "$2"; exit ;; esac
  shift
done
exit 22
BASH
printf '#!/bin/sh\n[ "$1" != --help ] || echo --zstd\n' >"$scratch/bin/tar"
printf '#!/bin/sh\necho "$STUB_REVISION"\n' >"$scratch/bin/git"
printf '#!/bin/sh\necho "$STUB_REVISION"\n' >"$scratch/bin/jq"
printf '#!/bin/sh\ncase $1 in -s) echo Linux ;; -m) echo x86_64 ;; esac\n' >"$scratch/bin/uname"
for tool in python3 sha256sum sha512sum zstd; do printf '#!/bin/sh\n' >"$scratch/bin/$tool"; done
printf '#!/bin/sh\n' >"$scratch/driver"
chmod +x "$scratch"/bin/* "$scratch/kubectl/kubectl" "$scratch/static/kubectl" "$scratch/driver"

failed=0
driver=()

# run_case NAME SCRIPT REF [VARIABLE=VALUE...] runs the script with the stand-ins, from a directory of
# its own, with a relative TMPDIR and a RUNNER_TEMP elsewhere, the node listing the loaded image as
# REF, and reads the arguments of its driver's `docker run` into driver.
run_case() {
  local name=$1 script=$2 ref=$3
  shift 3
  out=$scratch/$name
  mkdir -p "$out/tmp"
  (cd "$out" && env -u LEGION_E2E_KUBECTL -u LIVE_RIG_PREBUILT -u LEGION_E2E_KIND -u LEGION_E2E_DRIVER \
    -u OWN_WORKTREE_KIND_EVIDENCE_DIR -u TASK_PLACEMENT_KIND_EVIDENCE_DIR \
    PATH="$scratch/bin:$PATH" HOME="$scratch/home" TMPDIR=tmp RUNNER_TEMP="$scratch/runner" XDG_RUNTIME_DIR="$scratch/xdg" \
    STUB_LOG="$out" STUB_REVISION="$revision" STUB_DIGEST="$digest" STUB_REF="$ref" OWN_WORKTREE_KIND_ARMS=placed "$@" \
    bash "$tree/scripts/e2e/$script" >"$out/output" 2>&1) || true
  driver=()
  if [[ -f $out/driver-args ]]; then
    mapfile -d '' -t driver <"$out/driver-args"
  fi
}

check() {
  local label=$1
  shift
  if [[ ${#driver[@]} == 0 ]]; then
    printf 'FAIL %s: the script never started its driver; it ended with: %s\n' "$label" "$(tail -n 2 "$out/output" | tr '\n' ' ')" >&2
    failed=1
  elif "$@"; then
    printf 'PASS %s\n' "$label"
  else
    printf 'FAIL %s: the driver got: %s\n' "$label" "${driver[*]}" >&2
    failed=1
  fi
}

# given FLAG VALUE: the driver's arguments hold FLAG VALUE once.
given() {
  local i count=0
  for ((i = 0; i + 1 < ${#driver[@]}; i++)); do
    [[ ${driver[i]} == "$1" && ${driver[i + 1]} == "$2" ]] && count=$((count + 1))
  done
  [[ $count == 1 ]]
}
absent() { [[ " ${driver[*]} " != *" -e $1="* ]]; }
# mounted_once SOURCE DESTINATION: one -v of the driver's arguments mounts SOURCE, and one mounts at DESTINATION.
mounted_once() {
  local i from=0 at=0
  for ((i = 0; i + 1 < ${#driver[@]}; i++)); do
    [[ ${driver[i]} == -v ]] || continue
    [[ ${driver[i + 1]} == "$1:"* ]] && from=$((from + 1))
    [[ ${driver[i + 1]} == *":$2" || ${driver[i + 1]} == *":$2:"* ]] && at=$((at + 1))
  done
  [[ $from == 1 && $at == 1 ]]
}
# under VARIABLE DIRECTORY: the driver's VARIABLE names a directory made in DIRECTORY and mounted at its own path.
under() {
  local i value=
  for ((i = 0; i + 1 < ${#driver[@]}; i++)); do
    [[ ${driver[i]} == -e && ${driver[i + 1]} == "$1="* ]] && value=${driver[i + 1]#"$1="}
  done
  [[ $value == "$2"/* ]] && given -v "$value:$value"
}
# logged FILE LINE: the stand-in wrote LINE to FILE of the case.
logged() { grep -qxF -- "$2" "$out/$1" 2>/dev/null; }

library=docker.io/library/$tag
run_case local-tag own-worktree-kind.sh "$library" LEGION_E2E_IMAGE="$tag"
check 'own-worktree-kind.sh loads a local tag into kind by the name the node lists' logged kind-loads "$library"
check 'own-worktree-kind.sh tags the loaded image by its digest on the node' logged node-tags "$library ${library%:*}@$digest"
check 'own-worktree-kind.sh gives the pods the node'"'"'s digest name of a local tag' given -e "LEGION_E2E_IMAGE=${library%:*}@$digest"
check 'own-worktree-kind.sh gives the driver no kit when LIVE_RIG_PREBUILT is unset' absent LIVE_RIG_PREBUILT
check 'own-worktree-kind.sh gives the driver no prebuilt binaries when LIVE_RIG_PREBUILT is unset' absent LEGION_E2E_PREBUILT_ENVOY

hub=docker.io/localteam/$tag
run_case hub-tag own-worktree-kind.sh "$hub" LEGION_E2E_IMAGE="localteam/$tag"
check 'own-worktree-kind.sh gives the pods the node'"'"'s digest name of a Docker Hub tag with a namespace' given -e "LEGION_E2E_IMAGE=${hub%:*}@$digest"

run_case explicit-hub-tag own-worktree-kind.sh "$library" LEGION_E2E_IMAGE="docker.io/$tag"
check 'own-worktree-kind.sh gives the pods the node'"'"'s digest name of a docker.io tag of one part' given -e "LEGION_E2E_IMAGE=${library%:*}@$digest"

run_case kit own-worktree-kind.sh "$library" LEGION_E2E_IMAGE="$library" LIVE_RIG_PREBUILT="$scratch/kit"
check 'own-worktree-kind.sh mounts the kit read-only at /legion-kit' given -v "$scratch/kit:/legion-kit:ro"
check 'own-worktree-kind.sh mounts the kit once, and nothing else at /legion-kit' mounted_once "$scratch/kit" /legion-kit
check 'own-worktree-kind.sh forwards LIVE_RIG_PREBUILT, the kit' given -e LIVE_RIG_PREBUILT=/legion-kit
check 'own-worktree-kind.sh forwards LEGION_E2E_PREBUILT_ENVOY, the kit' given -e LEGION_E2E_PREBUILT_ENVOY=/legion-kit
check 'own-worktree-kind.sh forwards LEGION_E2E_LEGION_BINARY, the kit'"'"'s legion' given -e LEGION_E2E_LEGION_BINARY=/legion-kit/legion
check 'own-worktree-kind.sh forwards LEGION_E2E_NATS_BIN, the kit'"'"'s nats-server' given -e LEGION_E2E_NATS_BIN=/legion-kit/nats-server
check 'own-worktree-kind.sh tells a kit'"'"'s driver its checkout' given -e "LEGION_E2E_CHECKOUT_ROOT=$tree"
check 'own-worktree-kind.sh mounts the file a kubectl link names' given -v "$scratch/kubectl/kubectl:/usr/local/bin/kubectl:ro"
check 'own-worktree-kind.sh makes its work directory under TMPDIR, by its absolute path' under HOME "$out/tmp"
check 'own-worktree-kind.sh makes its evidence directory under TMPDIR, by its absolute path' under OWN_WORKTREE_KIND_EVIDENCE_DIR "$out/tmp"
check 'own-worktree-kind.sh gives the driver the fixed 8g of first-message-pod-kind.sh' given --memory 8g
check 'own-worktree-kind.sh sets no Go memory limit in the driver' absent GOMEMLIMIT

run_case kubectl own-worktree-kind.sh "$library" LEGION_E2E_IMAGE="$library" LEGION_E2E_KUBECTL="$scratch/static/kubectl"
check 'own-worktree-kind.sh mounts the kubectl LEGION_E2E_KUBECTL names' given -v "$scratch/static/kubectl:/usr/local/bin/kubectl:ro"

placement=(LEGION_E2E_IMAGE="$tag" LEGION_E2E_KIND="$scratch/bin/kind" LEGION_E2E_DRIVER="$scratch/driver")
run_case placement task-placement-kind.sh "$library" "${placement[@]}"
check 'task-placement-kind.sh gives the pods the node'"'"'s digest name of a local tag' given -e "LEGION_E2E_IMAGE=${library%:*}@$digest"
check 'task-placement-kind.sh mounts the file a kubectl link names' given -v "$scratch/kubectl/kubectl:/usr/local/bin/kubectl:ro"
run_case placement-kubectl task-placement-kind.sh "$library" "${placement[@]}" LEGION_E2E_KUBECTL="$scratch/static/kubectl"
check 'task-placement-kind.sh mounts the kubectl LEGION_E2E_KUBECTL names' given -v "$scratch/static/kubectl:/usr/local/bin/kubectl:ro"

exit "$failed"
