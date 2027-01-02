package mergebot

import (
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/logtest"
)

// capRun is one staging's run on a rig whose tester holds the runs of two stagings.
type capRun struct {
	s    Staging
	push StagingPush
}

// capRuns gives the rig's staging and a second one, each with one push, for one tester.
func capRuns(r *buildRig) (first, second capRun) {
	first = capRun{s: r.s, push: r.push}
	first.s.Pushes = []StagingPush{r.push}
	second = capRun{s: r.s, push: StagingPush{N: 1, Ref: "automation/merge-bot-build/y/1"}}
	second.s.ID = uuid.MustParse("01940000-0000-7000-8000-000000000002")
	second.s.Pushes = []StagingPush{second.push}
	return first, second
}

func (r *buildRig) on(c capRun) { r.s, r.push = c.s, c.push }

// startParts reads the run until its plan Job ended and the read after it sent parts, and gives
// the run's part Jobs.
func (r *buildRig) startParts(c capRun) []string {
	r.t.Helper()
	r.on(c)
	r.read()
	r.run(r.jobsOf(BuildRolePlan)[0], jobRun{objects: r.planObjects()})
	r.read()
	return r.jobsOf(BuildRolePart)
}

// endStaging ends the run's staging because its first member is no longer ready, as the bot does.
func (r *buildRig) endStaging(c capRun) {
	r.t.Helper()
	b, _ := r.bot()
	left := []StagingLeft{stagingLeft(c.s, c.s.Members[0], LeftNotReady, 0, "", nil)}
	if ended, err := b.endStaging(r.t.Context(), c.s, c.push.N, 0, StagingNotReady, left, nil); err != nil || !ended {
		r.t.Fatalf("end staging %s: %t, %v", c.s.ID, ended, err)
	}
}

func (r *buildRig) bucketReads() []string {
	r.bkt.mu.Lock()
	defer r.bkt.mu.Unlock()
	return slices.Clone(r.bkt.reads)
}

// TestBuildEndedStagingDeletesItsUnendedJobs: when a staging ends before its build run has a
// result, here because a member is no longer ready, the tester deletes the run's plan and part
// Jobs that have not ended, by the own-Jobs rules of DeleteOwnJob, so they free MaxRunningParts'
// slots for a run that the cap holds. It deletes no Job that ended and refuses a Job of the run's
// name that another sender made. The step's read of the ended staging after the end makes no
// second pass: no manager read, no second refusal.
func TestBuildEndedStagingDeletesItsUnendedJobs(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	withBuildCap(r, 2, 2)
	first, second := capRuns(r)
	parts := r.startParts(first)
	if len(parts) != 2 {
		t.Fatalf("the first run sent parts %v, want 2", parts)
	}
	own, ownUID := r.jobName(parts[0]), r.jobUID(parts[0])
	foreign, found, err := r.mgr.GetJob(t.Context(), r.jobName(parts[1]))
	if err != nil || !found {
		t.Fatalf("read part 2's Job: %t, %v", found, err)
	}
	// Another sender's Job takes part 2's name: the manager deletes Dispatch's Job, then creates it.
	r.mgr.changed(foreign, true)
	foreign.UID = "uid-other-sender"
	r.mgr.put(foreign)
	if held := r.startParts(second); len(held) != 0 {
		t.Fatalf("control: the second run sent parts %v while the first run's 2 part Jobs run, want none", held)
	}
	r.endStaging(first)
	if !slices.Equal(r.mgr.deletes, []string{own + "/" + ownUID}) {
		t.Fatalf("deletes %v after the first staging ended; want one, of its running part Job %s with the precondition on UID %s", r.mgr.deletes, own, ownUID)
	}
	if _, found, _ := r.mgr.GetJob(t.Context(), own); found {
		t.Fatal("the ended staging's running part Job is still on the manager")
	}
	if deleted := r.jr.kinds(BuildJobDeleted); len(deleted) != 1 || deleted[0].Staging != first.s.ID || deleted[0].Name != own {
		t.Fatalf("job_deleted events %+v, want one for %s in the first staging's run", deleted, own)
	}
	if job, found, _ := r.mgr.GetJob(t.Context(), foreign.Name); !found || job.UID != foreign.UID {
		t.Fatalf("the other sender's Job %s is %+v (found %t), want it left on the manager", foreign.Name, job, found)
	}
	if refusals := r.jr.kinds(BuildRefusal); len(refusals) != 1 || refusals[0].Name != foreign.Name {
		t.Fatalf("refusals %+v, want one for the other sender's Job %s", refusals, foreign.Name)
	}
	b, _ := r.bot()
	reads, events := r.mgr.managerReads(), len(r.jr.kinds(BuildRefusal))+len(r.jr.kinds(BuildJobDeleted))
	b.forgetBuild(first.s)
	if got := r.mgr.managerReads() - reads; got != 0 || len(r.jr.kinds(BuildRefusal))+len(r.jr.kinds(BuildJobDeleted)) != events {
		t.Fatalf("the step's read of the ended staging made %d manager reads and journaled refusals %+v, deletes %+v; want no second pass",
			got, r.jr.kinds(BuildRefusal), r.jr.kinds(BuildJobDeleted))
	}
	r.on(second)
	if read := r.read(); len(r.jobsOf(BuildRolePart)) != 1 {
		t.Fatalf("after the first staging ended, the second run sent %d parts (state %v, %s); want 1, the slot of the deleted Job",
			len(r.jobsOf(BuildRolePart)), read.State, read.Reason)
	}
}

