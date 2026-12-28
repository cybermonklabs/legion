package main

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// setTestMs is what a call of each read takes in the tests' trials: as long as production's took.
func setTestMs(d neighbourDatabase, r neighbourRead) float64 {
	for _, s := range d.Statements {
		if s.Hash == r.hash {
			return s.MeanExecMs
		}
	}
	return ratio(d.Target.workMs().sum(), r.production.sum())
}

const setTestWriteMs = 0.01

func setTestWrites(d neighbourDatabase, m int) float64 {
	var calls float64
	if d.Writes != nil {
		for _, op := range d.Writes.Operations {
			calls += op.Statements[m] + op.SyntheticStatements[m]
		}
	}
	return calls
}

// writeSetTestTrial writes the neighbour-cpu.json of a trial of p's minutes 0 to 9, whose first three
// read 5% of their blocks from disk. Each second of load costs perLoad CPU seconds. The statements of
// notRun, each by its database and hash, did not run.
// setTestRulings lets a setting of the small test series pass every limit but the ones named.
func setTestRulings(but ...string) []string {
	var args []string
	limits := []string{neighbourLimitForecast, neighbourLimitAgain, neighbourLimitWork, neighbourLimitBorrowed}
	for _, db := range []string{"broker", "legion_infra", "legion_linux_k8s", "legion_bet_v2"} {
		limits = append(limits, neighbourLimitReads+db, neighbourLimitBlocks+db)
	}
	for _, limit := range limits {
		if !slices.Contains(but, limit) {
			args = append(args, "-setting-ruling", limit+"=0.001,dispatch://EXAMPLE-1/comment/2", "-setting-ruling", limit+"=1000,dispatch://EXAMPLE-1/comment/2")
		}
	}
	return args
}

func writeSetTestTrial(t *testing.T, p neighbourProfile, sha string, at time.Time, perLoad float64, edit func(f *neighbourCPUFile), notRun ...[2]string) string {
	t.Helper()
	f := neighbourCPUFile{ProfileSHA256: sha, Hour: p.Hour, Multiple: p.Multiple, Setting: p.Setting, WindowStart: at, StartMinute: 0, Minutes: 10}
	for i := range p.Databases {
		d := &p.Databases[i]
		if d.IdleSeries != nil {
			continue
		}
		got := neighbourCPUDatabase{Name: d.Name, CPUTarget: neighbourDatabaseRunOf(*d, p.Instance).CPUTarget,
			CallBlocks: &neighbourCallBlocks{Calls: 100, Run: 110, Production: 100, OfProduction: 1.1, Within: true}}
		var load neighbourMinutes
		for _, r := range d.reads() {
			if slices.Contains(notRun, [2]string{d.Name, r.hash}) {
				continue
			}
			s := neighbourStatementCost{Hash: r.hash, MeanMs: setTestMs(*d, r), ListValues: 7, Blocks: 90, ProductionBlocks: 100}
			if r.hash == "s2" {
				s.Blocks, s.ProductionBlocks = 240, 200
			}
			for m := range 10 {
				s.Calls[m] = r.calls[m]
				load[m] += s.Calls[m] * s.MeanMs / 60e3
			}
			got.Statements = append(got.Statements, s)
		}
		writes := neighbourStatementCost{Hash: "INSERT", Writes: true, MeanMs: setTestWriteMs}
		for m := range 10 {
			writes.Calls[m] = setTestWrites(*d, m)
			load[m] += writes.Calls[m] * setTestWriteMs / 60e3
			got.CPU[m], got.WorkUs[m] = load[m]*perLoad, load[m]*60e6
			got.Disk[m], got.BufferCache[m] = 10, 990
			if m < 3 {
				got.Disk[m], got.BufferCache[m] = 50, 950
			}
			f.MeasuredCPU[m] += got.CPU[m]
			f.CPUSecondsPerSecond[m], f.SentShare[m] = f.MeasuredCPU[m], 1
		}
		got.Statements = append(got.Statements, writes)
		f.Databases = append(f.Databases, got)
	}
	if edit != nil {
		edit(&f)
	}
	path := filepath.Join(t.TempDir(), "trial-cpu.json")
	if err := writeIndentedJSON(path, f); err != nil {
		t.Fatal(err)
	}
	return path
}

