//go:build testhooks

package legion_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	apilegion "github.com/sjawhar/envoy/internal/dispatch/api/legion"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit/ratelimittest"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestACloseWhoseSettlementTheFenceRefusedAnswersThatRefusal: a keyed close by FENCEA's daemon at
// FENCEA/2 settles the issue's document in a transaction of its own before the transaction that
// closes the issue. A raise to 3 overtakes that settlement, whose refusal the close does not get as
// an error, and then the close meets something else that would answer it: another writer changed the
// issue since the sequence that the close names, or the daemon at FENCEA/3 closed the issue. It
// answers 409 STALE_EPOCH, not 409 ISSUE_CHANGED and not 200, and keeps no answer under its key.
// Where the document is at its item limit, the settlement has no room and its own transaction
// commits, and the raise overtakes the next one alone, which stores how long the document waits. A
// status change settles the documents of each issue it closes in one place of its own.
func TestACloseWhoseSettlementTheFenceRefusedAnswersThatRefusal(t *testing.T) {
	t.Parallel()
	patch := func(issue string, sequence int) (string, string, map[string]any) {
		return http.MethodPatch, "/api/v1/issues/" + issue, map[string]any{"expected_sequence": sequence}
	}
	for _, row := range []struct {
		name   string
		full   bool
		child  bool
		closed bool
		write  func(issue string, sequence int) (method, path string, body map[string]any)
	}{
		{name: "another writer changed the issue", write: patch},
		{name: "another writer changed the issue, whose document is full", full: true, write: patch},
		{name: "another writer changed the issue of a status change", child: true, write: func(issue string, sequence int) (string, string, map[string]any) {
			return http.MethodPost, "/api/v1/issues/" + issue + "/status-change", map[string]any{"expected_sequence": sequence, "include_children": true}
		}},
		{name: "the daemon at the new epoch closed the issue", closed: true, write: func(issue string, _ int) (string, string, map[string]any) {
			return http.MethodPatch, "/api/v1/issues/" + issue, map[string]any{}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRefusedWriteRig(t)
			issue := rig.issues[fenceTestProject]
			if row.child {
				apitest.CreatedIssue(t, "file a child that the close takes along", rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
					"project": fenceTestProject, "title": "A child", "parent": issue, "force": true,
				}))
			}
			notes := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue, "notes.md", "Written before the close.\n").Artifact.ID
			peer := apitest.ConnectBrowserPeer(t, rig.documents, notes)
			seeded := rig.history(t, notes, issue)
			typeParagraph(t, peer, "Typed before the close.", !row.full)
			rig.awaitStored(t, notes, issue, seeded, "the browser's paragraph")
			testserver.AwaitBackgroundWrites(t, rig.Served)

			reached := make(chan struct{})
			released, release := apitest.HeldUntilReleased(t)
			otherDone := make(chan struct{})
			switch {
			case row.closed:
				rig.watched.Store(&notes)
				rig.Served.Hooks.AfterCloseSettlement = func(context.Context, string) { <-otherDone }
			case row.full:
				rig.documents.LimitRoomItemsForTest(1)
				release = holdTriggerLock(t, rig.Database, 2)
				apitest.SeedExec(t, rig.Database, "hold the transaction that stores a full document's wait", `
					create function hold_full_document_wait() returns trigger language plpgsql as $$
					begin
						perform pg_advisory_xact_lock(7307, 2);
						return new;
					end $$`)
				apitest.SeedExec(t, rig.Database, "arm the hold", `
					create trigger hold_full_document_wait before update of tried_at on doc_settlements_pending
					for each row execute function hold_full_document_wait()`)
			default:
				var hold atomic.Bool
				rig.documents.BeforeSettleStartForTest(func(room string) {
					if room == notes && hold.CompareAndSwap(false, true) {
						close(reached)
						<-released
					}
				})
			}

			method, path, body := row.write(issue, apitest.IssueLastSeq(t, rig.Database, issue))
			body["status"], body["actor"] = "done", apitest.DaemonSessionOf(fenceTestProject)
			checks := rig.checkCounts(t)
			key := "a-close-a-raise-overtook"
			request := rig.daemonWrite(t, method, path, 2, body)
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
			answered := rig.sent(request)
			switch {
			case row.closed:
				testwait.Receive(t, "the close's settlement to queue its version", rig.atVersion)
			case row.full:
				apitest.WaitForLockWait(t, rig.Database, "%set tried_at = now() + make_interval(secs%", answered)
			default:
				testwait.Receive(t, "the close to start its settlement", reached)
			}
			if refused := rig.checkCounts(t)["transaction/stale_epoch"] - checks["transaction/stale_epoch"]; refused != 0 {
				t.Fatalf("the fence refused %d transactions of the close before the raise, want none", refused)
			}
			requireFenceAnswer(t, "the raise to 3 while the settlement is held", rig.Serve(rig.raiseBy(t, fenceTestProject, 3)), fenceTestProject, 3)
			if row.closed {
				other := rig.sent(rig.daemonWrite(t, http.MethodPut, "/api/v2/issues/"+issue+"/state", 3, map[string]any{"state": "done"}))
				rig.resume()
				apitest.WantStatus(t, "the close by the daemon at FENCEA/3", testwait.Receive(t, "the close at FENCEA/3", other), http.StatusOK)
				close(otherDone)
			} else {
				apitest.WantStatus(t, "another writer's title", rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"title": "A title of another writer"}), http.StatusOK)
				release()
			}
			rig.requireOvertaken(t, "the close whose settlement the fence refused", testwait.Receive(t, "the close", answered), checks, key)
			rig.requireDone(t, issue, row.closed)
		})
	}
}

