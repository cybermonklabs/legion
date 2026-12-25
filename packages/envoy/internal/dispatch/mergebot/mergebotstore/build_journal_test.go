package mergebotstore_test

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// TestStagingKeepsTheTesterThatStartedIt: a staging reads back the tester that started it, and a
// staging that names none is the GitHub tester's.
func TestStagingKeepsTheTesterThatStartedIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ tester, want string }{{mergebot.TesterBuild, mergebot.TesterBuild}, {mergebot.TesterGitHub, mergebot.TesterGitHub}, {"", mergebot.TesterGitHub}} {
		s, _ := openStore(t)
		g := mergebot.Staging{Repo: "acme/widgets", ID: newID(t), Group: newID(t), BaseSHA: "base", Members: []mergebot.Member{{Number: 1, Head: "head-1"}}, StartedMode: mergebot.ModeStage, Tester: tc.tester}
		if ok, err := s.StartStaging(t.Context(), g, nil); !ok || err != nil {
			t.Fatalf("StartStaging = %v, %v", ok, err)
		}
		got, _, found, err := s.InFlightStaging(t.Context(), g.Repo)
		if err != nil || !found || got.Tester != tc.want {
			t.Fatalf("started with tester %q: read %q (found %t, %v), want %q", tc.tester, got.Tester, found, err, tc.want)
		}
	}
}

// TestStagingAfterAnotherTestersVerdictStarts: a verdict of one tester stands for the same base
// and members only under that tester, so a switch of tester tests them again.
func TestStagingAfterAnotherTestersVerdictStarts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		first, second string
		starts        bool
	}{
		{"github after a build pass", mergebot.TesterBuild, mergebot.TesterGitHub, true},
		{"build after a github pass", mergebot.TesterGitHub, mergebot.TesterBuild, true},
		{"build after a build pass", mergebot.TesterBuild, mergebot.TesterBuild, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s, _ := openStore(t)
			members := []mergebot.Member{{Number: 1, Head: "head-1"}}
			first := mergebot.Staging{Repo: "acme/widgets", ID: newID(t), Group: newID(t), BaseSHA: "base", Members: members, StartedMode: mergebot.ModeStage, Tester: row.first}
			if ok, err := s.StartStaging(t.Context(), first, nil); !ok || err != nil {
				t.Fatalf("StartStaging = %v, %v", ok, err)
			}
			if ok, err := s.EndStaging(t.Context(), first.Repo, first.ID, 0, 0, mergebot.StagingPassed, nil, nil, mergebot.ModeStage); !ok || err != nil {
				t.Fatalf("EndStaging = %v, %v", ok, err)
			}
			again := mergebot.Staging{Repo: first.Repo, ID: newID(t), Group: newID(t), BaseSHA: first.BaseSHA, Members: members, StartedMode: mergebot.ModeStage, Tester: row.second}
			if ok, err := s.StartStaging(t.Context(), again, nil); ok != row.starts || err != nil {
				t.Fatalf("StartStaging = %v, %v; want %v", ok, err, row.starts)
			}
		})
	}
}

