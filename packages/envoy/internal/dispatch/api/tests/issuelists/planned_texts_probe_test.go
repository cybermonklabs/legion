//go:build testhooks

package issuelists_test

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func TestPlannedProbeTexts(t *testing.T) {
	texts := apitest.BuiltV2IssueListTexts(&api.ServerForTest{Server: &core.Server{}})
	all := sha256.New()
	planned, size, plannedSize := 0, 0, 0
	for _, name := range slices.Sorted(maps.Keys(texts)) {
		if strings.HasPrefix(name, "planned") {
			planned++
			plannedSize += len(texts[name])
			continue
		}
		size += len(texts[name])
		fmt.Fprintf(all, "%s %x\n", name, sha256.Sum256([]byte(texts[name])))
	}
	t.Errorf("@@probe texts: %d others of %d bytes, digest %x; %d planned of %d bytes", len(texts)-planned, size, all.Sum(nil), planned, plannedSize)
}