// TestACloseWhoseReadOfCITheFenceRefusedAnswersThatRefusal: a keyed close by FENCEA's daemon at
// FENCEA/2 reads the checks of the issue's Verification document, and GitHub lists a run at an open
// pull request's head that no record holds, so the read asks for a whole read of CI in a
// transaction of its own. A raise to 3 overtakes that transaction while GitHub answers. A status
// write then finds the issue changed by another writer, and a state write plans again and finds the
// issue closed by the daemon at FENCEA/3, which has the same session. A verified close asks for no
// whole read: GitHub answers it a rate limit, whose record the raise overtakes, and it finds the
// record that the daemon at FENCEA/3 left under the same request_id once the pull requests had
// merged. Each answers 409 STALE_EPOCH, not 409 ISSUE_CHANGED and not 200 with nothing committed,
// and keeps no answer under its key.
func TestACloseWhoseReadOfCITheFenceRefusedAnswersThatRefusal(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		closed, limited bool
		refused         bool
		write           func(issue string, sequence int) (method, path string, body map[string]any)
	}{
		{name: "another writer changed the issue", write: func(issue string, sequence int) (string, string, map[string]any) {
			return http.MethodPatch, "/api/v1/issues/" + issue, map[string]any{
				"status": "done", "expected_sequence": sequence, "actor": apitest.DaemonSessionOf(fenceTestProject),
			}
		}},
		{name: "the daemon at the new epoch closed the issue", closed: true, write: func(issue string, _ int) (string, string, map[string]any) {
			return http.MethodPut, "/api/v2/issues/" + issue + "/state", map[string]any{"state": "done"}
		}},
		{name: "the daemon at the new epoch made the same verified close", closed: true, limited: true, write: func(issue string, sequence int) (string, string, map[string]any) {
			return http.MethodPost, "/api/v2/issues/" + issue + "/close", map[string]any{"request_id": uuid.NewString(), "expected_revision": sequence}
		}},
		{name: "the daemon at the new epoch repeated a verified close that a check had refused", closed: true, limited: true, refused: true, write: func(issue string, sequence int) (string, string, map[string]any) {
			return http.MethodPost, "/api/v2/issues/" + issue + "/close", map[string]any{"request_id": uuid.NewString(), "expected_revision": sequence}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ci := newFenceCIRig(t)
			if row.limited {
				ci.approveChecks(t)
			}
			requireFenceAnswer(t, "the raise to 2", ci.Serve(ci.raiseBy(t, fenceTestProject, 2)), fenceTestProject, 2)
			method, path, body := row.write(ci.issue, apitest.IssueLastSeq(t, ci.Database, ci.issue))
			if row.refused {
				ci.mergePulls(t)
				ci.rerun(t, apitest.CompletedRun(32, apitest.CiCheckRun, "failure"))
				requireFenceRefusal(t, "the close that a failed check refuses", ci.Serve(ci.daemonWrite(t, method, path, 2, body)), http.StatusConflict, apicode.CloseCheckFailed.Name(), "")
				ci.passed = apitest.CompletedRun(33, apitest.CiCheckRun, "success")
				ci.rerun(t, ci.passed)
			}
			ci.runs.Set(ci.head, ci.passed, apitest.CompletedRun(34, apitest.CiCheckRun, "success"))
			reached := make(chan struct{})
			released, release := apitest.HeldUntilReleased(t)
			ci.onList(func(w http.ResponseWriter, r *http.Request) {
				listed := httptest.NewRecorder()
				ci.runs.Serve(listed, r)
				close(reached)
				<-released
				if row.limited {
					apitest.DiscoveryRateLimited.Write(w)
					return
				}
				w.WriteHeader(listed.Code)
				_, _ = w.Write(listed.Body.Bytes())
			})
			const key = "a-close-a-raise-overtook"
			request := ci.daemonWrite(t, method, path, 2, body)
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
			checks := ci.checkCounts(t)
			answered := ci.sent(request)
			testwait.Receive(t, "GitHub to be asked for the runs", reached)
			requireFenceAnswer(t, "the raise to 3 while GitHub lists the runs", ci.Serve(ci.raiseBy(t, fenceTestProject, 3)), fenceTestProject, 3)
			if row.closed {
				ci.runs.Set(ci.head, ci.passed)
				if row.limited && !row.refused {
					ci.mergePulls(t)
				}
				apitest.WantStatus(t, "the close by the daemon at FENCEA/3", ci.Serve(ci.daemonWrite(t, method, path, 3, body)), http.StatusOK)
			} else {
				apitest.WantStatus(t, "another writer's title", ci.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+ci.issue, map[string]any{"title": "A title of another writer"}), http.StatusOK)
			}
			release()
			ci.requireOvertaken(t, "the close whose read of CI the fence refused", testwait.Receive(t, "the close", answered), checks, key)
			if asked := apitest.CiReadWholeSHA(t, ci.Database, fenceCIRepo, fenceCIPull); asked != "" {
				t.Errorf("the refused read left a request for a whole read of %s, want none", asked)
			}
			ci.requireDone(t, ci.issue, row.closed)
		})
	}
}

