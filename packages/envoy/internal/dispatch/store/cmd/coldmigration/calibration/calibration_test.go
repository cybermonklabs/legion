package calibration

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

func measured() Record {
	return Record{
		Baseline:  "20261229092756_baseline.up.sql",
		Commit:    strings.Repeat("a", 40),
		Job:       "https://github.com/example/repository/actions/runs/1/job/2",
		Runner:    "example-runner",
		Processor: "Example CPU @ 2.70GHz",
		Load:      "59.84",
		Race:      true,
		Set:       Migration{Files: 74, Time: 2_826_302_242, Blocks: 760_299},
		Replay:    Migration{Files: 955, Time: 14_811_826_300, Blocks: 917_643},
		Newest:    Migration{Files: 300, Time: 5_937_797_400, Blocks: 363_259},
	}
}

func TestTheFiguresPriceBlocksAboveTheCalibrationAtTheReplaysCost(t *testing.T) {
	t.Parallel()
	of := func(set, replay, newest Migration) Record { return Record{Set: set, Replay: replay, Newest: newest} }
	tailDearer := of(Migration{Time: 4 * time.Second, Blocks: 500_000}, Migration{Time: 48 * time.Second, Blocks: 900_000}, Migration{Time: 24 * time.Second, Blocks: 300_000})
	replayDearer := tailDearer
	replayDearer.Newest.Time = 3 * time.Second
	averageLower := replayDearer
	averageLower.Set = Migration{Time: 16 * time.Second, Blocks: 250_000}
	for _, row := range []struct {
		name    string
		r       Record
		cost    float64
		seconds float64
		figure  int64
	}{
		{"the tail dearer, 20 s", tailDearer, 80e-6, 20, 700_000},
		{"the tail dearer, 12 s", tailDearer, 80e-6, 12, 600_000},
		{"the tail dearer, a fractional block", tailDearer, 80e-6, 12.00001, 600_000},
		{"the whole replay dearer, 20 s", replayDearer, 1.0 / 18_750, 20, 800_000},
		{"the average lower, 20 s", averageLower, 1.0 / 18_750, 20, 312_500},
	} {
		if cost := row.r.Cost(); cost != row.cost {
			t.Errorf("%s: Cost() = %g s a block, want %g", row.name, cost, row.cost)
		}
		if figure := row.r.Figure(row.seconds); figure != row.figure {
			t.Errorf("%s: Figure(%g) = %d blocks, want %d", row.name, row.seconds, figure, row.figure)
		}
	}
}

func figureInCI(r Record, factor float64) int64 {
	blocks, took := float64(r.Set.Blocks), r.Set.Time.Seconds()*factor
	cost := max(r.Replay.Time.Seconds()/float64(r.Replay.Blocks), r.Newest.Time.Seconds()/float64(r.Newest.Blocks)) * factor
	return int64(math.Floor(min(blocks*Limit/took, blocks+(Limit-took)/cost)))
}

func TestTheFigureOfEachMachineIsThatOfCI(t *testing.T) {
	t.Parallel()
	if ciOverReference < 1 {
		t.Fatalf("ci takes %g times as long as the machine of the reference; want 1 or more", ciOverReference)
	}
	const figureOfTheReference = 2_096_188
	for _, row := range []struct {
		name            string
		r               Record
		overThisMachine float64
		atRatioOne      int64
		figure          int64
		mark            int64
		ownSet          bool
	}{
		{"the reference", Record{
			Set:    Migration{Files: 342, Time: 10_351_209_280, Blocks: 1_037_501},
			Replay: Migration{Files: 1223, Time: 26_654_960_141, Blocks: 1_241_008},
			Newest: Migration{Files: 300, Time: 8_612_781_696, Blocks: 307_542},
		}, 1, figureOfTheReference, 1_783_747, 1_337_401, false},
		{"a machine with a load average of 84.94", Record{
			Set:    Migration{Files: 342, Time: 10_098_898_513, Blocks: 1_037_606},
			Replay: Migration{Files: 1223, Time: 24_507_977_278, Blocks: 1_238_559},
			Newest: Migration{Files: 300, Time: 7_835_342_375, Blocks: 303_617},
		}, 1.085457, 2_074_234, 1_761_869, 1_315_632, false},
		{"a machine with a load average of 59.84", Record{
			Set:    Migration{Files: 342, Time: 8_285_729_338, Blocks: 1_044_888},
			Replay: Migration{Files: 1223, Time: 18_058_814_049, Blocks: 1_230_478},
			Newest: Migration{Files: 300, Time: 5_511_627_947, Blocks: 315_570},
		}, 1.463484, 2_135_390, 1_793_067, 1_304_034, false},
		{"a machine of ubuntu-24.04, whose own figure is 3,676,235", Record{
			Set:    Migration{Files: 342, Time: 5_261_600_477, Blocks: 1_040_650},
			Replay: Migration{Files: 1223, Time: 12_826_416_960, Blocks: 1_232_133},
			Newest: Migration{Files: 300, Time: 4_107_802_105, Blocks: 311_657},
		}, 2.063268, 2_112_315, 1_790_565, 1_330_921, false},
		{"another set", measured(), 1.330665, 2_426_396, 2_024_114, 1_449_425, true},
	} {
		over := row.r.LoadFactor() / ciOverReference
		if math.Abs(over-row.overThisMachine) > 0.00001 {
			t.Errorf("%s: LoadFactor() is %.6f times the ratio of ci, want %g", row.name, over, row.overThisMachine)
		}
		known := figureInCI(row.r, over)
		if known != row.atRatioOne {
			t.Errorf("%s: with a ratio of 1, the figure at the limit is %d blocks, want %d", row.name, known, row.atRatioOne)
		}
		figure := row.r.Figure(Limit)
		if figure != row.figure {
			t.Errorf("%s: the figure at the limit is %d blocks, want %d", row.name, figure, row.figure)
		}
		if mark := row.r.Figure(Mark); mark != row.mark {
			t.Errorf("%s: the figure at the mark is %d blocks, want %d", row.name, mark, row.mark)
		}
		if bound := row.r.Bound(); bound != figure-figure%1000 {
			t.Errorf("%s: the bound is %d blocks, want the figure at the limit, %d, rounded down to a thousand", row.name, bound, figure)
		}
		if away := math.Abs(float64(known)/figureOfTheReference - 1); !row.ownSet && away >= 0.03 {
			t.Errorf("%s: with a ratio of 1, the figure at the limit is %d blocks, which is %.1f %% away from that of the reference; want less than 3 %%", row.name, known, 100*away)
		}
	}
}

func TestAMachineSlowerThanCIKeepsItsOwnFigure(t *testing.T) {
	t.Parallel()
	times := func(took time.Duration) time.Duration { return time.Duration(float64(took) * ciOverReference * 1.2) }
	slower := Record{
		Set:    Migration{Files: 342, Time: times(10_351_209_280), Blocks: 1_037_501},
		Replay: Migration{Files: 1223, Time: times(26_654_960_141), Blocks: 1_241_008},
		Newest: Migration{Files: 300, Time: times(8_612_781_696), Blocks: 307_542},
	}
	if factor := slower.LoadFactor(); factor != 1 {
		t.Errorf("LoadFactor() = %g, want 1", factor)
	}
	if figure, own := slower.Figure(Limit), figureInCI(slower, 1); figure != own {
		t.Errorf("the figure at the limit is %d blocks, want its own, %d", figure, own)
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
		{"no JSON", "calibration: the set as built", ""},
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
