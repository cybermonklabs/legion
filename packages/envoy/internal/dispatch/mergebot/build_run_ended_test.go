package mergebot

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// TestBuildServiceStartsNoJobOfAPushWhoseRunEnded: a bot can start a Job of a push from a read made
// before another bot ended the push's run, and the journal then refuses the Job's intent or its
// create (ErrBuildRunEnded). A refused intent creates no Job, and the read goes on with no error; a
// refused create deletes the Job that the manager just created, by its name and UID.
func TestBuildServiceStartsNoJobOfAPushWhoseRunEnded(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{BuildJobIntent, BuildJobCreated} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			r.jr.mu.Lock()
			r.jr.refuseAppend = func(e BuildEvent) error {
				if e.Kind == kind {
					return ErrBuildRunEnded
				}
				return nil
			}
			r.jr.mu.Unlock()
			r.now = r.now.Add(time.Second)
			if _, err := r.tester.Read(context.Background(), r.s, r.push, r.now); err != nil {
				t.Fatalf("the read of a push whose run ended: %v", err)
			}
			r.mgr.mu.Lock()
			defer r.mgr.mu.Unlock()
			if kind == BuildJobIntent {
				if len(r.mgr.creates) != 0 || len(r.mgr.deletes) != 0 {
					t.Fatalf("creates %v and deletes %v after a refused intent; want none", r.mgr.creates, r.mgr.deletes)
				}
				return
			}
			if len(r.mgr.creates) != 1 || len(r.mgr.jobs) != 0 || !slices.Equal(r.mgr.deletes, []string{r.mgr.creates[0] + "/uid-manager-1"}) {
				t.Fatalf("creates %v, deletes %v and Jobs %v after a refused create; want the created Job deleted by its name and UID",
					r.mgr.creates, r.mgr.deletes, slices.Collect(maps.Keys(r.mgr.jobs)))
			}
		})
	}
}

type lossCommitStagings struct {
	*buildStagings
	beforeCommit func()
}

func (s *lossCommitStagings) ObserveUnendedTest(context.Context, string, uuid.UUID, int, int64, string, string, *UnendedBuild) (bool, error) {
	s.beforeCommit()
	return true, nil
}

// TestBuildServiceDeletesTheJobOfARefusedCreateWhoseBindingIsNotRecorded: where the journal refuses
// the record of a create because the push's run ended, and then fails to record the Job's name and
// UID (BuildJobLost) too, the bot deletes the Job all the same, by the name and UID of the create's
// answer and with that UID as the delete's precondition: the answer shows that the Job is
// Dispatch's (R18), and no later step could bind its UID again, as the journal holds only the intent.
func TestBuildServiceDeletesTheJobOfARefusedCreateWhoseBindingIsNotRecorded(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	failed := 0
	r.jr.mu.Lock()
	r.jr.refuseAppend = func(e BuildEvent) error {
		switch {
		case e.Kind == BuildJobCreated:
			return ErrBuildRunEnded
		case e.Kind == BuildJobLost && e.UID != "" && failed == 0:
			failed++
			return errors.New("the journal could not record the Job's name and UID")
		}
		return nil
	}
	r.jr.mu.Unlock()
	r.now = r.now.Add(time.Second)
	_, err := r.tester.Read(context.Background(), r.s, r.push, r.now)
	r.jr.mu.Lock()
	failures := failed
	r.jr.mu.Unlock()
	r.mgr.mu.Lock()
	defer r.mgr.mu.Unlock()
	if failures != 1 || len(r.mgr.creates) != 1 {
		t.Fatalf("UNKNOWN: %d failed records of a Job's name and UID, and creates %v; want one of each (read error %v)", failures, r.mgr.creates, err)
	}
	if len(r.mgr.jobs) != 0 || !slices.Equal(r.mgr.deletes, []string{r.mgr.creates[0] + "/uid-manager-1"}) {
		t.Fatalf("deletes %v and Jobs %v after a refused create whose name and UID the journal did not record (read error %v); want the created Job deleted by its name and UID",
			r.mgr.deletes, slices.Collect(maps.Keys(r.mgr.jobs)), err)
	}
}

