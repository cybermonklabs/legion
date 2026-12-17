package indexupkeep

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/dbgauge"
)

// Statement is a maintenance statement the upkeep sends.
type Statement string

const (
	// StatementRebuild is a REINDEX INDEX CONCURRENTLY of one HNSW index of a named table.
	StatementRebuild Statement = "rebuild"
	// StatementCleanup is a cycle's VACUUM (INDEX_CLEANUP ON, PARALLEL 0) of a named table.
	StatementCleanup Statement = "cleanup"
	// StatementCleanupVacuum is a CleanupVacuum call's VACUUM (VERBOSE, INDEX_CLEANUP ON, PARALLEL 0).
	StatementCleanupVacuum Statement = "cleanup_vacuum"
)

// Guard is one of the guards a start must pass.
type Guard string

const (
	GuardPause       Guard = "pause"
	GuardFreezing    Guard = "freezing"
	GuardOtherBuilds Guard = "other_builds"
	GuardGauge       Guard = "gauge"
	GuardLoad        Guard = "load"
	GuardDisk        Guard = "disk"
)

// GuardInput is what Admit judges a start by, each read fresh at the start.
type GuardInput struct {
	Statement       Statement
	Paused          bool
	OldestAge       int64
	OldestName      string
	FreezeThreshold int64
	OtherBuilds     int // pg_stat_progress_create_index rows with datname = current_database()
	Reading         *dbgauge.Reading
	GaugeErr        error
	Now             time.Time
	CPUBar          float64
	StatementCores  float64 // 1 + workers for a parallel rebuild, 1 otherwise
	IndexBytes      int64
	NewIndexRatio   float64
	WALRatio        float64
	GrowthRatio     float64
}

// Admission is Admit's answer: whether the start may go, the guard that refused it otherwise, and
// the reading it judged, which a start records and logs and a refusal logs with its guard.
type Admission struct {
	Admitted bool
	Guard    Guard
	Reading  map[string]any
}

// Admit judges a start by the guards, in order, the first that refuses deciding: pause; freezing,
// a relation past the freeze threshold; other_builds, another index build of this database, for
// every statement but a cleanup_vacuum call; gauge, a failed or missing reading; load, a newest
// sample more than LoadFreshness old, or BusyCores + StatementCores not below CPUBar ×
// CurrentCores; and disk, for a rebuild alone: FreeBytes − ReserveBytes below IndexBytes ×
// NewIndexRatio + IndexBytes × WALRatio + IndexBytes × GrowthRatio, each term in the reading. Room
// that automatic storage increase could add later counts for nothing.
func Admit(in GuardInput) Admission {
	reading := map[string]any{"oldest_relation": in.OldestName, "oldest_age": in.OldestAge}
	refuse := func(guard Guard, fields ...any) Admission {
		for i := 0; i+1 < len(fields); i += 2 {
			reading[fields[i].(string)] = fields[i+1]
		}
		return Admission{Guard: guard, Reading: reading}
	}
	if in.Paused {
		return Admission{Guard: GuardPause, Reading: map[string]any{"paused": true}}
	}
	if in.OldestAge > in.FreezeThreshold {
		return refuse(GuardFreezing, "freeze_threshold", in.FreezeThreshold)
	}
	if in.Statement != StatementCleanupVacuum && in.OtherBuilds > 0 {
		return Admission{Guard: GuardOtherBuilds, Reading: map[string]any{"other_builds": in.OtherBuilds}}
	}
	if in.GaugeErr != nil {
		return Admission{Guard: GuardGauge, Reading: map[string]any{"error": in.GaugeErr.Error()}}
	}
	if in.Reading == nil {
		return Admission{Guard: GuardGauge, Reading: map[string]any{"error": "no reading"}}
	}
	r := in.Reading
	reading["busy_cores"], reading["statement_cores"], reading["current_cores"] = r.BusyCores, in.StatementCores, r.CurrentCores
	reading["bar"], reading["newest_sample"] = in.CPUBar, r.NewestSample
	reading["free_bytes"], reading["reserve_bytes"], reading["growable_bytes"] = r.FreeBytes, r.ReserveBytes, r.GrowableBytes
	if age := in.Now.Sub(r.NewestSample); age > LoadFreshness {
		return refuse(GuardLoad, "sample_age", age.String())
	}
	if r.BusyCores+in.StatementCores >= in.CPUBar*r.CurrentCores {
		return refuse(GuardLoad)
	}
	if in.Statement == StatementRebuild {
		term := func(ratio float64) int64 { return int64(math.Round(float64(in.IndexBytes) * ratio)) }
		newIndex, wal, growth := term(in.NewIndexRatio), term(in.WALRatio), term(in.GrowthRatio)
		reading["need_new_index_bytes"], reading["need_wal_bytes"], reading["need_growth_bytes"] = newIndex, wal, growth
		if r.FreeBytes-r.ReserveBytes < newIndex+wal+growth {
			return refuse(GuardDisk, "index_bytes", in.IndexBytes)
		}
	}
	return Admission{Admitted: true, Reading: reading}
}

// readingOrder is the order describe and the lines print a reading's fields in.
var readingOrder = []string{"paused", "oldest_relation", "oldest_age", "freeze_threshold", "other_builds", "error",
	"busy_cores", "statement_cores", "current_cores", "bar", "newest_sample", "sample_age",
	"free_bytes", "reserve_bytes", "growable_bytes", "index_bytes", "need_new_index_bytes", "need_wal_bytes", "need_growth_bytes"}

// readingFields is a's reading as alternating keys and values in readingOrder, for a log line.
func readingFields(reading map[string]any) []any {
	fields := make([]any, 0, 2*len(reading))
	for _, key := range readingOrder {
		if value, ok := reading[key]; ok {
			fields = append(fields, key, value)
		}
	}
	return fields
}

// describe is a refusal's guard and its reading, such as "load: busy_cores=9 statement_cores=1
// current_cores=16 bar=0.6 ...", as CleanupResult.Guard carries it.
func describe(a Admission) string {
	var text strings.Builder
	text.WriteString(string(a.Guard) + ":")
	fields := readingFields(a.Reading)
	for i := 0; i+1 < len(fields); i += 2 {
		text.WriteString(" " + fields[i].(string) + "=" + readingText(fields[i+1]))
	}
	return text.String()
}

// readingText prints one value of a reading.
func readingText(value any) string {
	switch v := value.(type) {
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case time.Time:
		return v.UTC().Format(time.RFC3339)
	case string:
		return v
	}
	return fmt.Sprint(value)
}
