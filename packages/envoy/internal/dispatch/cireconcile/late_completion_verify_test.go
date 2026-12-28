package cireconcile

import (
	"cmp"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

const lateSuite = "23101"

const (
	lateStarted   = "2026-11-05T02:31:00Z"
	lateEnded     = "2026-11-05T02:35:00Z"
	lateCompleted = "2026-11-05T02:36:00Z"
	lateLater     = "2026-11-05T02:41:00Z"
	lateNewEnd    = "2026-11-05T02:45:00Z"
)

func lateRun(name string, id uint64, started, ended string) contracts.CIObservation {
	return contracts.CIObservation{
		Owner: gitHubOwner, Repo: gitHubName, Number: pullNumber, SHA: headSHA,
		AppID: contracts.GithubActionsAppID, CheckName: name, CheckRunID: id, SuiteID: lateSuite,
		URL:    fmt.Sprintf("https://github.com/%s/runs/%d", gitHubRepository, id),
		Status: "completed", Conclusion: "success", StartedAt: started, CompletedAt: ended, ObservedAt: cmp.Or(ended, started),
	}
}

func lateListedRun(id int64, name, status, conclusion, started, ended string) object {
	run := object{
		"id": id, "name": name, "status": status, "head_sha": headSHA, "started_at": started,
		"html_url": fmt.Sprintf("https://github.com/%s/runs/%d", gitHubRepository, id),
		"app":      object{"id": githubActionsApp}, "check_suite": object{"id": 23101},
	}
	if conclusion != "" {
		run["conclusion"] = conclusion
	}
	if ended != "" {
		run["completed_at"] = ended
	}
	return listsPulls(run, gitHubRepository, 7)
}

func lateListedSuite(status, conclusion string, count int, updated string) object {
	suite := checkSuite(23101, status, conclusion, githubActionsApp, updated)
	suite["latest_check_runs_count"] = count
	if conclusion == "" {
		delete(suite, "conclusion")
	}
	return listsPulls(suite, gitHubRepository, 7)
}

func (h *harness) foldHeld(observation contracts.CIObservation) {
	h.t.Helper()
	observation.Number = ""
	var last error
	testwait.Until(h.t, fmt.Sprintf("the listener to fold run %d of suite %s onto the record held", observation.CheckRunID, observation.SuiteID), func() (string, bool) {
		heads, err := h.listener.RecordHeld(h.ctx, observation)
		if err != nil {
			last = err
			return err.Error(), false
		}
		return fmt.Sprintf("%d heads, last error %v", len(heads), last), len(heads) > 0
	})
}

func (h *harness) lateOutcome(settlements *nats.Subscription, request contracts.CIVerifyRequest, answer bool, span time.Duration) (string, int) {
	h.t.Helper()
	writer, err := h.reconciler.Open()
	if err != nil {
		h.t.Fatalf("open the writer: %v", err)
	}
	passes := 0
	until := h.ciClock.Now().Add(span)
	for h.ciClock.Now().Before(until) {
		waiting, _, err := settlements.Pending()
		if err != nil {
			h.t.Fatalf("read the settlements waiting: %v", err)
		}
		if waiting > 0 {
			sum := h.settlement(settlements, "the late completion's head")
			if sum.Failed.Count > 0 {
				return fmt.Sprintf("published red (%d passed, %d failed)", sum.Passed.Count, sum.Failed.Count), passes
			}
			return fmt.Sprintf("published green (%d passed, %d failed)", sum.Passed.Count, sum.Failed.Count), passes
		}
		if answer {
			requests, err := writer.VerifyRequests(h.ctx)
			if err != nil {
				h.t.Fatalf("list the verify requests: %v", err)
			}
			for _, asked := range requests {
				if asked.Head.SHA == headSHA && asked.Revision > request.Revision {
					request = asked
					h.verifyPass()
					passes++
				}
			}
		}
		if !h.driveLoop(h.loopStep()) {
			h.ciClock.Advance(listenerTick)
		}
	}
	return "nothing published", passes
}

// With ENVOY_CI_VERIFY on, attempt 1's late completion of a GitHub Actions suite, stamped with
// attempt 2, makes the listener ask Dispatch to verify the head, and Dispatch's verify read lists
// the commit's check runs and suites from GitHub before anything is published. Each row reaches
// the stamp 2 first, then answers the verification from a fake GitHub in one of these forms: (a)
// GitHub already lists attempt 2's new job, running or red; (b) GitHub does not list the new job
// yet; (c) Dispatch does not answer. The suite GitHub lists is in progress, with an updated_at
// later than attempt 1's completion or in the same second, or, where the new job is red, completed
// red with three runs. No row may publish the head green.
func TestALateCompletionOfAttemptOneIsVerifiedBeforeItSettles(t *testing.T) {
	t.Parallel()
	carried := []object{
		lateListedRun(201, "build", "completed", "success", lateStarted, lateEnded),
		lateListedRun(202, "lint", "completed", "success", lateStarted, lateEnded),
	}
	running := lateListedRun(203, "test", "in_progress", "", lateLater, "")
	red := lateListedRun(203, "test", "completed", "failure", lateLater, lateNewEnd)
	rows := []struct {
		name   string
		runs   []object
		suite  object
		answer bool
		span   time.Duration
	}{
		{"(a) the new job running, the suite in progress later", append(carried[:2:2], running), lateListedSuite("in_progress", "", 2, lateLater), true, 10 * time.Minute},
		{"(a) the new job running, the suite in progress in the same second", append(carried[:2:2], running), lateListedSuite("in_progress", "", 2, lateCompleted), true, 10 * time.Minute},
		{"(a) the new job red, the suite completed red with three runs", append(carried[:2:2], red), lateListedSuite("completed", "failure", 3, lateNewEnd), true, 10 * time.Minute},
		{"(b) no new job yet, the suite in progress later", carried[:2:2], lateListedSuite("in_progress", "", 2, lateLater), true, 10 * time.Minute},
		{"(b) no new job yet, the suite in progress in the same second", carried[:2:2], lateListedSuite("in_progress", "", 2, lateCompleted), true, 10 * time.Minute},
		{"(c) Dispatch does not answer", carried[:2:2], lateListedSuite("in_progress", "", 2, lateLater), false, 70 * time.Minute},
	}
	for _, row := range rows {
		for _, start := range []string{"unknown", "same second"} {
			t.Run(row.name+"/start "+start, func(t *testing.T) {
				t.Parallel()
				h := newVerifyHarness(t, verdictAppID)
				h.listHead()
				settlements := h.subscribe()
				for _, run := range []contracts.CIObservation{lateRun("build", 101, lateStarted, lateEnded), lateRun("lint", 102, lateStarted, lateEnded)} {
					if err := h.listener.Record(h.ctx, run); err != nil {
						t.Fatalf("record run %d: %v", run.CheckRunID, err)
					}
				}
				for _, job := range []uint64{201, 203} {
					if err := h.listener.NoteJobAttempt(h.ctx, contracts.JobAttempt{Owner: gitHubOwner, Repo: gitHubName, SHA: headSHA, JobID: job, Attempt: 2}); err != nil {
						t.Fatalf("note job %d in attempt 2: %v", job, err)
					}
				}
				if start == "same second" {
					if err := h.listener.RecordSuiteEvent(h.ctx, contracts.SuiteEventObservation{
						Owner: gitHubOwner, Repo: gitHubName, Number: pullNumber, SHA: headSHA, SuiteID: lateSuite,
						Event: "pull_request", Path: ".github/workflows/ci.yaml", RunID: "48668129", Attempt: 2, RunStartedAt: lateCompleted,
					}); err != nil {
						t.Fatalf("record attempt 2's start: %v", err)
					}
				}
				for _, run := range []contracts.CIObservation{lateRun("build", 201, lateStarted, lateEnded), lateRun("lint", 202, lateStarted, lateEnded)} {
					run.RunAttempt = 2
					h.foldHeld(run)
				}
				h.github.setCheckRuns(gitHubRepository, headSHA, row.runs...)
				h.github.setCheckSuites(gitHubRepository, headSHA, row.suite)
				h.foldHeld(contracts.CIObservation{
					Owner: gitHubOwner, Repo: gitHubName, SHA: headSHA, SuiteID: lateSuite, AppID: contracts.GithubActionsAppID,
					Status: "completed", Conclusion: "success", ObservedAt: lateCompleted, SuiteLatestRuns: 2,
				})
				stamped := h.waitForState("attempt 1's late completion in the record", func(st cistore.State) bool {
					return st.Suites[lateSuite].Status == "completed"
				})
				if got := stamped.Suites[lateSuite].CompletedAttempt; got != 2 {
					t.Fatalf("attempt 1's late completion was stamped attempt %d, want 2: the row does not reach its state", got)
				}
				request := h.waitForRequest(0)
				asked := fmt.Sprintf("asked at revision %d", request.Revision)
				answered := "not answered"
				passes := 0
				if row.answer {
					from := h.github.count()
					h.verifyPass()
					passes++
					reads := len(h.github.sincePath(from, checkRunsPath)) + len(h.github.sincePath(from, checkSuitesPath))
					state, _, _ := h.record()
					if reads == 0 || state.VerifiedRev < request.Revision {
						t.Fatalf("the verify pass made %d reads of the head's runs and suites and stamped revision %d, want reads and a stamp at or past %d", reads, state.VerifiedRev, request.Revision)
					}
					answered = fmt.Sprintf("answered: %d reads, stamped %d, suite %s observed %s", reads, state.VerifiedRev, state.Suites[lateSuite].Status, state.Suites[lateSuite].ObservedAt)
				}
				outcome, more := h.lateOutcome(settlements, request, row.answer, row.span)
				passes += more
				unanswered := strings.Count(h.loopLogs.String(), "checks verify request unanswered")
				gaveUp := strings.Contains(h.loopLogs.String(), "checks verify gave up")
				t.Logf("OUTCOME %s | start %s | stamp 2 | %s | %s | verify passes %d | %s | unanswered lines %d, gave up %t",
					row.name, start, asked, answered, passes, outcome, unanswered, gaveUp)
				if strings.HasPrefix(outcome, "published green") {
					t.Errorf("the head was published green while attempt 2's new job is red or running: %s", outcome)
				}
			})
		}
	}
}
