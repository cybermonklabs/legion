package mergebot

import (
	"context"
	"errors"
	"slices"
	"testing"
)

// TestMergeBotDeletesOnlyItsOwnJobs is c-own-jobs: Dispatch deletes, and cancels by a delete, only
// the Job that its journal binds to its own create (spec R18).
func TestMergeBotDeletesOnlyItsOwnJobs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	own := func(t *testing.T) (*buildRig, string) {
		r := newBuildRig(t)
		r.read()
		// The name the API server gave the plan Job, which a delete names.
		return r, r.jobName(r.jobsOf(BuildRolePlan)[0])
	}
	uidOf := func(r *buildRig, name string) string {
		job, _, _ := r.mgr.GetJob(ctx, name)
		return job.UID
	}
	refused := func(t *testing.T, r *buildRig, name string, err error) {
		t.Helper()
		if !errors.Is(err, ErrBuildJobRefused) {
			t.Fatalf("delete of %s: %v, want a refusal", name, err)
		}
		if len(r.mgr.deletes) != 0 {
			t.Fatalf("a refused delete reached the API server: %v", r.mgr.deletes)
		}
		refusals := r.jr.kinds(BuildRefusal)
		if len(refusals) != 1 || refusals[0].Name != name {
			t.Fatalf("refusals %+v, want one record naming %s", refusals, name)
		}
	}
	t.Run("own_job_deleted", func(t *testing.T) {
		t.Parallel()
		r, name := own(t)
		uid := uidOf(r, name)
		if err := r.tester.DeleteOwnJob(ctx, r.s.Repo, name); err != nil {
			t.Fatal(err)
		}
		if len(r.mgr.deletes) != 1 || r.mgr.deletes[0] != name+"/"+uid {
			t.Fatalf("deletes %v, want one with the precondition on UID %s", r.mgr.deletes, uid)
		}
		if _, found, _ := r.mgr.GetJob(ctx, name); found {
			t.Fatal("Dispatch's own Job is still on the manager")
		}
	})
	t.Run("own_job_cancelled", func(t *testing.T) {
		t.Parallel()
		r, name := own(t)
		uid := uidOf(r, name)
		inventory := r.jobName(r.jobsOf(BuildRoleInventory)[0])
		want := []string{name + "/" + uid, inventory + "/" + uidOf(r, inventory)}
		r.now = r.now.Add(61 * r.tester.Settings.AdmitLimit / 60)
		wantNoResult(t, r.read(), "not admitted")
		if !slices.Equal(r.mgr.deletes, want) {
			t.Fatalf("deletes %v, want the cancel as one delete of each of the run's Jobs with the precondition on its UID: %v", r.mgr.deletes, want)
		}
	})
	t.Run("other_sender_job_refused", func(t *testing.T) {
		t.Parallel()
		r, _ := own(t)
		r.mgr.put(BuildJob{Name: "legion-rt-someone", UID: "uid-someone", Labels: map[string]string{"legion-remote-test/run": "x"}})
		refused(t, r, "legion-rt-someone", r.tester.DeleteOwnJob(ctx, r.s.Repo, "legion-rt-someone"))
		if r.jr.kinds(BuildRefusal)[0].Labels["legion-remote-test/run"] != "x" {
			t.Fatal("the refusal does not record the Job's labels")
		}
	})
	t.Run("job_named_like_the_run_key_refused", func(t *testing.T) {
		t.Parallel()
		r, _ := own(t)
		run := r.jobsOf(BuildRolePlan)[0]
		r.mgr.put(BuildJob{Name: run, UID: "uid-other-sender", Labels: map[string]string{rigLabel: r.token(run)}})
		refused(t, r, run, r.tester.DeleteOwnJob(ctx, r.s.Repo, run))
	})
	t.Run("same_name_other_uid_refused", func(t *testing.T) {
		t.Parallel()
		r, name := own(t)
		r.mgr.edit(name, func(j *fakeBuildJob) { j.job.UID = "uid-same-name-other-sender" })
		refused(t, r, name, r.tester.DeleteOwnJob(ctx, r.s.Repo, name))
	})
	t.Run("no_label_refused", func(t *testing.T) {
		t.Parallel()
		r, name := own(t)
		r.mgr.edit(name, func(j *fakeBuildJob) { delete(j.job.Labels, rigLabel) })
		refused(t, r, name, r.tester.DeleteOwnJob(ctx, r.s.Repo, name))
	})
	t.Run("journal_unread_refused", func(t *testing.T) {
		t.Parallel()
		r, name := own(t)
		r.jr.readFail = true
		refused(t, r, name, r.tester.DeleteOwnJob(ctx, r.s.Repo, name))
		if r.jr.kinds(BuildRefusal)[0].Labels[rigLabel] == "" {
			t.Fatal("the refusal does not record the Job's labels, which the manager gave")
		}
	})
}
