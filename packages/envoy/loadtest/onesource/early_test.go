package onesource_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/loadtest/onesource"
)

func TestAMinuteThatNobodyKnowsYetPicksMoreHoursAndFailsNothing(t *testing.T) {
	t.Parallel()
	const (
		kept    = "every limit is kept"
		over    = "the database's processors miss a limit"
		unknown = "not known yet"
	)
	for _, tc := range []struct {
		name         string
		prepare      func(w *world)
		course       string
		heads        int
		first, later string
		waited       time.Duration
	}{
		{"each minute is there and both limits are kept", func(*world) {}, "short", 1, kept, kept, 0},
		{"the original build is over the p95", func(w *world) { w.cpu = map[string]float64{"first-1-try1": 0.651} }, "longer", 7, over, "", 0},
		{"a minute of the original build's hour is missing", func(w *world) { w.lacking = map[string]bool{"first-1-try1": true} }, "longer", 7, unknown, "", 30 * time.Minute},
		{"nobody gives minutes", func(w *world) { w.unread = true }, "longer", 7, unknown, "", 30 * time.Minute},
		{"a minute is missing and the others miss the limit already", func(w *world) {
			w.cpu, w.lacking = map[string]float64{"first-1-try1": 0.7}, map[string]bool{"first-1-try1": true}
		}, "longer", 7, over, "", 0},
		{"the head is over the p95", func(w *world) { w.cpu = map[string]float64{"head-1": 0.651} }, "short", 4, kept, over, 0},
		{"a minute of the head's hour never comes", func(w *world) { w.lacking = map[string]bool{"head-1": true} }, "short", 4, kept, unknown, 30 * time.Minute},
		{"the minutes of the head's hour come later", func(w *world) { w.late = map[string]time.Duration{"head-1": 10 * time.Minute} }, "short", 1, kept, kept, 10 * time.Minute},
		{"with no first half, those of the original build come later", func(w *world) {
			w.kept.First, w.late = lostHalf(w.now), map[string]time.Duration{"original-1-try1": 10 * time.Minute}
		}, "short", 1, kept, kept, 10 * time.Minute},
		{"with no first half, a minute of the original build is missing", func(w *world) {
			w.kept.First, w.lacking = lostHalf(w.now), map[string]bool{"original-1-try1": true}
		}, "longer", 7, unknown, "", 30 * time.Minute},
		{"a first result by hand that names no hour", func(w *world) {
			w.kept.First = resultOf(w.now, 200)
			w.kept.First.Hour = nil
		}, "longer", 7, unknown, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld()
			options := usual()
			options.MinutesWithin = 30 * time.Minute
			tc.prepare(w)
			var waited time.Duration
			w.paused = func(long time.Duration) { waited += long }
			out, err, _ := w.run(t, options)
			if err != nil {
				t.Fatal(err)
			}
			result := w.kept.Second.Result
			if got := len(w.loadsRun("graph")); result.Course != tc.course || got != tc.heads {
				t.Errorf("the %s course with %d hours of the head; want the %s one with %d", result.Course, got, tc.course, tc.heads)
			}
			if !result.PartTwoPassed {
				t.Error("part 2 fails, though each number of the program keeps its limit")
			}
			if missing := len(result.MissingMinutes) > 0; missing != (tc.first == unknown && w.kept.First.Hour != nil || tc.later == unknown || strings.Contains(tc.name, "missing")) {
				t.Errorf("the result names %v as missing", result.MissingMinutes)
			}
			if waited != tc.waited {
				t.Errorf("the run waited %v; want %v", waited, tc.waited)
			}
			whyOf := func(what string) string {
				for line := range strings.Lines(out) {
					var one struct{ What, Why string }
					if json.Unmarshal([]byte(line), &one) == nil && one.What == what {
						return one.Why
					}
				}
				return ""
			}
			if why := whyOf("the course"); !strings.Contains(why, tc.first) {
				t.Errorf("the course is chosen because %q; want %q", why, tc.first)
			}
			if why := whyOf("three more hours of the head follow"); (tc.heads == 4) != (why != "") || tc.heads == 4 && !strings.Contains(why, tc.later) {
				t.Errorf("three more hours follow because %q; want %q", why, tc.later)
			}
		})
	}
}

