package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

type windowChecksAnswer struct {
	name   string
	before string
	view   cistore.Summary
	writes bool
}

func windowChecksAnswers() []windowChecksAnswer {
	return []windowChecksAnswer{
		{"inserts head-7's checks row", "", cistore.SummaryOf(windowGreenRecord, true), true},
		{"answers head-7's unread checks row", "unread", cistore.SummaryOf(windowGreenRecord, true), true},
		{"writes head-7's read checks row again for a changed view", "read", windowChangedSummary(), true},
		{"finds head-7's read checks row at the view it holds", "read", cistore.SummaryOf(windowGreenRecord, true), false},
	}
}

func TestTheWindowKeepsTheLatestVerificationResultOfEachApp(t *testing.T) {
	t.Parallel()
	report := func(repo, conclusion string, id, app, generation uint64, observed string, updated int64) cistore.Summary {
		t.Helper()
		raw := fmt.Sprintf(`{"generation":%d,"check_runs":[{"name":"Dispatch verification","id":%d,"app_id":%d,"conclusion":%q}],"verification_updates":{"%d":{"repo":%q,"generation":%d,"observed_at":%q,"updated_at":%d}}}`,
			generation, id, app, conclusion, id, repo, generation, observed, updated)
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &fields); err != nil {
			t.Fatal(err)
		}
		summary, err := decodeWindowSettlement(fields)
		if err != nil {
			t.Fatal(err)
		}
		return summary
	}
	const before, after = "2026-11-22T00:05:00Z", "2026-11-22T00:06:00Z"
	first := report("o/R", "success", 200, 5341305, 2, before, 100)
	second := report("o/r", "success", 300, 5341240, 9, before, 200)
	view := reduceWindowChecks(nil, first)
	view = reduceWindowChecks(&view, second)
	failed := report("o/R", "failure", 200, 5341305, 3, after, 300)
	view = reduceWindowChecks(&view, failed)
	want := cistore.CheckRunRef{Name: "Dispatch verification", ID: 200, AppID: 5341305, Conclusion: "failure"}
	if !slices.Contains(windowAppRuns(view), want) || !slices.Equal(view.CheckRuns, second.CheckRuns) {
		t.Fatalf("pinned failure lost beside the newer App's run: %+v", view)
	}
	// A delayed view cannot restore the preceding conclusion even if its aggregate generation is higher.
	first.Generation = 10
	first.CheckRunsByApp = append(slices.Clone(second.CheckRuns), first.CheckRuns...)
	first.CheckRuns = second.CheckRuns
	view = reduceWindowChecks(&view, first)
	if !slices.Contains(windowAppRuns(view), want) {
		t.Fatalf("delayed success overwrote the pinned failure: %+v", view)
	}
	// For a single current run, a recreated record still cannot displace its older generation fence.
	recreated := report("o/R", "success", 200, 5341305, 0, after, 400)
	view = reduceWindowChecks(nil, failed)
	view = reduceWindowChecks(&view, recreated)
	if !slices.Contains(windowAppRuns(view), want) {
		t.Fatalf("a recreated record displaced the current result: %+v", view)
	}

	// A generation is local to one CI record. Another spelling of the repository can report
	// the same run failing at an independently lower generation.
	olderCasing := report("o/R", "success", 200, 5341305, 9, before, 100)
	newerCasing := report("o/r", "failure", 200, 5341305, 3, after, 300)
	view = reduceWindowChecks(nil, olderCasing)
	view = reduceWindowChecks(&view, newerCasing)
	if !slices.Contains(windowAppRuns(view), want) {
		t.Fatalf("another spelling's generation fenced a newer failure for the same primary run: %+v", view)
	}
	// The old GitHub observation cannot win merely because a writer received it later.
	delayed := report("o/R", "success", 200, 5341305, 10, before, 500)
	view = reduceWindowChecks(&view, delayed)
	recreated = report("o/r", "success", 200, 5341305, 0, after, 400)
	view = reduceWindowChecks(&view, recreated)
	if !slices.Contains(windowAppRuns(view), want) {
		t.Fatalf("a replay or a recreated record restored the pinned success: %+v", view)
	}
	// GitHub can update a conclusion without changing the reported completion time.
	corrected := report("o/R", "success", 200, 5341305, 11, after, 600)
	view = reduceWindowChecks(&view, corrected)
	if !slices.Contains(windowAppRuns(view), corrected.CheckRuns[0]) {
		t.Fatalf("a later update of the same GitHub completion was not applied: %+v", view)
	}
}

