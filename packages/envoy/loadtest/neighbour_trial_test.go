package main

import (
	"crypto/sha256"
	"encoding/hex"
	"math"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

const neighbourTestCPUPerWork = 61.0

// neighbourTestTrial writes the neighbour-cpu.json of a trial of p's first ten minutes. Minutes 0 to 2
// read 5% of their blocks from disk and burn 100 s/s, all of it in writes; minutes 3 to 9 read 1%.
// There legion_infra burns 20 s/s, a quarter of the server's time in its writes, legion_linux_k8s 12,
// half of it in its writes, legion_bet_v2 30 and broker 10, neither with a write, and each second of
// every one's work costs 61, as production's did over the hour.
func neighbourTestTrial(t *testing.T, p neighbourProfile, edit func(f *neighbourCPUFile)) string {
	t.Helper()
	f := neighbourCPUFile{ProfileSHA256: "the-trials-profile", Hour: p.Hour, Multiple: p.Multiple, StartMinute: 0, Minutes: 10}
	cpu := map[string]float64{"legion_infra": 20, "legion_linux_k8s": 12, "legion_bet_v2": 30, "broker": 10}
	writes := map[string]float64{"legion_infra": 250, "legion_linux_k8s": 500}
	for _, d := range p.Databases {
		if d.IdleSeries != nil {
			continue
		}
		got := neighbourCPUDatabase{Name: d.Name, CPUTarget: neighbourDatabaseRunOf(d, p.Instance).CPUTarget,
			CallBlocks: &neighbourCallBlocks{Calls: 100, Run: 110, Production: 100, OfProduction: 1.1, Within: true}}
		for m := range 10 {
			got.CPU[m], got.ReadsServerMs[m], got.WritesServerMs[m] = cpu[d.Name], 1000-writes[d.Name], writes[d.Name]
			got.WorkUs[m] = cpu[d.Name] / neighbourTestCPUPerWork * 60e6
			got.Disk[m], got.BufferCache[m] = 10, 990
			if m < 3 {
				got.CPU[m], got.ReadsServerMs[m], got.WritesServerMs[m] = 100, 0, 1000
				got.Disk[m], got.BufferCache[m] = 50, 950
			}
			f.MeasuredCPU[m] += got.CPU[m]
		}
		f.Databases = append(f.Databases, got)
	}
	for m := range 10 {
		f.SentShare[m] = 1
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

func trialDatabase(t *testing.T, databases []neighbourTrialDatabase, name string) neighbourTrialDatabase {
	t.Helper()
	i := slices.IndexFunc(databases, func(d neighbourTrialDatabase) bool { return d.Name == name })
	if i < 0 {
		t.Fatalf("the trial records no %s: %+v", name, databases)
	}
	return databases[i]
}

func trialReading(t *testing.T, f *neighbourCPUFile, name string) *neighbourCPUDatabase {
	t.Helper()
	i := slices.IndexFunc(f.Databases, func(d neighbourCPUDatabase) bool { return d.Name == name })
	if i < 0 {
		t.Fatalf("the trial read no %s", name)
	}
	return &f.Databases[i]
}

func checkReadsTimes(t *testing.T, given, remade neighbourDatabase, k float64) {
	t.Helper()
	checkReadsTimesEach(t, given, remade, func(int) float64 { return k })
}

// infraTestWrites is legion_infra's part of its writes' mean work over minutes 3 to 9 in minute m: they
// send 360 statements a minute, and in minute 9, which has no measured insert, 60 and one for each of
// the insert's two tables.
func infraTestWrites(m int) float64 {
	if m == 9 {
		return 62 / ((6*360 + 62) / 7.0)
	}
	return 360 / ((6*360 + 62) / 7.0)
}

func checkReadsTimesEach(t *testing.T, given, remade neighbourDatabase, times func(m int) float64) {
	t.Helper()
	near3 := func(got, want float64) bool { return math.Abs(got-want) <= 0.0005+1e-9 }
	for _, s := range given.Statements {
		got := profileStatement(t, remade, s.Hash)
		for m := range s.Calls {
			if !near3(got.Calls[m], s.Calls[m]*times(m)) {
				t.Errorf("%s's %s runs %g calls in minute %d, want the given profile's %g times %g", given.Name, s.Hash, got.Calls[m], m, s.Calls[m], times(m))
				break
			}
		}
	}
	if given.Fitted != nil {
		for m := range given.Fitted.Selects {
			if !near3(remade.Fitted.Selects[m], given.Fitted.Selects[m]*times(m)) {
				t.Errorf("%s's fitted reads run %g calls in minute %d, want the given profile's %g times %g", given.Name, remade.Fitted.Selects[m], m, given.Fitted.Selects[m], times(m))
				break
			}
		}
	}
	operations := func(d neighbourDatabase) []neighbourWriteOp {
		if d.Writes == nil {
			return nil
		}
		return d.Writes.Operations
	}
	if !reflect.DeepEqual(operations(remade), operations(given)) {
		t.Errorf("%s's writes are not the given profile's", given.Name)
	}
}

// TestATrialSetsOneFactorForEachDatabasesReads: from the trial's minutes 3 to 9, the first from which
// on at most 1% of the blocks come from disk, legion_infra's CPU target is (6 x 20 + 40) / 7 s/s, so
// 1.05 of it is 24; it measured 20, 5 of them its writes, so its reads take (24 - 5) / 15 of their calls
// over those minutes, and its writes keep theirs. Within the hour each minute's reads make up what its
// writes leave of its own target, W by the statements they send there: a minute of 20 takes
// (1.05 x 20 - W) / (15 x 20 / (160 / 7)) of its calls, and minute 7, of 40, (1.05 x 40 - W) /
// (15 x 40 / (160 / 7)). The three cold minutes count in none of it. The others come out the same way: broker 12 / 10 and legion_bet_v2 24 / 30 in every
// minute, since they write nothing, and legion_linux_k8s (12 - 6) / 6. An idle database takes none.
func TestATrialSetsOneFactorForEachDatabasesReads(t *testing.T) {
	dir := writeNeighbourTestSeries(t, nil)
	given, _, err := runNeighbourTestProfile(t, dir, storedTestHour)
	if err != nil {
		t.Fatalf("neighbour-profile: %v", err)
	}
	path := neighbourTestTrial(t, given, nil)
	p, _, err := runNeighbourTestProfile(t, dir, storedTestHour, "-trial", path)
	if err != nil {
		t.Fatalf("neighbour-profile -trial: %v", err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	trial := p.Trial
	if trial == nil || trial.File != path || trial.SHA256 != hex.EncodeToString(sum[:]) || trial.ProfileSHA256 != "the-trials-profile" || trial.StartMinute != 0 || trial.Minutes != 10 ||
		trial.FactorStartMinute != 3 || trial.FactorMinutes != 7 || trial.Aim != 1.05 || len(trial.DiskShares) != 10 || !nearRel(trial.DiskShares[2], 0.05) || !nearRel(trial.DiskShares[3], 0.01) {
		t.Fatalf("the profile records the trial %+v, want its file, hashes, minutes 0 to 9, their disk shares, the factors' minutes 3 to 9 and the aim of 1.05", trial)
	}
	if len(trial.Databases) != 4 {
		t.Errorf("the trial records %+v, want the four databases that schedule reads and no idle one", trial.Databases)
	}
	for name, want := range map[string]neighbourTrialDatabase{
		"legion_infra":     {Factor: 19.0 / 15, WorkShare: 1.0 / 3, WorkTarget: 160.0 / 7, Work: 20, WritesWork: 5, CPU: 20},
		"legion_linux_k8s": {Factor: 1, WorkShare: 1.0 / 6, WorkTarget: 80.0 / 7, Work: 12, WritesWork: 6, CPU: 12},
		"legion_bet_v2":    {Factor: 0.8, WorkShare: 1.0 / 3, WorkTarget: 160.0 / 7, Work: 30, CPU: 30},
		"broker":           {Factor: 1.2, WorkShare: 1.0 / 6, WorkTarget: 80.0 / 7, Work: 10, CPU: 10},
	} {
		got := trialDatabase(t, trial.Databases, name)
		if !nearRel(got.Factor, want.Factor) || !nearRel(got.WorkShare, want.WorkShare) || !nearRel(got.WorkTarget, want.WorkTarget/neighbourTestCPUPerWork) ||
			!nearRel(got.Work, want.Work/neighbourTestCPUPerWork) || !nearRel(got.WritesWork, want.WritesWork/neighbourTestCPUPerWork) || !nearRel(got.CPU, want.CPU) || got.Blocks.Calls != 100 || got.Ruling != "" {
			t.Errorf("%s records %+v, want %+v with its blocks for each call and no ruling", name, got, want)
		}
		inMinute := func(m int) float64 {
			target, writes := want.WorkTarget*7/8, want.WritesWork
			if m == 7 {
				target *= 2
			}
			if name == "legion_infra" {
				writes *= infraTestWrites(m)
			}
			return (1.05*target - writes) / ((want.Work - want.WritesWork) * target / want.WorkTarget)
		}
		checkReadsTimesEach(t, profileDatabase(t, given, name), profileDatabase(t, p, name), inMinute)
	}
	if s1 := profileStatement(t, profileDatabase(t, p, "legion_infra"), "s1"); math.Abs(s1.Calls[3]-200*10*2/1.5*60/61*(21-5*infraTestWrites(3))/13.125) > 1e-3 {
		t.Errorf("legion_infra's s1 runs %g calls in minute 3, want 200 at ten times by its minute's 2 / 1.5, its CPU's 60 / 61 and what its writes leave of 21 over 13.125", s1.Calls[3])
	}
	if !nearRel(trial.CPUPerWork, neighbourTestCPUPerWork) || len(trial.Forecast) != 2 || !nearRel(trial.Forecast[0].Hour, 1.05) || !nearRel(trial.Forecast[1].P95, 1.05) || !nearRel(trial.Forecast[1].Peak, 1.05) {
		t.Errorf("the trial forecasts %+v at %g CPU seconds a second of work, want each group's hour at the aim of its target at production's 61", trial.Forecast, trial.CPUPerWork)
	}
}

// TestATrialsFactorReachesFittedReadsAndNoDatabaseWithoutReads: a fitted database's reads take its
// factor as a statement's do, and a database that writes and schedules no read takes none.
func TestATrialsFactorReachesFittedReadsAndNoDatabaseWithoutReads(t *testing.T) {
	dir := writeNeighbourTestSeries(t, func(f *storedTestFixture) {
		f.files[neighbourSeriesQueryExec] = slices.DeleteFunc(f.files[neighbourSeriesQueryExec], func(s map[string]any) bool {
			return s["resource"].(map[string]any)["labels"].(map[string]string)["database"] == "broker"
		})
		f.database(neighbourSeriesStatements, "legion_vlx", map[string]string{"operation_type": "INSERT"}, everyMinute(5))
		f.database(neighbourSeriesTuplesProcessed, "legion_vlx", map[string]string{"operation_type": "insert"}, everyMinute(5))
	})
	given, _, err := runNeighbourTestProfile(t, dir, storedTestHour)
	if err != nil {
		t.Fatalf("neighbour-profile: %v", err)
	}
	if b := profileDatabase(t, given, "broker"); b.Fitted == nil || profileDatabase(t, given, "legion_vlx").Writes == nil {
		t.Fatalf("the fixture's broker is %s and its legion_vlx writes %+v, want fitted reads and writes", b.Source, profileDatabase(t, given, "legion_vlx").Writes)
	}
	p, _, err := runNeighbourTestProfile(t, dir, storedTestHour, "-trial", neighbourTestTrial(t, given, nil))
	if err != nil {
		t.Fatalf("neighbour-profile -trial: %v", err)
	}
	checkReadsTimes(t, profileDatabase(t, given, "broker"), profileDatabase(t, p, "broker"), 1.2)
	if slices.ContainsFunc(p.Trial.Databases, func(d neighbourTrialDatabase) bool { return d.Name == "legion_vlx" }) {
		t.Errorf("legion_vlx, which schedules no read, takes a factor: %+v", p.Trial.Databases)
	}
	checkReadsTimes(t, profileDatabase(t, given, "legion_vlx"), profileDatabase(t, p, "legion_vlx"), 1)
}

// TestATrialsOwnReadingsSetTheFactors: the file neighbour-cpu writes of a trial, read from Cloud
// Monitoring and the run's own server figures, is the one -trial takes, with the length of its lists: at one times, legion_infra
// works 2 s in each of the ten minutes, a quarter of its server time in its writes, and is to work 2 s
// at the CPU of production's minutes, 60 / 61 of the hour's in nine and 120 / 61 in one, so its reads
// take (1.05 x 66 / 61 - 0.25) / 0.75.
func TestATrialsOwnReadingsSetTheFactors(t *testing.T) {
	srv := httptest.NewServer(neighbourCPUTestFake(true, 32))
	t.Cleanup(srv.Close)
	dir := writeNeighbourTestSeries(t, nil)
	given, profile, err := runNeighbourTestProfile(t, dir, storedTestHour, "-multiple", "1")
	if err != nil {
		t.Fatalf("neighbour-profile: %v", err)
	}
	_, sum, err := readNeighbourProfile(profile)
	if err != nil {
		t.Fatal(err)
	}
	run := neighbourFile{ProfileSHA256: sum, Hour: given.Hour, Multiple: 1, WindowStart: neighbourCPUTestWindow, WindowEnd: neighbourCPUTestWindow.Add(10 * time.Minute),
		Minutes: 10, ServerStatements: true, Groups: given.Groups}
	for _, d := range given.Databases {
		r := neighbourDatabaseRunOf(d, given.Instance)
		if d.IdleSeries == nil {
			var sent [60]int64
			for m := range 10 {
				sent[m] = 30
			}
			reads, writes, mean := everyNeighbourMinute(30), everyNeighbourMinute(10), everyNeighbourMinute(1)
			r.Statements = []neighbourStatementRun{{Hash: "s1", Origin: neighbourSourceOwn, Share: 1, Scheduled: sent, Sent: sent, ListValues: 7, ServerCalls: &reads, ServerMeanMs: &mean, ServerMeanBlocks: 2, ProductionBlocks: 2}}
			if d.Writes != nil {
				r.Statements = append(r.Statements, neighbourStatementRun{Hash: "INSERT claims", Origin: neighbourOriginWrites, ServerCalls: &writes, ServerMeanMs: &mean})
			}
		}
		run.Databases = append(run.Databases, r)
	}
	run.ScheduleMinutes, _, _ = scheduleMinutes(run.Databases, 0, run.Minutes)
	neighbour, cpu := filepath.Join(t.TempDir(), "neighbour-trial.json"), filepath.Join(t.TempDir(), "trial-cpu.json")
	if err := writeCompactJSON(neighbour, run); err != nil {
		t.Fatal(err)
	}
	if err := neighbourCPUCommand([]string{"-neighbour", neighbour, "-project", cloudsqlTestProject, "-instance", "example-scratch-calibration", "-api", srv.URL, "-out", cpu}, cloudsqlTestTokens); err != nil {
		t.Fatalf("neighbour-cpu: %v", err)
	}
	p, _, err := runNeighbourTestProfile(t, dir, storedTestHour, "-multiple", "1", "-trial", cpu)
	if err != nil {
		t.Fatalf("neighbour-profile -trial: %v", err)
	}
	if s := profileStatement(t, profileDatabase(t, p, "legion_infra"), "s1"); s.ListValues != 7 {
		t.Errorf("legion_infra's read takes lists of %d values in the profile made with its trial, want the trial's 7", s.ListValues)
	}
	if got := trialDatabase(t, p.Trial.Databases, "legion_infra"); !nearRel(got.WorkTarget, 1.0/30*66/61) || !nearRel(got.Work, 1.0/30) || !nearRel(got.WritesWork, 1.0/120) || !nearRel(got.CPU, 2.2) || !nearRel(got.Factor, (1.05*66/61-0.25)/0.75) ||
		p.Trial.ProfileSHA256 != sum || p.Trial.FactorStartMinute != 0 || p.Trial.FactorMinutes != 10 {
		t.Errorf("legion_infra records %+v from minutes %d on for %d of a trial of %s; want its 2 s a minute of work, raised to the ten minutes' CPU, beside the run's 2 s, a quarter in its writes, and 2.2 CPU seconds a second, from all ten, of %s",
			got, p.Trial.FactorStartMinute, p.Trial.FactorMinutes, p.Trial.ProfileSHA256, sum)
	}
	if _, _, err := runNeighbourTestProfile(t, dir, storedTestHour, "-multiple", "1", "-trial", neighbour); err == nil {
		t.Error("-trial took the drive's own file, which holds no CPU")
	}
}

// TestAMinutesReadsMakeUpWhatItsWritesLeave: legion_infra's writes, half its work in the trial, run more
// often in minute 5 than in the others, so that minute's reads run less and the rest more, each
// minute's reads and writes together doing 1.05 of its target; where the writes alone do more than
// that, the minute's reads stop, and the forecast holds what the writes cost.
func TestAMinutesReadsMakeUpWhatItsWritesLeave(t *testing.T) {
	for _, burst := range []float64{1.5, 3} {
		statements, cpu := everyNeighbourMinute(100), everyNeighbourMinute(2)
		statements[5], cpu[5] = 100*burst, 2.2
		p := neighbourProfile{Groups: []neighbourGroup{{Name: neighbourGroupDaemons, Databases: []string{"legion_infra"}, CPUTarget: cpu}},
			Databases: []neighbourDatabase{{Name: "legion_infra", Target: neighbourDatabaseTarget{ExecMs: everyNeighbourMinute(60e3)},
				Statements: []neighbourStatement{{Hash: "s1", Calls: everyNeighbourMinute(600)}},
				Writes:     &neighbourWrites{Operations: []neighbourWriteOp{{Operation: "INSERT", Statements: statements}}}}}}
		trial := neighbourTrial{Aim: 1.05, FactorMinutes: 10, Databases: []neighbourTrialDatabase{{Name: "legion_infra", CPU: 2, Work: 1, WritesWork: 0.5}}}
		if err := trial.setFactors(p); err != nil {
			t.Fatal(err)
		}
		p.carry(trial)
		each := 0.5 / ((9 + burst) / 10)
		calls := p.Databases[0].Statements[0].Calls
		if at5, at20 := 600*max(0, 1.05-each*burst)/0.5, 600*(1.05-each)/0.5; math.Abs(calls[5]-at5) > 1e-3 || math.Abs(calls[20]-at20) > 1e-3 {
			t.Errorf("writes %g times as often in minute 5: s1 runs %g calls there and %g in minute 20, want %g and %g", burst, calls[5], calls[20], at5, at20)
		}
		if f := trial.Forecast; len(f) != 1 || !nearRel(f[0].Peak, 2*max(1.05, each*burst)/2.2) {
			t.Errorf("writes %g times as often in minute 5: the forecast is %+v, want the highest minute, 5, at %g CPU seconds a second", burst, f, 2*max(1.05, each*burst))
		}
	}
}

// TestATrialRunsTheTwentyMinutesMostLikeTheHour: a factor set on another mix than the hour's is wrong
// by what that mix costs. Half of the large database's work is a statement that runs three times as
// often as its other in minutes 30 to 49 and never else, so the hour's mix takes a third of its window
// from those; the small database, whose statement runs in the first minutes alone, decides nothing.
func TestATrialRunsTheTwentyMinutesMostLikeTheHour(t *testing.T) {
	var burst, first neighbourMinutes
	for m := range 20 {
		burst[30+m], first[m] = 30, 1
	}
	work := func(ms float64) neighbourDatabaseTarget {
		return neighbourDatabaseTarget{ExecMs: everyNeighbourMinute(ms)}
	}
	w := neighbourTrialWindowOf([]neighbourDatabase{
		{Name: "large", Source: neighbourSourceOwn, Target: work(1000), Statements: []neighbourStatement{
			{Hash: "steady", Calls: everyNeighbourMinute(10), MeanExecMs: 1}, {Hash: "burst", Calls: burst, MeanExecMs: 1}}},
		{Name: "small", Source: neighbourSourceOwn, Target: work(10), Statements: []neighbourStatement{
			{Hash: "steady", Calls: everyNeighbourMinute(10), MeanExecMs: 1}, {Hash: "first", Calls: first, MeanExecMs: 1}}},
	})
	if w.Minutes != 20 || len(w.Distances) != 1 || w.StartMinute != 17 || w.Distances["large"] > 0.02 {
		t.Errorf("the trial runs %+v, want 20 minutes from minute 17, 7 of them in the burst, by the large database's mix alone", w)
	}
}

// TestATrialOfAnotherRunIsRefused: a trial of another hour, multiple or profile than this one's is
// refused, as one of a profile that carries factors already is, one with a database that schedules
// reads and read none or that it did not run, named, one with a minute Cloud Monitoring had not
// given yet, named, and one whose work is not Query Insights', as production's is; none of them writes
// a file.
func TestATrialOfAnotherRunIsRefused(t *testing.T) {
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
		{"another profile", func(f *neighbourCPUFile) { trialReading(t, f, "legion_infra").CPUTarget[3] = 21 }, []string{"the-trials-profile", "legion_infra", "minute 3"}},
		{"a profile that carries factors", func(f *neighbourCPUFile) { f.Trial = &neighbourTrial{File: "first-cpu.json"} }, []string{"first-cpu.json"}},
		{"reads that took nothing", func(f *neighbourCPUFile) { trialReading(t, f, "legion_infra").ReadsServerMs = neighbourMinutes{} }, []string{"legion_infra", "took no"}},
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
		{"a window past the hour", func(f *neighbourCPUFile) { f.StartMinute = 55 }, []string{"55"}},
	} {
		_, out, err := runNeighbourTestProfile(t, dir, storedTestHour, "-trial", neighbourTestTrial(t, given, c.edit))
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

// TestATrialStopsTheCalibrationBeforeItsHour: where fewer than five of the trial's last minutes had
// their blocks in memory, a database's blocks for each call were outside their band, or the load of the
// factors' minutes was not sent, so that its work looks less than it is, no profile is
// written: the file holds the reason and the trial's figures, and reads as no profile.
func TestATrialStopsTheCalibrationBeforeItsHour(t *testing.T) {
	dir := writeNeighbourTestSeries(t, nil)
	given, _, err := runNeighbourTestProfile(t, dir, storedTestHour)
	if err != nil {
		t.Fatalf("neighbour-profile: %v", err)
	}
	cold := func(minutes ...int) func(f *neighbourCPUFile) {
		return func(f *neighbourCPUFile) {
			for i := range f.Databases {
				for _, m := range minutes {
					f.Databases[i].Disk[m], f.Databases[i].BufferCache[m] = 11, 989
				}
			}
		}
	}
	blocks := func(of float64) func(f *neighbourCPUFile) {
		return func(f *neighbourCPUFile) {
			trialReading(t, f, "legion_infra").CallBlocks = &neighbourCallBlocks{Calls: 400, Run: 100 * of, Production: 100, OfProduction: of, Within: math.Abs(of-1) <= neighbourBlockTolerance}
		}
	}
	calls := func(minute int, sent, failed float64) func(f *neighbourCPUFile) {
		return func(f *neighbourCPUFile) {
			for i := range f.Databases {
				f.Databases[i].CallsScheduled, f.Databases[i].CallsSent = everyNeighbourMinute(1000), everyNeighbourMinute(1000)
			}
			broker := trialReading(t, f, "broker")
			broker.CallsScheduled, broker.CallsSent = everyNeighbourMinute(10), everyNeighbourMinute(10)
			broker.CallsSent[minute], broker.CallsFailed[minute] = sent, failed
		}
	}
	for _, c := range []struct {
		what  string
		edit  func(f *neighbourCPUFile)
		stop  []string
		first int
	}{
		{"five minutes in memory", cold(4), nil, 5},
		{"four", cold(5), []string{"in memory", "4"}, 6},
		{"a cold minute late in the trial", cold(8), []string{"in memory", "1"}, 9},
		{"blocks at the band's edge", blocks(1.25), nil, 3},
		{"blocks just past it", blocks(1.26), []string{"legion_infra", "1.260"}, 3},
		{"blocks under it", blocks(0.74), []string{"legion_infra", "0.740"}, 3},
		{"a cold minute not sent whole", calls(2, 5, 0), nil, 3},
		{"a minute of the factors' at half the calls of one small database", calls(6, 5, 0), []string{"broker", "0.929", "0.95"}, 3},
		{"one with half its calls failed", calls(6, 10, 5), []string{"broker", "0.929", "0.95"}, 3},
		{"a minute of theirs at nine tenths", calls(6, 9, 0), nil, 3},
		{"work of too little CPU", func(f *neighbourCPUFile) {
			for i := range f.Databases {
				f.Databases[i].CPU = f.Databases[i].CPU.scaled(0.95)
			}
		}, []string{"57.950", "0.998"}, 3},
	} {
		p, out, err := runNeighbourTestProfile(t, dir, storedTestHour, "-trial", neighbourTestTrial(t, given, c.edit))
		if c.stop == nil {
			if err != nil || p.Trial.FactorStartMinute != c.first {
				t.Errorf("%s: %v with the trial %+v, want a profile with factors from minute %d", c.what, err, p.Trial, c.first)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s: a profile was written", c.what)
			continue
		}
		held, _, readErr := readStepFile[neighbourTrialHeld](out, "stop", "a stop", false)
		if readErr != nil {
			t.Errorf("%s: %v (%v)", c.what, readErr, err)
			continue
		}
		for _, want := range c.stop {
			if !strings.Contains(held.Stop, want) || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: the file stops the calibration for %q and the command says %v, want both naming %q", c.what, held.Stop, err, want)
			}
		}
		if held.Trial.Outcome != neighbourOutcomeStop || held.Trial.FactorStartMinute != c.first || held.Trial.File == "" {
			t.Errorf("%s: the file holds %+v, want the trial's figures with the blocks in memory from minute %d", c.what, held, c.first)
		}
		if _, _, err := readNeighbourProfile(out); err == nil {
			t.Errorf("%s: the stop reads as a profile", c.what)
		}
	}
	_, out, err := runNeighbourTestProfile(t, dir, storedTestHour, "-trial", neighbourTestTrial(t, given, blocks(1.26)))
	if err == nil {
		t.Fatal("blocks past their band did not stop the calibration")
	}
	held, _, err := readStepFile[neighbourTrialHeld](out, "stop", "a stop", false)
	if err != nil {
		t.Fatal(err)
	}
	if got := trialDatabase(t, held.Trial.Databases, "legion_infra"); !nearRel(got.Factor, 19.0/15) || !nearRel(got.WritesWork, 5.0/neighbourTestCPUPerWork) || !nearRel(got.Blocks.OfProduction, 1.26) || len(held.Trial.Databases) != 4 {
		t.Errorf("the stop holds legion_infra's %+v of %d databases, want each one's factor, CPU and blocks", got, len(held.Trial.Databases))
	}
}

// TestAFactorOutsideItsBoundsStopsTheCalibrationUnlessRuledOn: a factor above 1.6 of a database with a
// tenth or more of the neighbours' work, in a trial with no idle minute and no run alone, stops the
// calibration, the file naming it with the trial's figures, unless -factor-ruling gives a reference,
// which the profile records; a ruling on a factor within its bounds or on no database of the trial is
// refused, and none lifts a stop for a database's blocks.
func TestAFactorOutsideItsBoundsStopsTheCalibrationUnlessRuledOn(t *testing.T) {
	dir := writeNeighbourTestSeries(t, nil)
	given, _, err := runNeighbourTestProfile(t, dir, storedTestHour)
	if err != nil {
		t.Fatalf("neighbour-profile: %v", err)
	}
	const ruling = "dispatch://EX-1/comment/7"
	cheap := func(f *neighbourCPUFile) {
		trialReading(t, f, "legion_infra").WorkUs = everyNeighbourMinute(16.0 / neighbourTestCPUPerWork * 60e6)
	}
	trial := neighbourTestTrial(t, given, cheap)
	_, out, err := runNeighbourTestProfile(t, dir, storedTestHour, "-trial", trial)
	if err == nil || !strings.Contains(err.Error(), "legion_infra") || !strings.Contains(err.Error(), "-factor-ruling") {
		t.Errorf("a factor of (24 - 4) / 12 with no ruling answered %v, want it refused naming legion_infra and the flag", err)
	}
	held, _, err := readStepFile[neighbourTrialHeld](out, "file", "a held trial", false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(held.Stop, "legion_infra") || !strings.Contains(held.Stop, "1.667") || held.Trial.Outcome != neighbourOutcomeStop || !nearRel(trialDatabase(t, held.Trial.Databases, "legion_infra").Factor, 20.0/12) {
		t.Errorf("the file holds %+v, want a stop for legion_infra's factor of 1.667", held)
	}
	p, _, err := runNeighbourTestProfile(t, dir, storedTestHour, "-trial", trial, "-factor-ruling", "legion_infra="+ruling)
	if err != nil {
		t.Fatalf("neighbour-profile with the ruling: %v", err)
	}
	if got := trialDatabase(t, p.Trial.Databases, "legion_infra"); got.Ruling != ruling || !nearRel(got.Factor, 20.0/12) || p.Trial.Outcome != neighbourOutcomeRuled {
		t.Errorf("legion_infra records %+v in the outcome %q, want its factor of 20/12 on %s", got, p.Trial.Outcome, ruling)
	}
	checkReadsTimesEach(t, profileDatabase(t, given, "legion_infra"), profileDatabase(t, p, "legion_infra"), func(m int) float64 {
		if m == 7 {
			return (1.05*40 - 4*infraTestWrites(m)) / (12 * 40 / (160.0 / 7))
		}
		return (1.05*20 - 4*infraTestWrites(m)) / (12 * 20 / (160.0 / 7))
	})
	outside := neighbourTestTrial(t, given, func(f *neighbourCPUFile) {
		cheap(f)
		trialReading(t, f, "broker").CallBlocks = &neighbourCallBlocks{Calls: 10, Run: 200, Production: 100, OfProduction: 2}
	})
	for _, c := range []struct {
		what string
		args []string
		want string
	}{
		{"a ruling on a factor within its bounds", []string{"-trial", trial, "-factor-ruling", "legion_infra=" + ruling, "-factor-ruling", "broker=" + ruling}, "broker"},
		{"a ruling on no database of the trial", []string{"-trial", trial, "-factor-ruling", "legion_infra=" + ruling, "-factor-ruling", "ledger=" + ruling}, "ledger"},
		{"a ruling with no reference", []string{"-trial", trial, "-factor-ruling", "legion_infra="}, "DATABASE=REFERENCE"},
		{"a ruling with no trial", []string{"-factor-ruling", "legion_infra=" + ruling}, "-trial"},
		{"a ruling beside a stop", []string{"-trial", outside, "-factor-ruling", "legion_infra=" + ruling}, "broker"},
	} {
		if _, _, err := runNeighbourTestProfile(t, dir, storedTestHour, c.args...); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s answered %v, want a refusal naming %q", c.what, err, c.want)
		}
	}
	for _, c := range []struct {
		factor, share float64
		outside       bool
	}{{0.65, 0.5, false}, {0.649, 0.5, true}, {1.6, 0.5, false}, {1.601, 0.5, true}, {1.601, 0.1, true}, {1.601, 0.099, false}, {0, 0.02, false}} {
		if got := (neighbourTrialDatabase{Name: "x", Factor: c.factor, WorkShare: c.share}).outsideBounds(); got != c.outside {
			t.Errorf("a factor of %g with %g of the work is outside its bounds %t, want %t", c.factor, c.share, got, c.outside)
		}
	}
}
