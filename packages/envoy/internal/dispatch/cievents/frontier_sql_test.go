package cievents

import (
	"cmp"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The negative controls replace only the relation that dueNeeds reads, not its SQL.
// In the product test, replace this adapter with the indexed refresh and frontier read;
// keep the production view as the reference on the same facts, cutoff, and clock.
const frontierSQLRedEnv = "D7_FRONTIER_SQL_RED"

func frontierSQLRed(name string) bool {
	mode := os.Getenv(frontierSQLRedEnv)
	return mode == "all" || mode == name
}

func frontierSQLCached(t *testing.T, w *world) *RepairStep {
	t.Helper()
	cfg := w.pool.Config()
	cfg.ConnConfig.RuntimeParams["search_path"] = "frontier_sql_control, public"
	raw, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	pool := store.NewPool(raw)
	t.Cleanup(pool.Close)
	return &RepairStep{Pool: pool, Waits: DefaultWaits}
}

func frontierSQLSeedCache(w *world) {
	w.t.Helper()
	w.exec(`create schema frontier_sql_control`)
	w.exec(`create table frontier_sql_control.ci_repair_needs as table public.ci_repair_needs`)
}

func frontierSQLRefreshCache(w *world) {
	w.t.Helper()
	w.exec(`truncate frontier_sql_control.ci_repair_needs`)
	w.exec(`insert into frontier_sql_control.ci_repair_needs select * from public.ci_repair_needs`)
}

func frontierSQLDue(t *testing.T, step *RepairStep, cutoff, now time.Time) []owed {
	t.Helper()
	got, err := step.dueNeeds(t.Context(), cutoff, now)
	if err != nil {
		t.Fatalf("read due reasons: %v", err)
	}
	// Compare all the reason rows before choose, without treating SQL tie order as a contract.
	for i := range got {
		got[i].due = got[i].due.UTC()
		got[i].origin = got[i].origin.UTC()
	}
	slices.SortFunc(got, func(a, b owed) int {
		return cmp.Or(cmp.Compare(a.object.Repo, b.object.Repo), cmp.Compare(a.object.HeadSHA, b.object.HeadSHA),
			cmp.Compare(a.String(), b.String()), a.origin.Compare(b.origin), a.due.Compare(b.due),
			cmp.Compare(a.suiteID, b.suiteID), cmp.Compare(a.requests, b.requests))
	})
	return got
}

type frontierSQLReason struct {
	name        string
	origin, due time.Time
	neverRead   bool
}

func frontierSQLAt(name string, origin, due int, neverRead bool) frontierSQLReason {
	return frontierSQLReason{name, mins(origin), mins(due), neverRead}
}

func frontierSQLAssertReason(t *testing.T, label, name string, rows []owed, want *frontierSQLReason) {
	t.Helper()
	var got []frontierSQLReason
	for _, n := range rows {
		if n.String() == name {
			got = append(got, frontierSQLReason{name, n.origin, n.due, n.neverRead})
		}
	}
	if want == nil && len(got) == 0 || want != nil && len(got) == 1 && got[0] == *want {
		return
	}
	t.Errorf("%s: %s = %+v, want %+v", label, name, got, want)
}

func frontierSQLCompare(t *testing.T, label string, reference, candidate []owed) {
	t.Helper()
	if !slices.Equal(reference, candidate) {
		t.Errorf("%s: frontier differs from view: got %+v, want %+v", label, candidate, reference)
	}
}

func frontierSQLFormer(w *world, sha string) {
	w.t.Helper()
	w.openHead(testRepo, 1, headSHA(99))
	w.formerHead(testRepo, 1, sha)
}

func TestFrontierSQLRefreshUsesCurrentFacts(t *testing.T) {
	for _, tc := range []struct {
		name   string
		label  string
		before func(*world, string)
		after  func(*world, string)
		want   *frontierSQLReason
	}{
		{"unrefreshed", "newly due proof", func(*world, string) {},
			func(w *world, sha string) { w.doneSuite(201, sha, 1, 1, mins(20)) },
			new(frontierSQLAt("check_run 101 need 1", 20, 22, true))},
		{"resolved", "resolved proof is not due", func(w *world, sha string) { w.doneSuite(201, sha, 1, 1, mins(20)) },
			func(w *world, _ string) {
				w.exec(`update ci_check_runs set status = 'completed', conclusion = 'success' where check_run_id = 101`)
			}, nil},
		{"origin", "moved proof resets the wait", func(w *world, sha string) {
			w.doneSuite(201, sha, 1, 1, mins(20))
			w.readRun(101, mins(25), 502)
		}, func(w *world, _ string) {
			w.exec(`update ci_check_suites set last_delivery_at = $1, last_message_at = $1 where check_suite_id = 201`, mins(30))
		}, new(frontierSQLAt("check_run 101 need 1", 30, 32, true))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			sha := headSHA(1)
			frontierSQLFormer(w, sha)
			w.openRun(101, 201, sha, otherApp, mins(0))
			w.statusMarker(sha, "unchanged", mins(0))
			tc.before(w, sha)
			frontierSQLSeedCache(w)
			tc.after(w, sha)
			if !frontierSQLRed(tc.name) {
				frontierSQLRefreshCache(w)
			}
			at := mins(40)
			reference := frontierSQLDue(t, w.step(), at, at)
			candidate := frontierSQLDue(t, frontierSQLCached(t, w), at, at)
			adjacent := frontierSQLAt("status 0 unchanged need 5", 0, 0, true)
			frontierSQLAssertReason(t, "view literal", adjacent.name, reference, &adjacent)
			frontierSQLAssertReason(t, "frontier adjacent reason", adjacent.name, candidate, &adjacent)
			frontierSQLAssertReason(t, "view literal", "check_run 101 need 1", reference, tc.want)
			frontierSQLAssertReason(t, tc.label, "check_run 101 need 1", candidate, tc.want)
			frontierSQLCompare(t, tc.label, reference, candidate)
		})
	}
}