func TestTheWindowOrdersMarkedRunsWithMissingGitHubTimes(t *testing.T) {
	t.Parallel()
	const name = "Dispatch verification"
	const older = "2026-11-22T00:10:00Z"
	const newer = "2026-11-22T00:20:00Z"
	epoch := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)
	record := func(owner, repo, conclusion, observed string, minutes int64) cistore.State {
		return cistore.State{Owner: owner, Repo: repo, Number: "1", SHA: "head",
			Checks: map[string]cistore.Check{name: {Name: name, CheckRunID: 200, AppID: "5341305",
				Status: "completed", Conclusion: conclusion, ObservedAt: observed, Verification: true,
				VerificationUpdatedAt: epoch.Add(time.Duration(minutes) * time.Minute).UnixMicro()}}}
	}
	for _, tc := range []struct {
		name                    string
		failureAt, successAt    string
		failureStamp, passStamp int64
		want                    string
	}{
		{"GitHub time before recorder time", older, newer, 30, 10, "success"},
		{"undated failure holds against a dated success", "", newer, 5, 15, "failure"},
		{"dated failure beats an undated ahead-clock success", older, "", 15, 60, "failure"},
		{"later undated failure", "", older, 30, 20, "failure"},
		{"unusable GitHub time", "invalid", older, 30, 20, "failure"},
		{"equal recorder times", "", older, 10, 10, "failure"},
		{"equal GitHub and recorder times", older, older, 10, 10, "failure"},
		{"only undated marked copies have no usable result", "", "", 10, 20, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failed := record("o", "R", "failure", tc.failureAt, tc.failureStamp)
			passed := record("o", "r", "success", tc.successAt, tc.passStamp)
			for _, pair := range [][2]cistore.State{{failed, passed}, {passed, failed}} {
				view := reduceWindowChecks(nil, cistore.SummaryOf(pair[0], true))
				view = reduceWindowChecks(&view, cistore.SummaryOf(pair[1], true))
				ref := cistore.CheckRunRef{Name: name, ID: 200, AppID: 5341305, Conclusion: tc.want}
				if !slices.Contains(windowAppRuns(view), ref) {
					t.Errorf("window after %s then %s: got %+v, want %s",
						pair[0].Repo, pair[1].Repo, windowAppRuns(view), tc.want)
				}
				if got := cistore.MergeStates(pair[:]...).Checks[name].Conclusion; got != tc.want {
					t.Errorf("folded record after %s then %s: got %q, want %q", pair[0].Repo, pair[1].Repo, got, tc.want)
				}
			}
		})
	}
	t.Run("rollback", func(t *testing.T) {
		passed := record("o", "R", "success", older, 10)
		failed := record("o", "r", "failure", newer, 20)
		run := failed.Checks[name]
		// A record first seen while the App list is unset has no verification mark.
		run.Verification, run.VerificationUpdatedAt = false, 0
		failed.Checks[name] = run
		for _, pair := range [][2]cistore.State{{passed, failed}, {failed, passed}} {
			view := reduceWindowChecks(nil, cistore.SummaryOf(pair[0], false))
			view = reduceWindowChecks(&view, cistore.SummaryOf(pair[1], false))
			want := cistore.CheckRunRef{Name: name, ID: 200, AppID: 5341305, Conclusion: "failure"}
			if !slices.Contains(windowAppRuns(view), want) {
				t.Errorf("window after %s then %s: got %+v, want the unmarked failure", pair[0].Repo, pair[1].Repo, windowAppRuns(view))
			}
			folded := cistore.MergeStates(pair[:]...).Checks[name]
			if folded.Conclusion != "failure" {
				t.Errorf("folded record after %s then %s: got %+v, want the later failure", pair[0].Repo, pair[1].Repo, folded)
			}
		}
	})
	t.Run("legacy_undated_unmarked_failure", func(t *testing.T) {
		passed := record("o", "r", "success", newer, 20)
		failed := record("o", "R", "failure", "", 10)
		run := failed.Checks[name]
		run.Verification, run.VerificationUpdatedAt = false, 0
		failed.Checks[name] = run
		for _, readMarks := range []bool{false, true} {
			summary := cistore.SummaryOf(failed, readMarks)
			if update := summary.VerificationUpdates[200]; !update.Unmarked || update.Repo != "o/R" ||
				update.UpdatedAt != 0 || update.ObservedAt != "" {
				t.Errorf("legacy ordering data with readMarks=%t: got %+v, want an unstamped copy", readMarks, update)
			}
			if !slices.Contains(summary.Failed.Checks, name) {
				t.Errorf("the unmarked failure must remain ordinary CI: %+v", summary.Failed)
			}
			for _, pair := range [][2]cistore.State{{passed, failed}, {failed, passed}} {
				view := reduceWindowChecks(nil, cistore.SummaryOf(pair[0], readMarks))
				view = reduceWindowChecks(&view, cistore.SummaryOf(pair[1], readMarks))
				want := cistore.CheckRunRef{Name: name, ID: 200, AppID: 5341305, Conclusion: "failure"}
				if !slices.Contains(windowAppRuns(view), want) {
					t.Errorf("window after %s then %s, readMarks=%t: got %+v, want the unstamped failure",
						pair[0].Repo, pair[1].Repo, readMarks, windowAppRuns(view))
				}
				if got := cistore.MergeStates(pair[:]...).Checks[name].Conclusion; got != "failure" {
					t.Errorf("store after %s then %s: got %q, want the unstamped failure", pair[0].Repo, pair[1].Repo, got)
				}
			}
		}
	})
	t.Run("lone_undated_pass", func(t *testing.T) {
		passed := record("o", "r", "success", "", 20)
		view := reduceWindowChecks(nil, cistore.SummaryOf(passed, true))
		if got := windowAppRuns(view); len(got) != 1 || got[0].Conclusion != "" {
			t.Errorf("only an undated pass: got %+v, want an unusable result", got)
		}
		if got := cistore.MergeStates(passed).Checks[name].Conclusion; got != "" {
			t.Errorf("folded an undated pass as %q, want no usable conclusion", got)
		}
	})
	t.Run("lone_undated_unmarked_pass", func(t *testing.T) {
		passed := record("o", "r", "success", "", 20)
		run := passed.Checks[name]
		run.Verification = false
		passed.Checks[name] = run
		for _, readMarks := range []bool{false, true} {
			summary := cistore.SummaryOf(passed, readMarks)
			if !slices.Contains(summary.Passed.Checks, name) {
				t.Fatalf("unmarked result left the ordinary CI pass group: %+v", summary.Passed)
			}
			view := reduceWindowChecks(nil, summary)
			if got := windowPullRequestCheckRuns(view); len(got) != 1 || got[0].Conclusion != "" {
				t.Errorf("undated unmarked pass with readMarks=%t: got %+v, want no usable result", readMarks, got)
			}
			if _, ordinaryPassed, _, _ := windowCheckResults(view); !slices.Contains(ordinaryPassed, name) {
				t.Errorf("pinned projection changed the ordinary CI result: %v", ordinaryPassed)
			}
		}
	})
	for _, word := range []string{"neutral", "skipped"} {
		checkFailure := func(t *testing.T, candidate, failed cistore.State) {
			t.Helper()
			for _, pair := range [][2]cistore.State{{candidate, failed}, {failed, candidate}} {
				view := reduceWindowChecks(nil, cistore.SummaryOf(pair[0], true))
				view = reduceWindowChecks(&view, cistore.SummaryOf(pair[1], true))
				want := cistore.CheckRunRef{Name: name, ID: 200, AppID: 5341305, Conclusion: "failure"}
				if !slices.Contains(windowAppRuns(view), want) {
					t.Errorf("window after %s then %s: got %+v, want the dated failure", pair[0].Repo, pair[1].Repo, windowAppRuns(view))
				}
				if got := cistore.MergeStates(pair[:]...).Checks[name].Conclusion; got != "failure" {
					t.Errorf("store after %s then %s: got %q, want the dated failure", pair[0].Repo, pair[1].Repo, got)
				}
			}
		}
		t.Run("undated_"+word, func(t *testing.T) {
			undated := record("o", "R", word, "", 30)
			lone := reduceWindowChecks(nil, cistore.SummaryOf(undated, true))
			if got := windowAppRuns(lone); len(got) != 1 || got[0].Conclusion != "" {
				t.Errorf("only undated %s: got %+v, want no usable conclusion", word, got)
			}
			checkFailure(t, undated, record("o", "r", "failure", newer, 20))
		})
		t.Run("dated_tie_"+word, func(t *testing.T) {
			checkFailure(t, record("o", "R", word, newer, 20), record("o", "r", "failure", newer, 20))
		})
	}
	t.Run("three_records", func(t *testing.T) {
		a := record("o", "R", "failure", older, 30)
		b := record("o", "r", "success", newer, 10)
		c := record("O", "r", "failure", "", 5)
		for _, states := range [][3]cistore.State{{a, b, c}, {a, c, b}, {b, a, c}, {b, c, a}, {c, a, b}, {c, b, a}} {
			view := reduceWindowChecks(nil, cistore.SummaryOf(states[0], true))
			for _, st := range states[1:] {
				view = reduceWindowChecks(&view, cistore.SummaryOf(st, true))
			}
			if got := view.VerificationUpdates[200]; got.Repo != "O/r" {
				t.Errorf("window chose %+v, want the run from O/r", got)
			}
			if got := cistore.MergeStates(states[:]...).Checks[name]; got.VerificationUpdatedAt != c.Checks[name].VerificationUpdatedAt ||
				got.Conclusion != "failure" {
				t.Errorf("folded CI records chose %+v, want O/r's failure", got)
			}
		}
	})
}