// TestBuildHeldRunJournalsAndLogsTheCountAndTheCap: a run whose parts the cap holds back journals
// one parts_held event and logs one line with the count of running part Jobs, the cap and the
// parts left, each time it starts to hold parts: not at each read that still holds them, also
// after a restart.
func TestBuildHeldRunJournalsAndLogsTheCountAndTheCap(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	var logs logtest.Buffer
	r.tester.Log = slog.New(slog.NewJSONHandler(&logs, nil))
	withBuildCap(r, 2, 2)
	first, second := capRuns(r)
	parts := r.startParts(first)
	held := func(want ...[3]int) {
		t.Helper()
		var got [][3]int
		for _, e := range r.jr.kinds(BuildPartsHeld) {
			if e.Staging == second.s.ID && e.Push == second.push.N {
				got = append(got, [3]int{e.Running, e.MaxRunningParts, e.Waiting})
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("parts_held events of the second run (running, max_running_parts, waiting): %v, want %v", got, want)
		}
		var lines [][3]int
		for line := range strings.Lines(logs.String()) {
			var fields map[string]any
			if err := json.Unmarshal([]byte(line), &fields); err != nil {
				t.Fatalf("log line %q: %v", line, err)
			}
			if msg, _ := fields["msg"].(string); !strings.Contains(msg, "holds part Jobs back") || fields["staging"] != second.s.ID.String() {
				continue
			}
			number := func(key string) int {
				n, _ := fields[key].(float64)
				return int(n)
			}
			lines = append(lines, [3]int{number("running"), number("max_running_parts"), number("waiting")})
		}
		if !slices.Equal(lines, want) {
			t.Fatalf("log lines of the second run's hold (running, max_running_parts, waiting): %v, want %v; log:\n%s", lines, want, &logs)
		}
	}
	if sent := r.startParts(second); len(sent) != 0 {
		t.Fatalf("the second run sent parts %v while the first run's 2 part Jobs run, want none", sent)
	}
	held([3]int{2, 2, 2})
	r.read()
	held([3]int{2, 2, 2})
	r.restart(nil)
	r.on(second)
	if read := r.read(); read.State != BuildPending || len(r.jobsOf(BuildRolePart)) != 0 {
		t.Fatalf("the held run after a restart: state %v (%s), %d parts; want pending and none", read.State, read.Reason, len(r.jobsOf(BuildRolePart)))
	}
	held([3]int{2, 2, 2})
	r.on(first)
	r.run(parts[0], jobRun{objects: r.partObjects(1, 0, nil)})
	r.on(second)
	r.read()
	if n := len(r.jobsOf(BuildRolePart)); n != 1 {
		t.Fatalf("the second run sent %d parts after a slot freed, want 1", n)
	}
	held([3]int{2, 2, 2}, [3]int{2, 2, 1})
}

// TestBuildHeldPartsReadNoPlanOnceEveryPartIsSent: once the run's journal holds a Job of each of
// the plan's parts, here every native part of a plan with no Arm part, a read while a part runs
// reads nothing of the plan Job from the bucket.
func TestBuildHeldPartsReadNoPlanOnceEveryPartIsSent(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	withBuildCap(r, 2, 2)
	r.read()
	plan := r.jobsOf(BuildRolePlan)[0]
	planReads := func(read func() BuildRead) (BuildRead, int) {
		t.Helper()
		before := len(r.bucketReads())
		got := read()
		n := 0
		for _, object := range r.bucketReads()[before:] {
			if strings.Contains(object, "/"+plan+"/") {
				n++
			}
		}
		return got, n
	}
	r.run(plan, jobRun{objects: r.planObjects()})
	if _, n := planReads(r.read); n == 0 || len(r.jobsOf(BuildRolePart)) != 2 {
		t.Fatalf("control: the read that sent the parts read %d objects of the plan Job and sent %d parts; want the plan read and 2 parts",
			n, len(r.jobsOf(BuildRolePart)))
	}
	parts := r.jobsOf(BuildRolePart)
	r.run(parts[0], jobRun{objects: r.partObjects(1, 0, nil)})
	if read, n := planReads(r.read); read.State != BuildPending || n != 0 {
		t.Fatalf("a read while the last of every part runs: state %v (%s), %d reads of the plan Job's objects; want pending and none", read.State, read.Reason, n)
	}
	r.run(parts[1], jobRun{objects: r.partObjects(2, 0, nil)})
	if read := r.read(); read.State != BuildPassed {
		t.Fatalf("after every part ended: state %v (%s), want passed", read.State, read.Reason)
	}
}

// TestBuildHeldRunWakesAtTheEndOfAJobItDoesNotTrack: a run that the cap holds becomes due when a
// part Job of a staging that is over ends. Here the staging's part creates got no answer, so no
// delete reaches them when the staging ends, and its runs are no longer tracked.
func TestBuildHeldRunWakesAtTheEndOfAJobItDoesNotTrack(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	withBuildCap(r, 2, 2)
	first, second := capRuns(r)
	r.on(first)
	r.read()
	r.run(r.jobsOf(BuildRolePlan)[0], jobRun{objects: r.planObjects()})
	r.mgr.mu.Lock()
	r.mgr.noAnswer = true
	r.mgr.mu.Unlock()
	r.read()
	r.mgr.mu.Lock()
	r.mgr.noAnswer = false
	names := slices.Clone(r.mgr.creates[1:])
	r.mgr.mu.Unlock()
	parts := r.jobsOf(BuildRolePart)
	if len(parts) != 2 || len(names) != 2 || len(r.jr.kinds(BuildJobUnknown)) != 2 {
		t.Fatalf("the first run's part creates: intents %v, manager Jobs %v, unknown %d; want 2 of each", parts, names, len(r.jr.kinds(BuildJobUnknown)))
	}
	r.endStaging(first)
	if len(r.mgr.deletes) != 0 {
		t.Fatalf("deletes %v of Jobs whose creates got no answer", r.mgr.deletes)
	}
	r.tester.mu.Lock()
	tracked := r.tester.watchedLocked().tokens[r.token(parts[0])]
	r.tester.mu.Unlock()
	if tracked {
		t.Fatal("control: the watch still tracks a part Job of the ended staging")
	}
	if sent := r.startParts(second); len(sent) != 0 {
		t.Fatalf("the second run sent parts %v while the first staging's 2 part Jobs run, want none", sent)
	}
	if r.read(); len(r.jobsOf(BuildRolePart)) != 0 {
		t.Fatal("the held run sent a part with no Job end")
	}
	r.mgr.edit(names[0], func(j *fakeBuildJob) { j.job.Complete, j.job.CompletedAt = true, r.now })
	if read := r.read(); len(r.jobsOf(BuildRolePart)) != 1 {
		t.Fatalf("after a part Job of the ended staging ended, the held run sent %d parts (state %v, %s); want 1",
			len(r.jobsOf(BuildRolePart)), read.State, read.Reason)
	}
}
