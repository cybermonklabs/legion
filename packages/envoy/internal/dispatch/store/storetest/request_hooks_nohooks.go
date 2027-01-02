//go:build !testhooks

package storetest

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func observeStore(func(route string), func(ctx context.Context, sql string, args []any)) {}

func watchRequestViewers(ctx context.Context, _ func(sql, role string, viewer store.Viewer)) context.Context {
	return ctx
}

func eventKeyFunctions() []string { return nil }

func routeOf(context.Context) string { return "" }
