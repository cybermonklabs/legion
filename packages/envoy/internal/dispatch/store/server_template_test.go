package store_test

import (
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func init() { store.SetServerTemplateForTest(storetest.ServerTemplate, storetest.MakeServerTemplate) }
