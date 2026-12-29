package docs

import "github.com/sjawhar/envoy/internal/dispatch/store"

func fault(name string) bool { return store.Fault(name) }