func TestFrontierSQLWaitBoundaries(t *testing.T) {
	w := newWorld(t)
	former, quiet := headSHA(1), headSHA(2)
	frontierSQLFormer(w, former)
	w.openHead(testRepo, 2, quiet)
	w.openHead(testRepo, 3, headSHA(3))
	w.openRun(111, 211, headSHA(3), otherApp, mins(0))
	w.openRun(101, 201, former, otherApp, mins(0))
	w.doneSuite(201, former, 1, 1, mins(3))
	w.doneRun(104, 204, former, otherApp, mins(1))
	w.exec(`update ci_check_runs set unresolved = true, unresolved_at = $1 where check_run_id = 104`, mins(2))
	w.statusMarker(former, "marker", mins(2))
	w.job(106, 306, 1, former, "completed", mins(3))
	w.openRun(109, 209, quiet, otherApp, mins(0))
	w.doneRun(110, 210, quiet, otherApp, mins(20))
	for _, retry := range []struct {
		name string
		read int
	}{{"floor", 3}, {"elapsed", 80}, {"cap", 400}} {
		w.statusMarker(former, retry.name, mins(0))
		w.readStatus(former, retry.name, mins(retry.read), 502)
	}
	frontierSQLSeedCache(w)
	if frontierSQLRed("quiet") {
		w.exec(`update frontier_sql_control.ci_repair_needs set head_last_delivery_at = origin where need = 9`)
	}
	reference, candidate := w.step(), frontierSQLCached(t, w)
	for _, tc := range []struct {
		name              string
		w, g, gJob        int
		proof, job, floor int
		quietReady        int
		quietDue          int
	}{
		{"default", 10, 2, 2, 5, 5, 13, 30, 12},
		{"varied", 17, 7, 11, 10, 14, 20, 37, 24},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reference.Waits = Waits{time.Duration(tc.w) * time.Minute,
				time.Duration(tc.g) * time.Minute, time.Duration(tc.gJob) * time.Minute}
			candidate.Waits = reference.Waits
			if tc.name == "varied" && frontierSQLRed("waits") {
				candidate.Waits = DefaultWaits
			}
			for _, b := range []struct {
				label string
				ready int
				want  frontierSQLReason
			}{
				{"proof grace G", tc.proof, frontierSQLAt("check_run 101 need 1", 3, tc.proof, true)},
				{"need 4 immediate", 2, frontierSQLAt("check_run 104 need 4", 2, 2, true)},
				{"need 5 immediate", 2, frontierSQLAt("status 0 marker need 5", 2, 2, true)},
				{"job grace GJob", tc.job, frontierSQLAt("check_run 106 need 6", 3, tc.job, true)},
				{"retry floor W", tc.floor, frontierSQLAt("status 0 floor need 5", 0, tc.floor, false)},
				{"retry elapsed", 160, frontierSQLAt("status 0 elapsed need 5", 0, 160, false)},
				{"retry six-hour cap", 760, frontierSQLAt("status 0 cap need 5", 0, 760, false)},
				{"need 9 head last delivery", tc.quietReady, frontierSQLAt("check_run 109 need 9", 0, tc.quietDue, true)},
				{"need 9 object grace G plus W", tc.quietDue, frontierSQLAt("check_run 111 need 9", 0, tc.quietDue, true)},
			} {
				t.Run(b.label, func(t *testing.T) {
					for _, at := range []time.Time{mins(b.ready).Add(-time.Microsecond), mins(b.ready)} {
						var want *frontierSQLReason
						if at.Equal(mins(b.ready)) {
							want = &b.want
						}
						ref := frontierSQLDue(t, reference, at, at)
						got := frontierSQLDue(t, candidate, at, at)
						frontierSQLAssertReason(t, "view literal", b.want.name, ref, want)
						frontierSQLAssertReason(t, b.label, b.want.name, got, want)
						frontierSQLCompare(t, b.label, ref, got)
					}
				})
			}
		})
	}
}

