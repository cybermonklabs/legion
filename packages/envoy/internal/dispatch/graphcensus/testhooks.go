//go:build testhooks

package graphcensus

import "context"

type afterKindKey struct{}

func storeCensus(ctx context.Context, databaseURL string, sizing bool, declined ReturnDeclined, afterKind func(ctx context.Context, kind string) error) (*StoreReport, error) {
	return StoreCensus(context.WithValue(ctx, afterKindKey{}, afterKind), databaseURL, sizing, declined)
}

func runAfterKind(ctx context.Context, kind string) error {
	if afterKind, ok := ctx.Value(afterKindKey{}).(func(context.Context, string) error); ok {
		return afterKind(ctx, kind)
	}
	return nil
}