// TestACloseWhoseStoreOfGitHubsAnswerTheFenceRefusedAnswersThatRefusal: a close by FENCEA's daemon
// at FENCEA/2 asks GitHub for the pull requests of a result's commit that no record holds, and
// learns of one. A raise to 3 overtakes the transaction that stores it. Each way to close answers
// 409 STALE_EPOCH and not a refusal for the issue's checks, stores nothing that GitHub answered and
// leaves the issue open.
func TestACloseWhoseStoreOfGitHubsAnswerTheFenceRefusedAnswersThatRefusal(t *testing.T) {
	t.Parallel()
	const (
		learned = fenceCIPull + 1
		unheld  = "00000000000000000000000000000000000000a3"
	)
	for _, row := range []struct {
		name  string
		write func(issue string, sequence int) (method, path string, body map[string]any)
	}{
		{"the status of an issue edit", func(issue string, _ int) (string, string, map[string]any) {
			return http.MethodPatch, "/api/v1/issues/" + issue, map[string]any{"status": "done", "actor": apitest.DaemonSessionOf(fenceTestProject)}
		}},
		{"a status change", func(issue string, _ int) (string, string, map[string]any) {
			return http.MethodPost, "/api/v1/issues/" + issue + "/status-change", map[string]any{"status": "done", "actor": apitest.DaemonSessionOf(fenceTestProject)}
		}},
		{"an issue state write", func(issue string, _ int) (string, string, map[string]any) {
			return http.MethodPut, "/api/v2/issues/" + issue + "/state", map[string]any{"state": "done"}
		}},
		{"a verified close", func(issue string, sequence int) (string, string, map[string]any) {
			return http.MethodPost, "/api/v2/issues/" + issue + "/close", map[string]any{"request_id": uuid.NewString(), "expected_revision": sequence}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ci := newFenceCIRig(t, apitest.CiCheckBlock("c2", apitest.CiCheckOrdinary))
			ci.approveChecks(t)
			ci.mergePulls(t)
			for _, commit := range []string{fenceCIMerged, ci.head, unheld} {
				testserver.CloseCheckResult(t, ci.Handler, ci.issue, "c2", "pass", commit)
			}
			testserver.ForgetCommitPullReads(t, ci.Served)
			requireFenceAnswer(t, "the raise to 2", ci.Serve(ci.raiseBy(t, fenceTestProject, 2)), fenceTestProject, 2)
			reached := make(chan struct{})
			released, release := apitest.HeldUntilReleased(t)
			ci.onPulls(func(w http.ResponseWriter, r *http.Request) {
				close(reached)
				<-released
				_, _ = io.WriteString(w, apitest.OpenPullAt(learned, ci.issue)(fenceCIRepo, r.PathValue("sha")))
			})
			method, path, body := row.write(ci.issue, apitest.IssueLastSeq(t, ci.Database, ci.issue))
			const key = "a-close-a-raise-overtook"
			request := ci.daemonWrite(t, method, path, 2, body)
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
			checks := ci.checkCounts(t)
			answered := ci.sent(request)
			testwait.Receive(t, "GitHub to be asked for a commit's pull requests", reached)
			requireFenceAnswer(t, "the raise to 3 while GitHub answers", ci.Serve(ci.raiseBy(t, fenceTestProject, 3)), fenceTestProject, 3)
			release()
			ci.requireOvertaken(t, "the close whose store the fence refused", testwait.Receive(t, "the close", answered), checks, key)
			if stored := apitest.CountRows(t, ci.Database, `select count(*) from pull_request_heads where repo = $1 and number = $2`, fenceCIRepo, learned); stored != 0 {
				t.Errorf("the refused close stored %d heads of #%d, want none", stored, learned)
			}
			ci.requireDone(t, ci.issue, false)
		})
	}
}

