#!/usr/bin/env bash
# people-inboxes-update.sh: writes the hub's reference files with the tests' own update (cloud-config.golden, which has none, from the function that its test compares it with), prints the difference as a patch between two marks, then vets each Go module without a tag, with testhooks, and with the tags of the live tests
set -uo pipefail
export GOMAXPROCS=8
printf 'INBOXES_HEAD %s\n' "$(git rev-parse HEAD)"
bad=0; report() { printf 'INBOXES_%s_EXIT %d\n' "$1" "$2"; [ "$2" = 0 ] || bad=1; }
shown() { grep -E '^\s*--- |^(ok|FAIL|panic)|_test\.go:|^[^ ]+\.go:[0-9]+|Error|^#' | cut -c1-400 | tail -n 80; }
E=packages/envoy/infra
go -C "$E" test -tags testhooks -count=1 -timeout 15m -v -run '^(TestEachStepRendersItsGolden|TestLoginLevelRender|TestAPrivateHubsStepRenderKeepsBothTags|TestTheDefaultRenderIsMainsButTheBarrierDenyAndDispatchsControlReads)$' ./core -update-step-goldens 2>&1 | shown; report CORE "${PIPESTATUS[0]}"
PRODUCTION_RENDER_OUT="$PWD/$E/gcp/testdata/production-render.golden" go -C "$E" test -tags testhooks -count=1 -timeout 15m -v -run '^TestProductionRender$' ./gcp 2>&1 | shown; report PRODUCTION "${PIPESTATUS[0]}"
cat > "$E/gcp/zz_inboxes_update_test.go" <<'G'
package gcp_test

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
)

func TestZZWriteCloudConfig(t *testing.T) {
	_, text, err := gcp.CloudConfigOf(exampleArgs())
	require.NoError(t, err)
	require.NoError(t, os.WriteFile("testdata/cloud-config.golden", []byte(text), 0o644))
}
G
go -C "$E" test -tags testhooks -count=1 -timeout 15m -v -run '^TestZZWriteCloudConfig$' ./gcp 2>&1 | shown; report CLOUDCONFIG "${PIPESTATUS[0]}"
rm "$E/gcp/zz_inboxes_update_test.go"
git status --short | head -20
echo INBOXES_PATCH_BEGIN; git diff --binary -- "$E" | gzip -9 | base64 -w 200; echo INBOXES_PATCH_END
for module in $(go list -m -f '{{.Dir}}'); do
  for tags in none testhooks natslive,testhooks,e2e,twobuild,multiprocess,memory; do
    go -C "$module" vet -tags "$tags" ./... 2>&1 | grep -vE '^go: downloading' | cut -c1-300 | head -n 60; report "VET_$(basename "$module")_$tags" "${PIPESTATUS[0]}"
  done
done
printf 'INBOXES_UPDATE_EXIT %d\n' "$bad"; exit "$bad"