func TestTheWindowFoldsVerificationResultsByRecordBeforeTime(t *testing.T) {
	t.Parallel()
	const name = "Dispatch verification"
	epoch := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)
	record := func(repo, conclusion, observed string, generation uint64, minute int) cistore.State {
		return cistore.State{Owner: "o", Repo: repo, Number: "1", SHA: "head", Generation: generation,
			Checks: map[string]cistore.Check{name: {Name: name, CheckRunID: 200, AppID: "5341305",
				Status: "completed", Conclusion: conclusion, ObservedAt: observed, Verification: true,
				VerificationUpdatedAt: epoch.Add(time.Duration(minute) * time.Minute).UnixMicro()}}}
	}
	check := func(t *testing.T, want, wantRepo string, states ...cistore.State) {
		t.Helper()
		view := reduceWindowChecks(nil, cistore.SummaryOf(states[0], true))
		for _, st := range states[1:] {
			// Preserve the state in the same JSON form the next admission pass reads.
			wire, err := json.Marshal(view)
			if err != nil {
				t.Fatal(err)
			}
			var held cistore.Summary
			if err := json.Unmarshal(wire, &held); err != nil {
				t.Fatal(err)
			}
			view = reduceWindowChecks(&held, cistore.SummaryOf(st, true))
		}
		ref := cistore.CheckRunRef{Name: name, ID: 200, AppID: 5341305, Conclusion: want}
		if !slices.Contains(windowAppRuns(view), ref) || view.VerificationUpdates[200].Repo != wantRepo {
			t.Errorf("window got %+v with order %+v, want %q from %s", windowAppRuns(view), view.VerificationUpdates[200], want, wantRepo)
		}
		if got := cistore.MergeStates(states...).Checks[name].Conclusion; got != want {
			t.Errorf("folded CI store chose %q, want %q", got, want)
		}
	}
	clockAhead := record("R", "success", "", 1, 30)
	datedFailure := record("R", "failure", "2026-11-22T00:10:00Z", 2, 31)
	t.Run("same_record", func(t *testing.T) {
		check(t, "failure", "o/R", clockAhead, datedFailure)
		check(t, "failure", "o/R", datedFailure, clockAhead)
		undatedFailure := record("R", "failure", "", 1, 30)
		datedSuccess := record("R", "success", "2026-11-22T00:10:00Z", 2, 31)
		check(t, "success", "o/R", undatedFailure, datedSuccess)
		check(t, "success", "o/R", datedSuccess, undatedFailure)
	})
	t.Run("same_generation_dated_correction", func(t *testing.T) {
		undated := record("R", "failure", "", 1, 30)
		corrected := record("R", "failure", "2026-11-22T00:10:00Z", 1, 31)
		later := record("r", "success", "2026-11-22T00:20:00Z", 1, 22)
		for _, states := range [][3]cistore.State{
			{undated, corrected, later}, {undated, later, corrected},
			{corrected, undated, later}, {corrected, later, undated},
			{later, undated, corrected}, {later, corrected, undated},
		} {
			check(t, "success", "o/r", states[:]...)
		}
	})
	t.Run("undated_failure_under_claim", func(t *testing.T) {
		passed := record("R", "success", "2026-11-22T00:10:00Z", 1, 20)
		failed := record("R", "failure", "", 1, 30)
		view := reduceWindowChecks(nil, cistore.SummaryOf(passed, true))
		view = reduceWindowChecks(&view, cistore.SummaryOf(failed, true))
		if got := windowPullRequestCheckRuns(view); len(got) != 1 || got[0].Conclusion == "success" {
			t.Errorf("the same-generation undated failure left the pinned check passing: %+v", got)
		}
		if got := cistore.MergeStates(passed, failed).Checks[name].Conclusion; got == "success" {
			t.Error("the case-folded store still exposes the outdated pass")
		}
		// The same stored failure publishes again once the claim re-arms the record.
		failed.Generation++
		view = reduceWindowChecks(&view, cistore.SummaryOf(failed, true))
		order := view.VerificationUpdates[200]
		if order.Generation != failed.Generation || order.ObservedAt != "" {
			t.Fatalf("the next generation did not take the undated failure: %+v", order)
		}
		if got := windowPullRequestCheckRuns(view); len(got) != 1 || got[0].Conclusion == "success" {
			t.Errorf("the next generation left the pinned check passing: %+v", got)
		}
	})
	t.Run("same_generation_pass_does_not_clear_failure", func(t *testing.T) {
		failed := record("R", "failure", "", 1, 30)
		passed := record("R", "success", "2026-11-22T00:20:00Z", 1, 32)
		prior := failed.Checks[name]
		passed.HeldVerificationRuns = []cistore.AppRun{{
			CheckRunID: prior.CheckRunID, Status: prior.Status, Conclusion: prior.Conclusion, ObservedAt: prior.ObservedAt,
			Verification: prior.Verification, VerificationUpdatedAt: prior.VerificationUpdatedAt,
		}}
		for _, pair := range [][2]cistore.State{{failed, passed}, {passed, failed}} {
			view := reduceWindowChecks(nil, cistore.SummaryOf(pair[0], true))
			view = reduceWindowChecks(&view, cistore.SummaryOf(pair[1], true))
			if got := windowPullRequestCheckRuns(view); len(got) != 1 || got[0].Conclusion == "success" {
				t.Errorf("same-generation success cleared failure: %+v", got)
			}
			if got := cistore.MergeStates(pair[:]...).Checks[name].Conclusion; got == "success" {
				t.Errorf("folded CI store cleared the same-generation failure")
			}
		}
		other := record("r", "success", "2026-11-22T00:30:00Z", 1, 33)
		for _, states := range [][3]cistore.State{
			{failed, passed, other}, {failed, other, passed},
			{passed, failed, other}, {passed, other, failed},
			{other, failed, passed}, {other, passed, failed},
		} {
			check(t, "failure", "o/R", states[:]...)
		}
		tied := record("r", "success", "2026-11-22T00:20:00Z", 1, 33)
		check(t, "failure", "o/R", failed, tied, passed)
	})
	t.Run("held_pass_in_window_row", func(t *testing.T) {
		const at = "2026-11-22T00:20:00Z"
		for _, bAt := range []string{"2026-11-22T00:30:00Z", at} {
			r, ci := seedWindowChecksOrder(t, "")
			r.WithVerificationApps([]string{"5341305"})
			a := record("widgets", "failure", "", 1, 30)
			b := record("Widgets", "success", bAt, 1, 33)
			pending := record("widgets", "success", at, 1, 32)
			for _, state := range []*cistore.State{&a, &b, &pending} {
				state.Owner, state.Number, state.SHA = "acme", "7", "head-7"
			}
			prior := a.Checks[name]
			pending.HeldVerificationRuns = []cistore.AppRun{{CheckRunID: prior.CheckRunID, Status: prior.Status,
				Conclusion: prior.Conclusion, Verification: prior.Verification, VerificationUpdatedAt: prior.VerificationUpdatedAt}}
			deliver := func(state cistore.State) {
				t.Helper()
				payload, err := json.Marshal(cistore.SummaryOf(state, true))
				if err != nil {
					t.Fatal(err)
				}
				if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, string(payload)); err != nil {
					t.Fatal(err)
				}
			}
			assertFailure := func(path string) {
				t.Helper()
				view := windowStoredChecks(t, r)
				if got := windowPullRequestCheckRuns(view.view); len(got) != 1 || got[0].Conclusion != "failure" {
					t.Errorf("%s after the alias at %s: got %+v, want the held failure", path, bAt, got)
				}
			}
			deliver(a)
			deliver(b)
			deliver(pending)
			assertFailure("settlement")
			// Derive the direct read from the two original copies, not from the already
			// corrected settlement. The reader must project the same non-pass itself.
			if _, err := r.pool.Exec(t.Context(), `delete from pull_request_window_checks
				where repo = 'acme/widgets' and number = 7 and head_sha = 'head-7'`); err != nil {
				t.Fatal(err)
			}
			deliver(a)
			deliver(b)
			ci.set(pending, true, nil)
			runWindowChecksRead(t, r)
			assertFailure("direct read")
		}
	})
	t.Run("earlier_spelling", func(t *testing.T) {
		losingFailure := record("R", "failure", "2026-11-22T00:10:00Z", 2, 12)
		winner := record("r", "failure", "2026-11-22T00:20:00Z", 1, 22)
		stale := record("R", "success", "2026-11-22T00:30:00Z", 1, 30)
		check(t, "failure", "o/r", losingFailure, winner, stale)
	})
	t.Run("three_observations", func(t *testing.T) {
		other := record("r", "success", "2026-11-22T00:20:00Z", 1, 22)
		stale := record("R", "success", "2026-11-22T00:30:00Z", 1, 30)
		for _, states := range [][3]cistore.State{
			{stale, other, datedFailure}, {stale, datedFailure, other},
			{other, stale, datedFailure}, {other, datedFailure, stale},
			{datedFailure, stale, other}, {datedFailure, other, stale},
		} {
			check(t, "success", "o/r", states[:]...)
		}
	})
	t.Run("new_run_after_record_expiry", func(t *testing.T) {
		old := record("R", "success", "", 5, 30)
		recreated := record("R", "failure", "2026-11-22T00:10:00Z", 0, 31)
		newRun := recreated.Checks[name]
		newRun.CheckRunID = 300
		recreated.Checks[name] = newRun
		view := reduceWindowChecks(nil, cistore.SummaryOf(old, true))
		view = reduceWindowChecks(&view, cistore.SummaryOf(recreated, true))
		want := cistore.CheckRunRef{Name: name, ID: 300, AppID: 5341305, Conclusion: "failure"}
		if !slices.Contains(windowAppRuns(view), want) || view.VerificationUpdates[300].Repo != "o/R" {
			t.Fatalf("a recreated record's new run was hidden: %+v, order %+v", windowAppRuns(view), view.VerificationUpdates)
		}
	})
	t.Run("unmarked", func(t *testing.T) {
		running, complete := clockAhead, datedFailure
		running.Checks, complete.Checks = maps.Clone(running.Checks), maps.Clone(complete.Checks)
		run := running.Checks[name]
		run.Verification, run.VerificationUpdatedAt, run.Status, run.Conclusion = false, 0, "in_progress", ""
		running.Checks[name] = run
		run.Status, run.Conclusion = "completed", "success"
		complete.Checks[name] = run
		for _, pair := range [][2]cistore.State{{running, complete}, {complete, running}} {
			if got := cistore.MergeStates(pair[:]...).Checks[name]; got.Conclusion != "success" {
				t.Errorf("ordinary same-name run did not retain the completed success: %+v", got)
			}
		}
	})
}