// TestBuildJournalKeepsEachEventInOrder: the journal gives back each event of a run, in the order
// of its writes, and each event that names a Job, a refusal of no run among them.
func TestBuildJournalKeepsEachEventInOrder(t *testing.T) {
	t.Parallel()
	s, p := openStore(t)
	ctx := t.Context()
	staging := newID(t)
	at := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	events := []mergebot.BuildEvent{
		{Repo: "acme/widgets", Staging: staging, Push: 1, Kind: mergebot.BuildJobIntent, Job: "mbb-1-plan", Token: "token", Role: mergebot.BuildRolePlan, At: at},
		{Repo: "acme/widgets", Staging: staging, Push: 1, Kind: mergebot.BuildJobCreated, Job: "mbb-1-plan", UID: "uid-1", At: at.Add(time.Second)},
		{Repo: "acme/widgets", Staging: staging, Push: 1, Kind: mergebot.BuildPodEnd, Job: "mbb-1-plan",
			Pod: &mergebot.BuildPod{Name: "p", UID: "uid-p", OwnerUID: "uid-w", Phase: "Succeeded", Ended: []mergebot.BuildContainerEnd{{Name: "test", Message: "LEGION_REMOTE_TEST_EXIT=0\n"}}}},
		{Repo: "acme/widgets", Staging: staging, Push: 2, Kind: mergebot.BuildJobIntent, Job: "mbb-2-plan", Token: "token-2", Role: mergebot.BuildRolePlan},
		{Repo: "acme/widgets", Kind: mergebot.BuildRefusal, Job: "mbb-1-plan", Labels: map[string]string{"k": "v"}, Reason: "not Dispatch's"},
	}
	for _, e := range events {
		if err := s.AppendBuildEvent(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	run, err := s.BuildEvents(ctx, "acme/widgets", staging, 1)
	if err != nil || len(run) != 3 || run[0].Kind != mergebot.BuildJobIntent || run[1].UID != "uid-1" || run[2].Pod == nil || run[2].Pod.Ended[0].Message != "LEGION_REMOTE_TEST_EXIT=0\n" {
		t.Fatalf("run events %+v, %v", run, err)
	}
	if !run[0].At.Equal(at) || run[2].At.IsZero() {
		t.Fatalf("times %v and %v: want the written time, and the recorded time where none was written", run[0].At, run[2].At)
	}
	job, err := s.BuildJobEvents(ctx, "acme/widgets", "mbb-1-plan")
	if err != nil || len(job) != 4 || job[3].Kind != mergebot.BuildRefusal || job[3].Labels["k"] != "v" {
		t.Fatalf("job events %+v, %v", job, err)
	}
	var staged *string
	if err := p.QueryRow(ctx, `select staging::text from merge_bot_build_journal where kind='refusal'`).Scan(&staged); err != nil || staged != nil {
		t.Fatalf("the refusal's staging is %v (%v), want none", staged, err)
	}
	if _, err := p.Exec(ctx, `insert into merge_bot_build_journal(repo,kind,job,payload) values('acme/widgets','other','j','{}')`); err == nil {
		t.Fatal("the journal took an event of an unknown kind")
	}
	if _, err := p.Exec(ctx, `update merge_bot_build_journal set job='changed' where kind='refusal'`); err == nil {
		t.Fatal("the journal let a row change")
	}
	if _, err := p.Exec(ctx, `delete from merge_bot_build_journal where kind='refusal'`); err == nil {
		t.Fatal("the journal let a row be deleted")
	}
}

func TestBuildJournalWritesAWatchVersionOncePerStream(t *testing.T) {
	t.Parallel()
	s, _ := openStore(t)
	ctx := t.Context()
	event := mergebot.BuildEvent{Repo: "acme/widgets", Staging: newID(t), Push: 1, Kind: mergebot.BuildWorkerWatch,
		Job: "mbb-1-plan", Worker: "west", WatchResource: mergebot.BuildWatchPods,
		Watch: &mergebot.BuildWatchBatch{Version: "version-7"}}
	other := event
	other.Worker = "central"
	next := event
	next.Watch = &mergebot.BuildWatchBatch{Version: "version-8"}
	snapshot := event
	snapshot.Watch = &mergebot.BuildWatchBatch{Version: "version-7", Snapshot: true}
	pod := event
	pod.UID = "pod-1"
	for _, row := range []mergebot.BuildEvent{event, event, other, next, snapshot, snapshot, pod, pod} {
		if err := s.AppendBuildEvent(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.BuildEvents(ctx, event.Repo, event.Staging, event.Push)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 5 || got[0].Worker != "west" || got[1].Worker != "central" || got[2].Watch.Version != "version-8" ||
		!got[3].Watch.Snapshot || got[4].UID != "pod-1" {
		t.Fatalf("watch journal has %+v, want one observation for each worker and cursor", got)
	}
}

func TestBuildJournalReservesEachPartForOneSubmitter(t *testing.T) {
	t.Parallel()
	s, _ := openStore(t)
	ctx := t.Context()
	part := mergebot.BuildEvent{Repo: "acme/widgets", Staging: newID(t), Push: 1, Kind: mergebot.BuildJobIntent,
		Job: "mbb-1-p1", Role: mergebot.BuildRolePart, Part: 1, Token: "first"}
	if err := s.AppendBuildEvent(ctx, part); err != nil {
		t.Fatal(err)
	}
	rival := part
	rival.Job, rival.Token = "mbb-rival-p1", "rival"
	if err := s.AppendBuildEvent(ctx, rival); !errors.Is(err, mergebot.ErrBuildJobIntentExists) {
		t.Fatalf("a second submitter got %v, want the existing launch intent error", err)
	}
	rival.Part = 2
	if err := s.AppendBuildEvent(ctx, rival); err != nil {
		t.Fatalf("another part still needs its own slot: %v", err)
	}
	rival.Part, rival.Push = 1, 2
	if err := s.AppendBuildEvent(ctx, rival); err != nil {
		t.Fatalf("a new push must be able to reserve the part: %v", err)
	}
	got, err := s.BuildEvents(ctx, part.Repo, part.Staging, part.Push)
	if err != nil || len(got) != 2 || got[0].Token != "first" || got[1].Part != 2 {
		t.Fatalf("claimed part slots = %+v, %v", got, err)
	}
}
