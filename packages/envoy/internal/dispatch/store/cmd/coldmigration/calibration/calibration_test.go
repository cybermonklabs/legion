package calibration

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func measured() Record {
	return Record{
		Baseline:  "20261229092756_baseline.up.sql",
		Commit:    strings.Repeat("a", 40),
		Job:       "https://github.com/example/repository/actions/runs/1/job/2",
		Runner:    "example-runner",
		Processor: "Example CPU @ 2.70GHz",
		Race:      true,
		Set:       Migration{Files: 74, Time: 2_826_302_242, Blocks: 760_299},
		Replay:    Migration{Files: 955, Time: 14_811_826_300, Blocks: 917_643},
		Newest:    Migration{Files: 300, Time: 5_937_797_400, Blocks: 363_259},
	}
}

func TestTheFiguresPriceBlocksAboveTheCalibrationAtTheReplaysCost(t *testing.T) {
	t.Parallel()
	of := func(set, replay, newest Migration) Record { return Record{Set: set, Replay: replay, Newest: newest} }
	tailDearer := of(Migration{Time: 4 * time.Second, Blocks: 500_000}, Migration{Time: 12 * time.Second, Blocks: 900_000}, Migration{Time: 6 * time.Second, Blocks: 300_000})
	replayDearer := tailDearer
	replayDearer.Newest.Time = 3 * time.Second
	averageLower := of(Migration{Time: 4 * time.Second, Blocks: 500_000}, Migration{Time: 2 * time.Second, Blocks: 4_000_000}, Migration{Time: time.Second, Blocks: 1_000_000})
	for _, row := range []struct {
		name    string
		r       Record
		cost    float64
		seconds float64
		figure  int64
	}{
		{"the tail dearer, 20 s", tailDearer, 20e-6, 20, 1_300_000},
		{"the tail dearer, 12 s", tailDearer, 20e-6, 12, 900_000},
		{"the tail dearer, a fractional block", tailDearer, 20e-6, 12.00001, 900_000},
		{"the whole replay dearer, 20 s", replayDearer, 1.0 / 75_000, 20, 1_700_000},
		{"the average lower, 20 s", averageLower, 1e-6, 20, 2_500_000},
	} {
		if cost := row.r.Cost(); cost != row.cost {
			t.Errorf("%s: Cost() = %g s a block, want %g", row.name, cost, row.cost)
		}
		if figure := row.r.Figure(row.seconds); figure != row.figure {
			t.Errorf("%s: Figure(%g) = %d blocks, want %d", row.name, row.seconds, figure, row.figure)
		}
	}
}

func TestTheBoundIsTheTwentySecondFigureRoundedDown(t *testing.T) {
	t.Parallel()
	r := measured()
	if figure := r.Figure(20); figure != 1_810_941 {
		t.Errorf("the 20 s figure is %d blocks, want 1810941", figure)
	}
	if bound := r.Bound(); bound != 1_810_000 {
		t.Errorf("the bound is %d blocks, want 1810000", bound)
	}
}

func TestARecordReadsBackAsItWasWritten(t *testing.T) {
	t.Parallel()
	read, err := Read(measured().Text())
	if err != nil {
		t.Fatal(err)
	}
	if read != measured() {
		t.Errorf("read %+v, want %+v", read, measured())
	}
}

func TestARecordThatLacksAMeasurementIsRefused(t *testing.T) {
	t.Parallel()
	text := string(measured().Text())
	for _, row := range []struct{ name, text, names string }{
		{"no JSON", "calibration: the 12 s figure", ""},
		{"no baseline", strings.Replace(text, "20261229092756_baseline.up.sql", "", 1), "baseline"},
		{"a short commit", strings.Replace(text, strings.Repeat("a", 40), "aaaaaaa", 1), "commit"},
		{"no job", strings.Replace(text, measured().Job, "", 1), "job"},
		{"no runner class", strings.Replace(text, "example-runner", "", 1), "runner"},
		{"no blocks", strings.Replace(text, "917643", "0", 1), "replay"},
		{"no time", strings.Replace(text, "5937797400", "0", 1), "newest"},
		{"another field", strings.Replace(text, `"job"`, `"bound": 5, "job"`, 1), "bound"},
		{"text after the record", text + ">>>>>>> main\n", "after the record"},
		{"a second record", text + text, "after the record"},
	} {
		if _, err := Read([]byte(row.text)); err == nil || !strings.Contains(err.Error(), row.names) {
			t.Errorf("%s: Read answers the error %v, want one that names %q", row.name, err, row.names)
		}
	}
}

func TestOnlyACalibrationOfTheNewestBaselineCounts(t *testing.T) {
	t.Parallel()
	record := Record{
		Baseline: "0002_baseline.up.sql",
	}
	older := pgmigrate.Migration{Version: 2, Name: "0002_baseline.up.sql", Baseline: &pgmigrate.Baseline{}}
	newer := pgmigrate.Migration{Version: 4, Name: "0004_baseline.up.sql", Baseline: &pgmigrate.Baseline{}}
	ordinary := pgmigrate.Migration{Version: 5, Name: "0005_a.up.sql"}

	if err := record.Measures([]pgmigrate.Migration{older, ordinary}); err != nil {
		t.Errorf("the calibration of the newest baseline is refused: %v", err)
	}
	err := record.Measures([]pgmigrate.Migration{older, newer, ordinary})
	if err == nil {
		t.Fatal("a newer baseline passes with the calibration of an older one")
	}
	for _, name := range []string{older.Name, newer.Name, CutCommand} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("the refusal %q does not name %s", err, name)
		}
	}
	if err := record.Measures([]pgmigrate.Migration{ordinary}); err == nil {
		t.Error("a set with no baseline passes with a calibration")
	}
}