type windowChecksWriter struct {
	name      string
	preceding bool
	ask       bool
}

var windowChecksWriters = []windowChecksWriter{
	{name: "this build's settlement"},
	{name: "this build's settlement with its approval check ask", ask: true},
	{name: "the preceding build's settlement", preceding: true},
	{name: "the preceding build's settlement with its approval check ask", preceding: true, ask: true},
}

type windowMoment int

const (
	windowBeforeCapture windowMoment = iota
	windowDuringCIRead
	windowOnceReadWaits
	windowWhileReadHolds
	windowAfterRead
)

type windowChecksOrder struct {
	name       string
	begin, end windowMoment
	rollback   bool
}

var windowChecksOrders = []windowChecksOrder{
	{"committed before the read takes the row's version", windowBeforeCapture, windowBeforeCapture, false},
	{"begun before the read takes the version and committed during the CI read", windowBeforeCapture, windowDuringCIRead, false},
	{"begun and committed during the CI read", windowDuringCIRead, windowDuringCIRead, false},
	{"begun before the read takes the version and committed once the read waits on it", windowBeforeCapture, windowOnceReadWaits, false},
	{"begun during the CI read and committed once the read waits on it", windowDuringCIRead, windowOnceReadWaits, false},
	{"begun before the read takes the version and committed after the read", windowBeforeCapture, windowAfterRead, false},
	{"begun during the CI read and committed after the read", windowDuringCIRead, windowAfterRead, false},
	{"begun during the CI read and rolled back once the read waits on it", windowDuringCIRead, windowOnceReadWaits, true},
	{"begun during the CI read and committed while the read holds its reason uncommitted", windowDuringCIRead, windowWhileReadHolds, false},
	{"written while the read holds its mark and reason uncommitted, and committed after it", windowWhileReadHolds, windowAfterRead, false},
	{"begun after the read", windowAfterRead, windowAfterRead, false},
}

func (o windowChecksOrder) writeAt(a windowChecksAnswer, ask bool) windowMoment {
	switch {
	case o.end == windowAfterRead && o.begin != windowWhileReadHolds && (a.before != "" || ask):
		return windowAfterRead
	case o.begin == windowBeforeCapture && o.end != windowBeforeCapture:
		return windowDuringCIRead
	}
	return o.begin
}

func (o windowChecksOrder) infeasible(w windowChecksWriter, a windowChecksAnswer) string {
	switch {
	case o.end == windowOnceReadWaits && a.before == "" && !w.ask:
		return "a read that found no row waits only on the facts row, which an insert without an ask takes only in its commit's clearing trigger, where it waits on the read instead: the order while the read holds its reason"
	case o.end == windowWhileReadHolds && (a.before != "" || w.ask):
		return "a settlement begun during the CI read already holds the checks row (a row answer) or the facts row (its ask) that the read locks before its reason, so the read waits on it: the order once the read waits"
	case o.begin == windowWhileReadHolds && a.before == "" && !w.ask:
		return "an insert begun while the read holds its reason waits only in its commit, as the insert begun during the CI read does"
	case o.begin == windowWhileReadHolds && a.before == "":
		return "not driven: an insert with its ask begun while the read holds its reason waits at the ask, after its insert; its commit's clearing trigger then takes the read's key, as in the order without the ask"
	}
	return ""
}

// An unchanged observation is no answer until it finds a row the failed read marked unread.
func (o windowChecksOrder) leavesUnread(a windowChecksAnswer) bool {
	return o.end == windowBeforeCapture || o.rollback ||
		!a.writes && (o.end == windowDuringCIRead || o.end == windowOnceReadWaits)
}

func testWindowChecksOrders(t *testing.T) {
	for _, w := range windowChecksWriters {
		for _, a := range windowChecksAnswers() {
			for _, o := range windowChecksOrders {
				if o.infeasible(w, a) != "" {
					continue
				}
				t.Run("against "+w.name+" that "+a.name+", "+o.name, func(t *testing.T) {
					t.Parallel()
					testWindowChecksOrder(t, w, a, o)
				})
			}
		}
	}
	testWindowChecksVersions(t)
	t.Run("a successful CI record read whose answer fails keeps the earlier failure's reason", func(t *testing.T) {
		t.Parallel()
		r, ci := seedWindowChecksOrder(t, "read")
		runWindowChecksRead(t, r)
		for _, statement := range []string{
			`create function fail_window_checks_answer() returns trigger language plpgsql as $$
			begin
				raise exception 'the answer of head-7''s checks failed';
			end;
			$$`,
			`create trigger fail_window_checks_answer before update on pull_request_window_checks
				for each row when (old.unread and not new.unread) execute function fail_window_checks_answer()`,
		} {
			if _, err := r.pool.Exec(t.Context(), statement); err != nil {
				t.Fatal(err)
			}
		}
		ci.set(cistore.State{}, true, nil)
		if err := r.readChecks(t.Context(), windowRepo{"acme/widgets", "acme", "widgets"}, 7, "head-7", &windowPassCost{}); err == nil {
			t.Fatal("the read whose answer the trigger refused succeeded")
		}
		assertWindowChecksState(t, r, true, true, failedWindowChecksRead, false)
	})
}

