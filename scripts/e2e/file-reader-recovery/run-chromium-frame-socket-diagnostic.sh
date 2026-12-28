#!/usr/bin/env bash
set -euo pipefail

generation=$1
digest=$2
shift 2
root="${LEGION_VIEWER_WORKDIR:?}"
source=739a2d85674d9cb2c78deaba8862eecb769a2ff9
tree=a21d935789d9dfdce759f199515ed7f61c39ca8c
receipt=$root/chromium-frame-socket-diagnostic.launch.log
if [[ "${1:-}" == "--dry-run" ]]; then
  receipt=$root/chromium-frame-socket-diagnostic.admission.log
fi

remote='set -euo pipefail
git bundle verify "$RT_INPUTS/viewer.bundle"
git fetch --no-tags "$RT_INPUTS/viewer.bundle" refs/heads/test/infra-3895-current-53
test "$(git rev-parse FETCH_HEAD)" = "$1"
git switch --detach "$1"
test "$(git rev-parse "HEAD^{tree}")" = "$2"
printf "CHROMIUM_SOCKET_DIAGNOSTIC_COMMIT=%s TREE=%s\n" "$1" "$2"
sha256sum "$RT_INPUTS/socket-diagnostic.ts"
mkdir -p /work/out
cp "$RT_INPUTS/socket-diagnostic.ts" packages/dispatch/e2e/chromium-frame-socket-diagnostic.local.ts
/work/bin/rt-npm-cache bun install --frozen-lockfile
cd packages/dispatch
env -u DATABASE_URL -u PLAYWRIGHT_BASE_URL bun e2e/chromium-frame-socket-diagnostic.local.ts'
encoded=$(printf %s "$remote" | base64 -w0)

"$LEGION_REMOTE_TEST" \
  --ref 422e5eecb3967f589544a99875c9f0ee0dede5a7 \
  --owner "${LEGION_BUILD_OWNER:?}" --project "${LEGION_BUILD_PROJECT:?}" --browser --cpus 2 --mem 4Gi --deadline 600 \
  --artifacts /work/out \
  --input "viewer.bundle=${LEGION_VIEWER_INPUT_PREFIX:?}/$source.bundle#1798420716337726@d31f24f5d0ea09e250278e07075c40df0428b473e070e416bb33b0d99b02b6f0" \
  --input "socket-diagnostic.ts=${LEGION_VIEWER_INPUT_PREFIX:?}/verification/${digest:0:12}-chromium-frame-socket.ts#$generation@$digest" \
  --out "$root/chromium-frame-socket-diagnostic.log" "$@" \
  --sh "set -o pipefail; printf %s $encoded | base64 -d | bash -s -- $source $tree" 2>&1 | tee "$receipt"
