//go:build !testhooks

package refs

import (
	"testing"
	"unsafe"
)

func TestTheProductionVersionTextCacheCarriesNoParseCounterState(t *testing.T) {
	t.Parallel()
	if size := unsafe.Sizeof(VersionTexts{}.parses); size != 0 {
		t.Fatalf("the production version-text cache carries %d bytes of test-only parse counter state; want zero", size)
	}
}