func TestFrontierSQLKeepsGiveUpHistoryOutOfDue(t *testing.T) {
	for _, mode := range []string{"give-up-history", "give-up-due"} {
		t.Run(mode, func(t *testing.T) { frontierSQLGiveUp(t, mode) })
	}
}

func frontierSQLGiveUp(t *testing.T, mode string) {
	w := newWorld(t)
	sha := headSHA(1)
	w.openHead(testRepo, 1, sha)
	w.statusMarker(sha, "expired", mins(0))
	w.readStatus(sha, "expired", mins(1), 502)
	w.statusMarker(sha, "still-live", mins(0))
	frontierSQLSeedCache(w)
	reference, candidate := w.step(), frontierSQLCached(t, w)
	for _, now := range []time.Time{mins(1440).Add(-time.Microsecond), mins(1440)} {
		ref := frontierSQLDue(t, reference, mins(500), now)
		candidateNow := now
		if mode == "give-up-due" && frontierSQLRed(mode) {
			candidateNow = mins(500) // Wrong: expire against the intake cutoff, not the wall clock.
		}
		got := frontierSQLDue(t, candidate, mins(500), candidateNow)
		var want *frontierSQLReason
		if now.Before(mins(1440)) {
			want = new(frontierSQLAt("status 0 expired need 5", 0, 11, false))
		}
		frontierSQLAssertReason(t, "view literal", "status 0 expired need 5", ref, want)
		frontierSQLAssertReason(t, "give-up boundary uses clock, not cutoff", "status 0 expired need 5", got, want)
		frontierSQLCompare(t, "give-up boundary", ref, got)
	}
	if mode == "give-up-history" && frontierSQLRed(mode) {
		w.exec(`delete from frontier_sql_control.ci_repair_needs where gave_up_at <= $1`, mins(1440))
	}
	for _, step := range []*RepairStep{reference, candidate} {
		if err := step.noteGaveUp(t.Context(), mins(1440)); err != nil {
			t.Fatal(err)
		}
		key := giveUpKey{kind: "status", repo: testRepo, sha: sha, name: "expired"}
		if len(step.seen) != 1 || !step.seen[key] {
			t.Errorf("expired give-up retained: got %+v, want only %+v", step.seen, key)
		}
	}
}

func TestFrontierSQLReceiptShadowsOneReasonNotTheObject(t *testing.T) {
	for _, mode := range []string{"ignore-receipt", "over-shadow"} {
		t.Run(mode, func(t *testing.T) {
			w := newWorld(t)
			sha := headSHA(1)
			frontierSQLFormer(w, sha)
			w.openRun(101, 201, sha, otherApp, mins(0))
			w.doneSuite(201, sha, 1, 1, mins(20))
			w.exec(`update ci_check_runs set unresolved = true, unresolved_at = $1 where check_run_id = 101`, mins(30))
			w.statusMarker(sha, "unchanged", mins(0))
			frontierSQLSeedCache(w) // Receipt arrives after materialization, without changing the need facts.
			w.exec(`insert into ci_receipt_debts
				(repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq, received_at, claimed_through)
				values ($1, $2, $3, 'check_run', 101, '', 0, 'frontier-receipt', $4, 10, $5, 10)`,
				testRepo, testRepoID, sha, testEpoch, mins(25))
			if frontierSQLRed(mode) {
				w.exec(`create table frontier_sql_control.ci_receipt_debts as table public.ci_receipt_debts`)
				if mode == "ignore-receipt" {
					w.exec(`delete from frontier_sql_control.ci_receipt_debts`)
				} else {
					w.exec(`update frontier_sql_control.ci_receipt_debts set received_at = $1`, mins(35))
				}
			}
			at := mins(40)
			ref := frontierSQLDue(t, w.step(), at, at)
			got := frontierSQLDue(t, frontierSQLCached(t, w), at, at)
			want := frontierSQLAt("check_run 101 need 4", 30, 30, true)
			frontierSQLAssertReason(t, "view literal", "check_run 101 need 1", ref, nil)
			frontierSQLAssertReason(t, "view literal", want.name, ref, &want)
			frontierSQLAssertReason(t, "matching receipt shadows old reason", "check_run 101 need 1", got, nil)
			frontierSQLAssertReason(t, "newer alternate reason survives", want.name, got, &want)
			frontierSQLCompare(t, "live receipt arbitration", ref, got)
		})
	}
}
