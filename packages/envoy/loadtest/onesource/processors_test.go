package onesource_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/loadtest/onesource"
)

const (
	theP95 = "p95 of the minutes of the database's processors"
	theMax = "the highest minute of the database's processors"
)

type countedHour struct {
	What, Half, Clone, Build string
	Place                    int
	From, To                 time.Time
}

func minutesFor(t *testing.T, half, out string, used func(name string, minute int) (share float64, there bool)) []byte {
	t.Helper()
	var hours []countedHour
	for line := range strings.Lines(out) {
		var hour countedHour
		if json.Unmarshal([]byte(line), &hour) == nil && hour.What == "an hour counts for the database's processors" && hour.Half == half {
			hours = append(hours, hour)
		}
	}
	if len(hours) == 0 {
		t.Fatalf("the log names no hour of the %s half", half)
	}
	from, to := hours[0].From, hours[0].To
	for _, hour := range hours {
		if hour.From.Before(from) {
			from = hour.From
		}
		if hour.To.After(to) {
			to = hour.To
		}
	}
	type point struct {
		At          time.Time `json:"at"`
		Utilization float64   `json:"utilization"`
	}
	var points []point
	for at := from.Add(-10*time.Minute + 20*time.Second); at.Before(to.Add(10 * time.Minute)); at = at.Add(time.Minute) {
		share, there := 0.99, true
		for _, hour := range hours {
			if began := at.Add(-time.Minute); !began.Before(hour.From) && !at.After(hour.To) {
				share, there = used(fmt.Sprintf("%s-%d", hour.Build, hour.Place), int(began.Sub(hour.From)/time.Minute)+1)
			}
		}
		if there {
			points = append(points, point{at, share})
		}
	}
	raw, err := json.Marshal(map[string]any{"instance": hours[0].Clone, "points": points})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestTheProcessorsOfTheOneHourThatIsEnoughHaveToKeepTheirLimits(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name            string
		share           float64
		gap             bool
		p95, max, whole bool
	}{{"it keeps both", 0.4, false, true, true, true}, {"it is over one", 0.7, false, false, true, true}, {"it is over both", 0.9, false, false, false, true}, {"a minute is missing", 0.4, true, false, false, false}} {
		w, options := newWorld(), usual()
		options.Answers, options.EnoughWithin = answered(onesource.Answers{Enough: "graph-1"}), time.Minute
		out := w.passes(t, options)
		used := func(hour string, minute int) (float64, bool) {
			if strings.HasPrefix(hour, "graph") {
				return c.share, !c.gap || minute != 7
			}
			return 0.99, true
		}
		var halves [2]onesource.Minutes
		for i, half := range []string{"first", "second"} {
			minutes, err := onesource.ReadMinutes(minutesFor(t, half, out, used))
			if err != nil {
				t.Fatal(err)
			}
			halves[i] = minutes
		}
		got, err := onesource.JudgeProcessors(onesource.NewLog(io.Discard, time.Now), [][]byte{[]byte(out)}, halves[0], halves[1])
		if err != nil || len(got) != 2 {
			t.Fatalf("%s: %v, %+v", c.name, err, got)
		}
		for i, want := range []bool{c.p95, c.max} {
			if got[i].Pass != want || (got[i].By == onesource.NoProcessors) == want || c.whole && got[i].Head != c.share {
				t.Errorf("%s: %+v; want pass %v", c.name, got[i], want)
			}
		}
	}
}

