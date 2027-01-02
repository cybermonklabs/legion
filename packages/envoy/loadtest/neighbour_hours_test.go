package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
)

var (
	hoursTestMoment     = time.Date(2026, 12, 21, 10, 5, 0, 0, time.UTC)
	hoursTestCalibrated = time.Date(2026, 12, 13, 22, 0, 0, 0, time.UTC)
	hoursTestBusiest    = time.Date(2026, 12, 18, 15, 0, 0, 0, time.UTC)
)

// fakeHours is production's Query Insights: hours is the other databases' work in seconds, a quarter of it
// broker's, usual the work of an hour it does not name. Dispatch's work is beside it, and each database
// also waits for I/O and locks. The series end at until, and lost minutes have no sample.
type fakeHours struct {
	hours map[time.Time]float64
	usual float64
	until time.Time
	lost  func(metric string, end time.Time) bool
	cpu   float64
}

func (f fakeHours) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q, metric := r.URL.Query(), cloudsqlMetricOf(r)
	from, err := time.Parse(time.RFC3339, q.Get("interval.startTime"))
	to, err2 := time.Parse(time.RFC3339, q.Get("interval.endTime"))
	if err != nil || err2 != nil || to.Sub(from) > 25*time.Hour || r.URL.Path != "/v3/projects/"+cloudsqlTestProject+"/timeSeries" ||
		!strings.Contains(q.Get("filter"), cloudsqlDatabaseID(cloudsqlTestProject, cloudsqlTestInstance)) {
		http.Error(w, "an unexpected read: "+r.URL.String(), http.StatusBadRequest)
		return
	}
	var ends []time.Time
	for end := from.Add(time.Minute); !end.After(to) && !end.After(f.until); end = end.Add(time.Minute) {
		if f.lost == nil || !f.lost(metric, end) {
			ends = append(ends, end)
		}
	}
	if metric == neighbourCPUUsageMetric {
		var points []cloudsqlPoint
		for _, end := range ends {
			points = append(points, cloudsqlPoint{At: end, Value: 60 * f.cpu})
		}
		fmt.Fprint(w, cloudsqlSeriesAnswer(metric, false, "", points...))
		return
	}
	const ioUs, lockUs, dispatchS = 1.5e6, 0.5e6, 3600.0
	series := map[string][]cloudsqlPoint{}
	for db, share := range map[string]float64{"broker": 0.25, "legion_infra": 0.75, "dispatch": 0, "postgres": 0} {
		for _, end := range ends {
			work, named := f.hours[end.Add(-time.Second).Truncate(time.Hour)]
			if !named {
				work = f.usual
			}
			us := work * share / 60 * 1e6
			if share == 0 {
				us = dispatchS / 60 * 1e6
			}
			v, ok := map[string]float64{insightsMetricPrefix + "aggregate/execution_time": us + ioUs + lockUs,
				insightsMetricPrefix + "aggregate/io_time": ioUs, insightsMetricPrefix + "aggregate/lock_time": lockUs}[metric]
			if !ok {
				http.Error(w, "no such metric in the fake: "+metric, http.StatusBadRequest)
				return
			}
			series[db] = append(series[db], cloudsqlPoint{At: end, Value: v})
		}
	}
	fmt.Fprint(w, cloudsqlLabeledAnswer(metric, "database", series))
}

type hoursRun struct {
	fake     fakeHours
	profile  func(p *neighbourProfile)
	releases string
	newerAge time.Duration
	now      time.Time
	flags    []string
}

