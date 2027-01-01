package onesource_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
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

func TestTheProcessorsAreJudgedLaterFromTheLogsAndTheMinutesOfTheClones(t *testing.T) {
	t.Parallel()
	kept := map[string]float64{}
	for _, tc := range []struct {
		name          string
		longer, retry bool
		shares        map[string]float64
		plans         map[string]string
		peak          string
		gaps          []string
		p95, max      bool
		by            string
	}{
		{name: "one hour under both limits", shares: kept, p95: true, max: true, by: "one hour"},
		{name: "one hour over the p95", shares: map[string]float64{"graph-1": 0.7}, max: true, by: "one hour"},
		{name: "one hour with one high minute", shares: kept, peak: "graph-1", p95: true, by: "one hour"},
		{name: "over it in both builds, with no hours repeated", shares: map[string]float64{"original-1": 0.7, "graph-1": 0.7}, max: true, by: "only the longer course repeats"},
		{name: "a minute is missing", shares: kept, gaps: []string{"graph-1"}, by: "no value"},
		{name: "a minute is missing in the only hour of the original build", shares: kept, gaps: []string{"original-1"}, by: "no value"},
		{name: "a minute is missing in the only hour of the original build, and the head misses the p95", shares: map[string]float64{"graph-1": 0.7}, gaps: []string{"original-1"}, by: "one hour"},
		{name: "a minute is missing and the others miss the p95 already", shares: map[string]float64{"graph-1": 0.7}, gaps: []string{"graph-1"}, by: "one hour"},
		{name: "a minute of the uncounted first hour is missing", retry: true, shares: kept, gaps: []string{"graph-1"}, p95: true, max: true, by: "later hours"},
		{name: "the longer course, with a minute of the uncounted first hour missing", longer: true, shares: kept, gaps: []string{"graph-1"}, p95: true, max: true, by: "later hours"},
		{name: "a minute is missing in one of three hours, and the higher of the two others counts", retry: true, max: true, by: "later hours",
			shares: map[string]float64{"graph-2": 0.6, "graph-4": 0.7}, gaps: []string{"graph-3"}},
		{name: "a minute is missing in two of three hours, one of which misses the p95 already", retry: true, by: "no value", shares: map[string]float64{"graph-2": 0.7}, gaps: []string{"graph-2", "graph-3"}},
		{name: "a minute is missing in two of three hours, which miss the p95 already", retry: true, max: false, by: "later hours", shares: map[string]float64{"graph-2": 0.7, "graph-3": 0.7}, gaps: []string{"graph-2", "graph-3"}},
		{name: "the longer course, over it in both builds, with a minute missing in each hour of the original build", longer: true, by: "no value",
			shares: map[string]float64{"original-2": 0.7, "original-3": 0.7, "original-4": 0.7, "graph-2": 0.7, "graph-3": 0.7, "graph-4": 0.7, "graph-5": 0.7, "graph-6": 0.7, "graph-7": 0.7}, gaps: []string{"original-2", "original-3", "original-4"}},
		{name: "the longer course, over it in both builds, with the highest hour of the original build incomplete", longer: true, max: true, by: "misses this limit",
			shares: map[string]float64{"original-2": 0.68, "original-3": 0.7, "original-4": 0.84, "graph-2": 0.74, "graph-3": 0.74, "graph-4": 0.74, "graph-5": 0.74, "graph-6": 0.74, "graph-7": 0.74}, gaps: []string{"original-4"}},
		{name: "a minute is missing in the only hour of the original build, which misses the p95 already", shares: map[string]float64{"original-1": 0.7}, gaps: []string{"original-1"}, by: "no value"},
		{name: "a minute is missing in two of three hours", retry: true, shares: kept, gaps: []string{"graph-2", "graph-3"}, by: "no value"},
		{name: "the longer course, with a minute missing in two of the head's six hours", longer: true, shares: kept, gaps: []string{"graph-2", "graph-3"}, p95: true, max: true, by: "later hours"},
		{name: "the longer course, with a minute missing in three of the head's six hours", longer: true, shares: kept, gaps: []string{"graph-2", "graph-3", "graph-7"}, by: "no value"},
		{name: "the longer course, over it in both builds, where the lower of two hours of the original build counts", longer: true, max: true, by: "misses this limit",
			shares: map[string]float64{"original-2": 0.66, "original-3": 0.4, "original-4": 0.72, "graph-2": 0.725, "graph-3": 0.725, "graph-4": 0.725, "graph-5": 0.725, "graph-6": 0.725, "graph-7": 0.725}, gaps: []string{"original-3"}},
		{name: "the longer course, over it in both builds, where two of the head's first three hours lack a minute", longer: true, max: true, by: "misses this limit",
			shares: map[string]float64{"original-2": 0.68, "original-3": 0.7, "original-4": 0.72, "graph-4": 0.75, "graph-5": 0.75, "graph-6": 0.75, "graph-7": 0.75}, gaps: []string{"graph-2", "graph-3"}},
		{name: "three more hours and a first one that was only cold", retry: true, shares: map[string]float64{"graph-1": 0.7}, p95: true, max: true, by: "later hours"},
		{name: "three more hours and a first one with another plan", retry: true, shares: map[string]float64{"graph-1": 0.7}, plans: map[string]string{"head-1": "Seq Scan asks"}, max: true, by: "later hours"},
		{name: "the longer course with a plan that changed, over it in the last three hours", longer: true, max: true, by: "the last three alone",
			shares: map[string]float64{"graph-5": 0.7, "graph-6": 0.7, "graph-7": 0.7}, plans: map[string]string{"head-6": "Seq Scan asks"}},
		{name: "the longer course with the same plan, over it in two of the six hours", longer: true, p95: true, max: true, by: "later hours",
			shares: map[string]float64{"graph-5": 0.7, "graph-7": 0.7}},
		{name: "the longer course with the same plan, over it in three of the six hours, where the higher of the two in the middle counts", longer: true, max: true, by: "later hours",
			shares: map[string]float64{"graph-5": 0.7, "graph-6": 0.7, "graph-7": 0.7}},
		{name: "three more hours with a high median", retry: true, shares: map[string]float64{"graph-2": 0.7, "graph-3": 0.7}, max: true, by: "later hours"},
		{name: "the longer course under both limits", longer: true, shares: kept, p95: true, max: true, by: "later hours"},
		{name: "the longer course, over it in the head alone", longer: true, max: true, by: "later hours",
			shares: map[string]float64{"graph-2": 0.7, "graph-3": 0.7, "graph-4": 0.7, "graph-5": 0.7}},
		{name: "the longer course, over it in both builds and no further apart than the original build's hours", longer: true, p95: true, max: true, by: "misses this limit",
			shares: map[string]float64{"original-2": 0.68, "original-3": 0.7, "original-4": 0.72, "graph-2": 0.73, "graph-3": 0.73, "graph-4": 0.73, "graph-5": 0.73, "graph-6": 0.73, "graph-7": 0.73}},
		{name: "the longer course, over it in both builds and further apart than that", longer: true, max: true, by: "misses this limit",
			shares: map[string]float64{"original-2": 0.68, "original-3": 0.7, "original-4": 0.72, "graph-2": 0.75, "graph-3": 0.75, "graph-4": 0.75, "graph-5": 0.75, "graph-6": 0.75, "graph-7": 0.75}},
		{name: "the longer course, with a minute missing in two hours of the original build", longer: true, shares: kept, gaps: []string{"original-3", "original-4"}, by: "no value"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld()
			w.plans = tc.plans
			if tc.longer {
				w.loads["first-1-try1"] = 301
			}
			if tc.retry {
				w.loads["head-1"] = 301
			}
			out, err, _ := w.run(t, usual())
			if err != nil {
				t.Fatal(err)
			}
			used := func(hour string, minute int) (float64, bool) {
				share := 0.4
				if own, ok := tc.shares[hour]; ok {
					share = own
				}
				if hour == tc.peak && minute == 1 {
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
			err = onesource.RunLists(t.Context(), flag.NewFlagSet("one-source-lists", flag.ContinueOnError), (*flag.FlagSet).Parse, onesource.Also{}, args, &said)
			if (err == nil) != (tc.p95 && tc.max) {
				t.Errorf("the command ends with %v", err)
			}
			holdsNoWord(t, said.String())
			var result string
			got := map[string]bool{}
			for line := range strings.Lines(said.String()) {
				var one struct {
					What, Number, By, Result string
					Incomplete               int  `json:"incomplete_hours"`
					First                    bool `json:"first_hour_incomplete"`
					Pass                     bool
				}
				if json.Unmarshal([]byte(line), &one) != nil || one.What != "part 2" {
					if one.What == "part 2 is judged by the database's processors" {
						result = one.Result
					}
					continue
				}
				got[one.Number] = one.Pass
				if one.Incomplete != len(tc.gaps) || one.First != slices.Contains(tc.gaps, "graph-1") {
					t.Errorf("%q names %d incomplete hours, the first one among them: %v; want %q", one.Number, one.Incomplete, one.First, tc.gaps)
				}
				about := theP95
				if tc.p95 && !tc.max {
					about = theMax
				}
				if one.Number == about && !strings.Contains(one.By, tc.by) {
					t.Errorf("%q is judged by %q; want %q", one.Number, one.By, tc.by)
				}
			}
			want := "fail"
			switch {
			case tc.p95 && tc.max:
				want = "pass"
			case strings.Contains(tc.by, "no value"):
				want = "no result for the CPU"
			}
			if result != want {
				t.Errorf("the result is %q; want %q", result, want)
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
	var unmet onesource.Unmet
	if err := judge("second=" + half(0, end)); !errors.As(err, &unmet) || unmet.Status != onesource.NotJudged {
		t.Errorf("an hour that broke off is judged by its processors: %v", err)
	}
	if err := os.WriteFile(log, []byte(whole), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := judge("second=" + half(0, middle)); err == nil {
		t.Error("minutes that end within the hour are enough")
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