// TestARateLimitedCloseLeavesItsKeyForTheRetry: the record of a GitHub rate limit is no part of the
// close whose read of CI met the limit. Its transaction leaves the close's key uncommitted, so after
// the limit ends the same close runs under the same key, and a third call replays its answer.
// Raising the fence after the unavailable answer leaves that key for the new leader too.
func TestARateLimitedCloseLeavesItsKeyForTheRetry(t *testing.T) {
	t.Parallel()
	for _, raised := range []bool{false, true} {
		name := "without a fence"
		if raised {
			name = "a new leader after the unavailable answer"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const key = "the-rate-limited-close"
			ci := newFenceCIRig(t)
			if raised {
				requireFenceAnswer(t, "the old leader's raise", ci.Serve(ci.raiseBy(t, fenceTestProject, 2)), fenceTestProject, 2)
			}
			ci.onList(func(w http.ResponseWriter, _ *http.Request) { apitest.DiscoveryRateLimited.Write(w) })
			send := func(epoch int64) *httptest.ResponseRecorder {
				t.Helper()
				request := ci.daemonWrite(t, http.MethodPatch, "/api/v1/issues/"+ci.issue, epoch, map[string]any{
					"status": "done", "actor": apitest.DaemonSessionOf(fenceTestProject),
				})
				if !raised {
					request.Header.Del(contracts.LegionEpochHeader)
				}
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				return ci.Serve(request)
			}
			requireFenceRefusal(t, "the rate-limited close", send(2), http.StatusServiceUnavailable, apicode.IssueChecksUnreadable.V1Name(), "")
			ci.requireDone(t, ci.issue, false)
			committed := apitest.CountRows(t, ci.Database, `select count(*) from request_keys where idempotency_key = $1 and committed_at is not null`, key)
			limits := apitest.CountRows(t, ci.Database, `select count(*) from github_rate_limits`)
			if committed != 0 || limits != 1 {
				t.Errorf("the unavailable close left %d committed keys and %d limits; want 0 and 1", committed, limits)
			}
			if raised {
				requireFenceAnswer(t, "the new leader's raise", ci.Serve(ci.raiseBy(t, fenceTestProject, 3)), fenceTestProject, 3)
			}
			ratelimittest.PassLimits(t, ci.Database)
			repeat := apitest.WantStatus(t, "the close once the limit passed", send(3), http.StatusOK)
			if apitest.Replayed(repeat) {
				t.Errorf("the retry answered %s replayed, want the close run", repeat.Body.String())
			}
			ci.requireDone(t, ci.issue, true)
			third := apitest.WantStatus(t, "the third call", send(3), http.StatusOK)
			if !apitest.Replayed(third) || third.Body.String() != repeat.Body.String() {
				t.Errorf("the third call answered %s (replayed %v), want the retry's answer %s replayed", third.Body.String(), apitest.Replayed(third), repeat.Body.String())
			}
		})
	}
}