func TestTheProcessorsOfMachinesOfAnotherSpeedCountOnlyAgainstTheirDifference(t *testing.T) {
	t.Parallel()
	const limit, other = "the median of the three runs against its limit", 0.9
	for _, c := range []struct {
		fast, share float64
		pass        bool
		want        onesource.Word
	}{{105, 0.4, true, limit}, {80, 0.4, false, onesource.FasterMachine}, {80, other, false, limit}, {120, 0.4, true, limit}, {120, other, false, onesource.SlowerMachine}, {0, 0.4, false, onesource.UnknownMachine}} {
		w := newWorld()
		w.worked, w.fixed = map[onesource.Build]float64{onesource.Original: 1, onesource.Graph: 1}, map[onesource.Build]float64{onesource.Original: 100, onesource.Graph: c.fast}
		if c.fast == 0 {
			delete(w.fixed, onesource.Graph)
		}
		out := w.passes(t, usual())
		var halves [2]onesource.Minutes
		for i, half := range []string{"first", "second"} {
			minutes, err := onesource.ReadMinutes(minutesFor(t, half, out, func(hour string, _ int) (float64, bool) {
				if strings.HasPrefix(hour, "graph") {
					return c.share, true
				}
				return 0.4, true
			}))
			if err != nil {
				t.Fatal(err)
			}
			halves[i] = minutes
		}
		got, err := onesource.JudgeProcessors(onesource.NewLog(io.Discard, time.Now), [][]byte{[]byte(out)}, halves[0], halves[1])
		if err != nil || len(got) != 2 || got[0].By != c.want || got[0].Pass != c.pass || got[0].Open != (c.want != limit) {
			t.Errorf("a machine at %v of 100 with the share %v: %+v, %v; want %v by %q", c.fast, c.share, got, err, c.pass, c.want)
		}
	}
}

