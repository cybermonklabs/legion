package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
)

func jobsOfPush(t *testing.T, r *stagingRig, s mergebot.Staging, n int, role string) map[string]string {
	t.Helper()
	keys := map[string]bool{}
	jobs := map[string]string{}
	for _, e := range buildEventsOf(t, r, s, n) {
		switch {
		case e.Kind == mergebot.BuildJobIntent && e.Role == role:
			keys[e.Job] = true
		case e.Kind == mergebot.BuildJobCreated && keys[e.Job]:
			jobs[e.Name] = e.UID
		}
	}
	return jobs
}

func wantOnManager(t *testing.T, r *stagingRig, tester *mergebot.BuildTester, jobs map[string]string, what string) {
	t.Helper()
	on := mergebot.BuildManagerJobsForTest(t, tester)
	for name, uid := range jobs {
		if on[name] != uid {
			t.Fatalf("%s: Job %s of UID %s is not on the manager, which holds %v; logs %s", what, name, uid, on, r.logs.String())
		}
	}
}

func wantJobsDeleted(t *testing.T, r *stagingRig, tester *mergebot.BuildTester, s mergebot.Staging, n int, jobs map[string]string) {
	t.Helper()
	on := mergebot.BuildManagerJobsForTest(t, tester)
	deleted := map[string]string{}
	for _, e := range buildEventsOf(t, r, s, n) {
		if e.Kind == mergebot.BuildJobDeleted {
			deleted[e.Name] = e.UID
		}
	}
	for name, uid := range jobs {
		if _, kept := on[name]; kept || deleted[name] != uid {
			t.Fatalf("Job %s of UID %s of the ended push %d: on the manager %t, UID of the journal's delete %q; want it deleted by its name and UID and the delete journaled; logs %s",
				name, uid, n, kept, deleted[name], r.logs.String())
		}
	}
}

func wantPlanOnManager(t *testing.T, r *stagingRig, tester *mergebot.BuildTester, s mergebot.Staging, n int) map[string]string {
	t.Helper()
	plan := jobsOfPush(t, r, s, n, mergebot.BuildRolePlan)
	if len(plan) != 1 {
		t.Fatalf("push %d has the plan Jobs %v; want one; logs %s", n, plan, r.logs.String())
	}
	wantOnManager(t, r, tester, plan, fmt.Sprintf("the plan Job of push %d", n))
	return plan
}

func queuedPartsRig(t *testing.T) (*stagingRig, *mergebot.BuildTester, mergebot.Staging, map[string]string) {
	t.Helper()
	r, tester, _, s := sentBuildRig(t)
	if err := mergebot.CompleteBuildPlanForTest(t, tester, s, s.Pushes[0], r.dbTimeAgo(t, "10 hours")); err != nil {
		t.Fatalf("the read after the plan Job completed: %v", err)
	}
	parts := jobsOfPush(t, r, s, 1, mergebot.BuildRolePart)
	if len(parts) == 0 {
		t.Fatalf("UNKNOWN: the push has no part Job, so no row can see one deleted; logs %s", r.logs.String())
	}
	wantOnManager(t, r, tester, parts, "a queued part Job")
	r.ageSend(t, s, 1, "10 hours")
	return r, tester, s, parts
}

func unansweredPartsRig(t *testing.T, age string) (*stagingRig, *mergebot.BuildTester, mergebot.Staging, map[string]string, map[string]string) {
	t.Helper()
	r, tester, _, s := sentBuildRig(t)
	mergebot.AnswerNoBuildCreatesForTest(t, tester, true)
	if err := mergebot.CompleteBuildPlanForTest(t, tester, s, s.Pushes[0], r.dbTimeAgo(t, age)); err != nil {
		t.Logf("the read after the plan Job completed, whose part Jobs' creates got no answer: %v", err)
	}
	mergebot.AnswerNoBuildCreatesForTest(t, tester, false)
	var keys []string
	unanswered := map[string]bool{}
	for _, e := range buildEventsOf(t, r, s, 1) {
		switch {
		case e.Kind == mergebot.BuildJobIntent && e.Role == mergebot.BuildRolePart:
			keys = append(keys, e.Job)
		case e.Kind == mergebot.BuildJobUnknown:
			unanswered[e.Job] = true
		}
	}
	jobs, keyOf := map[string]string{}, map[string]string{}
	for name, uid := range mergebot.BuildManagerJobsForTest(t, tester) {
		for _, key := range keys {
			if unanswered[key] && strings.HasPrefix(name, key+"-") {
				jobs[name], keyOf[name] = uid, key
			}
		}
	}
	if len(keys) == 0 || len(jobs) != len(keys) {
		t.Fatalf("UNKNOWN: the part intents %v, whose creates got no answer (%v), have the manager's Jobs %v; want one each; logs %s", keys, unanswered, jobs, r.logs.String())
	}
	return r, tester, s, jobs, keyOf
}