// A full pass writes facts before it reads CI, so a settlement holding the facts row could not
// begin before a pass's capture. The real read, called after a healthy pass, takes no facts lock
// before its capture, and no hook in production is needed to place a settlement there.
func seedWindowChecksOrder(t *testing.T, before string) (*WindowReconcile, *windowTestCI) {
	t.Helper()
	ci := &windowTestCI{present: true}
	r, _ := newWindowTestReconcile(t, ci)
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the healthy pass before the failed read: %v", err)
	}
	switch before {
	case "":
		if _, err := r.pool.Exec(t.Context(), `delete from pull_request_window_checks
			where repo = 'acme/widgets' and number = 7 and head_sha = 'head-7'`); err != nil {
			t.Fatal(err)
		}
	case "unread":
		precedingChecksMark(t, r, 7, "head-7")
	}
	ci.set(cistore.State{}, false, errors.New("the CI record could not be read"))
	return r, ci
}

func TestTheWindowReconcileReadsAMarkAsAbsentWithNoApp(t *testing.T) {
	t.Parallel()
	for _, configured := range []bool{false, true} {
		r, ci := seedWindowChecksOrder(t, "")
		if configured {
			r.WithVerificationApps([]string{"5341305"})
		}
		state := cistore.State{Owner: "acme", Repo: "widgets", Number: "7", SHA: "head-7", Generation: 1,
			Checks: map[string]cistore.Check{
				"ci-ok":                 {Name: "ci-ok", CheckRunID: 1, Status: "completed", Conclusion: "success"},
				"Dispatch verification": {Name: "Dispatch verification", AppID: "5341305", CheckRunID: 2, Status: "completed", Conclusion: "failure", Verification: true},
			}}
		ci.set(state, true, nil)
		runWindowChecksRead(t, r)
		got := windowStoredChecks(t, r)
		if !got.found || got.unread || (got.view.Failed.Count == 0) != configured {
			t.Fatalf("configured=%t: recorded checks = %+v, want failure only with no configured App", configured, got)
		}
		if !configured && (len(got.view.Failed.Checks) != 1 || got.view.Failed.Checks[0] != "Dispatch verification") {
			t.Fatalf("recorded failing checks = %v, want the verification run", got.view.Failed.Checks)
		}
	}
}

func TestWindowIntakeFiltersVerificationRunsUsingProcessApps(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	r := &WindowReconcile{pool: pool}
	const name = "Dispatch verification"
	intake := func(options ...IntakeOption) *Intake {
		return &Intake{pool: pool, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"},
			heldDurable: heldDurable{tuning: tunedBy(options)}}
	}
	deliver := func(in *Intake, payload string) {
		t.Helper()
		if _, err := in.route(ctx, nil, &contracts.Envelope{Payload: payload}); err != nil {
			t.Fatal(err)
		}
	}
	// Neither envelope declares verification_apps. App 41's failure predates enabling
	// the process setting. Its greater run ID must not fence off App 5341305's result.
	const foreign = `{"kind":"checks","repo":"acme/widgets","number":"7","sha":"head-7","generation":1,"snapshot":"foreign",
		"check_runs":[{"name":"Dispatch verification","id":300,"app_id":41,"conclusion":"failure"}],
		"failed":{"count":1,"checks":["Dispatch verification"]}}`
	const allowed = `{"kind":"checks","repo":"acme/widgets","number":"7","sha":"head-7","generation":2,"snapshot":"allowed",
		"check_runs":[{"name":"Dispatch verification","id":200,"app_id":5341305,"conclusion":"success"}],
		"failed":{"count":0,"checks":[]}}`
	deliver(intake(), foreign)
	baseline := windowStoredChecks(t, r)
	if !baseline.found || !slices.Equal(baseline.view.Failed.Checks, []string{name}) ||
		!slices.Equal(baseline.view.CheckRuns, []cistore.CheckRunRef{{Name: name, ID: 300, AppID: 41, Conclusion: "failure"}}) {
		t.Fatalf("before enabling the process App list, want App 41's failure; got %+v", baseline.view)
	}

	configured := intake(WithRecordVerificationApps([]string{"5341305"}))
	assertAllowed := func(step string) {
		t.Helper()
		row := windowStoredChecks(t, r)
		want := []cistore.CheckRunRef{{Name: name, ID: 200, AppID: 5341305, Conclusion: "success"}}
		if !row.found || row.unread || row.view.Generation != 2 || row.view.Snapshot != "allowed" ||
			!slices.Equal(row.view.CheckRuns, want) || !slices.Equal(windowAppRuns(row.view), want) ||
			len(row.view.Failed.Checks) != 0 {
			t.Errorf("%s: want only App 5341305's success at generation 2; got %+v", step, row.view)
		}
	}
	deliver(configured, allowed)
	assertAllowed("after the lower run ID from the allowed App")
	deliver(configured, foreign)
	assertAllowed("after replaying the foreign settlement without an App list")
}

func TestWindowReconcileDropsVerificationFromAnUnlistedAppAfterEnabling(t *testing.T) {
	t.Parallel()
	r, ci := seedWindowChecksOrder(t, "")
	const name = "Dispatch verification"
	state := cistore.State{Owner: "acme", Repo: "widgets", Number: "7", SHA: "head-7", Generation: 1,
		Checks: map[string]cistore.Check{
			"ci-ok": {Name: "ci-ok", CheckRunID: 1, Status: "completed", Conclusion: "success"},
			name:    {Name: name, AppID: "41", CheckRunID: 300, Status: "completed", Conclusion: "failure"},
		}}
	ci.set(state, true, nil)
	runWindowChecksRead(t, r)
	if got := windowStoredChecks(t, r); !slices.Contains(got.view.Failed.Checks, name) {
		t.Fatalf("unconfigured window did not record the foreign failure: %+v", got.view)
	}
	r.WithVerificationApps([]string{"5341305"})
	ci.set(state, true, nil)
	runWindowChecksRead(t, r)
	got := windowStoredChecks(t, r).view
	if slices.Contains(got.Failed.Checks, name) || slices.ContainsFunc(windowAppRuns(got), func(run cistore.CheckRunRef) bool {
		return run.Name == name && run.AppID == 41
	}) {
		t.Errorf("configured window kept the previously recorded foreign verification run: %+v", got)
	}
}

func TestTheWindowReconcileRegroupsTheSameMarkedRunAfterAnAppSettingChange(t *testing.T) {
	t.Parallel()
	const verification = "Dispatch verification"
	for _, tc := range []struct {
		conclusion        string
		failed, cancelled []string
	}{
		{conclusion: "failure", failed: []string{verification, "lint"}},
		{conclusion: "cancelled", failed: []string{"lint"}, cancelled: []string{verification}},
	} {
		t.Run(tc.conclusion, func(t *testing.T) {
			assertWindowRegroupsMarkedRun(t, tc.conclusion, tc.failed, tc.cancelled)
		})
	}
}

