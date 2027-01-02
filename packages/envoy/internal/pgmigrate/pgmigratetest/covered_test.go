package pgmigratetest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func TestOnlyAMissingFileThatTheNewestBaselineCoversIsCoveredAndGone(t *testing.T) {
	t.Parallel()
	covers := func(names ...string) *pgmigrate.Baseline {
		baseline := &pgmigrate.Baseline{}
		for _, name := range names {
			baseline.Covers = append(baseline.Covers, pgmigrate.Covered{Identity: pgmigrate.Identity{Name: name}})
		}
		return baseline
	}
	migrations := []pgmigrate.Migration{
		{Name: "0002_stands.up.sql"},
		{Name: "0004_baseline.up.sql", Baseline: covers("0001_older.up.sql")},
		{Name: "0005_baseline.up.sql", Baseline: covers("0002_stands.up.sql", "0003_gone.up.sql")},
	}
	for file, want := range map[string]bool{
		"0003_gone.up.sql":     true,
		"0003_gone.down.sql":   true,
		"0002_stands.up.sql":   false,
		"0002_stands.down.sql": false,
		"0001_older.up.sql":    false,
		"0003_other.up.sql":    false,
		"0006_later.up.sql":    false,
	} {
		if got := CoveredAndGone(migrations, file); got != want {
			t.Errorf("CoveredAndGone of %s = %t, want %t", file, got, want)
		}
	}
	if CoveredAndGone(migrations[:1], "0003_gone.up.sql") {
		t.Error("a set without a baseline covers a file")
	}
}