func stepUntilRunsAgain(t *testing.T, r *stagingRig) {
	t.Helper()
	for range 3 {
		r.step(t)
		if got := r.first(t); len(got.Pushes) >= 2 && !got.Pushes[1].SentAt.IsZero() {
			return
		}
	}
	t.Fatalf("UNKNOWN: the run whose part Jobs' creates got no answer did not end with its push run again: %+v; logs %s", r.first(t), r.logs.String())
}

type stopsAfterLoss struct {
	*mergebotstore.Store
	stop func()
}

func (s *stopsAfterLoss) ObserveUnendedTest(ctx context.Context, repo string, id uuid.UUID, n int, run int64, work, reason string, build *mergebot.UnendedBuild) (bool, error) {
	lost, err := s.Store.ObserveUnendedTest(ctx, repo, id, n, run, work, reason, build)
	if lost {
		s.stop()
	}
	return lost, err
}

type lossBeforeCreate struct {
	mergebot.BuildJournal
	lose func(context.Context) (bool, error)
	once sync.Once
	lost bool
	err  error
}

func (j *lossBeforeCreate) AppendBuildEvent(ctx context.Context, e mergebot.BuildEvent) error {
	if e.Kind == mergebot.BuildJobCreated {
		j.once.Do(func() { j.lost, j.err = j.lose(ctx) })
	}
	return j.BuildJournal.AppendBuildEvent(ctx, e)
}

