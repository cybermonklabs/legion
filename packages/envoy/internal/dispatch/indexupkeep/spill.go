package indexupkeep

import (
	"log/slog"
	"math"
)

// Spill reports whether an HNSW build of population elements at bytesPerElement outgrows the build
// memory, in which case pgvector writes the rest of the graph to disk and the build slows. expected
// is the graph's bytes, at most math.MaxInt64; a population too large to count in bytes spills at
// that count rather than wrapping round to a small one.
func Spill(population float64, bytesPerElement, memoryBytes int64) (expected int64, spills bool) {
	bytes := math.Ceil(max(population, 0) * float64(bytesPerElement))
	if bytes >= math.MaxInt64 {
		return math.MaxInt64, true
	}
	expected = int64(bytes)
	return expected, expected > memoryBytes
}

// warnSpill logs LineSpill at WARN before a rebuild of index on table whose graph will outgrow
// the build memory, with what Spill judged, and answers whether it does. The rebuild still runs: a
// build that spills is slower, not wrong. The population is logged as a whole number of rows, as
// the planner estimates it.
func warnSpill(log *slog.Logger, table, index string, population float64, bytesPerElement, memoryBytes int64) bool {
	expected, spills := Spill(population, bytesPerElement, memoryBytes)
	if spills {
		log.Warn(LineSpill, "table", table, "index", index, "population", int64(math.Round(population)),
			"bytes_per_element", bytesPerElement, "expected_bytes", expected, "memory_bytes", memoryBytes)
	}
	return spills
}