func (r hoursRun) run(t *testing.T) (*neighbourHoursFile, error) {
	t.Helper()
	root := t.TempDir()
	write := func(name string, v any) string {
		b, ok := v.([]byte)
		if !ok {
			var err error
			if b, err = json.Marshal(v); err != nil {
				t.Fatal(err)
			}
		}
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	if r.fake.until.IsZero() {
		r.fake.until = hoursTestMoment.Add(12 * time.Hour)
	}
	if r.fake.usual == 0 {
		r.fake.usual = 600
	}
	srv := httptest.NewServer(r.fake)
	defer srv.Close()
	if r.newerAge == 0 {
		r.newerAge = 24 * time.Hour
	}
	p := neighbourProfile{Hour: hoursTestCalibrated, Multiple: 10, Instance: neighbourInstance{DispatchDatabase: "dispatch", CPUPerWork: neighbourCPUPerWork{neighbourEveryOther: 1}},
		Sizes: neighbourSizesSource{Newer: &neighbourSnapshotRef{StartedAt: hoursTestMoment.Add(-r.newerAge)}}, Databases: []neighbourDatabase{{Name: "broker"}}}
	if r.profile != nil {
		r.profile(&p)
	}
	if r.now.IsZero() {
		r.now = hoursTestMoment
	}
	out := filepath.Join(root, neighbourHoursFileName)
	args := []string{"-profile", write("profile.json", p), "-project", cloudsqlTestProject, "-instance", cloudsqlTestInstance, "-at", stampUTC(hoursTestMoment),
		"-releases", write("releases.json", []byte(r.releases)), "-out", out, "-api", srv.URL}
	for i := 0; i < len(r.flags); i += 2 {
		args = append(dropFlags(args, r.flags[i]), r.flags[i], r.flags[i+1])
	}
	err := neighbourHoursCommand(context.Background(), args, cloudsqlTestTokens, clocktest.New(r.now))
	f, found, readErr := readWrittenFile[neighbourHoursFile](out, "a neighbour-hours output")
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !found {
		return nil, err
	}
	return &f, err
}

func TestNeighbourHoursHoldsTheCalibratedHourAgainstTheBusiest(t *testing.T) {
	t.Parallel()
	busiest := func(work float64) fakeHours {
		return fakeHours{hours: map[time.Time]float64{hoursTestCalibrated: 1000, hoursTestBusiest: work}}
	}
	last := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	withLast := func(until time.Time, lost func(string, time.Time) bool) fakeHours {
		return fakeHours{hours: map[time.Time]float64{hoursTestCalibrated: 1000, hoursTestBusiest: 1000, last: 5000}, until: until, lost: lost}
	}
	inWindow := hoursTestBusiest.Add(48 * time.Hour)
	release := func(at time.Time, share float64) string {
		return fmt.Sprintf(`[{"at":%q,"share":%g,"what":"example-service 1.2"}]`, stampUTC(at), share)
	}
	cut := fakeHours{hours: map[time.Time]float64{hoursTestCalibrated: 1000, hoursTestBusiest: 2000, inWindow: 1000}}
	for _, c := range []struct {
		name       string
		run        hoursRun
		holds      bool
		heavier    bool
		ratio      float64
		whole      int
		why        string
		incomplete string
	}{
		{name: "19.9% more", run: hoursRun{fake: busiest(1199)}, holds: true, ratio: 1.199, whole: 167},
		{name: "19.9% less", run: hoursRun{fake: busiest(801)}, holds: true, ratio: 0.801, whole: 167},
		{name: "a fifth more", run: hoursRun{fake: busiest(1200)}, ratio: 1.2, whole: 167, why: "a fifth or more apart"},
		{name: "a fifth less", run: hoursRun{fake: busiest(800)}, holds: true, heavier: true, ratio: 0.8, whole: 167, why: "the calibrated load is the heavier one"},
		{name: "a fifth less, over 7 days old", run: hoursRun{fake: busiest(800), newerAge: 7*24*time.Hour + time.Second}, heavier: true, ratio: 0.8, whole: 167, why: "more than 7 days"},
		{name: "7 days old", run: hoursRun{fake: busiest(1000), newerAge: 7 * 24 * time.Hour}, holds: true, ratio: 1, whole: 167},
		{name: "over 7 days old", run: hoursRun{fake: busiest(1000), newerAge: 7*24*time.Hour + time.Second}, ratio: 1, whole: 167, why: "more than 7 days"},
		{name: "a calibration on seed sizes", run: hoursRun{fake: busiest(1000), profile: func(p *neighbourProfile) { p.Sizes.Newer = nil }}, ratio: 1, whole: 167, why: "no pair of catalog snapshots"},
		{name: "a late metric", run: hoursRun{fake: withLast(last.Add(40*time.Minute), nil)}, holds: true, ratio: 1, whole: 166, incomplete: "20 of its 60 minutes"},
		{name: "a metric that ends with the hour", run: hoursRun{fake: withLast(last.Add(time.Hour), nil)}, holds: true, ratio: 1, whole: 166, incomplete: "no sample ends after it"},
		{name: "one metric with a gap", run: hoursRun{fake: withLast(time.Time{}, func(metric string, end time.Time) bool {
			return metric == insightsMetricPrefix+"aggregate/lock_time" && end.Equal(last.Add(30*time.Minute))
		})}, holds: true, ratio: 1, whole: 166, incomplete: "1 of its 60 minutes"},
		{name: "a release that changed a fifth cuts the window", run: hoursRun{fake: cut, releases: release(hoursTestBusiest.Add(90*time.Minute), 0.2)}, holds: true, ratio: 1, whole: 65},
		{name: "a release that took a fifth away cuts it too", run: hoursRun{fake: cut, releases: release(hoursTestBusiest.Add(time.Minute), -0.2)}, holds: true, ratio: 1, whole: 66},
		{name: "a release that changed 19.9% cuts nothing", run: hoursRun{fake: cut, releases: release(hoursTestBusiest.Add(90*time.Minute), 0.199)}, ratio: 2, whole: 167, why: "a fifth or more apart"},
		{name: "24 whole hours since the release", run: hoursRun{fake: fakeHours{usual: 1000}, releases: release(hoursTestMoment.Add(-24*time.Hour-5*time.Minute), 1)}, holds: true, ratio: 1, whole: 24},
		{name: "23 whole hours since the release", run: hoursRun{fake: fakeHours{usual: 1000}, releases: release(hoursTestMoment.Add(-24*time.Hour-4*time.Minute), 1)}, ratio: 1, whole: 23, why: "fewer than 24"},
		{name: "what came after the moment", run: hoursRun{fake: fakeHours{hours: map[time.Time]float64{hoursTestCalibrated: 1000, hoursTestBusiest: 1000, hoursTestMoment.Truncate(time.Hour): 5000}},
			releases: release(hoursTestMoment.Add(time.Hour), 4), now: hoursTestMoment.Add(3 * time.Hour)}, holds: true, ratio: 1, whole: 167},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if c.run.releases == "" {
				c.run.releases = "[]"
			}
			f, err := c.run.run(t)
			if f == nil {
				t.Fatalf("the reading wrote no file and ended with %v", err)
			}
			var exit exitStatusError
			if c.holds != (err == nil) || !c.holds && (!errors.As(err, &exit) || exit.status != neighbourHoursNotHeld || !strings.Contains(err.Error(), c.why)) {
				t.Errorf("the reading ended with %v, want holds %t for %q", err, c.holds, c.why)
			}
			if f.Holds != c.holds || f.Heavier != c.heavier || math.Abs(f.Ratio-c.ratio) > 1e-6 || f.WholeHours != c.whole || !strings.Contains(f.Why, c.why) || len(f.Hours) != 167 {
				t.Errorf("the reading gives holds %t, heavier %t, ratio %g, %d whole of %d hours and %q, want %t, %t, %g, %d of 167 and %q", f.Holds, f.Heavier, f.Ratio, f.WholeHours, len(f.Hours), f.Why, c.holds, c.heavier, c.ratio, c.whole, c.why)
			}
			if i := busiestOfTheWeek(f.Hours); i < 0 || !strings.Contains(f.Why, "the busiest hour of the 7 days is "+f.Hours[i].String()) {
				t.Errorf("the reading does not name the busiest hour of the 7 days beside the two others: %q", f.Why)
			}
			var named []string
			for _, h := range f.Hours {
				if h.Incomplete != "" {
					named = append(named, stampUTC(h.Start)+" "+h.Incomplete)
				}
				if h.InWindow != !h.Start.Before(f.WindowStart) {
					t.Errorf("the hour %s is in the window from %s: %t", h, stampUTC(f.WindowStart), h.InWindow)
				}
			}
			if want := c.incomplete != ""; len(named) > 1 || want != (len(named) == 1 && strings.HasPrefix(named[0], stampUTC(last)) && strings.Contains(named[0], c.incomplete)) {
				t.Errorf("the reading names the incomplete hours %q, want the last hour with %q", named, c.incomplete)
			}
		})
	}
}