// TestStagingDeletesTheJobsThatAnEndedBuildRunLeft: a Job that an ended build run left on the
// manager is deleted at a later staging step of a bot with a build tester, by its name and UID, and
// the delete is journaled, where the bot that ended the run did not delete it: the manager gave no
// answer at the loss and answers later; the bot stopped between the loss's commit and its delete,
// and a new process steps; a bot with no build tester stored the loss; the staging ended stalled; or
// the delete of a Job whose create the journal refused, as another bot's loss ended the push's run
// first, failed once. A Job whose create got no answer is found by its run token and deleted by the
// UID that the manager then gives, after its run ended, also where the manager made it only after a
// step that found none. In the rows of a loss, the Jobs are part Jobs that wait for admission, and
// the next push's plan Job stays. A staging ends stalled only while its journal holds no start of a
// Job, and a part Job is created only after the plan's admission, so the stalled row's Job is the
// plan Job, which waits for admission.
func TestStagingDeletesTheJobsThatAnEndedBuildRunLeft(t *testing.T) {
	t.Parallel()
	t.Run("the manager answers after the loss", func(t *testing.T) {
		t.Parallel()
		r, tester, s, parts := queuedPartsRig(t)
		tester = managerGivesNoAnswer(t, tester)
		r.b.BuildTester = tester
		r.step(t)
		wantRanAgain(t, r, mergebot.BuildServiceWork, mergebot.PushRunsAgain)
		wantOnManager(t, r, tester, parts, "UNKNOWN: the loss deleted a part Job although the manager gave no answer")
		mergebot.FailBuildManagerGetsForTest(t, tester, nil)
		r.step(t)
		wantJobsDeleted(t, r, tester, s, 1, parts)
		wantPlanOnManager(t, r, tester, s, 2)
	})
	t.Run("a new process after the bot stopped between the loss and its delete", func(t *testing.T) {
		t.Parallel()
		r, tester, s, parts := queuedPartsRig(t)
		workers := tester.Workers
		tester = mergebot.RestartBuildTesterWithForTest(t, tester, func(tester *mergebot.BuildTester) { tester.Workers = nil })
		r.b.BuildTester = tester
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		r.b.Stagings = &stopsAfterLoss{Store: r.s, stop: stop}
		r.evaluate(t, r.b)
		mergebot.StagingStepForTest(ctx, r.b, stagingRepo)
		r.b.Stagings = r.s
		if got := r.first(t); len(got.Pushes) == 0 || !slices.Equal(got.Pushes[0].Cancelled, []string{mergebot.BuildServiceWork}) {
			t.Fatalf("UNKNOWN: the loss did not commit before the bot stopped: %+v; logs %s", got, r.logs.String())
		}
		wantOnManager(t, r, tester, parts, "UNKNOWN: the bot that stopped after the loss's commit deleted a part Job")
		tester = mergebot.RestartBuildTesterWithForTest(t, tester, func(tester *mergebot.BuildTester) { tester.Workers = workers })
		r.b.BuildTester = tester
		r.step(t)
		wantJobsDeleted(t, r, tester, s, 1, parts)
		wantPlanOnManager(t, r, tester, s, 2)
	})
	t.Run("a bot with a build tester after a bot with none stored the loss", func(t *testing.T) {
		t.Parallel()
		r, tester, s, parts := queuedPartsRig(t)
		r.b.BuildTester = nil
		r.step(t)
		wantRanAgain(t, r, mergebot.BuildServiceWork, mergebot.PushRunsAgain)
		wantOnManager(t, r, tester, parts, "UNKNOWN: a part Job was deleted while no bot had a build tester")
		r.b.BuildTester = tester
		r.step(t)
		wantJobsDeleted(t, r, tester, s, 1, parts)
		wantPlanOnManager(t, r, tester, s, 2)
	})
	t.Run("a later step after the staging ended stalled", func(t *testing.T) {
		t.Parallel()
		r, tester, _, s := sentBuildRig(t)
		plan := wantPlanOnManager(t, r, tester, s, 1)
		tester = managerGivesNoAnswer(t, tester)
		r.b.BuildTester = tester
		r.ageSend(t, s, 1, "31 minutes")
		r.step(t)
		if got, found, err := r.s.Staging(t.Context(), stagingRepo, s.ID); err != nil || !found || got.Verdict != mergebot.StagingStalled {
			t.Fatalf("the staging whose plan Job waits for admission did not end stalled: %+v, %t, %v; logs %s", got, found, err, r.logs.String())
		}
		wantOnManager(t, r, tester, plan, "UNKNOWN: the stalled end deleted the plan Job although the manager gave no answer")
		mergebot.FailBuildManagerGetsForTest(t, tester, nil)
		r.step(t)
		wantJobsDeleted(t, r, tester, s, 1, plan)
	})
	t.Run("a later step after the delete of a refused create failed", func(t *testing.T) {
		t.Parallel()
		r, tester, _, s := sentBuildRig(t)
		r.ageSend(t, s, 1, "10 hours")
		loss := &lossBeforeCreate{lose: func(ctx context.Context) (bool, error) {
			return r.s.ObserveUnendedTest(ctx, stagingRepo, s.ID, 1, 0, mergebot.BuildServiceWork, mergebot.PushRunsAgain,
				&mergebot.UnendedBuild{Result: mergebot.BuildEvent{Kind: mergebot.BuildResult, Result: "none", Reason: "the build had no result within its test limit"}})
		}}
		tester = mergebot.RestartBuildTesterWithForTest(t, tester, func(tester *mergebot.BuildTester) {
			loss.BuildJournal = tester.Journal
			tester.Journal = loss
		})
		mergebot.FailBuildManagerDeletesForTest(t, tester, errors.New("the manager gave no answer to the delete"))
		readErr := mergebot.CompleteBuildPlanForTest(t, tester, s, s.Pushes[0], r.dbTimeAgo(t, "10 hours"))
		if !loss.lost || loss.err != nil {
			t.Fatalf("UNKNOWN: another bot's loss did not commit between a part Job's intent and the record of its create: %t, %v", loss.lost, loss.err)
		}
		if readErr == nil {
			t.Fatal("UNKNOWN: the delete of the refused create did not fail, so the row sees no second try")
		}
		var keys []string
		for _, e := range buildEventsOf(t, r, s, 1) {
			if e.Kind == mergebot.BuildJobIntent && e.Role == mergebot.BuildRolePart {
				keys = append(keys, e.Job)
			}
		}
		refused := map[string]string{}
		for name, uid := range mergebot.BuildManagerJobsForTest(t, tester) {
			if slices.ContainsFunc(keys, func(key string) bool { return strings.HasPrefix(name, key+"-") }) {
				refused[name] = uid
			}
		}
		if len(refused) != 1 || len(jobsOfPush(t, r, s, 1, mergebot.BuildRolePart)) != 0 {
			t.Fatalf("the manager holds the part Jobs %v, of the intents %v; want the one Job whose create the journal refused; logs %s", refused, keys, r.logs.String())
		}
		mergebot.FailBuildManagerDeletesForTest(t, tester, nil)
		r.b.BuildTester = tester
		r.step(t)
		wantJobsDeleted(t, r, tester, s, 1, refused)
	})
	t.Run("a later step after a create that got no answer", func(t *testing.T) {
		t.Parallel()
		r, tester, s, jobs, _ := unansweredPartsRig(t, "10 hours")
		stepUntilRunsAgain(t, r)
		r.step(t)
		wantJobsDeleted(t, r, tester, s, 1, jobs)
		wantPlanOnManager(t, r, tester, s, 2)
	})
	t.Run("a later step after the manager made the Job of a create that got no answer", func(t *testing.T) {
		t.Parallel()
		r, tester, s, jobs, keyOf := unansweredPartsRig(t, "1 minute")
		var late []mergebot.BuildJob
		for name := range jobs {
			late = append(late, mergebot.RemoveBuildJobForTest(t, tester, name))
		}
		stepUntilRunsAgain(t, r)
		r.step(t)
		for _, e := range buildEventsOf(t, r, s, 1) {
			if e.Kind == mergebot.BuildRefusal && slices.Contains(slices.Collect(maps.Values(keyOf)), e.Job) {
				t.Fatalf("the bot gave up on the Job of the create %s, which got no answer a minute before, while the manager could still make it: %+v", e.Job, e)
			}
		}
		for _, job := range late {
			mergebot.PutBuildJobForTest(t, tester, job)
		}
		r.step(t)
		wantJobsDeleted(t, r, tester, s, 1, jobs)
	})
}

