//go:build !testhooks

package graphcensus

import "context"

func runAfterKind(context.Context, string) error { return nil }
