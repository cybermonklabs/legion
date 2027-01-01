package mergewindow_test

import (
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp/ratelimit/ratelimittest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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

// An acknowledged create logs GitHub's run even when its verdict cannot be saved locally.
// A refused create and an output patch log no new run.
func TestACreateLogsItsRunBeforeRecordingTheVerdict(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	t.Run("journal-failure", func(t *testing.T) {
		t.Parallel()
		x := newPair(t)
		h := x.h
		h.Approve(2, x.q)
		h.Pass()
		first := requireLatestPublication(t, h, x.p, "failure", "Held by #2")
		publicationSQL(t, h, `create function refuse_success_journal() returns trigger language plpgsql as $$
			begin if new.head_sha = '`+x.p+`' and new.conclusion = 'success' then
				raise exception 'injected lost publication save'; end if; return new; end $$;
			create trigger refuse_success_journal before insert or update on merge_window_verdicts
			for each row execute function refuse_success_journal()`)
		logged := logJSON(h.Evaluator)
		h.Settle(2, x.q, "ci-ok")
		h.Pass()
		unrecorded := requireLatestPublication(t, h, x.p, "success", freeTitle(1))
		if unrecorded.ID <= first.ID {
			t.Fatal("the replacement was not accepted by GitHub")
		}
		conclusion, title, id, ok := published(t, h, x.p)
		if !ok || conclusion != "failure" || title != "Held by #2" || id != first.ID {
			t.Fatalf("the refused verdict save changed the journal: got %s %q run %d (%t), want %+v", conclusion, title, id, ok, first)
		}
		requireLoggedErrorOnce(t, logged, "dispatch: merge window: record the posted check run", "injected lost publication save")
		requireCreatedLines(t, logged, createdLine(x.p, "conclusion changed", unrecorded.ID))
		if got := strings.Count(logged.Lines("dispatch: merge window: create a check run"), `"head":`); got != 1 {
			t.Fatalf("the create log repeated or omitted head (%d times):\n%s", got, logged.String())
		}
	})
	t.Run("create-success", func(t *testing.T) {
		t.Parallel()
		x := newPair(t)
		h := x.h
		logged := logJSON(h.Evaluator)
		h.Pass()
		created := x.w.require(t, "acknowledged create", create(x.p, "success", freeTitle(1)))[0]
		latest := requireLatestPublication(t, h, x.p, "success", freeTitle(1))
		conclusion, title, id, ok := published(t, h, x.p)
		if latest.ID != created.ID || !ok || conclusion != "success" || title != freeTitle(1) || id != created.ID {
			t.Fatalf("the acknowledged create was not recorded: GitHub=%+v journal=%s %q run %d (%t), want %+v", latest, conclusion, title, id, ok, created)
		}
		requireCreatedLines(t, logged, createdLine(x.p, "no posted run", created.ID))
	})
	t.Run("create-failure", func(t *testing.T) {
		t.Parallel()
		x := newPair(t)
		h := x.h
		logged := logJSON(h.Evaluator)
		h.GitHub.RefuseWrites(http.MethodPost, http.StatusUnprocessableEntity, 1)
		h.Pass()
		x.w.require(t, "GitHub refused the create")
		if attempts := h.GitHub.Attempts(); attempts != 1 {
			t.Fatalf("GitHub received %d writes, want the one refused create", attempts)
		}
		requireLoggedErrorOnce(t, logged, "dispatch: merge window: post the check run", "injected check write refusal")
		if latest, ok := h.GitHub.LatestCheckRun(x.p); ok {
			t.Fatalf("the refused create left a GitHub run: %+v", latest)
		}
		requireCreatedLines(t, logged)
	})
	t.Run("patch", func(t *testing.T) {
		t.Parallel()
		x := newPair(t)
		h := x.h
		h.Pass()
		first := x.w.require(t, "initial run", create(x.p, "success", freeTitle(1)))[0]
		h.Issue("ACME-1", "ACME", 3, "M")
		logged := logJSON(h.Evaluator)
		h.Pass()
		patched := x.w.require(t, "changed rank patches the summary", patch(x.p))[0]
		if patched.ID != first.ID || patched.Summary == first.Summary {
			t.Fatalf("the patch did not change the original run's summary: first=%+v patched=%+v", first, patched)
		}
		latest := requireLatestPublication(t, h, x.p, "success", freeTitle(1))
		if latest.ID != first.ID || latest.Summary != patched.Summary {
			t.Fatalf("GitHub did not keep the patched run: latest=%+v patched=%+v", latest, patched)
		}
		requireCreatedLines(t, logged)
	})
}

// logJSON points e's log at a buffer of JSON lines and answers the buffer, which the goroutines of
// a pass may write while the test reads it.
func logJSON(e *mergewindow.Evaluator) *logtest.Buffer {
	logged := &logtest.Buffer{}
	e.Log = slog.New(slog.NewJSONHandler(logged, nil))
	return logged
}

func requireLoggedErrorOnce(t *testing.T, logged *logtest.Buffer, msg, errSubstr string) {
	t.Helper()
	var count int
	for _, record := range logtest.JSONLines(t, logged.String()) {
		if record["msg"] == msg && strings.Contains(fmt.Sprint(record["error"]), errSubstr) {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("logged %d %q errors matching %q, want 1:\n%s", count, msg, errSubstr, logged.String())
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
	if _, err := limits.Record(t.Context(), githubapp.InstallationScope(1), time.Hour, githubrate.CausePrimaryLimit); err != nil {
		t.Fatal(err)
	}
	h.Settle(2, x.q, "ci-ok")
	h.Pass()
	if got := h.GitHub.Attempts(); got != before {
		t.Fatalf("locally held replacement reached GitHub: %d -> %d", before, got)
	}
	requirePublicationAttempts(t, h, before)
	ratelimittest.ClearLimits(t, h.Store)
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
			old.GitHub = h.GitHubClient(githubapptest.WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(t)))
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
			done := make(chan struct{})
			go func() {
				defer close(done)
				old.Pass(t.Context())
				select {
				case arrived <- false:
				default:
				}
			}()
			if !testwait.Receive(t, "the old pass's check create at GitHub", arrived) {
				t.Fatal("old pass returned before the required check-create seam")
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