const (
	fenceCIRepo   = "acme/widgets"
	fenceCIPull   = 101
	fenceCIMerged = "00000000000000000000000000000000000000a1"
)

type fenceCIRig struct {
	*fenceRig
	runs        *apitest.CheckRunsFake
	issue, head string
	passed      map[string]any
	list, pulls atomic.Pointer[http.HandlerFunc]
}

func newFenceCIRig(t *testing.T, checks ...string) *fenceCIRig {
	t.Helper()
	ci := &fenceCIRig{
		runs: apitest.NewCheckRunsFake(), head: "00000000000000000000000000000000000000a2",
		passed: apitest.CompletedRun(31, apitest.CiCheckRun, "success"),
	}
	ci.runs.Record = apitest.NewListenerCIRig(t)
	serving := testserver.ResultsGitHubOptions(t, map[string]bool{fenceCIRepo: true}, nil, "main",
		func(base, head string) (int, string) {
			if base == "main" && head == apitest.MergeCommit {
				return http.StatusOK, "behind"
			}
			return http.StatusOK, "diverged"
		},
		apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/commits/{sha}/check-runs", Handler: func(w http.ResponseWriter, r *http.Request) {
			if r.PathValue("sha") == ci.head {
				if list := ci.list.Swap(nil); list != nil {
					(*list)(w, r)
					return
				}
			}
			ci.runs.Serve(w, r)
		}},
		apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/commits/{sha}/pulls", Handler: func(w http.ResponseWriter, r *http.Request) {
			if pulls := ci.pulls.Swap(nil); pulls != nil {
				(*pulls)(w, r)
				return
			}
			_, _ = io.WriteString(w, `[]`)
		}},
		apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/pulls/{number}/commits", Handler: func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `[]`)
		}})
	serving.StagedCI, serving.CiRecords = true, ci.runs.Record.Reader
	ci.fenceRig = newFenceRigOn(t, serving)
	testserver.SetDefaultRepository(t, ci.Handler, fenceTestProject, fenceCIRepo)
	apitest.SeedExec(t, ci.Database, "the default branch of "+fenceCIRepo,
		`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', 'base', '{}', now()) on conflict (repo) do nothing`, fenceCIRepo)
	ci.issue = apitest.IssueOfProject(t, ci.Handler, fenceTestProject, "An issue a daemon closes", strings.Join(append([]string{apitest.CiCheckBlock("c1", apitest.CiCheckKept)}, checks...), "\n"))
	for _, pull := range []struct {
		number      int
		head, state string
	}{{fenceCIPull - 1, fenceCIMerged, "merged"}, {fenceCIPull, ci.head, "open"}} {
		apitest.WriteHead(t, ci.Database, fenceCIRepo, pull.number, pull.head, pull.state, ci.issue)
		apitest.DeliverListenerCIRuns(t, ci.runs.Record, fenceCIRepo, pull.number, pull.head, []map[string]any{ci.passed})
		ci.runs.Set(pull.head, ci.passed)
	}
	testserver.AwaitBackgroundWrites(t, ci.Served)
	return ci
}

