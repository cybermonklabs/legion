#!/usr/bin/env bash
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
cd packages/envoy; go vet ./internal/bus ./natslayout/verify; echo "=== vet rc=$?"
go test -count=1 -run 'Reduc|Filter|Overlap|Consumer|Planned|Subject|Meet|Retention' ./internal/bus 2>&1 | grep -E '^(ok|FAIL|---)|_test.go' | tail -30; echo "=== bus done"
go test -count=1 ./natsgrant ./natslayout/... ./natscensus 2>&1 | tail -12
cat > internal/bus/zz_bench_test.go <<'G'
package bus

import (
	"testing"

	"github.com/sjawhar/envoy/internal/shapetest"
)

func BenchmarkPlannedFilters(b *testing.B) {
	topics := shapetest.Planned("legion-controller", "ses_largest_holder")
	for b.Loop() {
		SessionConsumerFilters(topics, nil)
	}
}
G
GOMAXPROCS=1 go test -run '^$' -bench PlannedFilters -benchmem -count=3 ./internal/bus 2>&1 | grep -E 'Benchmark|FAIL|zz_bench'; rm internal/bus/zz_bench_test.go
cd ../..; packages/envoy/scripts/airlock-mutants.sh $(cat wipcheck/faults.txt)
