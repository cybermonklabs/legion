//go:build testhooks

package conversations_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
)

func TestStoredItemsKeepTheirBlocksAcrossTheSwitch(t *testing.T) {
	t.Parallel()
	testserver.RequireKeptBlocksAcrossTheSwitch(t, doctexttest.Codec{WriterNumber: doctext.EditorWriter})
}
