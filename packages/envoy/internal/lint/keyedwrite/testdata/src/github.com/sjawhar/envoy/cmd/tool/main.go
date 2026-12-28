// Command tool is a main package that stores the server's notice writer.
package main

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func main() {
	api.Notify = func(ctx context.Context, pool *store.Pool) {
		_ = pool.Exec(ctx, "update notices set sent = true") // want `^keyedwrite: a keyed route's handler reaches, in the function literal at cmd/tool/main\.go:12 in main\.main, a bare write: update notices set sent = true\. Make the write inside a transaction of the shared pool`
	}
}
