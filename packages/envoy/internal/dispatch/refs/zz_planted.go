package refs

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	_ "github.com/sjawhar/envoy/internal/shellword"
)

func PlantedRead(ctx context.Context, q store.Queryer) error {
	var one int
	return q.QueryRow(ctx, "select 1").Scan(&one)
}