func assertWindowRegroupsMarkedRun(t *testing.T, conclusion string, failed, cancelled []string) {
	t.Helper()
	r, ci := seedWindowChecksOrder(t, "")
	const verification = "Dispatch verification"
	state := cistore.State{Owner: "acme", Repo: "widgets", Number: "7", SHA: "head-7", Generation: 2,
		Checks: map[string]cistore.Check{
			"ci-ok":      {Name: "ci-ok", CheckRunID: 1, Status: "completed", Conclusion: "success"},
			"lint":       {Name: "lint", CheckRunID: 3, Status: "completed", Conclusion: "failure"},
			verification: {Name: verification, AppID: "5341305", CheckRunID: 2, Status: "completed", Conclusion: conclusion, Verification: true},
		}}
	ci.set(state, true, nil)
	apps := []string{"5341305"}
	for _, row := range []struct {
		apps              []string
		failed, cancelled []string
	}{
		{apps: apps, failed: []string{"lint"}},
		{failed: failed, cancelled: cancelled},
		{apps: apps, failed: []string{"lint"}},
	} {
		r.WithVerificationApps(row.apps)
		runWindowChecksRead(t, r)
		got := windowStoredChecks(t, r)
		if !got.found || got.unread || got.view.Generation != state.Generation || got.view.Snapshot != state.Hash() {
			t.Fatalf("App list %v: expected the original settlement identity, got %+v", row.apps, got)
		}
		if !slices.Equal(got.view.Failed.Checks, row.failed) {
			t.Fatalf("App list %v: failed group = %v, want %v at the same generation", row.apps, got.view.Failed.Checks, row.failed)
		}
		if !slices.Equal(got.view.Cancelled.Checks, row.cancelled) {
			t.Fatalf("App list %v: cancelled group = %v, want %v at the same generation", row.apps, got.view.Cancelled.Checks, row.cancelled)
		}
		if row.apps == nil {
			// A replay of the listener's earlier grouping must not undo Dispatch's direct read.
			changed, err := recordWindowObservation(t.Context(), r.pool, state.Owner+"/"+state.Repo, 7,
				state.SHA, cistore.SummaryOf(state, true), nil, false, nil)
			if err != nil || changed {
				t.Fatalf("replaying the original settlement changed the window view: changed=%t, error=%v", changed, err)
			}
		}
	}
}

// windowChecksConnection is a pool of one connection and its backend's pid. The read and this
// build's settlement each run on one, its COMMIT and deferred triggers included, so a lock wait
// read by that pid is theirs and no other session's.
func windowChecksConnection(t *testing.T, pool *store.Pool, tracer pgx.QueryTracer) (*store.Pool, uint32) {
	t.Helper()
	one := storetest.Reopened(t, &store.Store{Pool: pool}, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		if tracer != nil {
			config.ConnConfig.Tracer = tracer
		}
	}).Pool
	var pid uint32
	if err := one.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	return one, pid
}

type windowChecksSettlement struct {
	t            *testing.T
	pool         *store.Pool
	writer       windowChecksWriter
	answer       windowChecksAnswer
	ctx          context.Context
	cancel       context.CancelFunc
	pid          uint32
	tx           pgx.Tx
	running      bool
	reached      chan struct{}
	askErr       error
	release      chan bool
	done         chan struct{}
	err          error
	writeReached chan struct{}
	resumeWrite  func()
}

func newWindowChecksSettlement(t *testing.T, pool *store.Pool, w windowChecksWriter, a windowChecksAnswer, delayWrite bool) *windowChecksSettlement {
	ctx, cancel := context.WithCancel(testwait.Context(t))
	s := &windowChecksSettlement{t: t, pool: pool, writer: w, answer: a, ctx: ctx, cancel: cancel,
		reached: make(chan struct{}), release: make(chan bool, 1), done: make(chan struct{})}
	if w.preceding {
		return s
	}
	var tracer pgx.QueryTracer
	if delayWrite {
		s.writeReached = make(chan struct{})
		resume := make(chan struct{})
		s.resumeWrite = sync.OnceFunc(func() { close(resume) })
		// BEGIN can precede capture without holding a row lock if the first INSERT is not sent.
		gate := storetest.NewStatementGate()
		gate.Arm(func(data pgx.TraceQueryStartData) bool {
			return strings.Contains(data.SQL, "insert into pull_request_window_checks")
		}, func(ctx context.Context, _ *pgx.Conn) {
			close(s.writeReached)
			select {
			case <-resume:
			case <-ctx.Done():
			}
		})
		tracer = gate
	}
	s.pool, s.pid = windowChecksConnection(t, pool, tracer)
	return s
}

func (s *windowChecksSettlement) begin() {
	s.t.Helper()
	if !s.writer.preceding {
		s.observe()
		return
	}
	tx, err := s.pool.Begin(s.ctx)
	if err != nil {
		s.t.Fatal(err)
	}
	s.tx, s.pid = tx, tx.Conn().PgConn().PID()
}

func (s *windowChecksSettlement) observe() {
	s.running = true
	go func() {
		defer close(s.done)
		if !s.writer.preceding {
			_, s.err = recordWindowObservation(s.ctx, s.pool, "acme/widgets", 7, "head-7", s.answer.view, nil, false, s.hold)
			return
		}
		defer rollbackOnItsOwnContext(s.ctx, s.tx)
		if s.err = precedingChecksObservationWrite(s.ctx, s.tx, 7, "head-7", s.answer.view); s.err != nil {
			return
		}
		if s.err = s.hold(s.tx); s.err != nil {
			return
		}
		s.err = s.tx.Commit(s.ctx)
	}()
}

func (s *windowChecksSettlement) hold(tx pgx.Tx) error {
	if s.writer.ask {
		var asked bool
		asked, s.askErr = askWindowApprovalCheckRead(s.ctx, tx, "acme/widgets", 7, "head-7", "ci-ok",
			cistore.CheckRunRef{ID: 1, Name: "ci-ok", Conclusion: "success"})
		if s.askErr == nil && !asked {
			s.askErr = errors.New("the ask of an approval check read asked nothing, so it locked no facts row")
		}
	}
	close(s.reached)
	if s.askErr != nil {
		return s.askErr
	}
	select {
	case commit := <-s.release:
		if commit {
			return nil
		}
	case <-s.ctx.Done():
	}
	// A cancelled context fails recordWindowObservation's savepoint rollback, so it rolls back
	// the whole observation rather than commit it without its callback.
	s.cancel()
	return s.ctx.Err()
}

func (s *windowChecksSettlement) held() {
	s.t.Helper()
	if !windowChecksFirst(s.t, "the settlement to hold its write", s.reached, s.done) {
		s.t.Fatalf("the settlement ended before it held its write: %v", s.err)
	}
	if s.askErr != nil {
		s.t.Fatalf("the settlement's ask: %v", s.askErr)
	}
}

func (s *windowChecksSettlement) endAsync(rollback bool) {
	s.release <- !rollback
}

func (s *windowChecksSettlement) ended(rollback bool) {
	s.t.Helper()
	testwait.Receive(s.t, "the settlement's end", s.done)
	if s.err != nil && (!rollback || !errors.Is(s.err, context.Canceled)) {
		s.t.Fatalf("the settlement: %v", s.err)
	}
}

func (s *windowChecksSettlement) close() {
	s.cancel()
	if s.running {
		testwait.Receive(s.t, "the settlement to end once cancelled", s.done)
	} else if s.tx != nil {
		rollbackOnItsOwnContext(s.ctx, s.tx)
	}
}