// TestBuildServiceRefusesTheDeleteOfAReplacedJobOfARefusedCreateWhoseBindingIsNotRecorded: where the
// bot deletes the Job of a refused create by the UID of the create's answer, as the journal failed to
// record the Job's name and UID, and the manager refuses the delete's precondition, as another Job of
// that name replaced Dispatch's, the bot journals a refusal that names the Job that stays and its UID
// (R18), as the delete of a Job whose UID the journal binds does, and deletes nothing.
func TestBuildServiceRefusesTheDeleteOfAReplacedJobOfARefusedCreateWhoseBindingIsNotRecorded(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	failed := 0
	r.jr.mu.Lock()
	r.jr.refuseAppend = func(e BuildEvent) error {
		switch {
		case e.Kind == BuildJobCreated:
			return ErrBuildRunEnded
		case e.Kind == BuildJobLost && e.UID != "" && failed == 0:
			failed++
			return errors.New("the journal could not record the Job's name and UID")
		}
		return nil
	}
	r.jr.mu.Unlock()
	r.mgr.mu.Lock()
	r.mgr.beforeDelete = func() {
		r.mgr.mu.Lock()
		defer r.mgr.mu.Unlock()
		for _, j := range r.mgr.jobs {
			j.job.UID = "uid-replacement"
		}
	}
	r.mgr.mu.Unlock()
	r.now = r.now.Add(time.Second)
	_, err := r.tester.Read(context.Background(), r.s, r.push, r.now)
	r.jr.mu.Lock()
	failures := failed
	r.jr.mu.Unlock()
	r.mgr.mu.Lock()
	creates, deletes, jobs := slices.Clone(r.mgr.creates), slices.Clone(r.mgr.deletes), len(r.mgr.jobs)
	r.mgr.mu.Unlock()
	if failures != 1 || len(creates) != 1 || !slices.Equal(deletes, []string{creates[0] + "/uid-manager-1"}) {
		t.Fatalf("UNKNOWN: %d failed records of a Job's name and UID, creates %v and deletes %v; want one of each, by the answer's UID (read error %v)", failures, creates, deletes, err)
	}
	refusals := r.jr.kinds(BuildRefusal)
	if jobs != 1 || len(refusals) != 1 || refusals[0].Name != creates[0] || refusals[0].UID != "uid-replacement" || !strings.Contains(refusals[0].Reason, "precondition") {
		t.Fatalf("Jobs %d and refusals %+v after the manager refused the fallback delete's precondition (read error %v); want the replacement kept and one refusal that names it", jobs, refusals, err)
	}
}

// TestBuildServiceLossAtTheTestLimitDeletesAJobCreatedBeforeItsCommit: a bot loses a build at its
// test limit from a read of the push's journal, and another bot can create a Job of the push after
// that read and before the loss commits. The loss deletes each Job of the journal as the loss left
// it, that Job with the others, so no Job of the lost push runs beside the next push's.
func TestBuildServiceLossAtTheTestLimitDeletesAJobCreatedBeforeItsCommit(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.read()
	if plans := r.jobsOf(BuildRolePlan); len(plans) != 1 {
		t.Fatalf("the first read made plan Jobs %v; want one", plans)
	}
	var peer string
	stagings := &lossCommitStagings{buildStagings: &buildStagings{staging: &r.s}, beforeCommit: func() {
		body := json.RawMessage(`{"metadata":{"generateName":"peer-part-","labels":{"` + rigLabel + `":"peer-token"}},` +
			`"spec":{"activeDeadlineSeconds":60,"template":{"spec":{"activeDeadlineSeconds":60}}}}`)
		name, uid, err := r.mgr.CreateJob(context.Background(), body)
		if err != nil {
			t.Errorf("the peer's create: %v", err)
			return
		}
		peer = name + "/" + uid
		for _, e := range []BuildEvent{
			{Kind: BuildJobIntent, Job: "peer-part", Role: BuildRolePart, Part: 1, Token: "peer-token"},
			{Kind: BuildJobCreated, Job: "peer-part", Name: name, UID: uid},
		} {
			e.Repo, e.Staging, e.Push, e.At = r.s.Repo, r.s.ID, r.push.N, r.now
			if err := r.jr.AppendBuildEvent(context.Background(), e); err != nil {
				t.Errorf("the peer's %s: %v", e.Kind, err)
			}
		}
	}}
	b := &Bot{Modes: Modes{r.s.Repo: ModeStage}, Stagings: stagings, BuildTester: r.tester, NewStagingTester: TesterBuild}
	s := r.s
	s.Pushes = []StagingPush{r.push}
	if lost, err := b.loseUnendedTest(context.Background(), s, r.now.Add(48*time.Hour)); !lost || err != nil {
		t.Fatalf("loseUnendedTest = %v, %v; want the build lost", lost, err)
	}
	r.mgr.mu.Lock()
	defer r.mgr.mu.Unlock()
	if peer == "" || !slices.Contains(r.mgr.deletes, peer) || len(r.mgr.jobs) != 0 {
		t.Fatalf("the loss deleted %v and left the Jobs %v; want the peer's Job %s deleted with the plan",
			r.mgr.deletes, slices.Collect(maps.Keys(r.mgr.jobs)), peer)
	}
}