// TestStagingJobCleanupLeavesALandedStagingsJobs: the bots delete no Job of a landed staging: not
// the Jobs of its tested push, whose run passed, nor its main build's plan Job and part Jobs, which
// wait for admission, as the main build's push comes after the staging's last.
func TestStagingJobCleanupLeavesALandedStagingsJobs(t *testing.T) {
	r, g := newLandingRig(t)
	r.landSteps(t, g, 4)
	if !landed(t, r) {
		t.Fatalf("the staging did not land: %+v; logs %s", r.first(t), r.logs.String())
	}
	s := r.first(t)
	last := s.Pushes[len(s.Pushes)-1].N
	tested := jobsOfPush(t, r, s, last, mergebot.BuildRolePlan)
	maps.Copy(tested, jobsOfPush(t, r, s, last, mergebot.BuildRolePart))
	if len(tested) < 2 {
		t.Fatalf("UNKNOWN: the landed staging's tested push has the Jobs %v; want its plan and parts", tested)
	}
	tester := r.b.BuildTester
	r.step(t)
	intents, err := r.s.MainBuildIntents(t.Context(), stagingRepo, s.ID)
	if err != nil || len(intents) != 1 {
		t.Fatalf("main build intents = %+v, %v; want one", intents, err)
	}
	main := intents[0]
	mainJobs := wantPlanOnManager(t, r, tester, s, main.Push)
	onMain := mergebot.Staging{Repo: stagingRepo, ID: s.ID, SHA: main.MainCommit, BaseSHA: main.MainBase, Tree: main.MainTree}
	if err := mergebot.CompleteBuildPlanForTest(t, tester, onMain, mergebot.StagingPush{N: main.Push, Ref: "refs/heads/main"}, time.Now().UTC()); err != nil {
		t.Fatalf("the main build's read after its plan Job completed: %v", err)
	}
	parts := jobsOfPush(t, r, s, main.Push, mergebot.BuildRolePart)
	if len(parts) == 0 {
		t.Fatalf("UNKNOWN: the main build has no part Job; logs %s", r.logs.String())
	}
	maps.Copy(mainJobs, parts)
	r.step(t)
	r.step(t)
	wantOnManager(t, r, tester, tested, "a Job of the landed staging's tested push, whose run passed")
	wantOnManager(t, r, tester, mainJobs, "a Job of the landed staging's main build")
	for _, n := range []int{last, main.Push} {
		for _, e := range buildEventsOf(t, r, s, n) {
			if e.Kind == mergebot.BuildJobDeleted || e.Kind == mergebot.BuildRefusal {
				t.Fatalf("push %d of the landed staging journals %s of Job %s; want none", n, e.Kind, e.Name)
			}
		}
	}
}