func TestTheMinutesOfOneCloneAreReadFromItsFileAlone(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	here := &onesource.Here{Early: dir}
	read := func(clone string) ([]onesource.Minute, int, error) { return here.Minutes(t.Context(), clone) }
	if minutes, others, err := read("clone-1"); len(minutes) != 0 || others != 0 || err != nil {
		t.Errorf("an empty directory gives %d minutes, %d other files, %v", len(minutes), others, err)
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("a.json", `{"instance": "clone-1", "points": [{"at": "2027-01-13T17:01:00Z", "utilization": 0.4, "cores": 12.8}]}`)
	write("b.json", `{"instance": "clone-2", "points": [{"at": "2027-01-13T17:01:00Z", "utilization": 0.9}]}`)
	minutes, others, err := read("clone-1")
	if len(minutes) != 1 || *minutes[0].Utilization != 0.4 || others != 1 || err != nil {
		t.Errorf("the first clone has %d minutes beside %d other files, %v; want 1 beside 1", len(minutes), others, err)
	}
	write("c.json", `{"points": [{"at": "2027-01-13T17:01:00Z", "utilization": 0.9}]}`)
	if minutes, others, err = read("clone-1"); len(minutes) != 1 || others != 1 || err == nil || !strings.Contains(err.Error(), "does not name the clone") {
		t.Errorf("a file that names no clone: %d minutes beside %d other files, %v; want it refused, and the minutes of the clone all the same", len(minutes), others, err)
	}
	write("c.json", `{"instance": "clone-1", "points": [{"at": "2027-01-13T17:01:00Z", "utilization": 0.9}]}`)
	if minutes, _, err = read("clone-1"); len(minutes) != 0 || err == nil || !strings.Contains(err.Error(), "two shares") {
		t.Errorf("two files with another share for one minute give %d minutes, %v; want none of them", len(minutes), err)
	}
	write("c.json", `{"instance": "clone-1", "points": [{"at": "2027-01-13T17:01:00Z", "utilization": 0.4001}]}`)
	if minutes, _, err = read("clone-1"); len(minutes) != 1 || err != nil {
		t.Errorf("two files with the same minute give %d minutes, %v; want it once", len(minutes), err)
	}
	write("d.json", "a-planted-word")
	if minutes, _, err = read("clone-1"); len(minutes) != 1 || err == nil || strings.Contains(err.Error(), "planted") {
		t.Errorf("with a broken file beside it: %d minutes, %v", len(minutes), err)
	}
	write("a.json", `{"instance": "clone-1", "points": [{"at": "2027-01-13T17:01:00Z", "utilization": 0.4}, {"at": "2027-01-13T17:02:00Z", "utilization": 0.5}]}`)
	if minutes, _, _ = read("clone-1"); len(minutes) != 2 {
		t.Errorf("a file that gained a minute gives %d; want 2", len(minutes))
	}
}

func TestTheMinutesInTheClusterComeFromAConfigMap(t *testing.T) {
	t.Parallel()
	c := inCluster(t)
	refused := func(want string) {
		t.Helper()
		if minutes, _, err := c.Minutes(t.Context(), "a-clone"); len(minutes) != 0 || err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%d minutes come with %v; want none, and %q", len(minutes), err, want)
		}
		c.out.Reset()
		if err := c.Rights(t.Context()); err != nil || !strings.Contains(c.out.String(), want) {
			t.Errorf("the rights end with %v and say %q; want no stop, and %q", err, c.out, want)
		}
	}
	refused("nobody names where")
	c.Early = "minutes"
	refused("is not there")
	c.write(t, "configmap/minutes", "Forbidden")
	refused("Forbidden")
	point := `{"at": "2027-01-13T17:01:00Z", "utilization": 0.4}`
	raw, err := json.Marshal(map[string]any{"data": map[string]string{
		"one": `{"instance": "a-clone", "points": [` + point + `]}`, "two": `{"instance": "another", "points": [` + point + `]}`,
	}})
	if err != nil {
		t.Fatal(err)
	}
	c.write(t, "configmap/minutes", string(raw))
	if minutes, others, err := c.Minutes(t.Context(), "a-clone"); len(minutes) != 1 || others != 1 || err != nil {
		t.Errorf("the clone has %d minutes beside %d other clones, %v; want 1 beside 1", len(minutes), others, err)
	}
}
