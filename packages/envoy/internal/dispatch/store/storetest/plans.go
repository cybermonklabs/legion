package storetest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type Plan string

const (
	SequentialScan Plan = "sequential scan"
	IndexScan      Plan = "index scan"
)

var Plans = []Plan{SequentialScan, IndexScan}

func PlannedApplication(plan Plan) string {
	return "storetest planned " + string(plan)
}

func Planned(t testing.TB, pool *store.Pool, plan Plan) *store.Pool {
	t.Helper()
	var settings map[string]string
	switch plan {
	case SequentialScan:
		settings = map[string]string{"enable_indexscan": "off", "enable_indexonlyscan": "off", "enable_bitmapscan": "off"}
	case IndexScan:
		settings = map[string]string{"enable_seqscan": "off", "enable_bitmapscan": "off"}
	default:
		t.Fatalf("storetest.Planned: unknown plan %q", plan)
	}
	config := pool.Config()
	for name, value := range settings {
		config.ConnConfig.RuntimeParams[name] = value
	}
	config.ConnConfig.RuntimeParams["application_name"] = PlannedApplication(plan)
	opened, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open a pool reading with a %s: %v", plan, err)
	}
	planned := store.NewPool(opened, defaultDecorators...)
	closeThroughTheSharedWait(t, "the pool reading with a "+string(plan), planned)
	return planned
}