func TestTheProcessorsAreJudgedLaterFromTheLogsAndTheMinutesOfTheClones(t *testing.T) {
	t.Parallel()
	const byLimit, byOriginal, noResult = "against its limit", "a tenth over the original build's", "under two of the three hours"
	each := func(build string, shares ...float64) map[string]float64 {
		all := map[string]float64{}
		for i, share := range shares {
			all[fmt.Sprintf("%s-%d", build, i+1)] = share
		}
		return all
	}
	both := func(a, b map[string]float64) map[string]float64 {
		maps.Copy(a, b)
		return a
	}
	for _, tc := range []struct {
		name     string
		shares   map[string]float64
		peaks    []string
		gaps     []string
		recounts map[string]float64
		p95, max bool
		by       string
	}{
		{name: "each hour under both limits", p95: true, max: true, by: byLimit},
		{name: "one hour of the head over the p95", shares: each("graph", 0.7), p95: true, max: true, by: byLimit},
		{name: "two hours of the head over the p95", shares: each("graph", 0.7, 0.4, 0.7), max: true, by: byLimit},
		{name: "two hours of the head with one high minute", peaks: []string{"graph-1", "graph-2"}, p95: true, by: byLimit},
		{name: "both builds over the p95, a tenth apart", shares: both(each("original", 0.7, 0.7, 0.7), each("graph", 0.77, 0.77, 0.77)), p95: true, max: true, by: byOriginal},
		{name: "both builds over the p95, further apart", shares: both(each("original", 0.7, 0.7, 0.7), each("graph", 0.78, 0.78, 0.78)), max: true, by: byOriginal},
		{name: "a minute is missing in one of the head's hours, and the higher of the two others counts", shares: each("graph", 0.6, 0.7), gaps: []string{"graph-3"}, max: true, by: byLimit},
		{name: "a minute is missing in one of the original build's hours, and the lower of the two others counts", gaps: []string{"original-3"}, max: true, by: byOriginal,
			shares: both(each("original", 0.66, 0.72), each("graph", 0.73, 0.73, 0.73))},
		{name: "a minute is missing in one of the original build's hours, and the head is a tenth over the lower one", gaps: []string{"original-3"}, p95: true, max: true, by: byOriginal,
			shares: both(each("original", 0.66, 0.72), each("graph", 0.726, 0.726, 0.726))},
		{name: "a minute is missing in two of the head's hours", gaps: []string{"graph-1", "graph-3"}, by: noResult},
		{name: "a minute is missing in two of the original build's hours, and the head keeps both limits", gaps: []string{"original-1", "original-3"}, p95: true, max: true, by: byLimit},
		{name: "a minute is missing in two of the original build's hours, and the head misses the p95", shares: each("graph", 0.7, 0.7, 0.7), gaps: []string{"original-1", "original-3"}, max: true, by: noResult},
		{name: "a minute is missing in two of the original build's hours and in one of the head's, which keeps both limits in the other two", gaps: []string{"original-1", "original-3", "graph-2"}, by: noResult},
		{name: "a minute is missing in two of the original build's hours, and the head is over the p95 in one of its own", shares: each("graph", 0.7), gaps: []string{"original-1", "original-3"}, max: true, by: noResult},
		{name: "old work in the hour that warms the memory", recounts: map[string]float64{"graph-warm": 1, "original-warm": 1}, p95: true, max: true, by: byLimit},
		{name: "old work in an hour of the head", recounts: map[string]float64{"graph-2": 1}, p95: true, max: true, by: byLimit},
		{name: "old work in two hours of the head, which are over the p95", recounts: map[string]float64{"graph-1": 1, "graph-2": 1}, shares: each("graph", 0.7, 0.7), max: true, by: byLimit},
		{name: "old work in an hour of the original build, and the head misses the p95", recounts: map[string]float64{"original-3": 1}, shares: each("graph", 0.7, 0.7, 0.7), max: true, by: byLimit},
		{name: "old work in an hour of the original build, which would be over the p95 with it alone", recounts: map[string]float64{"original-3": 1}, shares: both(each("original", 0.6, 0.72, 0.8), each("graph", 0.75, 0.75, 0.75)), max: true, by: byLimit},
		{name: "old work in two hours of the original build, and the head misses the p95", recounts: map[string]float64{"original-2": 1, "original-3": 1}, shares: each("graph", 0.7, 0.7, 0.7), max: true, by: noResult},
		{name: "old work in an hour, and minutes are missing in two hours", recounts: map[string]float64{"graph-2": 1}, gaps: []string{"graph-1", "graph-3"}, by: noResult},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld()
			w.recounts = tc.recounts
			out := w.passes(t, usual())
			used := func(hour string, minute int) (float64, bool) {
				share := 0.4
				if own, ok := tc.shares[hour]; ok {
					share = own
				}
				if slices.Contains(tc.peaks, hour) && minute == 1 {
					share = 0.86
				}
				return share, !slices.Contains(tc.gaps, hour) || minute != 30
			}
			dir := t.TempDir()
			args := []string{"-half-log", filepath.Join(dir, "log")}
			files := map[string][]byte{"log": []byte("a line that is no JSON\n" + out), "first": minutesFor(t, "first", out, used), "second": minutesFor(t, "second", out, used)}
			for name, raw := range files {
				if err := os.WriteFile(filepath.Join(dir, name), raw, 0o600); err != nil {
					t.Fatal(err)
				}
				if name != "log" {
					args = append(args, "-clone-minutes", name+"="+filepath.Join(dir, name))
				}
			}
			var said bytes.Buffer
			err := onesource.RunLists(t.Context(), flag.NewFlagSet("one-source-lists", flag.ContinueOnError), (*flag.FlagSet).Parse, onesource.Also{}, args, &said)
			if (err == nil) != (tc.p95 && tc.max) {
				t.Errorf("the command ends with %v", err)
			}
			holdsNoWord(t, said.String())
			var unmet onesource.Unmet
			errors.As(err, &unmet)
			var result string
			got := map[string]bool{}
			for line := range strings.Lines(said.String()) {
				var one struct {
					What, Number, By, Result string
					Incomplete               int `json:"incomplete_hours"`
					Pass                     bool
				}
				if json.Unmarshal([]byte(line), &one) != nil || one.What != "part 2" {
					if one.What == "part 2 is judged by the database's processors" {
						result = one.Result
					}
					continue
				}
				got[one.Number] = one.Pass
				if one.Incomplete != len(tc.gaps) {
					t.Errorf("%q names %d incomplete hours; want %q", one.Number, one.Incomplete, tc.gaps)
				}
				about := theP95
				if tc.p95 && !tc.max {
					about = theMax
				}
				if one.Number == about && !strings.Contains(one.By, tc.by) {
					t.Errorf("%q is judged by %q; want %q", one.Number, one.By, tc.by)
				}
			}
			want, status := "fail", onesource.PartFailed
			switch {
			case tc.p95 && tc.max:
				want, status = "pass", 0
			case tc.by == noResult:
				want, status = "no result for the CPU", onesource.NotJudged
			}
			if result != want || unmet.Status != status {
				t.Errorf("the result is %q with the status %d; want %q with %d", result, unmet.Status, want, status)
			}
			if named := strings.Count(said.String(), "minutes of the database's processors are missing"); named != len(tc.gaps) {
				t.Errorf("%d gaps are named; want %d", named, len(tc.gaps))
			}
			if p95, known := got[theP95]; !known || p95 != tc.p95 {
				t.Errorf("the p95 passes: %v (judged %v); want %v\n%s", p95, known, tc.p95, said.String())
			}
			if highest, known := got[theMax]; !known || highest != tc.max {
				t.Errorf("the highest minute passes: %v (judged %v); want %v\n%s", highest, known, tc.max, said.String())
			}
		})
	}
}

