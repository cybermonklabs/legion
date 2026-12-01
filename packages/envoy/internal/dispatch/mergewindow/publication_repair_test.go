package mergewindow_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The old per-head journal must not suppress F's failure after an accepted replacement G
// whose response or journal write was lost. Read GitHub's latest run, not just that journal.
func TestAnUnrecordedReplacementCannotHideStaleSuccess(t *testing.T) {
	for _, lost := range []string{"response", "journal"} {
		t.Run(lost, func(t *testing.T) {
			x := newPair(t)
			h := x.h
			h.Approve(2, x.q)
			h.Pass()
			first := requireLatestPublication(t, h, x.p, "failure", "Held by #2")
			if lost == "response" {
				h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: x.p, Conclusion: "success", LoseResponse: true})
			} else {
				publicationSQL(t, h, `create function refuse_success_journal() returns trigger language plpgsql as $$
					begin if new.head_sha = '`+x.p+`' and new.conclusion = 'success' then
						raise exception 'injected lost publication save'; end if; return new; end $$;
					create trigger refuse_success_journal before insert or update on merge_window_verdicts
					for each row execute function refuse_success_journal()`)
			}
			h.Settle(2, x.q, "ci-ok")
			h.Pass()
			unrecorded := requireLatestPublication(t, h, x.p, "success", freeTitle(1))
			if unrecorded.ID <= first.ID {
				t.Fatal("the replacement was not accepted by GitHub")
			}
			if lost == "journal" {
				publicationSQL(t, h, `drop trigger refuse_success_journal on merge_window_verdicts; drop function refuse_success_journal()`)
			}
			h.Evaluator = replica(h.Evaluator)
			h.Settle(2, x.q)
			h.Pass()
			repaired := requireLatestPublication(t, h, x.p, "failure", "Held by #2")
			if repaired.ID <= unrecorded.ID {
				t.Fatalf("F reused run %d after the unrecorded success %d", repaired.ID, unrecorded.ID)
			}
			requirePublicationAttempts(t, h, h.GitHub.Attempts())
			before := h.GitHub.Attempts()
			h.Pass()
			if got := h.GitHub.Attempts(); got != before {
				t.Fatalf("confirmed unchanged F made another write: %d -> %d", before, got)
			}
		})
	}
}

func TestALocallyRefusedReplacementKeepsTheConfirmedRun(t *testing.T) {
	x := newPair(t)
	h := x.h
	limits := ratelimit.New(h.Store.Pool)
	h.Evaluator.GitHub = h.GitHubClient(githubapp.WithLimits(limits))
	h.Approve(2, x.q)
	h.Pass()
	first := requireLatestPublication(t, h, x.p, "failure", "Held by #2")
	before := h.GitHub.Attempts()
	if err := limits.Record(t.Context(), githubapp.InstallationScope(1), time.Hour); err != nil {
		t.Fatal(err)
	}
	h.Settle(2, x.q, "ci-ok")
	h.Pass()
	if got := h.GitHub.Attempts(); got != before {
		t.Fatalf("locally held replacement reached GitHub: %d -> %d", before, got)
	}
	requirePublicationAttempts(t, h, before)
	publicationSQL(t, h, `delete from github_rate_limits`)
	h.Settle(2, x.q)
	h.Pass()
	latest := requireLatestPublication(t, h, x.p, "failure", "Held by #2")
	if latest.ID != first.ID || h.GitHub.Attempts() != before {
		t.Fatalf("return to confirmed F replaced a run that was never superseded: first=%+v latest=%+v attempts=%d", first, latest, h.GitHub.Attempts())
	}
}

