//go:build !testhooks

package storetest

import "context"

func observeStore(func(route string), func(ctx context.Context, sql string, args []any)) {}

func eventKeyFunctions() []string { return nil }

func routeOf(context.Context) string { return "" }
