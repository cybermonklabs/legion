package cireconcile

import (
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
	lateStarted   = "2026-11-05T02:50:00Z"
	lateEnded     = "2026-11-05T02:52:00Z"
	lateCompleted = "2026-11-05T02:52:30Z"
)

func lateRun(name string, id uint64, started, ended string) contracts.CIObservation {
	return contracts.CIObservation{
		Owner: gitHubOwner, Repo: gitHubName, Number: pullNumber, SHA: headSHA,
		AppID: contracts.GithubActionsAppID, CheckName: name, CheckRunID: id, SuiteID: lateSuite,
		URL:    fmt.Sprintf("https://github.com/%s/runs/%d", gitHubRepository, id),
		Status: "completed", Conclusion: "success", StartedAt: started, CompletedAt: ended, ObservedAt: ended,
	}
}

func lateListedRun(id int64, name, status, conclusion, started, ended string) object {
	run := object{
		"id": id, "name": name, "status": status, "head_sha": headSHA, "started_at": started,
		"html_url": fmt.Sprintf("https://github.com/%s/runs/%d", gitHubRepository, id),
		"app":      object{"id": githubActionsApp, "slug": "github-actions"}, "check_suite": object{"id": 23101},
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
	suite["app"] = object{"id": githubActionsApp, "slug": "github-actions"}
	suite["latest_check_runs_count"] = count
	if conclusion == "" {
		delete(suite, "conclusion")
	}
	return listsPulls(suite, gitHubRepository, 7)
}

func lateCarried() []object {
	return []object{
		lateListedRun(201, "build", "completed", "success", lateStarted, lateEnded),
		lateListedRun(202, "lint", "completed", "success", lateStarted, lateEnded),
	}
}

func (h *harness) foldHeld(observation contracts.CIObservation) {
	h.t.Helper()
	observation.Number = ""
	testwait.Until(h.t, fmt.Sprintf("the listener to fold run %d of suite %s onto the record held", observation.CheckRunID, observation.SuiteID), func() (string, bool) {
		heads, err := h.listener.RecordHeld(h.ctx, observation)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%d heads", len(heads)), len(heads) > 0
	})
}

func (h *harness) lateOutcome(settlements *nats.Subscription, answer bool, span time.Duration, after func(h *harness, now time.Time)) (string, int) {
	h.t.Helper()
	passes := 0
	began := h.ciClock.Now()
	until := began.Add(span)
	for h.ciClock.Now().Before(until) {
		waiting, _, err := settlements.Pending()
		if err != nil {
			h.t.Fatalf("read the settlements waiting: %v", err)
		}
		if waiting > 0 {
			sum := h.settlement(settlements, "the late completion's head")
			colour := "green"
			if sum.Failed.Count > 0 {
				colour = "red"
			}
			return fmt.Sprintf("published %s (%d passed, %d failed) %s after the first verify read", colour, sum.Passed.Count, sum.Failed.Count, h.ciClock.Now().Sub(began)), passes
		}
		if answer {
			if after != nil {
				after(h, h.ciClock.Now())
			}
			h.verifyPass()
			passes++
		}
		if !h.driveLoop(h.loopStep()) {
			h.ciClock.Advance(listenerTick)
		}
	}
	return fmt.Sprintf("nothing published in %s", span), passes
}

// With ENVOY_CI_VERIFY on, as production runs it, attempt 1's late completion of a GitHub Actions
// suite, stamped with attempt 2, makes the listener ask Dispatch to verify the head, and Dispatch's
// verify read lists the commit's check runs and suites from GitHub before anything is published.
// Each row reaches the stamp 2 first, then answers the verification from a fake GitHub: (a) GitHub
// already lists attempt 2's new job, running, or red with the suite completed red; (b) GitHub does
// not list the new job, with the suite in progress and quiet for more than two minutes, or changed
// ten seconds before the read and the job never coming, or coming five seconds later; (c) Dispatch
// does not answer. Only the forms where GitHub never lists the job may publish the head green.
func TestALateCompletionOfAttemptOneIsVerifiedBeforeItSettles(t *testing.T) {
	t.Parallel()
	ago := func(now time.Time, d time.Duration) string { return now.Add(-d).UTC().Format(time.RFC3339) }
	rows := []struct {
		name      string
		github    func(h *harness, now time.Time)
		after     func(h *harness, now time.Time)
		answer    bool
		span      time.Duration
		mayBeGood bool
	}{
		{"(a) the new job listed running", func(h *harness, now time.Time) {
			h.github.setCheckRuns(gitHubRepository, headSHA, append(lateCarried(), lateListedRun(203, "test", "in_progress", "", ago(now, 30*time.Second), ""))...)
			h.github.setCheckSuites(gitHubRepository, headSHA, lateListedSuite("in_progress", "", 3, ago(now, 30*time.Second)))
		}, nil, true, 10 * time.Minute, false},
		{"(a) the new job listed red, the suite completed red", func(h *harness, now time.Time) {
			h.github.setCheckRuns(gitHubRepository, headSHA, append(lateCarried(), lateListedRun(203, "test", "completed", "failure", ago(now, 90*time.Second), ago(now, 10*time.Second)))...)
			h.github.setCheckSuites(gitHubRepository, headSHA, lateListedSuite("completed", "failure", 3, ago(now, 10*time.Second)))
		}, nil, true, 10 * time.Minute, false},
		{"(b) no new job at GitHub, the suite quiet for ten minutes", func(h *harness, now time.Time) {
			h.github.setCheckRuns(gitHubRepository, headSHA, lateCarried()...)
			h.github.setCheckSuites(gitHubRepository, headSHA, lateListedSuite("in_progress", "", 2, ago(now, 10*time.Minute)))
		}, nil, true, 10 * time.Minute, true},
		{"(b) no new job at GitHub, the suite changed ten seconds before, the job never comes", func(h *harness, now time.Time) {
			h.github.setCheckRuns(gitHubRepository, headSHA, lateCarried()...)
			h.github.setCheckSuites(gitHubRepository, headSHA, lateListedSuite("in_progress", "", 2, ago(now, 10*time.Second)))
		}, nil, true, 10 * time.Minute, true},
		{"(b) no new job at GitHub at the first read, the job comes running five seconds later", func(h *harness, now time.Time) {
			h.github.setCheckRuns(gitHubRepository, headSHA, lateCarried()...)
			h.github.setCheckSuites(gitHubRepository, headSHA, lateListedSuite("in_progress", "", 2, ago(now, 10*time.Second)))
		}, func() func(h *harness, now time.Time) {
			var first time.Time
			return func(h *harness, now time.Time) {
				if first.IsZero() {
					first = now
				}
				if now.Sub(first) >= 5*time.Second {
					h.github.setCheckRuns(gitHubRepository, headSHA, append(lateCarried(), lateListedRun(203, "test", "in_progress", "", ago(now, time.Second), ""))...)
					h.github.setCheckSuites(gitHubRepository, headSHA, lateListedSuite("in_progress", "", 3, ago(now, time.Second)))
				}
			}
		}(), true, 10 * time.Minute, false},
		{"(c) Dispatch does not answer", func(h *harness, now time.Time) {
			h.github.setCheckRuns(gitHubRepository, headSHA, lateCarried()...)
			h.github.setCheckSuites(gitHubRepository, headSHA, lateListedSuite("in_progress", "", 2, ago(now, 10*time.Second)))
		}, nil, false, 70 * time.Minute, false},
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
				row.github(h, h.ciClock.Now())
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
					row.github(h, h.ciClock.Now())
					from := h.github.count()
					h.verifyPass()
					passes++
					reads := len(h.github.sincePath(from, checkRunsPath)) + len(h.github.sincePath(from, checkSuitesPath))
					state, _, _ := h.record()
					holdsNewJob := false
					for _, check := range state.Checks {
						holdsNewJob = holdsNewJob || check.CheckRunID == 203
					}
					switch {
					case reads == 0:
						t.Fatalf("the verify pass read nothing of the head from GitHub")
					case state.VerifiedRev >= request.Revision:
						answered = fmt.Sprintf("answered, stamped verified at %d", state.VerifiedRev)
					case state.VerifyHeldRev >= request.Revision:
						answered = fmt.Sprintf("held at %d: GitHub still runs the suite", state.VerifyHeldRev)
					case holdsNewJob:
						answered = "answered by writing the new job's run onto the record"
					default:
						t.Fatalf("the verify pass made %d reads and neither stamped, held nor changed the record", reads)
					}
					answered += fmt.Sprintf(" (%d reads)", reads)
				}
				outcome, more := h.lateOutcome(settlements, row.answer, row.span, row.after)
				passes += more
				logs := h.loopLogs.String()
				t.Logf("OUTCOME %s | start %s | stamp 2 | %s | %s | verify passes %d | %s | unanswered lines %d, gave up %t, held lines %d",
					row.name, start, asked, answered, passes, outcome,
					strings.Count(logs, "checks verify request unanswered"), strings.Contains(logs, "checks verify gave up"),
					strings.Count(logs, "checks verify request held"))
				if !row.mayBeGood && strings.HasPrefix(outcome, "published green") {
					t.Errorf("the head was published green while GitHub lists attempt 2's new job red or running, or Dispatch never answered: %s", outcome)
				}
			})
		}
	}
}

