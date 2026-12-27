// Package startup stands in for a package that fills a variable of package api, which it imports.
package startup

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func init() {
	api.SelectionInstalled = (*store.Pool).Exec
	api.SelectionComputed = compute()
}

func compute() any {
	if api.SelectionComputed != nil {
		return compute()
	}
	return (*store.Pool).Exec
}
