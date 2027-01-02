package mergebot

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
)

// TestBuildServiceStartsNoJobOfAPushWhoseRunEnded: a bot can start a Job of a push from a read made
// before another bot ended the push's run, and the journal then refuses the Job's intent or its
// create (ErrBuildRunEnded), and each intent and create of the push after it, as the store does. A
// refused intent creates no Job, and the read goes on with no error; a refused create deletes the
// Job that the manager just created, by its name and UID, and the planning Job after it starts no
// create.
func TestBuildServiceStartsNoJobOfAPushWhoseRunEnded(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{BuildJobIntent, BuildJobCreated} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			r.jr.mu.Lock()
			ended := false
			r.jr.refuseAppend = func(e BuildEvent) error {
				if e.Kind == kind || ended && (e.Kind == BuildJobIntent || e.Kind == BuildJobCreated) {
					ended = true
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

// TestBuildUnendedRunKeepsNoPlanningJob: a run lost at its test limit deletes its plan Job and its
// inventory Job, which have not ended, from the manager.
func TestBuildUnendedRunKeepsNoPlanningJob(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.read()
	plans, inventories := r.jobsOf(BuildRolePlan), r.jobsOf(BuildRoleInventory)
	if len(plans) != 1 || len(inventories) != 1 {
		t.Fatalf("the first read made plan Jobs %v and inventory Jobs %v; want one of each", plans, inventories)
	}
	events, err := r.jr.BuildEvents(t.Context(), r.s.Repo, r.s.ID, r.push.N)
	if err != nil {
		t.Fatal(err)
	}
	r.tester.abandonUnended(t.Context(), r.s, r.push.N, foldBuildEvents(events))
	for role, job := range map[string]string{BuildRolePlan: plans[0], BuildRoleInventory: inventories[0]} {
		if _, found, err := r.mgr.GetJob(t.Context(), r.jobName(job)); found || err != nil {
			t.Errorf("the %s Job %s is on the manager (read error %v) after the run was lost at its test limit; want it deleted", role, r.jobName(job), err)
		}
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