func (h *harness) lateRecord(observations ...contracts.CIObservation) {
	h.t.Helper()
	for _, observation := range observations {
		if err := h.listener.Record(h.ctx, observation); err != nil {
			h.t.Fatalf("record run %d: %v", observation.CheckRunID, err)
		}
	}
}

func (h *harness) lateJobs(ids ...uint64) {
	h.t.Helper()
	for _, id := range ids {
		if err := h.listener.NoteJobAttempt(h.ctx, contracts.JobAttempt{Owner: gitHubOwner, Repo: gitHubName, SHA: headSHA, JobID: id, Attempt: 2}); err != nil {
			h.t.Fatalf("note job %d in attempt 2: %v", id, err)
		}
	}
}

func (h *harness) lateStart(at string) {
	h.t.Helper()
	if err := h.listener.RecordSuiteEvent(h.ctx, contracts.SuiteEventObservation{
		Owner: gitHubOwner, Repo: gitHubName, Number: pullNumber, SHA: headSHA, SuiteID: lateSuite,
		Event: "pull_request", Path: ".github/workflows/ci.yaml", RunID: "48668129", Attempt: 2, RunStartedAt: at,
	}); err != nil {
		h.t.Fatalf("record attempt 2's start: %v", err)
	}
}

func lateCompletion() contracts.CIObservation {
	return contracts.CIObservation{
		Owner: gitHubOwner, Repo: gitHubName, Number: pullNumber, SHA: headSHA, SuiteID: lateSuite, AppID: contracts.GithubActionsAppID,
		Status: "completed", Conclusion: "success", ObservedAt: lateCompleted, SuiteLatestRuns: 2,
	}
}

