#!/usr/bin/env bash
set -euo pipefail

generation=$1
digest=$2
overlay_tree=$3
shift 3
root="${LEGION_VIEWER_WORKDIR:?}"
source=739a2d85674d9cb2c78deaba8862eecb769a2ff9
tree=a21d935789d9dfdce759f199515ed7f61c39ca8c
prefix=$root/viewer-html-native-${digest:0:12}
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
printf "HTML_NATIVE_BASE=%s TREE=%s\n" "$1" "$2"
sha256sum "$RT_INPUTS/native-control.patch"
git apply --index "$RT_INPUTS/native-control.patch"
test "$(git write-tree)" = "$3"
printf "HTML_NATIVE_OVERLAY_TREE=%s\n" "$3"
git diff --cached --stat
mkdir -p /work/out
for mode in standard testhooks; do
  flags=()
  if [[ "$mode" == testhooks ]]; then flags=(-tags=testhooks); fi
  go -C packages/envoy list "${flags[@]}" -f "{{range .GoFiles}}{{println .}}{{end}}" ./internal/dispatch/api > "/work/out/api-$mode-go-files.txt"
done
if grep -Fx artifact_page_testhooks.go /work/out/api-standard-go-files.txt ||
   grep -Fx artifact_page_notesthooks.go /work/out/api-testhooks-go-files.txt; then
  echo "Wrong file-page control implementation selected" >&2
  exit 1
fi
grep -Fx artifact_page_notesthooks.go /work/out/api-standard-go-files.txt
grep -Fx artifact_page_testhooks.go /work/out/api-testhooks-go-files.txt
/work/bin/rt-npm-cache bun install --frozen-lockfile
cd packages/dispatch
bun run build:contracts
NODE_OPTIONS=--max-old-space-size=8192 bun run typecheck
bun run build:web:test
browser=(env -u DATABASE_URL -u PLAYWRIGHT_BASE_URL -u DISPATCH_E2E_STACKS
  -u DISPATCH_E2E_REUSE_SERVERS -u DISPATCH_E2E_SERVER_URL -u DISPATCH_E2E_SIGNIN
  -u DISPATCH_FORMER_ORIGINS -u DISPATCH_E2E_FILE_STORE_ENDPOINT -u DISPATCH_E2E_FILE_STORE_BUCKET
  -u DISPATCH_FILE_STORE_BUCKET -u DISPATCH_E2E_SERVER_BIN -u DISPATCH_E2E_IAP_SERVER_BIN
  DISPATCH_E2E_IDENTITY=cookie DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
  bunx --no-install playwright test --config e2e/playwright.config.ts --workers=1 --retries=0
  --project=chromium --project=firefox --project=webkit e2e/file-views-html.e2e.ts
  --grep "an HTML file.s script cannot read Dispatch or act as the reader")
list="$("${browser[@]}" --list --reporter=list)"
printf "%s\n" "$list"
if [[ "$list" != *"Total: 3 tests in 1 file"* ]]; then
  echo "Expected exactly one authenticated HTML case per browser" >&2
  exit 1
fi
PLAYWRIGHT_JSON_OUTPUT_FILE=/work/out/html-authentication-native.json "${browser[@]}" --reporter=list,json --output=/work/out/html-authentication-native'
encoded=$(printf %s "$remote" | base64 -w0)

env -u GIT_INDEX_FILE "$LEGION_REMOTE_TEST" \
  --ref 422e5eecb3967f589544a99875c9f0ee0dede5a7 \
  --owner "${LEGION_BUILD_OWNER:?}" --project "${LEGION_BUILD_PROJECT:?}" --browser --cpus 8 --mem 12Gi --deadline 1800 \
  --artifacts /work/out \
  --input "viewer.bundle=${LEGION_VIEWER_INPUT_PREFIX:?}/$source.bundle#1798420716337726@d31f24f5d0ea09e250278e07075c40df0428b473e070e416bb33b0d99b02b6f0" \
  --input "native-control.patch=${LEGION_VIEWER_INPUT_PREFIX:?}/verification/${digest:0:12}-native-control.patch#$generation@$digest" \
  --out "$prefix.log" "$@" \
  --sh "set -o pipefail; printf %s $encoded | base64 -d | env -u GIT_INDEX_FILE bash -s -- $source $tree $overlay_tree" 2>&1 | tee "$receipt"