func TestNeighbourHoursNamesTheReleaseThatStartsTheWindow(t *testing.T) {
	t.Parallel()
	first, second := hoursTestBusiest, hoursTestBusiest.Add(12*time.Hour)
	f, err := hoursRun{fake: fakeHours{usual: 1000}, releases: fmt.Sprintf(`[{"at":%q,"share":-0.3,"what":"second"},{"at":%q,"share":0.5,"what":"first"},{"at":%q,"share":0.1,"what":"small"}]`,
		stampUTC(second), stampUTC(first), stampUTC(second.Add(time.Hour)))}.run(t)
	if err != nil || f == nil {
		t.Fatalf("the reading ended with %v and wrote %+v", err, f)
	}
	if !f.WindowStart.Equal(second) || !strings.Contains(f.WindowWhy, "second") || !strings.Contains(f.WindowWhy, "-30.0%") {
		t.Errorf("the window starts at %s, since %q, want the later large release with its share", f.WindowStart, f.WindowWhy)
	}
	var effects []string
	for _, r := range f.Releases {
		effects = append(effects, r.What+": "+r.Effect)
	}
	if want := []string{"first: none: a later release starts the window", "second: it starts the window", "small: none: it changed under a fifth of the work"}; !slices.Equal(effects, want) {
		t.Errorf("the releases' effects are %q, want %q", effects, want)
	}
}