func (h *harness) lateDelivered() {
	h.t.Helper()
	if err := h.listener.RecordSuite(h.ctx, lateCompletion()); err != nil {
		h.t.Fatalf("record attempt 1's completion: %v", err)
	}
}

func (h *harness) lateStamp(want int, why string) cistore.State {
	h.t.Helper()
	stamped := h.waitForState("attempt 1's completion in the record", func(st cistore.State) bool {
		return st.Suites[lateSuite].Status == "completed"
	})
	if got := stamped.Suites[lateSuite].CompletedAttempt; got != want {
		h.t.Fatalf("attempt 1's completion was stamped attempt %d, want %d (%s): the row does not reach its state", got, want, why)
	}
	return stamped
}

func (h *harness) lateAnswer(request contracts.CIVerifyRequest) string {
	h.t.Helper()
	from := h.github.count()
	h.verifyPass()
	reads := len(h.github.sincePath(from, checkRunsPath)) + len(h.github.sincePath(from, checkSuitesPath))
	state, _, _ := h.record()
	switch {
	case reads == 0:
		h.t.Fatalf("the verify pass read nothing of the head from GitHub")
	case state.VerifiedRev >= request.Revision:
		return fmt.Sprintf("answered, stamped verified at %d (%d reads)", state.VerifiedRev, reads)
	case state.VerifyHeldRev >= request.Revision:
		return fmt.Sprintf("held at %d (%d reads)", state.VerifyHeldRev, reads)
	}
	return fmt.Sprintf("answered by a write that changed the record to generation %d (%d reads)", state.Generation, reads)
}

