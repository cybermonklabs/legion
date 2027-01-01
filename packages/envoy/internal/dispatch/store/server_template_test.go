package store_test

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func init() { store.SetServerTemplateForTest(storetest.ServerTemplate) }