func TestNeighbourHoursGivesTheCPUOfTheWeeksBusiestHour(t *testing.T) {
	t.Parallel()
	fake := fakeHours{hours: map[time.Time]float64{hoursTestCalibrated: 1000, hoursTestBusiest: 2160, hoursTestBusiest.Add(48 * time.Hour): 1000}, cpu: 4}
	released := fmt.Sprintf(`[{"at":%q,"share":0.5,"what":"example-service 1.2"}]`, stampUTC(hoursTestBusiest.Add(2*time.Hour)))
	calibration := filepath.Join(t.TempDir(), neighbourCPUFileName)
	if err := writeIndentedJSON(calibration, neighbourCPUFile{Tier: &neighbourTier{VCPUs: 32}}); err != nil {
		t.Fatal(err)
	}
	const work, dispatch, system = 0.6, 1.0, 1.0
	for name, c := range map[string]struct {
		perWork neighbourCPUPerWork
		cpu     float64
		vcpus   int
		holds   bool
	}{
		"by each database's own cost": {neighbourCPUPerWork{"broker": 2, neighbourEveryOther: 4}, 10 * work * (0.25*2 + 0.75*4), 48, false},
		"by the instance's CPU":       {nil, 10 * 4 * work / (work + dispatch + system), 32, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, err := hoursRun{fake: fake, releases: released, profile: func(p *neighbourProfile) {
				p.Instance.CPUPerWork = c.perWork
				p.Groups = []neighbourGroup{{CPUTarget: neighbourMinutes{7: 30}}}
			}, flags: []string{"-tier", calibration}}.run(t)
			if err != nil || f == nil || f.CPU == nil {
				t.Fatalf("the reading ended with %v and wrote %+v", err, f)
			}
			if got := f.CPU; !got.Hour.Start.Equal(hoursTestBusiest) || got.Hour.InWindow || got.Multiple != 10 || math.Abs(got.P95-c.cpu) > 0.001 || math.Abs(got.Peak-c.cpu) > 0.001 ||
				math.Abs(got.Target[59]-c.cpu) > 0.001 || got.FewestVCPUs != c.vcpus || got.TierVCPUs != 32 || got.TierHolds == nil || *got.TierHolds != c.holds ||
				got.CalibratedPeak != 30 || got.CalibratedFewestVCPUs != 48 {
				t.Errorf("the CPU with the busiest hour is %+v, want %.3f s/s in each minute of %s, outside the window, %d vCPUs the fewest and the tier holding it %t", got, c.cpu, hoursTestBusiest, c.vcpus, c.holds)
			}
			if got := f.AgainCPU; got == nil || f.Busiest == nil || got.Hour != *f.Busiest || !got.Hour.InWindow || got.Peak <= 0 {
				t.Errorf("the CPU with the hour taken again is %+v, want that of the window's busiest hour, %v (%s)", got, f.Busiest, f.AgainCPUWhy)
			}
		})
	}
}

func TestNeighbourHoursRefusesWhatItCannotRead(t *testing.T) {
	t.Parallel()
	sound := fakeHours{usual: 1000}
	for name, c := range map[string]struct {
		run   hoursRun
		names string
	}{
		"no releases given":                         {hoursRun{fake: sound, releases: "[]", flags: []string{"-releases", ""}}, "-releases is required"},
		"a releases file with no list":              {hoursRun{fake: sound, releases: "null"}, "[] says that there was no release"},
		"a release with no share":                   {hoursRun{fake: sound, releases: `[{"at":"2026-12-19T00:00:00Z","what":"example"}]`}, "release 1 needs"},
		"a moment that has not come":                {hoursRun{fake: sound, releases: "[]", now: hoursTestMoment.Add(-time.Minute)}, "has not come yet"},
		"a moment before the newer snapshot":        {hoursRun{fake: sound, releases: "[]", newerAge: -time.Minute}, "before -profile's newer catalog snapshot"},
		"a calibrated hour that is no longer whole": {hoursRun{fake: fakeHours{usual: 1000, lost: func(_ string, end time.Time) bool { return end.Equal(hoursTestCalibrated.Add(time.Minute)) }}, releases: "[]"}, "the calibrated hour"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var exit exitStatusError
			if f, err := c.run.run(t); f != nil || err == nil || errors.As(err, &exit) || !strings.Contains(err.Error(), c.names) {
				t.Errorf("the reading ended with %v and wrote %+v, want a refusal naming %q and no file", err, f, c.names)
			}
		})
	}
}