// Terminate only the test database's current merge-window lock session while its callback is
// held at HTTP. The callback's context stays live; a successor can enter the released gate.
func TestALostPublicationLeaseCannotOverwriteItsSuccessor(t *testing.T) {
	for _, schedule := range []struct{ accepted, lost bool }{{true, false}, {false, false}, {false, true}} {
		t.Run(fmt.Sprintf("accepted before successor %t response lost %t", schedule.accepted, schedule.lost), func(t *testing.T) {
			x := newPair(t)
			h := x.h
			h.Approve(2, x.q)
			old := h.Evaluator
			old.GitHub = h.GitHubClient(githubapp.WithRequestDeadline(githubapptest.RequestDeadlineAtTheGiveUp(t)))
			arrived, release := make(chan bool, 1), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			fault := mergewindowtest.CheckCreateFault{Head: x.p, Conclusion: "failure", LoseResponse: schedule.lost}
			block := func() { arrived <- true; <-release }
			if schedule.accepted {
				fault.After = block
			} else {
				fault.Before = block
			}
			h.GitHub.FaultNextCheckCreate(fault)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan struct{})
			go func() {
				defer close(done)
				old.Pass(ctx)
				select {
				case arrived <- false:
				default:
				}
			}()
			if !testwait.Receive(t, "the old pass's check create at GitHub", arrived) {
				t.Fatalf("old pass returned before the required check-create seam: %v", ctx.Err())
			}
			var terminated bool
			err := h.Store.Pool.QueryRow(t.Context(), `select pg_terminate_backend(pid) from pg_locks
				where locktype='advisory' and database=(select oid from pg_database where datname=current_database())
				and classid=$1::oid and objid=hashtext('merge-window')::oid and objsubid=2 and granted`, int64(0x4c4f4f50)).Scan(&terminated)
			if err != nil || !terminated {
				t.Fatalf("terminate the exact held merge-window session: terminated=%t error=%v", terminated, err)
			}
			// Waiting on the lock itself establishes that termination released it, without polling.
			publicationSQL(t, h, `select pg_advisory_lock(1280266064,hashtext('merge-window')); select pg_advisory_unlock(1280266064,hashtext('merge-window'))`)
			if ctx.Err() != nil {
				t.Fatalf("the caller cancelled the old pass instead of losing its lease: %v", ctx.Err())
			}
			h.Evaluator = replica(old)
			h.Evaluator.GitHub = h.GitHubClient()
			h.Settle(2, x.q, "ci-ok")
			h.Pass()
			successor := requireLatestPublication(t, h, x.p, "success", freeTitle(1))
			unblock()
			testwait.Receive(t, "the old pass after its lease was lost", done)
			conclusion, title, id, ok := published(t, h, x.p)
			if !ok || conclusion != "success" || title != freeTitle(1) || id != successor.ID {
				t.Errorf("old pass overwrote successor journal: got %s %q run %d (%t), successor=%+v", conclusion, title, id, ok, successor)
			}
			// A request already sent cannot be un-sent. If it lands late, the next unchanged G
			// pass must repair GitHub, not trust G's completed fingerprint indefinitely.
			h.Clock.Advance(mergewindow.PassInterval)
			h.Pass()
			requireLatestPublication(t, h, x.p, "success", freeTitle(1))
			h.Settle(2, x.q)
			h.Pass()
			requireLatestPublication(t, h, x.p, "failure", "Held by #2")
			requirePublicationAttempts(t, h, h.GitHub.Attempts())
		})
	}
}

func TestAConfirmedUnchangedPublicationMakesNoGitHubRead(t *testing.T) {
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Evaluator.Load = groupLoad(1)
	h.Pass()
	requireLatestPublication(t, h, fmt.Sprintf("%040x", 1), "success", mergeGroupTitle)
	before := h.GitHub.Attempts()
	h.Clock.Advance(mergewindow.PassInterval)
	h.Pass()
	if got := h.GitHub.PublicationReads(); got != 0 {
		t.Fatalf("a confirmed unchanged head made %d publication reads", got)
	}
	if got := h.GitHub.Attempts(); got != before {
		t.Fatalf("a confirmed unchanged head wrote again: %d -> %d", before, got)
	}
}

func requireLatestPublication(t *testing.T, h *mergewindowtest.Harness, head, conclusion, title string) mergewindowtest.PostedCheckRun {
	t.Helper()
	latest, ok := h.GitHub.LatestCheckRun(head)
	if !ok || latest.Conclusion != conclusion || latest.Title != title {
		t.Fatalf("GitHub's actual latest run at %s = %+v (present %t), want %s %q", head, latest, ok, conclusion, title)
	}
	return latest
}

func requirePublicationAttempts(t *testing.T, h *mergewindowtest.Harness, want int) {
	t.Helper()
	var count int
	if err := h.Store.Pool.QueryRow(t.Context(), `select count(*) from merge_window_post_attempts`).Scan(&count); err != nil || count != want {
		t.Fatalf("charged publication attempts=%d, want %d: %v", count, want, err)
	}
}

func publicationSQL(t *testing.T, h *mergewindowtest.Harness, sql string) {
	t.Helper()
	if _, err := h.Store.Pool.Exec(t.Context(), sql); err != nil {
		t.Fatal(err)
	}
}