func TestTheProcessorsAreJudgedWhereOneCloneServedBothBuilds(t *testing.T) {
	t.Parallel()
	w := newWorld()
	w.gone[1] = true
	out, _, _ := w.run(t, usual())
	minutes, err := onesource.ReadMinutes(minutesFor(t, "second", out, func(string, int) (float64, bool) { return 0.1, true }))
	if err != nil {
		t.Fatal(err)
	}
	got, err := onesource.JudgeProcessors(onesource.NewLog(io.Discard, time.Now), [][]byte{[]byte(out)}, onesource.Minutes{}, minutes)
	if err != nil || len(got) != 2 || !got[0].Pass || got[0].Original != 0.1 {
		t.Errorf("%+v, %v; want both builds judged by the minutes of the second clone", got, err)
	}
}

func TestTheProcessorsAreNotJudgedWithoutALogThatComesToTheEndOfPartTwo(t *testing.T) {
	t.Parallel()
	whole, _, _ := newWorld().run(t, usual())
	short := whole[:strings.Index(whole, `"what":"what the reading of the database's processors needs"`)]
	minutes, err := onesource.ReadMinutes(minutesFor(t, "second", whole, func(string, int) (float64, bool) { return 0.1, true }))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := onesource.JudgeProcessors(onesource.NewLog(io.Discard, time.Now), [][]byte{[]byte(whole)}, onesource.Minutes{}, minutes); err != nil {
		t.Errorf("the whole log: %v", err)
	}
	if got, err := onesource.JudgeProcessors(onesource.NewLog(io.Discard, time.Now), [][]byte{[]byte(short)}, minutes, minutes); err == nil {
		t.Errorf("a log that ends before part 2 is judged gives %+v; want a refusal", got)
	}
	var second strings.Builder
	for line := range strings.Lines(whole) {
		if !strings.Contains(line, `"half":"first"`) {
			second.WriteString(line)
		}
	}
	if got, err := onesource.JudgeProcessors(onesource.NewLog(io.Discard, time.Now), [][]byte{[]byte(second.String())}, minutes, minutes); err == nil {
		t.Errorf("without the first half's log: %+v; want a refusal", got)
	}
	other := minutes
	other.Clone = "another-clone"
	if got, err := onesource.JudgeProcessors(onesource.NewLog(io.Discard, time.Now), [][]byte{[]byte(whole)}, minutes, other); err == nil {
		t.Errorf("with the minutes of another clone: %+v; want a refusal", got)
	}
	half := func(from, to int) string {
		some := onesource.Minutes{Clone: minutes.Clone, All: minutes.All[from:to]}
		raw, err := json.Marshal(map[string]any{"instance": some.Clone, "points": some.All})
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "minutes")
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	log := filepath.Join(t.TempDir(), "log")
	if err := os.WriteFile(log, []byte(whole), 0o600); err != nil {
		t.Fatal(err)
	}
	first := filepath.Join(t.TempDir(), "first")
	if err := os.WriteFile(first, minutesFor(t, "first", whole, func(string, int) (float64, bool) { return 0.1, true }), 0o600); err != nil {
		t.Fatal(err)
	}
	middle, end := len(minutes.All)-40, len(minutes.All)
	judge := func(files ...string) error {
		args := []string{"-half-log", log, "-clone-minutes", "first=" + first}
		for _, file := range files {
			args = append(args, "-clone-minutes", file)
		}
		return onesource.RunLists(t.Context(), flag.NewFlagSet("one-source-lists", flag.ContinueOnError), (*flag.FlagSet).Parse, onesource.Also{}, args, io.Discard)
	}
	broke := regexp.MustCompile(`("build":"graph","place":1,.*"whole":)true`).ReplaceAllString(whole, "${1}false")
	if broke == whole {
		t.Fatal("the log names no whole hour of the head")
	}
	if err := os.WriteFile(log, []byte(broke), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := judge("second=" + half(0, end)); err == nil || !strings.Contains(err.Error(), "the logs lack an hour that counts") {
		t.Errorf("an hour that broke off is judged by its processors: %v", err)
	}
	if err := os.WriteFile(log, []byte(whole), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := judge("second=" + half(0, middle)); err != nil {
		t.Errorf("minutes that end within the last of the three hours: %v; want the two others to count", err)
	}
	if err := judge("second=" + half(0, middle-60)); err == nil || !strings.Contains(err.Error(), "no result for the CPU") {
		t.Errorf("minutes that end within the second of the three hours: %v; want no result", err)
	}
	if err := judge("second="+half(0, middle), "second="+half(middle-3, end)); err != nil {
		t.Errorf("with the missing minutes from a second file: %v", err)
	}
	high := 0.5
	minutes.All[middle-2].Utilization = &high
	if err := judge("second="+half(0, middle), "second="+half(middle-2, end)); err != nil {
		t.Errorf("a minute that both files give alike: %v", err)
	}
	spoilt := half(0, end)
	low := 0.1
	minutes.All[middle-2].Utilization = &low
	if err := judge("second="+spoilt, "second="+half(0, end)); err == nil || !strings.Contains(err.Error(), "two shares") {
		t.Errorf("two files that give another share for one minute: %v; want a refusal", err)
	}
	for _, broken := range []string{`a-planted-word`, `{"points": []}`, `{"points": [{"at": "2027-01-13T17:00:00Z"}]}`, `{"points": [{"utilization": 0.4}]}`,
		`{"points": [{"at": "2027-01-13T17:00:00Z", "utilization": 0.4}]}`,
		`{"instance": "a", "points": [{"at": "2027-01-13T17:00:00Z", "utilization": 0.4}, {"at": "2027-01-13T17:00:00Z", "utilization": 0.7}]}`} {
		if _, err := onesource.ReadMinutes([]byte(broken)); err == nil || strings.Contains(err.Error(), "planted") {
			t.Errorf("%s: %v; want a refusal without a word of it", broken, err)
		}
	}
}

func TestTheWorkOfTheProcessesIsKnownOnlyWhereEachHourHasIt(t *testing.T) {
	t.Parallel()
	hour := func(seconds float64) onesource.Hour {
		return onesource.Hour{Worked: &seconds, Fixed: &[2]float64{1000, 1000}}
	}
	if used, known := onesource.WorkedIn([]onesource.Hour{hour(3), hour(5), hour(4)}); !known || used.Seconds != 4 || used.Fixed != 4 {
		t.Errorf("three hours give %+v, known %v; want the middle one", used, known)
	}
	for name, hours := range map[string][]onesource.Hour{
		"no hour": nil, "one without the time": {hour(3), {Fixed: &[2]float64{1000, 1000}}, hour(4)}, "one without the calculation": {hour(3), {Worked: new(float64)}, hour(4)},
	} {
		if used, known := onesource.WorkedIn(hours); known {
			t.Errorf("%s: the work is %+v", name, used)
		}
	}
}