func windowChecksFirst(t *testing.T, what string, want, ended <-chan struct{}) bool {
	t.Helper()
	return testwait.Until(t, what, func() (string, bool) {
		select {
		case <-want:
			return "reached", true
		default:
		}
		select {
		case <-ended:
			return "ended first", true
		default:
		}
		return "neither yet", false
	}) == "reached"
}

type windowChecksWait struct {
	Statement string
	Blockers  []int32
	Waiting   bool
	Finished  bool
	Reached   bool
}

func waitForWindowChecksBackend(t *testing.T, pool *store.Pool, pid, blocker uint32, done, reached <-chan struct{}) windowChecksWait {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("backend %d to wait on backend %d, or its call to end", pid, blocker), func() (windowChecksWait, bool) {
		var state windowChecksWait
		select {
		case <-done:
			state.Finished = true
			return state, true
		case <-reached:
			state.Reached = true
			return state, true
		default:
		}
		err := pool.QueryRow(context.Background(), `
			select query, `+lockwaittest.Waiting+`, pg_blocking_pids(pid)
			from pg_stat_activity where datname = current_database() and pid = $1`, pid).
			Scan(&state.Statement, &state.Waiting, &state.Blockers)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal(err)
		}
		if !state.Waiting || !slices.Contains(state.Blockers, int32(blocker)) {
			return state, false
		}
		// A select copies pg_stat_activity's query from the backends' status when it first reads
		// it, and reads pg_locks later, so one select can see the wait beside the statement before
		// the one that waits. The backend stays blocked until its blocker ends, so a second select
		// names the waiting statement.
		if err := pool.QueryRow(context.Background(), `select query from pg_stat_activity where pid = $1`, pid).Scan(&state.Statement); err != nil {
			t.Fatal(err)
		}
		return state, true
	})
}