// TestStagingJobCleanupRefusesAJobOfTheSameNameWithAnotherUID: where the manager's Job of the name
// of a Job that an ended build run left has another UID than the one that the journal binds to
// Dispatch's create, the bots do not delete it and journal a refusal that names it (R18); they
// delete the run's other Jobs.
func TestStagingJobCleanupRefusesAJobOfTheSameNameWithAnotherUID(t *testing.T) {
	t.Parallel()
	r, tester, s, parts := queuedPartsRig(t)
	tester = managerGivesNoAnswer(t, tester)
	r.b.BuildTester = tester
	r.step(t)
	wantRanAgain(t, r, mergebot.BuildServiceWork, mergebot.PushRunsAgain)
	names := slices.Sorted(maps.Keys(parts))
	other := mergebot.ReplaceBuildJobForTest(t, tester, names[0])
	mergebot.FailBuildManagerGetsForTest(t, tester, nil)
	r.step(t)
	if on := mergebot.BuildManagerJobsForTest(t, tester); on[names[0]] != other {
		t.Fatalf("the manager's Job %s of UID %s, which is not the Job of Dispatch's create, is gone or changed: %v", names[0], other, on)
	}
	if !slices.ContainsFunc(buildEventsOf(t, r, s, 1), func(e mergebot.BuildEvent) bool {
		return e.Kind == mergebot.BuildRefusal && e.Name == names[0]
	}) {
		t.Fatalf("the journal holds no refusal of the delete of Job %s, whose UID changed; logs %s", names[0], r.logs.String())
	}
	rest := maps.Clone(parts)
	delete(rest, names[0])
	wantJobsDeleted(t, r, tester, s, 1, rest)
}

// TestStagingJobCleanupThatKeepsFailingHoldsNoPushBack: where each delete of the Jobs that an ended
// build run left fails, at each step, the staging's next push runs all the same: its plan Job is
// created in the step of the loss, and its admission is journaled at a later step, while the ended
// run's Jobs stay on the manager.
func TestStagingJobCleanupThatKeepsFailingHoldsNoPushBack(t *testing.T) {
	t.Parallel()
	r, tester, s, parts := queuedPartsRig(t)
	tester = managerGivesNoAnswer(t, tester)
	r.b.BuildTester = tester
	r.step(t)
	wantRanAgain(t, r, mergebot.BuildServiceWork, mergebot.PushRunsAgain)
	plan := wantPlanOnManager(t, r, tester, s, 2)
	mergebot.FailBuildManagerGetsForTest(t, tester, nil)
	mergebot.FailBuildManagerDeletesForTest(t, tester, errors.New("the manager refused the delete"))
	r.step(t)
	for name := range plan {
		mergebot.AdmitBuildJobForTest(t, tester, name)
	}
	r.step(t)
	if !slices.ContainsFunc(buildEventsOf(t, r, s, 2), func(e mergebot.BuildEvent) bool { return e.Kind == mergebot.BuildJobAdmitted }) {
		t.Fatalf("the admission of push 2's plan Job was not journaled while the deletes of push 1's Jobs failed; logs %s", r.logs.String())
	}
	wantOnManager(t, r, tester, parts, "a part Job whose deletes fail")
	deletes := mergebot.BuildDeletesForTest(t, tester)
	for name, uid := range parts {
		if !slices.Contains(deletes, name+"/"+uid) {
			t.Fatalf("UNKNOWN: the manager was sent no delete of Job %s of UID %s (deletes %v), so no cleanup failed in this control", name, uid, deletes)
		}
	}
}

// TestStagingJobCleanupRefusesAnUnansweredCreateWhoseRunTokenTwoJobsCarry: where the manager holds
// two Jobs that carry the run token of a create that got no answer, Dispatch's Job and a copy of it
// under another name, the bots cannot tell which one the create made: they delete neither, and
// journal a refusal of the create's run key (R18). They delete the Jobs of the run's other
// unanswered creates.
func TestStagingJobCleanupRefusesAnUnansweredCreateWhoseRunTokenTwoJobsCarry(t *testing.T) {
	t.Parallel()
	r, tester, s, jobs, keyOf := unansweredPartsRig(t, "10 hours")
	name := slices.Sorted(maps.Keys(jobs))[0]
	copied := "copied-" + name
	copyUID := mergebot.CopyBuildJobForTest(t, tester, name, copied)
	stepUntilRunsAgain(t, r)
	r.step(t)
	if on := mergebot.BuildManagerJobsForTest(t, tester); on[name] != jobs[name] || on[copied] != copyUID {
		t.Fatalf("the manager holds %v; want Job %s of UID %s and its copy %s of UID %s kept; logs %s", on, name, jobs[name], copied, copyUID, r.logs.String())
	}
	if !slices.ContainsFunc(buildEventsOf(t, r, s, 1), func(e mergebot.BuildEvent) bool {
		return e.Kind == mergebot.BuildRefusal && e.Job == keyOf[name]
	}) {
		t.Fatalf("the journal holds no refusal of the create %s, whose run token two Jobs carry; logs %s", keyOf[name], r.logs.String())
	}
	rest := maps.Clone(jobs)
	delete(rest, name)
	wantJobsDeleted(t, r, tester, s, 1, rest)
}
