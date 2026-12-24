//go:build !testhooks

package store

import (
	"testing"
	"unsafe"
)

func TestTheProductionRegistryCarriesNoBucketWrapperState(t *testing.T) {
	t.Parallel()
	if size := unsafe.Sizeof(openOpts{}.bucketWrap); size != 0 {
		t.Fatalf("the production interest registry carries %d bytes of test-only bucket wrapper state; want zero", size)
	}
}
