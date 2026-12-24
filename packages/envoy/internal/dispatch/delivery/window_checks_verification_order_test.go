package delivery

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
)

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
	if !slices.Contains(windowAppRuns(view.Summary), want) || !slices.Equal(view.CheckRuns, second.CheckRuns) {
		t.Fatalf("pinned failure lost beside the newer App's run: %+v", view)
	}
	// A delayed view cannot restore the preceding conclusion even if its aggregate generation is higher.
	first.Generation = 10
	first.CheckRunsByApp = append(slices.Clone(second.CheckRuns), first.CheckRuns...)
	first.CheckRuns = second.CheckRuns
	view = reduceWindowChecks(&view, first)
	if !slices.Contains(windowAppRuns(view.Summary), want) {
		t.Fatalf("delayed success overwrote the pinned failure: %+v", view)
	}
	// For a single current run, a recreated record still cannot displace its older generation fence.
	recreated := report("o/R", "success", 200, 5341305, 0, after, 400)
	view = reduceWindowChecks(nil, failed)
	view = reduceWindowChecks(&view, recreated)
	if !slices.Contains(windowAppRuns(view.Summary), want) {
		t.Fatalf("a recreated record displaced the current result: %+v", view)
	}

	// A generation is local to one CI record. Another spelling of the repository can report
	// the same run failing at an independently lower generation.
	olderCasing := report("o/R", "success", 200, 5341305, 9, before, 100)
	newerCasing := report("o/r", "failure", 200, 5341305, 3, after, 300)
	view = reduceWindowChecks(nil, olderCasing)
	view = reduceWindowChecks(&view, newerCasing)
	if !slices.Contains(windowAppRuns(view.Summary), want) {
		t.Fatalf("another spelling's generation fenced a newer failure for the same primary run: %+v", view)
	}
	// The old GitHub observation cannot win merely because a writer received it later.
	delayed := report("o/R", "success", 200, 5341305, 10, before, 500)
	view = reduceWindowChecks(&view, delayed)
	recreated = report("o/r", "success", 200, 5341305, 0, after, 400)
	view = reduceWindowChecks(&view, recreated)
	if !slices.Contains(windowAppRuns(view.Summary), want) {
		t.Fatalf("a replay or a recreated record restored the pinned success: %+v", view)
	}
	// A later recorder stamp on an equal GitHub time cannot clear another record's failure.
	corrected := report("o/R", "success", 200, 5341305, 11, after, 600)
	view = reduceWindowChecks(&view, corrected)
	if !slices.Contains(windowAppRuns(view.Summary), want) {
		t.Fatalf("an equal-time replay cleared the pinned failure: %+v", view)
	}
	// A correction with a strictly later GitHub completion can clear it.
	corrected = report("o/R", "success", 200, 5341305, 12, "2026-11-22T00:06:01Z", 601)
	view = reduceWindowChecks(&view, corrected)
	if !slices.Contains(windowAppRuns(view.Summary), corrected.CheckRuns[0]) {
		t.Fatalf("a later GitHub completion was not applied: %+v", view)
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
				if !slices.Contains(windowAppRuns(view.Summary), ref) {
					t.Errorf("window after %s then %s: got %+v, want %s",
						pair[0].Repo, pair[1].Repo, windowAppRuns(view.Summary), tc.want)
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
			if !slices.Contains(windowAppRuns(view.Summary), want) {
				t.Errorf("window after %s then %s: got %+v, want the unmarked failure", pair[0].Repo, pair[1].Repo, windowAppRuns(view.Summary))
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
				if !slices.Contains(windowAppRuns(view.Summary), want) {
					t.Errorf("window after %s then %s, readMarks=%t: got %+v, want the unstamped failure",
						pair[0].Repo, pair[1].Repo, readMarks, windowAppRuns(view.Summary))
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
		if got := windowAppRuns(view.Summary); len(got) != 1 || got[0].Conclusion != "" {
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
			if got := windowPullRequestCheckRuns(view.Summary); len(got) != 1 || got[0].Conclusion != "" {
				t.Errorf("undated unmarked pass with readMarks=%t: got %+v, want no usable result", readMarks, got)
			}
			if _, ordinaryPassed, _, _ := windowCheckResults(view.Summary); !slices.Contains(ordinaryPassed, name) {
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
				if !slices.Contains(windowAppRuns(view.Summary), want) {
					t.Errorf("window after %s then %s: got %+v, want the dated failure", pair[0].Repo, pair[1].Repo, windowAppRuns(view.Summary))
				}
				if got := cistore.MergeStates(pair[:]...).Checks[name].Conclusion; got != "failure" {
					t.Errorf("store after %s then %s: got %q, want the dated failure", pair[0].Repo, pair[1].Repo, got)
				}
			}
		}
		t.Run("undated_"+word, func(t *testing.T) {
			undated := record("o", "R", word, "", 30)
			lone := reduceWindowChecks(nil, cistore.SummaryOf(undated, true))
			if got := windowAppRuns(lone.Summary); len(got) != 1 || got[0].Conclusion != "" {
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
			var held windowChecksView
			if err := json.Unmarshal(wire, &held); err != nil {
				t.Fatal(err)
			}
			view = reduceWindowChecks(&held, cistore.SummaryOf(st, true))
		}
		ref := cistore.CheckRunRef{Name: name, ID: 200, AppID: 5341305, Conclusion: want}
		if !slices.Contains(windowAppRuns(view.Summary), ref) || view.VerificationUpdates[200].Repo != wantRepo {
			t.Errorf("window got %+v with order %+v, want %q from %s", windowAppRuns(view.Summary), view.VerificationUpdates[200], want, wantRepo)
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
		if got := windowPullRequestCheckRuns(view.Summary); len(got) != 1 || got[0].Conclusion == "success" {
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
		if got := windowPullRequestCheckRuns(view.Summary); len(got) != 1 || got[0].Conclusion == "success" {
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
			if got := windowPullRequestCheckRuns(view.Summary); len(got) != 1 || got[0].Conclusion == "success" {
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
		if !slices.Contains(windowAppRuns(view.Summary), want) || view.VerificationUpdates[300].Repo != "o/R" {
			t.Fatalf("a recreated record's new run was hidden: %+v, order %+v; want %+v from o/R", windowAppRuns(view.Summary), view.VerificationUpdates[300], want)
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
