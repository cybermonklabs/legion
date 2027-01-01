//go:build testhooks

package delivery_test

import (
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func windowSlowFirstRun(t *testing.T, q *store.Pool, viewer model.Viewer, project string, asOf time.Time, hours float64) bool {
	t.Helper()
	start := asOf.Add(-time.Duration(hours * float64(time.Hour)))
	got, err := core.ReadIssueTaskSigns(t.Context(), q, viewer, project, "", asOf,
		[]core.TaskForSigns{{Runs: []core.TaskSignRun{{Role: "implement", StartedAt: &start}}}})
	if err != nil {
		t.Fatal(err)
	}
	return got[0].SlowFirstRunHours != nil
}

func TestIssueTaskSignsSlowFirstRunUsesNewestVisibleFinishedTasks(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		seed   uint64
		issues int
	}{
		{"small", 3, 100}, {"small again", 11, 105}, {"sparse", 29, 60},
		{"large", 47, 300}, {"large again", 53, 500},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			q := storetest.Open(t).Pool
			w := windowFixture{rng: rand.New(rand.NewPCG(c.seed, 0)), asOf: time.Now()}
			type sample struct {
				done, checked bool
				team          string
				minutes       int
			}
			var newest []sample
			for n := range c.issues {
				done, checked := n%9 != 0, n%11 != 0
				closed := w.asOf.Add(-time.Duration(n+1) * time.Minute)
				issue := w.addIssue(done, closed)
				team := "WIN"
				if n%7 == 0 {
					team = "HIDE"
				}
				start, check := closed.Add(-5*time.Hour), closed.Add(-time.Hour)
				minutes := 30 + w.rng.IntN(180)
				end := start.Add(time.Duration(minutes) * time.Minute)
				if n%2 == 0 {
					slot := w.closedNativeSlot(issue, "work", "work", team, closed)
					issue.attempts[0].started, issue.attempts[0].ended = start, &end
					if checked {
						review := w.nativeAttempt(slot, team, check)
						review.role = "reviewer"
						issue.attempts = append(issue.attempts, review)
					}
				} else {
					issue.steps = append(issue.steps, windowStep{task: "work", role: "implementer", team: team, place: 1, start: start, end: end})
					if checked {
						issue.steps = append(issue.steps, windowStep{task: "work", role: "tester", team: team, place: 2, start: check, end: closed})
					}
				}
				newest = append(newest, sample{done, checked, team, minutes})
			}
			w.seed(t, q)
			for _, reader := range []struct {
				name        string
				viewer      model.Viewer
				privateTeam bool
			}{
				{"server", *model.ServerViewer, true},
				{"member", model.Viewer{Person: "member@example.test", Open: true, AnyPrivate: true, Sees: []string{"WIN", "HIDE"}}, true},
				{"outsider", model.Viewer{Person: "outsider@example.test", Open: true, AnyPrivate: true, Sees: []string{"WIN"}}, false},
			} {
				var minutes []int
				var selected int
				for _, task := range newest {
					if !task.done || (!reader.privateTeam && task.team == "HIDE") {
						continue
					}
					selected++
					if task.checked {
						minutes = append(minutes, task.minutes)
					}
					if selected == 200 {
						break
					}
				}
				t.Logf("%s: %d tasks, %d usable comparisons", reader.name, selected, len(minutes))
				if c.issues >= 300 && (selected != 200 || len(minutes) < 50) {
					t.Fatalf("%s: the large fixture must fill the window and exercise a real threshold", reader.name)
				}
				if len(minutes) < 50 {
					if windowSlowFirstRun(t, q, reader.viewer, "WIN", w.asOf, 10000) {
						t.Errorf("%s: a 10,000-hour run got a sign with only %d samples", reader.name, len(minutes))
					}
					continue
				}
				slices.Sort(minutes)
				limit := float64(minutes[(2*len(minutes)+2)/3-1]) / 60
				if windowSlowFirstRun(t, q, reader.viewer, "WIN", w.asOf, limit) {
					t.Errorf("%s: a run at the %.6f-hour limit was marked slow", reader.name, limit)
				}
				if !windowSlowFirstRun(t, q, reader.viewer, "WIN", w.asOf, limit+1.0/3600) {
					t.Errorf("%s: a run one second above the %.6f-hour limit was not marked slow", reader.name, limit)
				}
			}
		})
	}
}