// Pause after the reason write so the clearing trigger must wait for a reason invisible to its
// first snapshot, rather than encounter a reason that was already committed.
func parkWindowChecksReason(t *testing.T, pool *store.Pool) (unpark func(), pid uint32) {
	t.Helper()
	conn, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Release)
	if _, err := conn.Exec(t.Context(), `select pg_advisory_lock(9102)`); err != nil {
		t.Fatal(err)
	}
	unpark = sync.OnceFunc(func() {
		if _, err := conn.Exec(context.Background(), `select pg_advisory_unlock(9102)`); err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(unpark)
	for _, statement := range []string{
		`create function park_window_checks_reason() returns trigger language plpgsql as $$
		begin
			perform pg_advisory_xact_lock(9102);
			return null;
		end;
		$$`,
		`create trigger park_window_checks_reason after update of unread_causes on pull_request_window_facts
			for each row when (new.unread_causes ? 'checks@head-7' and not coalesce(old.unread_causes ? 'checks@head-7', false))
			execute function park_window_checks_reason()`,
	} {
		if _, err := pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	return unpark, conn.Conn().PgConn().PID()
}

func testWindowChecksOrder(t *testing.T, w windowChecksWriter, a windowChecksAnswer, o windowChecksOrder) {
	r, ci := seedWindowChecksOrder(t, a.before)
	readerPool, readPID := windowChecksConnection(t, r.pool, nil)
	reader := &WindowReconcile{pool: readerPool, ci: ci, clock: r.clock}
	delayWrite := !w.preceding && o.end == windowAfterRead &&
		(o.begin == windowBeforeCapture || o.begin == windowDuringCIRead) && (a.before != "" || w.ask)
	s := newWindowChecksSettlement(t, r.pool, w, a, delayWrite)
	var unpark func()
	var parkPID uint32
	if o.begin == windowWhileReadHolds || o.end == windowWhileReadHolds {
		unpark, parkPID = parkWindowChecksReason(t, r.pool)
	}
	ctx, cancel := context.WithCancel(testwait.Context(t))
	inCI, leaveCI, readDone := make(chan struct{}), make(chan struct{}), make(chan struct{})
	leave := sync.OnceFunc(func() { close(leaveCI) })
	var readErr error
	reading := false
	defer func() {
		if unpark != nil {
			unpark()
		}
		leave()
		cancel()
		s.close()
		if reading {
			testwait.Receive(t, "the failed read to end once its locks were let go", readDone)
		}
	}()
	step := func(moment windowMoment) {
		if o.begin == moment {
			s.begin()
			switch {
			case delayWrite:
				if !windowChecksFirst(t, "the settlement's transaction to reach its first write", s.writeReached, s.done) {
					t.Fatalf("the settlement ended before its first write: %v", s.err)
				}
			case !w.preceding:
				s.held()
			}
		}
		if w.preceding && o.writeAt(a, w.ask) == moment {
			s.observe()
			s.held()
		}
		if delayWrite && moment == windowAfterRead {
			s.resumeWrite()
			s.held()
		}
		if o.end == moment {
			s.endAsync(o.rollback)
			s.ended(o.rollback)
		}
	}
	version := windowStoredChecks(t, r).version
	step(windowBeforeCapture)
	ci.during = func() {
		close(inCI)
		select {
		case <-leaveCI:
		case <-ctx.Done():
		}
	}
	reading = true
	go func() {
		defer close(readDone)
		readErr = reader.readChecks(ctx, windowRepo{"acme/widgets", "acme", "widgets"}, 7, "head-7", &windowPassCost{})
	}()
	if !windowChecksFirst(t, "the read to ask CI once it took the row's version", inCI, readDone) {
		t.Fatalf("the read ended before it asked CI: %v", readErr)
	}
	step(windowDuringCIRead)
	if !a.writes && o.end == windowDuringCIRead {
		after := windowStoredChecks(t, r).version
		if version == nil || after == nil || *version != *after {
			t.Errorf("an unchanged observation changed the version from %v to %v", windowValue(version), windowValue(after))
		}
	}
	leave()
	switch {
	case o.end == windowOnceReadWaits:
		statement := windowChecksVersionLock
		if a.before == "" {
			statement = windowFactsLock
		}
		if wait := waitForWindowChecksBackend(t, r.pool, readPID, s.pid, readDone, nil); wait.Finished {
			t.Errorf("the read ended without waiting on the settlement: %v", readErr)
		} else if wait.Statement != statement {
			t.Errorf("the read waited on the settlement in %q, want %q", wait.Statement, statement)
		}
		s.endAsync(o.rollback)
		s.ended(o.rollback)
	case o.end == windowWhileReadHolds || o.begin == windowWhileReadHolds:
		wait := waitForWindowChecksBackend(t, r.pool, readPID, parkPID, readDone, nil)
		if wait.Finished {
			t.Fatalf("the read ended without holding its reason uncommitted: %v", readErr)
		}
		if !strings.Contains(wait.Statement, "update pull_request_window_facts set unread_causes") {
			t.Fatalf("the read waited on the test's trigger in %q, want its reason write", wait.Statement)
		}
		if o.end == windowWhileReadHolds {
			s.endAsync(false)
			// A clearing trigger that does not lock the facts row first commits at once, blind to
			// the uncommitted reason. Either way the read is then let go, and the stored key decides.
			waitForWindowChecksBackend(t, r.pool, s.pid, readPID, s.done, nil)
		} else {
			s.begin()
			if w.preceding {
				s.observe()
			}
			if wait := waitForWindowChecksBackend(t, r.pool, s.pid, readPID, s.done, s.reached); wait.Finished || wait.Reached ||
				!strings.Contains(wait.Statement, "pull_request_window_checks") {
				t.Errorf("the settlement %+v, want it waiting on the checks row the read holds", wait)
			}
		}
		unpark()
	}
	testwait.Receive(t, "the failed read's commit", readDone)
	if readErr != nil {
		t.Fatalf("the failed read: %v", readErr)
	}
	switch {
	case o.begin == windowWhileReadHolds:
		s.held()
		s.endAsync(false)
		s.ended(false)
	case o.end == windowWhileReadHolds:
		s.ended(false)
	default:
		step(windowAfterRead)
	}
	unread := o.leavesUnread(a)
	cause := ""
	if unread {
		cause = failedWindowChecksRead
	}
	assertWindowChecksState(t, r, a.before != "" || !o.rollback, unread, cause, a.before == "read" && a.writes && !o.rollback)
}

type windowChecksStored struct {
	found   bool
	unread  bool
	version *int64
	view    cistore.Summary
}

func windowStoredChecks(t *testing.T, r *WindowReconcile) windowChecksStored {
	t.Helper()
	var row windowChecksStored
	var raw []byte
	err := r.pool.QueryRow(t.Context(), `select unread, version, settlement from pull_request_window_checks
		where repo = 'acme/widgets' and number = 7 and head_sha = 'head-7'`).Scan(&row.unread, &row.version, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return row
	}
	if err != nil {
		t.Fatal(err)
	}
	row.found = true
	if err := json.Unmarshal(raw, &row.view); err != nil {
		t.Fatal(err)
	}
	return row
}

func assertWindowChecksState(t *testing.T, r *WindowReconcile, present, unread bool, cause string, changed bool) {
	t.Helper()
	row := windowStoredChecks(t, r)
	stored := storedUnreadCause(t, r, 7, "checks@head-7")
	if row.found != present || row.found && row.unread != unread {
		t.Errorf("checks row there %t, unread %t; want there %t, unread %t", row.found, row.unread, present, unread)
	}
	if cause == "" && stored != nil || cause != "" && (stored == nil || *stored != cause) {
		t.Errorf("stored checks reason %v; want %q, and no key for none", windowValue(stored), cause)
	}
	if row.found {
		runs := []cistore.CheckRunRef{{Name: "CodeQL", ID: 2, Conclusion: "success"}, {Name: "ci-ok", ID: 1, Conclusion: "success"}}
		generation := uint64(1)
		if changed {
			runs = append(runs, cistore.CheckRunRef{Name: "lint", ID: 3, Conclusion: "success"})
			generation = 2
		}
		if !slices.Equal(row.view.CheckRuns, runs) || row.view.Generation != generation || len(row.view.Failed.Checks) != 0 {
			t.Errorf("stored checks view %+v; want generation %d with runs %+v and nothing failed", row.view, generation, runs)
		}
	}
	facts := windowOpenFactsOf(t, r, 7)
	if slices.Contains(facts.Unread, mergewindow.UnreadChecks) != unread || facts.UnreadCauses[mergewindow.UnreadChecks] != cause {
		t.Errorf("rendered facts %+v; want checks unread %t with reason %q", facts, unread, cause)
	}
	ready := windowReadinessOf(t, r, 7)
	if unread {
		if ready.Ready || ready.Unread != "the checks of #7 at head-7" || ready.Cause != cause {
			t.Errorf("readiness %+v; want the checks of #7 at head-7 unread with reason %q", ready, cause)
		}
	} else if !ready.Ready || ready.Unread != "" || ready.Cause != "" {
		t.Errorf("readiness %+v; want ready with nothing unread", ready)
	}
}

func testWindowChecksVersions(t *testing.T) {
	for _, answered := range []bool{false, true} {
		name := "a failed CI record read takes an old checks row's null version as unchanged"
		if answered {
			name = "a failed CI record read that took an old row's null version yields to an earlier build's answer during it"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, ci := seedWindowChecksOrder(t, "read")
			for _, statement := range []string{
				`alter table pull_request_window_checks disable trigger user`,
				`update pull_request_window_checks set version = null where repo = 'acme/widgets' and number = 7 and head_sha = 'head-7'`,
				`alter table pull_request_window_checks enable trigger user`,
			} {
				if _, err := r.pool.Exec(t.Context(), statement); err != nil {
					t.Fatal(err)
				}
			}
			if row := windowStoredChecks(t, r); row.version != nil {
				t.Fatalf("the old row's version = %d, want null", *row.version)
			}
			if answered {
				ci.during = func() { precedingChecksCommit(t, r, precedingChecksRewriteIn) }
			}
			runWindowChecksRead(t, r)
			cause := failedWindowChecksRead
			if answered {
				cause = ""
			}
			assertWindowChecksState(t, r, true, !answered, cause, answered)
			if row := windowStoredChecks(t, r); row.version == nil {
				t.Error("the write of the old row left its version null")
			}
		})
	}
	for _, again := range []bool{false, true} {
		name := "a checks row deleted during a failed CI record read takes neither its mark nor its reason"
		if again {
			name = "a checks row deleted and inserted again during a failed CI record read takes a new version"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, ci := seedWindowChecksOrder(t, "read")
			before := windowStoredChecks(t, r)
			ci.during = func() {
				precedingChecksCommit(t, r, func(ctx context.Context, tx pgx.Tx, number int, head string) error {
					if _, err := tx.Exec(ctx, `delete from pull_request_window_checks
						where repo = 'acme/widgets' and number = $1 and head_sha = $2`, number, head); err != nil || !again {
						return err
					}
					return precedingChecksAnswerWrite(ctx, tx, number, head)
				})
			}
			runWindowChecksRead(t, r)
			assertWindowChecksState(t, r, again, !again, "", false)
			if after := windowStoredChecks(t, r); again && (before.version == nil || after.version == nil || *before.version == *after.version) {
				t.Errorf("versions before and after the insert again %v, %v; want two versions, not one", windowValue(before.version), windowValue(after.version))
			}
		})
	}
	t.Run("a same-view SQL update is a write unlike an unchanged observation", func(t *testing.T) {
		t.Parallel()
		r, ci := seedWindowChecksOrder(t, "read")
		before := windowStoredChecks(t, r).version
		ci.during = func() {
			if _, err := r.pool.Exec(t.Context(), `update pull_request_window_checks
				set settlement = settlement, unread = false, updated_at = updated_at
				where repo = 'acme/widgets' and number = 7 and head_sha = 'head-7'`); err != nil {
				t.Fatal(err)
			}
		}
		runWindowChecksRead(t, r)
		assertWindowChecksState(t, r, true, false, "", false)
		after := windowStoredChecks(t, r).version
		if before == nil || after == nil || *before == *after {
			t.Errorf("same-view UPDATE versions before %v, after %v; want distinct non-null tokens", windowValue(before), windowValue(after))
		}
	})
}

func precedingChecksCommit(t *testing.T, r *WindowReconcile, write func(context.Context, pgx.Tx, int, string) error) {
	t.Helper()
	ctx := t.Context()
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if err := write(ctx, tx, 7, "head-7"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func runWindowChecksRead(t *testing.T, r *WindowReconcile) {
	t.Helper()
	if err := r.readChecks(t.Context(), windowRepo{"acme/widgets", "acme", "widgets"}, 7, "head-7", &windowPassCost{}); err != nil {
		t.Fatalf("the failed CI record read: %v", err)
	}
}
