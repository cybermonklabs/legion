package storetest

import (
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
	planned, _ := reopenedPool(t, pool, func(config *pgxpool.Config) {
		for name, value := range settings {
			config.ConnConfig.RuntimeParams[name] = value
		}
		config.ConnConfig.RuntimeParams["application_name"] = PlannedApplication(plan)
	})
	return planned
}
