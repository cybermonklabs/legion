#!/usr/bin/env bash
set -euo pipefail

generation=$1
digest=$2
shift 2
root="${LEGION_VIEWER_WORKDIR:?}"
source=739a2d85674d9cb2c78deaba8862eecb769a2ff9
tree=a21d935789d9dfdce759f199515ed7f61c39ca8c
overlay=85d24efccaba5c72f1bb374e34b7fea127a996bc
prefix=$root/viewer-go-controls-${digest:0:12}
receipt=$prefix.launch.log
if [[ "${1:-}" == "--dry-run" ]]; then
  receipt=$prefix.admission.log
fi

remote='set -euo pipefail
git bundle verify "$RT_INPUTS/viewer.bundle"
git fetch --no-tags "$RT_INPUTS/viewer.bundle" refs/heads/test/infra-3895-current-53
test "$(git rev-parse FETCH_HEAD)" = "$1"
git switch --detach "$1"
test "$(git rev-parse "HEAD^{tree}")" = "$2"
git apply --index "$RT_INPUTS/native-control.patch"
test "$(git write-tree)" = "$3"
sha256sum "$RT_INPUTS/go-controls.py" "$RT_INPUTS/native-control.patch"
python3 "$RT_INPUTS/go-controls.py"'
encoded=$(printf %s "$remote" | base64 -w0)

env -u GIT_INDEX_FILE TMPDIR="${LEGION_VIEWER_KUBE_DIR:?}" "$LEGION_REMOTE_TEST" \
  --ref 422e5eecb3967f589544a99875c9f0ee0dede5a7 \
  --owner "${LEGION_BUILD_OWNER:?}" --project "${LEGION_BUILD_PROJECT:?}" --browser --cpus 8 --mem 12Gi --deadline 1800 \
  --artifacts /work/out \
  --input "viewer.bundle=${LEGION_VIEWER_INPUT_PREFIX:?}/$source.bundle#1798420716337726@d31f24f5d0ea09e250278e07075c40df0428b473e070e416bb33b0d99b02b6f0" \
  --input "native-control.patch=${LEGION_VIEWER_INPUT_PREFIX:?}/verification/6ed5f6a9a37e-native-control.patch#1798428379263196@6ed5f6a9a37e009a8a11d2d813cb3e06e5b4870ef3d928ab68d22410ab9d1079" \
  --input "go-controls.py=${LEGION_VIEWER_INPUT_PREFIX:?}/verification/${digest:0:12}-go-controls.py#$generation@$digest" \
  --out "$prefix.log" "$@" \
  --sh "set -o pipefail; printf %s $encoded | base64 -d | env -u GIT_INDEX_FILE bash -s -- $source $tree $overlay" 2>&1 | tee "$receipt"