func (ci *fenceCIRig) approveChecks(t *testing.T) {
	t.Helper()
	var document string
	if err := ci.Database.Pool.QueryRow(t.Context(), `select id::text from artifacts where issue_key = $1 and slug = 'verification-md'`, ci.issue).Scan(&document); err != nil {
		t.Fatalf("read the Verification document of %s: %v", ci.issue, err)
	}
	apitest.ApproveVersion(t, ci.Handler, document, "alice", 1)
}

func (ci *fenceCIRig) mergePulls(t *testing.T) {
	t.Helper()
	for number, head := range map[int]string{fenceCIPull - 1: fenceCIMerged, fenceCIPull: ci.head} {
		apitest.WriteKnownMergeOnBase(t, ci.Database, fenceCIRepo, number, head, ci.issue, "main", apitest.MergeCommit)
		apitest.VerifyFixturePullRepository(t, ci.Database, fenceCIRepo, number)
	}
}

func (ci *fenceCIRig) onList(answer http.HandlerFunc) { ci.list.Store(&answer) }

func (ci *fenceCIRig) onPulls(answer http.HandlerFunc) { ci.pulls.Store(&answer) }

func (ci *fenceCIRig) rerun(t *testing.T, run map[string]any) {
	t.Helper()
	apitest.DeliverListenerCIRuns(t, ci.runs.Record, fenceCIRepo, fenceCIPull, ci.head, []map[string]any{run})
	ci.runs.Set(ci.head, run)
}

func (rig *fenceRig) requireOvertaken(t *testing.T, what string, answer *httptest.ResponseRecorder, before map[string]int64, key string) {
	t.Helper()
	requireFenceRefusal(t, what, answer, http.StatusConflict, contracts.StaleEpochCode, "")
	testserver.AwaitBackgroundWrites(t, rig.Served)
	if rows := rig.keyRows(t, key); rows != 0 {
		t.Errorf("%s left %d rows of its key, want none", what, rows)
	}
	if refused := rig.checkCounts(t)["transaction/stale_epoch"] - before["transaction/stale_epoch"]; refused == 0 {
		t.Errorf("the fence refused no transaction of %s, so the answer is not that refusal", what)
	}
}

func (rig *fenceRig) requireDone(t *testing.T, issue string, want bool) {
	t.Helper()
	var done bool
	if err := rig.Database.Pool.QueryRow(context.Background(), `select closed_at is not null from issues where key = $1`, issue).Scan(&done); err != nil {
		t.Fatalf("read %s: %v", issue, err)
	}
	if done != want {
		t.Errorf("after the refused close %s is closed: %t, want %t", issue, done, want)
	}
}

