package copyrule_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/outbox/copyrule"
)

// Task E composition control (INFRA-9487): the main side adds this test, which reads DeliberateHolder.
// Only the incoming row adds DeliberateHolder, in copyrule.go; this change touches none of the row's paths.
type refusingQuerier struct{}

func (refusingQuerier) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("control query refused")
}

func TestMainControlReadsTheRowsDeliberateHolder(t *testing.T) {
	holder, err := copyrule.DeliberateHolder(context.Background(), refusingQuerier{}, 1, "control", nil)
	if err == nil || holder != nil {
		t.Fatalf("DeliberateHolder = %v, %v; want the refused query's error", holder, err)
	}
}