func setTestDatabase(t *testing.T, f *neighbourCPUFile, name string) *neighbourCPUDatabase {
	t.Helper()
	i := slices.IndexFunc(f.Databases, func(d neighbourCPUDatabase) bool { return d.Name == name })
	if i < 0 {
		t.Fatalf("the trial holds no %s", name)
	}
	return &f.Databases[i]
}

func setTestCPUPerLoad(p neighbourProfile) float64 {
	all, _, work, _ := neighbourCPUTargets(p)
	return all.sum() / work.sum()
}

// TestTrialsSetTheReadsOfEachMinute: a second of load costs in the trial what a second of
// production's work did over the hour, so each database's reads and writes of each minute, at the times
// that the trial gave their calls, come to 5% more than its own CPU target there, but where its writes
// alone cost more. A read keeps the length of its lists in the trial, and one that the trial did not run
// keeps its calls and is named. The writes stay as they are.
func TestTrialsSetTheReadsOfEachMinute(t *testing.T) {
	dir := writeNeighbourTestSeries(t, nil)
	snapshots, _, _ := neighbourTestSnapshots(t, nil)
	given, _, err := runNeighbourTestProfile(t, dir, storedTestHour, "-catalog-snapshots", snapshots)
	if err != nil {
		t.Fatalf("neighbour-profile: %v", err)
	}
	perLoad := setTestCPUPerLoad(given)
	trial := writeSetTestTrial(t, given, "first", storedTestStart, perLoad, nil, [2]string{"legion_infra", "s2"})
	p, out, err := runNeighbourTestProfile(t, dir, storedTestHour, append(setTestRulings(), "-catalog-snapshots", snapshots, "-trials", trial)...)
	if err != nil {
		t.Fatalf("neighbour-profile -trials: %v", err)
	}
	if p.Setting == nil || len(p.Setting.Trials) != 1 || len(p.Setting.Trials[0].Readings) != 7 || p.Setting.Trials[0].Readings[0].Minute != 3 {
		t.Fatalf("the setting is %+v, want one trial with minutes 3 to 9", p.Setting)
	}
	databases := 0
	for i := range p.Databases {
		d, was := &p.Databases[i], given.Databases[i]
		if d.IdleSeries != nil {
			continue
		}
		databases++
		target := neighbourDatabaseRunOf(was, p.Instance).CPUTarget
		for m := range target {
			var ms float64
			for _, r := range d.reads() {
				if !(d.Name == "legion_infra" && r.hash == "s2") {
					ms += r.calls[m] * setTestMs(was, r)
				}
			}
			writes := setTestWrites(was, m) * setTestWriteMs
			cpu, want := (ms+writes)/60e3*perLoad, max(1.05*target[m], writes/60e3*perLoad)
			if math.Abs(cpu-want) > 1e-3*want+1e-6 {
				t.Errorf("%s's calls of minute %d cost %.4f CPU s/s by the trial's times, want %.4f", d.Name, m, cpu, want)
				break
			}
		}
		if d.Writes != nil && !reflect.DeepEqual(d.Writes.Operations, was.Writes.Operations) {
			t.Errorf("%s's writes changed from %+v to %+v", d.Name, was.Writes.Operations, d.Writes.Operations)
		}
	}
	if databases < 3 {
		t.Fatalf("the test's profile loads %d databases, want three or more", databases)
	}
	was, is := profileStatement(t, profileDatabase(t, given, "legion_infra"), "s2"), profileStatement(t, profileDatabase(t, p, "legion_infra"), "s2")
	if is.Calls != was.Calls || len(p.Setting.NoTrial) != 1 || !strings.Contains(p.Setting.NoTrial[0], "legion_infra's s2") {
		t.Errorf("s2, which no trial ran, runs %g calls of %g, and the setting names %q", is.Calls.sum(), was.Calls.sum(), p.Setting.NoTrial)
	}
	if s := profileStatement(t, profileDatabase(t, p, "legion_infra"), "s1"); s.ListValues != 7 {
		t.Errorf("s1's lists hold %d values, want the trial's 7", s.ListValues)
	}
	if err := checkSetTestProfile(t, dir, snapshots, out); err != nil {
		t.Errorf("the profile's own check: %v", err)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func checkSetTestProfile(t *testing.T, dir, snapshots, path string) error {
	t.Helper()
	return runNeighbourProfile([]string{"-series", dir, "-hour", storedTestHour.Format(time.RFC3339), "-catalog-snapshots", snapshots,
		"-seed-sizes", neighbourTestFile(t, "seed.csv", neighbourTestSeedSizesCSV), "-check", path})
}

// TestASettingForecastsTheBlocksOfTheHour: s1 touches 0.9 of production's blocks and s2 1.2 times them,
// so a call of the hour touches what the hour's mix of the two gives, whatever the trial's minutes ran.
func TestASettingForecastsTheBlocksOfTheHour(t *testing.T) {
	dir := writeNeighbourTestSeries(t, nil)
	given, _, err := runNeighbourTestProfile(t, dir, storedTestHour)
	if err != nil {
		t.Fatalf("neighbour-profile: %v", err)
	}
	p, _, err := runNeighbourTestProfile(t, dir, storedTestHour, append(setTestRulings(), "-trials", writeSetTestTrial(t, given, "first", storedTestStart, setTestCPUPerLoad(given), nil))...)
	if err != nil {
		t.Fatalf("neighbour-profile -trials: %v", err)
	}
	d := profileDatabase(t, p, "legion_infra")
	s1, s2 := profileStatement(t, d, "s1").Calls.sum(), profileStatement(t, d, "s2").Calls.sum()
	i := slices.IndexFunc(p.Setting.Databases, func(s neighbourSetDatabase) bool { return s.Name == "legion_infra" })
	b := p.Setting.Databases[i].Blocks
	if want := (90*s1 + 240*s2) / (100*s1 + 200*s2); b == nil || !nearRel(b.OfProduction, want) || !b.Within || b.LeftOutWorkShare != 0 {
		t.Errorf("legion_infra's blocks are forecast at %+v, want %.3f of production's from %.0f calls of s1 and %.0f of s2", b, want, s1, s2)
	}
}

// TestAReadOfLargeRowsRunsItsAddedCallsWithoutSendingThem: a call above production's of a read whose
// rows are over 64 kB costs what that form costs, half of the plain one here, so more of them run; a
// read of 64 kB sends every row.
func TestAReadOfLargeRowsRunsItsAddedCallsWithoutSendingThem(t *testing.T) {
	dir := writeNeighbourTestSeries(t, nil)
	given, _, err := runNeighbourTestProfile(t, dir, storedTestHour)
	if err != nil {
		t.Fatalf("neighbour-profile: %v", err)
	}
	perLoad := setTestCPUPerLoad(given) / 2
	costs := neighbourReadForms{Source: "a test", Databases: map[string]map[string]neighbourReadFormCost{}}
	for _, d := range given.Databases {
		costs.Databases[d.Name] = map[string]neighbourReadFormCost{}
		for _, r := range d.reads() {
			costs.Databases[d.Name][r.hash] = neighbourReadFormCost{RowBytes: 65536, PlainMs: 4, SerializeMs: 2, PlainBlocks: 100, SerializeBlocks: 91}
		}
	}
	large := costs.Databases["legion_infra"]["s1"]
	large.RowBytes++
	costs.Databases["legion_infra"]["s1"] = large
	forms := neighbourTestFile(t, "forms.json", string(mustJSON(t, costs)))
	p, _, err := runNeighbourTestProfile(t, dir, storedTestHour, append(setTestRulings(), "-trials", writeSetTestTrial(t, given, "first", storedTestStart, perLoad, nil), "-read-forms", forms)...)
	if err != nil {
		t.Fatalf("neighbour-profile -trials: %v", err)
	}
	was, d := profileDatabase(t, given, "legion_infra"), profileDatabase(t, p, "legion_infra")
	s1, s2 := profileStatement(t, d, "s1"), profileStatement(t, d, "s2")
	if !s1.Serialize || s2.Serialize || s1.ProductionCalls == nil {
		t.Fatalf("s1 has serialize %t and s2 %t, want the first alone, with production's calls beside its own", s1.Serialize, s2.Serialize)
	}
	target := neighbourDatabaseRunOf(was, p.Instance).CPUTarget
	for m := range target {
		added := max(0, s1.Calls[m]-s1.ProductionCalls[m])
		ms := (s1.Calls[m]-added)*s1.MeanExecMs + added*s1.MeanExecMs/2 + s2.Calls[m]*s2.MeanExecMs + setTestWrites(was, m)*setTestWriteMs
		if cpu, want := ms/60e3*perLoad, 1.05*target[m]; math.Abs(cpu-want) > 1e-3*want+1e-6 {
			t.Errorf("legion_infra's calls of minute %d cost %.4f CPU s/s, want %.4f", m, cpu, want)
			break
		}
	}
}

// TestTheReadsOfATrialStandWhereItForecastsTheHour: a trial of the set reads that costs what the
// forecast said leaves them as they are, byte for byte, for the hour. One that costs a fifth more sets
// them again, and where a trial of those costs more again, no profile is written: the file holds why,
// which cluster.sh calibrate reads, until a ruling is named.
func TestTheReadsOfATrialStandWhereItForecastsTheHour(t *testing.T) {
	dir := writeNeighbourTestSeries(t, nil)
	given, _, err := runNeighbourTestProfile(t, dir, storedTestHour)
	if err != nil {
		t.Fatalf("neighbour-profile: %v", err)
	}
	perLoad := setTestCPUPerLoad(given)
	first := writeSetTestTrial(t, given, "first", storedTestStart, perLoad, nil)
	profile := func(rulings []string, args ...string) (neighbourProfile, string, error) {
		return runNeighbourTestProfile(t, dir, storedTestHour, append(rulings, args...)...)
	}
	others := setTestRulings(neighbourLimitAgain, neighbourLimitForecast)
	set, setPath, err := profile(others, "-trials", first)
	if err != nil {
		t.Fatalf("neighbour-profile -trials: %v", err)
	}
	if !set.Setting.Forecast.within() || !nearRel(math.Round(1e3*set.Setting.Forecast.Hour)/1e3, 1.05) {
		t.Fatalf("the set reads are forecast at %s, want 1.05", set.Setting.Forecast)
	}
	_, sum, err := readNeighbourProfile(setPath)
	if err != nil {
		t.Fatal(err)
	}
	second := func(times float64) string {
		return writeSetTestTrial(t, set, sum, storedTestStart.Add(time.Hour), times*perLoad, nil)
	}
	_, stands, err := profile(others, "-trials", second(1)+","+first, "-ran", setPath)
	if err != nil {
		t.Fatalf("a trial that costs what the forecast said: %v", err)
	}
	want, _ := os.ReadFile(setPath)
	if got, _ := os.ReadFile(stands); !bytes.Equal(got, want) {
		t.Error("a trial that costs what the forecast said does not answer the profile it ran")
	}
	if _, _, err := profile(others, "-trials", first, "-ran", setPath); err == nil || !strings.Contains(err.Error(), sum) {
		t.Errorf("-ran beside a trial of another profile answered %v, want a refusal naming %s", err, sum)
	}
	dear := second(1.2)
	again, againPath, err := profile(others, "-trials", first+","+dear, "-ran", setPath)
	if err != nil {
		t.Fatalf("a trial that costs a fifth more: %v", err)
	}
	if again.Setting.RanForecast == nil || math.Abs(again.Setting.RanForecast.Hour-1.26) > 0.005 || math.Abs(again.Setting.Forecast.Hour-1.05) > 0.001 {
		t.Fatalf("the reads that the trial ran are forecast at %v and the new ones at %s, want 1.26 and 1.05", again.Setting.RanForecast, again.Setting.Forecast)
	}
	_, sum, err = readNeighbourProfile(againPath)
	if err != nil {
		t.Fatal(err)
	}
	third := writeSetTestTrial(t, again, sum, storedTestStart.Add(2*time.Hour), 1.4*perLoad, nil)
	args := []string{"-trials", first + "," + dear + "," + third, "-ran", againPath}
	_, out, err := profile(others, args...)
	if err == nil || !strings.Contains(err.Error(), "misses again") {
		t.Fatalf("a second miss answered %v, want a stop", err)
	}
	stop, _, readErr := readStepFile[neighbourStop](out, "stop", "a stop", false)
	if readErr != nil || !strings.Contains(stop.Stop, "misses again") || stop.Setting == nil || len(stop.Setting.Databases) == 0 {
		t.Errorf("the stop's file holds %+v (%v), want the reason beside the setting", stop, readErr)
	}
	if _, _, err := readNeighbourProfile(out); err == nil {
		t.Error("the stop's file reads as a profile")
	}
	_, stands, err = profile(setTestRulings(), args...)
	if err != nil {
		t.Fatalf("a second miss whose forecast is ruled on: %v", err)
	}
	want, _ = os.ReadFile(againPath)
	if got, _ := os.ReadFile(stands); !bytes.Equal(got, want) {
		t.Error("a forecast that a ruling allows does not answer the profile that the trial ran, so another trial would run")
	}
	ruled, _, err := profile(setTestRulings(neighbourLimitForecast), args...)
	if err != nil {
		t.Fatalf("a second miss with a ruling: %v", err)
	}
	if !slices.ContainsFunc(ruled.Setting.Beyond, func(b neighbourBeyond) bool {
		return b.Limit == neighbourLimitAgain && b.Ruling == "dispatch://EXAMPLE-1/comment/2"
	}) {
		t.Errorf("a second miss with a ruling leaves the setting %+v, want the miss and its ruling", ruled.Setting.Beyond)
	}
}

// TestASettingNamesEachLimitItIsBeyond: the limits hold at their edges.
func TestASettingNamesEachLimitItIsBeyond(t *testing.T) {
	edge := neighbourForecast{Hour: 1, P95: 1.1, Peak: 1.05}
	for _, c := range []struct {
		what string
		edit func(s *neighbourSetting)
		want string
	}{
		{"each limit's edge", func(s *neighbourSetting) {}, ""},
		{"an hour short of its target", func(s *neighbourSetting) { s.Forecast.Hour = 0.999 }, "0.999"},
		{"a p95 minute over a tenth above", func(s *neighbourSetting) { s.Forecast.P95 = 1.101 }, "1.101"},
		{"a highest minute short of its target", func(s *neighbourSetting) { s.Forecast.Peak = 0.99 }, "0.990"},
		{"more work than 1.3 times", func(s *neighbourSetting) { s.WorkOfProduction = 1.31 }, "1.31"},
		{"a small database's reads at under 0.65", func(s *neighbourSetting) { s.Databases[1].ReadsCost = 0.64 }, "small's reads"},
		{"a large one's reads at over 2.5", func(s *neighbourSetting) { s.Databases[0].ReadsCost = 2.51 }, "large's reads"},
		{"a small one's reads at over 2.5", func(s *neighbourSetting) { s.Databases[1].ReadsCost = 20 }, ""},
		{"reads that touch a third more blocks", func(s *neighbourSetting) {
			s.Databases[1].Blocks = &neighbourCallBlocks{Calls: 1, Run: 133, Production: 100, OfProduction: 1.33}
		}, "small's hour is forecast at 133"},
		{"a third more, not judged", func(s *neighbourSetting) {
			s.Databases[1].Blocks = &neighbourCallBlocks{Calls: 1, Run: 133, Production: 100, OfProduction: 1.33, NotJudged: "it borrows"}
		}, ""},
	} {
		s := neighbourSetting{Forecast: edge, WorkOfProduction: 1.3,
			Databases: []neighbourSetDatabase{{Name: "large", Runs: true, WorkShare: 0.1, ReadsCost: 2.5}, {Name: "small", Runs: true, WorkShare: 0.099, ReadsCost: 0.65}}}
		c.edit(&s)
		got := s.beyond(0.05)
		if c.want == "" && len(got) > 0 || c.want != "" && (len(got) != 1 || !strings.Contains(got[0].Text, c.want)) {
			t.Errorf("%s: beyond %q, want %q", c.what, got, c.want)
		}
	}
}

// TestAReadTakesTheFormThatSendsNoRowsOnlyWhereItsPlanStays: above 64 kB of rows, and only where both
// forms touch the same blocks within a tenth.
func TestAReadTakesTheFormThatSendsNoRowsOnlyWhereItsPlanStays(t *testing.T) {
	for _, c := range []struct {
		rows, plain, serialize float64
		want                   bool
	}{{65537, 100, 100, true}, {65536, 100, 100, false}, {1 << 20, 100, 90, true}, {1 << 20, 100, 89, false}, {1 << 20, 100, 110, true}, {1 << 20, 100, 111, false}} {
		form := neighbourReadFormCost{RowBytes: c.rows, PlainMs: 1, SerializeMs: 1, PlainBlocks: c.plain, SerializeBlocks: c.serialize}
		if got := form.serializes(); got != c.want {
			t.Errorf("a read of %g bytes that touches %g blocks plain and %g in the explain takes that form: %t, want %t", c.rows, c.plain, c.serialize, got, c.want)
		}
	}
}

// TestARulingLetsItsOwnLimitPassAsFarAsItSays: a ruling on one figure covers no other limit, no other
// database and no worse figure.
func TestARulingLetsItsOwnLimitPassAsFarAsItSays(t *testing.T) {
	const reference = "dispatch://EXAMPLE-1/comment/2"
	for _, c := range []struct {
		ruling string
		passed neighbourBeyond
		allows bool
	}{
		{"work=1.6", neighbourBeyond{Limit: "work", Value: 1.6}, true},
		{"work=1.6", neighbourBeyond{Limit: "work", Value: 1.61}, false},
		{"work=1.6", neighbourBeyond{Limit: "borrowed", Value: 0.06}, false},
		{"reads:legion_infra=2.7", neighbourBeyond{Limit: "reads:legion_infra", Value: 2.6}, true},
		{"reads:legion_infra=2.7", neighbourBeyond{Limit: "reads:legion_vlx", Value: 2.6}, false},
		{"reads:legion_infra=2.7", neighbourBeyond{Limit: "blocks:legion_infra", Value: 1.3}, false},
		{"blocks:broker=0.6", neighbourBeyond{Limit: "blocks:broker", Value: 0.7, Below: true}, true},
		{"blocks:broker=0.6", neighbourBeyond{Limit: "blocks:broker", Value: 0.5, Below: true}, false},
		{"blocks:broker=0.6", neighbourBeyond{Limit: "blocks:broker", Value: 1.3}, false},
	} {
		r, err := parseNeighbourRuling(c.ruling + "," + reference)
		if err != nil {
			t.Fatal(err)
		}
		if got := c.passed.under([]neighbourRuling{r}); (got.Ruling == reference) != c.allows {
			t.Errorf("%s on %s at %g (below: %t) allows %t, want %t", c.ruling, c.passed.Limit, c.passed.Value, c.passed.Below, got.Ruling == reference, c.allows)
		}
	}
	for _, text := range []string{reference, "work=1.6", "work=1.6,", "work=x," + reference, "work=-1," + reference, "reads:=2," + reference, "speed=2," + reference} {
		if r, err := parseNeighbourRuling(text); err == nil || !strings.Contains(err.Error(), "LIMIT=VALUE,REFERENCE") {
			t.Errorf("-setting-ruling %q answered %+v and %v, want it refused with its form", text, r, err)
		}
	}
}

// TestALoadCostsWhatTheTrialsMinutesSay: the newest trial's minutes give 1.0 at 10 s/s and 1.4 at 30,
// which hold in between and no higher; an older trial of 5 s/s at 1.2 holds up to its load, and the way
// between the two is a line. A forecast by the first minutes alone would call 30 s/s a third cheaper.
func TestALoadCostsWhatTheTrialsMinutesSay(t *testing.T) {
	cpu := func(r neighbourTrialMinute) float64 { return r.CPU }
	newest := neighbourTrial{Readings: []neighbourTrialMinute{{Load: 10, CPU: 10}, {Load: 20, CPU: 24}, {Load: 30, CPU: 42}}}
	low := neighbourTrial{Readings: []neighbourTrialMinute{{Load: 4, CPU: 4.8}, {Load: 6, CPU: 7.2}}}
	both, one := neighbourRiseOf([]neighbourTrial{low, newest}, cpu), neighbourRiseOf([]neighbourTrial{newest}, cpu)
	for _, c := range []struct{ load, both, one float64 }{{1, 1.2, 1}, {5, 1.2, 1}, {7.5, 1.1, 1}, {10, 1, 1}, {20, 1.2, 1.2}, {30, 1.4, 1.4}, {60, 1.4, 1.4}} {
		if got := both.rate(c.load); !nearRel(got, c.both) {
			t.Errorf("with a trial of a lower load, a second at %g s/s costs %g, want %g", c.load, got, c.both)
		}
		if got := one.rate(c.load); !nearRel(got, c.one) {
			t.Errorf("a second at %g s/s costs %g, want %g", c.load, got, c.one)
		}
	}
	if both.MissMost > 1e-9 {
		t.Errorf("the line misses minutes that lie on it by %g", both.MissMost)
	}
}

// TestATrialRunsTenMinutesWithTheHighest: and with the p95 minute, the fourth highest of the hour, where
// ten minutes hold both, after two minutes of its own load; as many of them as can be are quiet ones, as
// most of the hour is.
func TestATrialRunsTenMinutesWithTheHighest(t *testing.T) {
	for _, c := range []struct {
		what  string
		loads map[int]float64
		start int
	}{
		{"the judged minutes close together and the quiet ones after them", map[int]float64{40: 3, 41: 3, 42: 3, 43: 3, 44: 3.8, 45: 3.4, 46: 4, 47: 3.9}, 43},
		{"the p95 minute far from the highest", map[int]float64{5: 3.4, 6: 3.4, 7: 3.4, 40: 3, 41: 3, 46: 4}, 42},
		{"the highest minute the last of the hour", map[int]float64{59: 4, 58: 3.9, 57: 3.8}, 50},
	} {
		target := everyNeighbourMinute(1)
		for m, v := range c.loads {
			target[m] = v
		}
		if w := neighbourTrialWindowOf(target); w.Minutes != 10 || w.StartMinute != c.start {
			t.Errorf("%s: the trial runs %+v, want ten minutes from minute %d", c.what, w, c.start)
		}
	}
}

// TestATrialThatCannotSetTheReadsIsRefused, each for a reason that names what is wrong, and no file is
// written.
func TestATrialThatCannotSetTheReadsIsRefused(t *testing.T) {
	dir := writeNeighbourTestSeries(t, nil)
	given, _, err := runNeighbourTestProfile(t, dir, storedTestHour)
	if err != nil {
		t.Fatalf("neighbour-profile: %v", err)
	}
	for _, c := range []struct {
		what string
		edit func(f *neighbourCPUFile)
		want []string
	}{
		{"another hour", func(f *neighbourCPUFile) { f.Hour = storedTestStart }, []string{"hour", "21:00"}},
		{"another multiple", func(f *neighbourCPUFile) { f.Multiple = 1 }, []string{"multiple 1"}},
		{"a profile of other targets", func(f *neighbourCPUFile) { setTestDatabase(t, f, "legion_infra").CPUTarget[3] = 21 }, []string{"legion_infra", "minute 3"}},
		{"one database alone", func(f *neighbourCPUFile) { f.Only = []string{"legion_infra"} }, []string{"whole load"}},
		{"a run that timed no statement", func(f *neighbourCPUFile) { setTestDatabase(t, f, "legion_infra").Statements = nil }, []string{"legion_infra", "statements"}},
		{"a database it did not run", func(f *neighbourCPUFile) {
			f.Databases = slices.DeleteFunc(f.Databases, func(d neighbourCPUDatabase) bool { return d.Name == "legion_linux_k8s" })
		}, []string{"legion_linux_k8s"}},
		{"a minute with no CPU yet", func(f *neighbourCPUFile) { f.MeasuredCPU[9] = 0 }, []string{"[9]"}},
		{"work that Query Insights did not give", func(f *neighbourCPUFile) { f.ShareSource = neighbourShareStatements }, []string{"Query Insights"}},
		{"a minute with no blocks yet", func(f *neighbourCPUFile) {
			for i := range f.Databases {
				f.Databases[i].Disk[8], f.Databases[i].BufferCache[8] = 0, 0
			}
		}, []string{"[8]"}},
		{"a minute not sent whole", func(f *neighbourCPUFile) { f.SentShare[6] = 0.94 }, []string{"0.940", "minute 6"}},
		{"four minutes in memory", func(f *neighbourCPUFile) {
			for i := range f.Databases {
				f.Databases[i].Disk[5], f.Databases[i].BufferCache[5] = 11, 989
			}
		}, []string{"in memory", "last 4"}},
		{"a window past the hour", func(f *neighbourCPUFile) { f.StartMinute = 55 }, []string{"55"}},
	} {
		_, out, err := runNeighbourTestProfile(t, dir, storedTestHour, "-trials", writeSetTestTrial(t, given, "first", storedTestStart, setTestCPUPerLoad(given), c.edit))
		if err == nil {
			t.Errorf("a trial of %s was taken", c.what)
			continue
		}
		for _, want := range c.want {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("a trial of %s answered %v, want a refusal naming %q", c.what, err, want)
			}
		}
		if _, err := os.Stat(out); err == nil {
			t.Errorf("a refused trial of %s wrote %s", c.what, out)
		}
	}
}