// TestEachRefusalOfAWriteIsTheFencesOnceItRefusedATransaction: once the fence has refused a
// transaction of a daemon's write, each writer of a refusal answers 409 STALE_EPOCH in place of the
// refusal it is given, naming the fence, and leaves out the headers that belong to that refusal.
// The refusal that the write keeps is the first one, also where a later one comes from work that
// runs beside it. A write whose transactions the fence let through, a write whose outcome stood
// before the fence refused a record that follows it, a write whose credential was then found to have
// ended, and a request that no fence let through answer the refusal they are given.
func TestEachRefusalOfAWriteIsTheFencesOnceItRefusedATransaction(t *testing.T) {
	t.Parallel()
	first := &legion.StaleEpochError{Project: "FENCEA", Epoch: 1, Fence: 2}
	overtaken := func() context.Context {
		ctx := apilegion.WithFencedWrite(context.Background(), "FENCEA", 1)
		core.KeepFenceRefusal(context.WithoutCancel(ctx), first)
		var later sync.WaitGroup
		for range 2 {
			later.Go(func() { core.KeepFenceRefusal(ctx, &legion.StaleEpochError{Project: "FENCEA", Epoch: 1, Fence: 9}) })
		}
		later.Wait()
		return ctx
	}
	endedAfter := func(ctx context.Context) context.Context {
		core.ForgetEndedCaller(ctx, http.Header{}, core.Errorf(apicode.BrokerTokenNotActive, "the token has ended"))
		core.KeepFenceRefusal(ctx, first)
		return ctx
	}
	unfenced := context.Background()
	core.KeepFenceRefusal(unfenced, first)
	stale := apicode.StaleEpoch.V1Name()
	contended := core.Errorf(apicode.ParentContended, "read the issue and retry")
	contended.RetryAfter = 1
	kept := core.Errorf(apicode.AnswerNotKept, "the first answer is not kept")
	kept.StatusOverride = http.StatusCreated
	changes := &issues.Server{Server: &core.Server{}}
	writers := []struct {
		name  string
		write func(w http.ResponseWriter, r *http.Request)
		code  string
	}{
		{"an error", func(w http.ResponseWriter, r *http.Request) {
			core.WriteError(w, r, apicode.IssueChanged, "it changed")
		}, apicode.IssueChanged.V1Name()},
		{"an error with a wait", func(w http.ResponseWriter, r *http.Request) { (&core.Server{}).WriteHandlerError(w, r, contended) }, apicode.ParentContended.V1Name()},
		{"a body", func(w http.ResponseWriter, r *http.Request) {
			core.WriteBody(w, r, apicode.IssueChanged, 0, func(name string) any { return core.ErrorBody{Code: name, Error: "it changed"} })
		}, apicode.IssueChanged.V1Name()},
		{"an error at the first answer's status", func(w http.ResponseWriter, r *http.Request) { (&core.Server{}).WriteHandlerError(w, r, kept) }, apicode.AnswerNotKept.V1Name()},
		{"a status change's refusal", func(w http.ResponseWriter, r *http.Request) { changes.WriteStatusChangeRefusal(w, r, contended, nil) }, apicode.ParentContended.V1Name()},
	}
	for _, test := range []struct {
		name  string
		ctx   func() context.Context
		stale bool
	}{
		{"the fence refused a transaction", overtaken, true},
		{"the fence refused one before the outcome stood", func() context.Context { return core.WithFenceRefusalSoFar(overtaken()) }, true},
		{"the fence refused a record that follows the outcome", func() context.Context {
			ctx := apilegion.WithFencedWrite(context.Background(), "FENCEA", 1)
			decided := core.WithFenceRefusalSoFar(ctx)
			core.KeepFenceRefusal(ctx, first)
			return decided
		}, false},
		{"the credential ended after the fence refused a transaction", func() context.Context { return endedAfter(overtaken()) }, false},
		{"the credential ended before the outcome stood", func() context.Context { return core.WithFenceRefusalSoFar(endedAfter(overtaken())) }, false},
		{"the fence let each transaction through", func() context.Context { return apilegion.WithFencedWrite(context.Background(), "FENCEA", 1) }, false},
		{"no fence let it through", func() context.Context { return unfenced }, false},
	} {
		for _, writer := range writers {
			t.Run(test.name+", "+writer.name, func(t *testing.T) {
				t.Parallel()
				recorder := httptest.NewRecorder()
				writer.write(recorder, httptest.NewRequestWithContext(test.ctx(), http.MethodPatch, "/api/v1/issues/FENCEA-1", nil))
				answer := apitest.DecodeBody[core.ErrorBody](t, recorder)
				if !test.stale {
					if answer.Code != writer.code {
						t.Fatalf("answered %s, want %s", recorder.Body, writer.code)
					}
					return
				}
				if want := first.Error() + "; this write's transaction rolled back"; recorder.Code != http.StatusConflict || answer.Code != stale || answer.Error != want {
					t.Errorf("answered %d %s, want 409 %s: %s", recorder.Code, recorder.Body, stale, want)
				}
				if wait := recorder.Header().Get("Retry-After"); wait != "" {
					t.Errorf("the refusal carries Retry-After %q, want none", wait)
				}
			})
		}
	}
}