type lateForm struct {
	name     string
	build    func(h *harness)
	listed   func(h *harness, now time.Time)
	unlisted func(h *harness, now time.Time)
}

// The tester of INFRA-10001 found three more forms that publish a head green while attempt 2 of
// its GitHub Actions suite is red, with verification off: (1) attempt 2's start lies one second
// before attempt 1's completion, which completionCurrent counts as attempt 2's before it reads the
// stamp, the completion late (stamp 2) or on time (stamp 1); (2) the completion came on time, the
// start is unknown, and the same completion is delivered again once attempt 2 is known, which
// keepSuiteCounts raises to stamp 2; (3) the missing run is an old job that ran again in attempt 2,
// while the new job is on record as skipped in the completion's second. Each form runs with
// verification off, on with GitHub listing the missing run red and the suite completed red, and on
// with GitHub not listing it and the suite in progress and quiet (the control). Each row checks
// first that it reaches the state it names.
func TestTheTesterFormsOfALateCompletion(t *testing.T) {
	t.Parallel()
	ago := func(now time.Time, d time.Duration) string { return now.Add(-d).UTC().Format(time.RFC3339) }
	const before = "2026-11-05T02:52:29Z"
	attemptOne := func(h *harness) {
		h.lateRecord(lateRun("build", 101, lateStarted, lateEnded), lateRun("lint", 102, lateStarted, lateEnded))
	}
	carried := func(h *harness, names ...string) {
		for i, name := range names {
			run := lateRun(name, uint64(201+i), lateStarted, lateEnded)
			run.RunAttempt = 2
			h.foldHeld(run)
		}
	}
	newRed := func(h *harness, now time.Time) {
		h.github.setCheckRuns(gitHubRepository, headSHA, append(lateCarried(), lateListedRun(203, "test", "completed", "failure", ago(now, 90*time.Second), ago(now, 10*time.Second)))...)
		h.github.setCheckSuites(gitHubRepository, headSHA, lateListedSuite("completed", "failure", 3, ago(now, 10*time.Second)))
	}
	newUnlisted := func(h *harness, now time.Time) {
		h.github.setCheckRuns(gitHubRepository, headSHA, lateCarried()...)
		h.github.setCheckSuites(gitHubRepository, headSHA, lateListedSuite("in_progress", "", 2, ago(now, 10*time.Minute)))
	}
	skipped := lateListedRun(203, "test", "completed", "skipped", lateCompleted, lateCompleted)
	forms := []lateForm{
		{"(1) attempt 2 starts one second before the completion, the completion late", func(h *harness) {
			attemptOne(h)
			h.lateJobs(201, 203)
			carried(h, "build", "lint")
			h.lateStart(before)
			h.foldHeld(lateCompletion())
			h.lateStamp(2, "late")
		}, newRed, newUnlisted},
		{"(1) attempt 2 starts one second before the completion, the completion on time", func(h *harness) {
			attemptOne(h)
			h.lateDelivered()
			h.lateJobs(201, 203)
			h.lateStart(before)
			carried(h, "build", "lint")
			h.lateStamp(1, "on time")
		}, newRed, newUnlisted},
		{"(2) the start unknown, the completion on time and delivered again", func(h *harness) {
			attemptOne(h)
			h.lateDelivered()
			h.lateJobs(201, 203)
			carried(h, "build", "lint")
			h.lateStamp(1, "before the second delivery")
			for range 10 {
				h.driveLoop(h.loopStep())
			}
			if state, _, _ := h.record(); state.SettledEmitted || state.Claim != nil {
				h.t.Fatalf("the head was claimed or settled before the second delivery: claim %+v, settled %t", state.Claim, state.SettledEmitted)
			}
			h.lateDelivered()
			h.lateStamp(2, "after the second delivery")
		}, newRed, newUnlisted},
	}
	for _, start := range []string{"unknown", "same second"} {
		forms = append(forms, lateForm{"(3) an old job ran again with its run missing, the new job skipped, start " + start, func(h *harness) {
			attemptOne(h)
			h.lateJobs(202, 203)
			if start == "same second" {
				h.lateStart(lateCompleted)
			}
			carried(h, "build")
			skip := lateRun("test", 203, lateCompleted, lateCompleted)
			skip.Conclusion = "skipped"
			h.lateRecord(skip)
			h.foldHeld(lateCompletion())
			state := h.lateStamp(2, "late")
			for _, check := range state.Checks {
				if check.CheckRunID == 202 {
					h.t.Fatalf("the record holds lint's run of attempt 2, which the form has missing")
				}
			}
		}, func(h *harness, now time.Time) {
			h.github.setCheckRuns(gitHubRepository, headSHA,
				lateListedRun(201, "build", "completed", "success", lateStarted, lateEnded),
				lateListedRun(202, "lint", "completed", "failure", ago(now, 90*time.Second), ago(now, 10*time.Second)), skipped)
			h.github.setCheckSuites(gitHubRepository, headSHA, lateListedSuite("completed", "failure", 3, ago(now, 10*time.Second)))
		}, func(h *harness, now time.Time) {
			h.github.setCheckRuns(gitHubRepository, headSHA, lateListedRun(201, "build", "completed", "success", lateStarted, lateEnded), skipped)
			h.github.setCheckSuites(gitHubRepository, headSHA, lateListedSuite("in_progress", "", 2, ago(now, 10*time.Minute)))
		}})
	}
	for _, form := range forms {
		for _, mode := range []string{"verify off", "verify on, GitHub lists the missing run", "verify on, GitHub does not list it"} {
			t.Run(form.name+"/"+mode, func(t *testing.T) {
				t.Parallel()
				verify := mode != "verify off"
				var h *harness
				if verify {
					h = newVerifyHarness(t, verdictAppID)
				} else {
					h = newHarness(t, verdictAppID)
				}
				h.listHead()
				settlements := h.subscribe()
				github := form.unlisted
				if mode == "verify on, GitHub lists the missing run" {
					github = form.listed
				}
				github(h, h.ciClock.Now())
				form.build(h)
				asked, answered := "no verification", ""
				if verify {
					request := h.waitForRequest(0)
					asked = fmt.Sprintf("asked at revision %d", request.Revision)
					github(h, h.ciClock.Now())
					answered = h.lateAnswer(request)
				}
				outcome, passes := h.lateOutcome(settlements, verify, 10*time.Minute, nil)
				t.Logf("FORM %s | %s | %s | %s | verify passes %d | %s", form.name, mode, asked, answered, passes, outcome)
				if mode == "verify on, GitHub lists the missing run" && strings.HasPrefix(outcome, "published green") {
					t.Errorf("verification with GitHub listing the missing run red still published the head green: %s", outcome)
				}
			})
		}
	}
}