// TestAnEndedCredentialsRefusalStandsOverTheFences: a write whose transaction the fence refused, and
// whose credential is then found to have ended, answers what the credential's next request gets. It
// names no project and no fence. An outage of the broker ends no credential, so the fence's refusal
// answers in its place.
func TestAnEndedCredentialsRefusalStandsOverTheFences(t *testing.T) {
	t.Parallel()
	for _, writer := range []struct {
		name  string
		write func(w http.ResponseWriter, r *http.Request, err error)
	}{
		{"a write", (&core.Server{}).WriteHandlerError},
		{"a status change", func(w http.ResponseWriter, r *http.Request, err error) {
			(&issues.Server{Server: &core.Server{}}).WriteStatusChangeRefusal(w, r, err, nil)
		}},
	} {
		for _, late := range []struct {
			name    string
			refusal *apicode.Refused
			stale   bool
		}{
			{"the token has ended", core.Errorf(apicode.BrokerTokenNotActive, "the token has ended"), false},
			{"the broker is unavailable", core.Errorf(apicode.BrokerUnavailable, "the broker did not answer"), true},
		} {
			t.Run(writer.name+", "+late.name, func(t *testing.T) {
				t.Parallel()
				ctx := apilegion.WithFencedWrite(context.Background(), "FENCEA", 1)
				core.KeepFenceRefusal(ctx, &legion.StaleEpochError{Project: "FENCEA", Epoch: 1, Fence: 2})
				recorder := httptest.NewRecorder()
				refusal := core.RefuseWrite(ctx, &core.WriteCredential{Header: recorder.Header()}, late.refusal)
				writer.write(recorder, httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/issues/ELSE-1/status-change", nil), refusal)
				answer := apitest.DecodeBody[core.ErrorBody](t, recorder)
				if late.stale {
					if recorder.Code != http.StatusConflict || answer.Code != apicode.StaleEpoch.V1Name() {
						t.Errorf("answered %d %s, want 409 %s", recorder.Code, recorder.Body, apicode.StaleEpoch.V1Name())
					}
					return
				}
				if recorder.Code != http.StatusUnauthorized || answer.Code != late.refusal.Code.V1Name() || answer.Error != late.refusal.Message ||
					strings.Contains(recorder.Body.String(), "FENCEA") {
					t.Errorf("answered %d %s, want 401 %s: %s, with no project", recorder.Code, recorder.Body, late.refusal.Code.V1Name(), late.refusal.Message)
				}
			})
		}
	}
}

// TestTheFencesRefusalStandsPastTheBodysLimit: where the fence refuses a write before its body is
// read, at the request's check or in the record of a borrowed token's session, the answer stays 409
// STALE_EPOCH though the unread body runs past the route's limit, which puts 413 in the place of
// another early answer (TestAnEarlyAnswerDrainsTheBodyUpToTheRoutesLimit). The write that the fence
// lets through is told of the limit.
func TestTheFencesRefusalStandsPastTheBodysLimit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, epoch string
		overtaken   bool
		status      int
		code        string
	}{
		{name: "at the request's check", epoch: "ACME/1", status: http.StatusConflict, code: contracts.StaleEpochCode},
		{name: "in the record of a borrowed token's session", epoch: "ACME/2", overtaken: true, status: http.StatusConflict, code: contracts.StaleEpochCode},
		{name: "a write that the fence lets through", epoch: "ACME/2", status: http.StatusRequestEntityTooLarge, code: apicode.RequestTooLarge.V1Name()},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewDelegationAPIRig(t)
			project := testserver.SeedProject(t, rig.BrokerTokenRig, "ACME", "A body past the limit")
			borrowedRaise(t, rig, 2)
			if row.overtaken {
				var raised atomic.Bool
				rig.Served.Hooks.AfterFenceCheck = func() {
					if raised.CompareAndSwap(false, true) {
						borrowedRaise(t, rig, 3)
					}
				}
			}
			operation := delegationOperations("/api/v1", apitest.DelegationScene{ProjectFixture: project})[0]
			request := borrowedRequest(t, rig, operation, row.epoch, "a-body-past-the-limit")
			sent := apitest.EndlessBody(2 << 20)
			request.Body, request.ContentLength = io.NopCloser(sent), 2<<20
			requireFenceRefusal(t, "the write with a body past the limit", rig.Serve(request), row.status, row.code, "")
			if read := sent.ReadField.Load(); read != core.MaxJSONRequestBytesForTest+1 {
				t.Errorf("the server read %d bytes of the body, want %d", read, core.MaxJSONRequestBytesForTest+1)
			}
		})
	}
}
