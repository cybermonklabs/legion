package mergebotstore_test

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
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

func TestBuildJournalClaimsEachPlanAndPartOnce(t *testing.T) {
	t.Parallel()
	s, _ := openStore(t)
	ctx := t.Context()
	const repo = "acme/widgets"
	id := newID(t)
	plan := mergebot.BuildEvent{Repo: repo, Staging: id, Push: 1, Kind: mergebot.BuildJobIntent,
		Role: mergebot.BuildRolePlan, Job: "first-plan", Token: "first-token"}
	second := plan
	second.Job, second.Token = "other-plan", "other-token"
	for _, e := range []mergebot.BuildEvent{
		plan,
		{Repo: repo, Staging: id, Push: 1, Kind: mergebot.BuildJobIntent, Role: mergebot.BuildRolePart, Part: 1, Job: "part", Token: "part-token"},
		{Repo: repo, Staging: id, Push: 2, Kind: mergebot.BuildJobIntent, Role: mergebot.BuildRolePlan, Job: "retry-plan", Token: "retry-token"},
	} {
		if err := s.AppendBuildEvent(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AppendBuildEvent(ctx, second); !errors.Is(err, mergebot.ErrBuildJobIntentExists) {
		t.Fatalf("the overlapping plan took a second launch claim: %v", err)
	}
	events, err := s.BuildEvents(ctx, repo, id, 1)
	if err != nil || len(events) != 2 || events[0].Job != plan.Job || events[0].Token != plan.Token || events[1].Part != 1 {
		t.Fatalf("the original plan and part must retain their independent identities: %+v, %v", events, err)
	}
}

// TestBuildJournalTakesEveryKindTheTesterWrites: the journal's check takes each kind of
// mergebot.BuildEventKinds, the refusal of a Job placed outside the workers among them.
func TestBuildJournalTakesEveryKindTheTesterWrites(t *testing.T) {
	t.Parallel()
	s, _ := openStore(t)
	staging := newID(t)
	kinds := slices.Clone(mergebot.BuildEventKinds)
	if !slices.Contains(kinds, mergebot.BuildJobRefused) {
		t.Errorf("the journal's kinds %v leave out %s", kinds, mergebot.BuildJobRefused)
		kinds = append(kinds, mergebot.BuildJobRefused)
	}
	for i, kind := range kinds {
		e := mergebot.BuildEvent{Repo: "acme/widgets", Staging: staging, Push: 1, Kind: kind, Job: fmt.Sprintf("job-%d", i), Role: mergebot.BuildRolePlan}
		if err := s.AppendBuildEvent(t.Context(), e); err != nil {
			t.Errorf("the journal refused an event of kind %s: %v", kind, err)
		}
	}
}

// TestUnfinishedBuildIntentsListTheRunsANewProcessWatches: a new process watches the Jobs of each
// run with no result whose staging is in flight or whose main build is recorded, and no others.
func TestUnfinishedBuildIntentsListTheRunsANewProcessWatches(t *testing.T) {
	t.Parallel()
	s, _ := openStore(t)
	ctx := t.Context()
	flight := pushedBuildStaging(t, s, "acme/widgets", false)
	landed := confirmedBuildLanding(t, s, "acme/landed")
	mainRun, found, err := s.NextMainBuild(ctx, landed.Repo)
	if err != nil || !found {
		t.Fatalf("control: NextMainBuild = %+v, %t, %v; want the landed staging's main build", mainRun, found, err)
	}
	if ok, err := s.FinishLanding(ctx, landed.Repo, landed.ID); !ok || err != nil {
		t.Fatalf("FinishLanding = %t, %v", ok, err)
	}
	intent := func(g mergebot.Staging, push int, token string) mergebot.BuildEvent {
		return mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: push, Kind: mergebot.BuildJobIntent, Job: token + "-plan", Token: token, Role: mergebot.BuildRolePlan}
	}
	for _, e := range []mergebot.BuildEvent{
		intent(flight, 1, "decided"),
		{Repo: flight.Repo, Staging: flight.ID, Push: 1, Kind: mergebot.BuildResult, Result: "none"},
		intent(flight, 2, "in-flight"),
		intent(landed, 2, "ended"),
		intent(landed, mainRun.Push, "main"),
	} {
		if err := s.AppendBuildEvent(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.UnfinishedBuildIntents(ctx)
	tokens := make([]string, len(got))
	for i, e := range got {
		tokens[i] = e.Token
	}
	if err != nil || !slices.Equal(tokens, []string{"in-flight", "main"}) {
		t.Fatalf("UnfinishedBuildIntents = %v (%+v), %v; want the in-flight staging's run with no result and the landed staging's main build", tokens, got, err)
	}
	if e := got[0]; e.Kind != mergebot.BuildJobIntent || e.Repo != flight.Repo || e.Staging != flight.ID || e.Push != 2 || e.Job != "in-flight-plan" {
		t.Fatalf("the in-flight run's intent = %+v; want its repository, staging, push and Job", e)
	}
}

// TestBuildJournalTakesANULInATerminationMessage: PostgreSQL's jsonb holds no U+0000, and a
// container's termination message can carry one, since a Job with terminationMessagePolicy
// FallbackToLogsOnError gets the end of its log there. The journal stores each NUL as U+FFFD,
// keeps a backslash and "u0000" written in the text as they are, and the run's later appends and
// reads still work.
func TestBuildJournalTakesANULInATerminationMessage(t *testing.T) {
	t.Parallel()
	s, _ := openStore(t)
	ctx := t.Context()
	const repo = "acme/widgets"
	staging := newID(t)
	end := mergebot.BuildEvent{Repo: repo, Staging: staging, Push: 1, Kind: mergebot.BuildPodEnd, Job: "mbb-1-part-1",
		Pod: &mergebot.BuildPod{Name: "p", UID: "uid-p", OwnerUID: "uid-w", Phase: "Failed",
			Ended: []mergebot.BuildContainerEnd{{Name: "test", ExitCode: 1, Message: "log tail\x00 and \\u0000 as written\n"}}}}
	if err := s.AppendBuildEvent(ctx, end); err != nil {
		t.Fatalf("the journal refused a termination message with a NUL: %v", err)
	}
	lost := mergebot.BuildEvent{Repo: repo, Staging: staging, Push: 1, Kind: mergebot.BuildJobLost, Job: "mbb-1-part-1", Reason: "after the NUL"}
	if err := s.AppendBuildEvent(ctx, lost); err != nil {
		t.Fatalf("the append after the NUL: %v", err)
	}
	run, err := s.BuildEvents(ctx, repo, staging, 1)
	if err != nil || len(run) != 2 || run[0].Pod == nil || len(run[0].Pod.Ended) != 1 || run[1].Reason != lost.Reason {
		t.Fatalf("run events %+v, %v", run, err)
	}
	if got, want := run[0].Pod.Ended[0].Message, "log tail\uFFFD and \\u0000 as written\n"; got != want {
		t.Fatalf("journaled message %q, want %q", got, want)
	}
}

// TestBuildCauseTakesANULInATestLog: a cause copies the text of a test's log, which can carry a
// NUL. RecordBuildCause journals it with U+FFFD in its place and gives back that journaled cause,
// the first time and to a later call that brings another cause.
func TestBuildCauseTakesANULInATestLog(t *testing.T) {
	t.Parallel()
	s, _ := openStore(t)
	ctx := t.Context()
	const repo = "acme/widgets"
	staging := newID(t)
	if err := s.AppendBuildEvent(ctx, mergebot.BuildEvent{Repo: repo, Staging: staging, Push: 1, Kind: mergebot.BuildResult, Result: "failed", Bound: true}); err != nil {
		t.Fatal(err)
	}
	for i, log := range []string{"FAIL\x00 here", "a later cause's log"} {
		cause := mergebot.Cause{Complete: true, Targets: []mergebot.CauseTarget{{Label: "//pkg:red_test", Log: log}}}
		got, err := s.RecordBuildCause(ctx, mergebot.BuildEvent{Repo: repo, Staging: staging, Push: 1, Cause: &cause})
		if err != nil {
			t.Fatalf("record %d, with log %q: %v", i+1, log, err)
		}
		if len(got.Targets) != 1 || got.Targets[0].Log != "FAIL\uFFFD here" {
			t.Fatalf("record %d gave back %+v, want the first cause's log with U+FFFD for the NUL", i+1, got)
		}
	}
}

func pushedBuildStaging(t *testing.T, s *mergebotstore.Store, repo string, stacked bool) mergebot.Staging {
	t.Helper()
	g := mergebot.Staging{
		Repo: repo, ID: newID(t), Group: newID(t), BaseSHA: "original-base",
		Members:     []mergebot.Member{{Number: 1, Head: "head-1"}, {Number: 2, Head: "head-2"}},
		StartedMode: mergebot.ModeLand, Tester: mergebot.TesterBuild,
	}
	if stacked {
		g.Members[1].Lower = 1
	}
	pushBuildStagingFixture(t, s, g)
	return g
}

func pushBuildStagingFixture(t *testing.T, s *mergebotstore.Store, g mergebot.Staging) {
	t.Helper()
	ctx := t.Context()
	if ok, err := s.StartStaging(ctx, g, nil); !ok || err != nil {
		t.Fatalf("StartStaging = %t, %v", ok, err)
	}
	if ok, err := s.RecordStagingBuild(ctx, g.Repo, g.ID, "stage-tip", "tested-tree", []string{"stage-first", "stage-tip"}); !ok || err != nil {
		t.Fatalf("RecordStagingBuild = %t, %v", ok, err)
	}
	for i, reason := range []string{mergebot.PushFirst, mergebot.PushOutsideCancel} {
		n := i + 1
		push := mergebot.StagingPush{N: n, Ref: fmt.Sprintf("automation/merge-bot-build/%s/%d", g.ID, n), Reason: reason}
		if ok, err := s.IntendPush(ctx, g.Repo, g.ID, i, 0, push); !ok || err != nil {
			t.Fatalf("IntendPush %d = %t, %v", n, ok, err)
		}
		if ok, err := s.MarkPushSent(ctx, g.Repo, g.ID, n); !ok || err != nil {
			t.Fatalf("MarkPushSent %d = %t, %v", n, ok, err)
		}
	}
}

func buildLandingLayers() []mergebot.MergeLayer {
	return []mergebot.MergeLayer{
		{Commit: "first-landed", Parent: "original-base", Tree: "first-tree"},
		{Commit: "last-landed", Parent: "first-landed", Tree: "tested-tree"},
	}
}

func intendBuildLanding(t *testing.T, s *mergebotstore.Store, g mergebot.Staging) int64 {
	t.Helper()
	ctx := t.Context()
	if ok, err := s.EndStaging(ctx, g.Repo, g.ID, 2, 0, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); !ok || err != nil {
		t.Fatalf("EndStaging = %t, %v", ok, err)
	}
	id, err := s.IntendMerge(ctx, g.Repo, g.ID, g.Members, g.BaseSHA)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func confirmedBuildLanding(t *testing.T, s *mergebotstore.Store, repo string) mergebot.Staging {
	t.Helper()
	g := pushedBuildStaging(t, s, repo, true)
	id := intendBuildLanding(t, s, g)
	if err := s.ConfirmMerge(t.Context(), id, buildLandingLayers(), true); err != nil {
		t.Fatal(err)
	}
	return g
}

func TestConfirmMergeJournalsMainBuildAtomically(t *testing.T) {
	t.Parallel()
	s, p := openStore(t)
	ctx := t.Context()
	g := pushedBuildStaging(t, s, "acme/widgets", true)
	id := intendBuildLanding(t, s, g)
	if _, err := p.Exec(ctx, `update merge_bot_staging_pushes set n=2147483647 where repo=$1 and staging=$2 and n=2`, g.Repo, g.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Exec(ctx, `alter table merge_bot_build_journal add constraint planted_failure check (kind <> 'main_intent')`); err != nil {
		t.Fatal(err)
	}
	layers := buildLandingLayers()
	if err := s.ConfirmMerge(ctx, id, layers, true); err == nil || !strings.Contains(err.Error(), "planted_failure") {
		t.Fatalf("ConfirmMerge with the refused journal insert = %v; want the planted failure", err)
	}
	merges, err := s.Merges(ctx, g.Repo, g.ID)
	if err != nil || len(merges) != 1 || merges[0].Action != mergebot.MergeIntended || !merges[0].ConfirmedAt.IsZero() {
		t.Fatalf("after the refused insert, Merges = %+v, %v", merges, err)
	}
	for _, layer := range merges[0].Layers {
		if layer.Commit != "" || layer.Parent != "" || layer.Tree != "" {
			t.Fatalf("after the refused insert, persisted layer = %+v", layer)
		}
	}
	if got, err := s.MainBuildIntents(ctx, g.Repo, g.ID); err != nil || len(got) != 0 {
		t.Fatalf("after the refused insert, MainBuildIntents = %+v, %v", got, err)
	}
	if ok, err := s.FinishLanding(ctx, g.Repo, g.ID); ok || err != nil {
		t.Fatalf("FinishLanding without confirmation and intent = %t, %v", ok, err)
	}
	if _, err := p.Exec(ctx, `alter table merge_bot_build_journal drop constraint planted_failure`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.ConfirmMerge(ctx, id, layers, true); err != nil {
			t.Fatal(err)
		}
	}
	for _, change := range []func(*mergebot.MergeLayer){
		func(l *mergebot.MergeLayer) { l.Commit = "other-commit" },
		func(l *mergebot.MergeLayer) { l.Parent = "other-parent" },
		func(l *mergebot.MergeLayer) { l.Tree = "other-tree" },
	} {
		other := buildLandingLayers()
		change(&other[1])
		if err := s.ConfirmMerge(ctx, id, other, true); err == nil {
			t.Fatalf("ConfirmMerge accepted a different subject: %+v", other[1])
		}
	}
	merges, err = s.Merges(ctx, g.Repo, g.ID)
	if err != nil || len(merges) != 1 || merges[0].Action != mergebot.MergeFoundDone || merges[0].ConfirmedAt.IsZero() ||
		len(merges[0].Layers) != 2 {
		t.Fatalf("after confirmation and replay, Merges = %+v, %v", merges, err)
	}
	last := merges[0].Layers[1]
	if last.Number != 2 || last.Head != "head-2" || last.Commit != "last-landed" || last.Parent != "first-landed" || last.Tree != "tested-tree" {
		t.Fatalf("persisted final layer = %+v", last)
	}
	got, found, err := s.NextMainBuild(ctx, g.Repo)
	if err != nil || !found || got.Kind != mergebot.BuildMainIntent || got.Repo != g.Repo || got.Staging != g.ID || got.Push != 2147483648 ||
		got.MainCommit != "last-landed" || got.MainBase != "first-landed" || got.MainTree != "tested-tree" ||
		!got.At.Equal(merges[0].ConfirmedAt) || got.At.Location() != time.UTC {
		t.Fatalf("NextMainBuild before closing the staging = %+v, %t, %v", got, found, err)
	}
	if ok, err := s.FinishLanding(ctx, g.Repo, g.ID); !ok || err != nil {
		t.Fatalf("FinishLanding = %t, %v", ok, err)
	}
	if ok, err := s.FinishLanding(ctx, g.Repo, g.ID); ok || err != nil {
		t.Fatalf("FinishLanding replay = %t, %v", ok, err)
	}
	var ended *time.Time
	if err := p.QueryRow(ctx, `select ended_at from merge_bot_stagings where repo=$1 and id=$2`, g.Repo, g.ID).Scan(&ended); err != nil || ended == nil {
		t.Fatalf("after FinishLanding, ended_at = %v, %v", ended, err)
	}
	intents, err := s.MainBuildIntents(ctx, g.Repo, g.ID)
	if err != nil || len(intents) != 1 || got.Staging != intents[0].Staging || got.Push != intents[0].Push {
		t.Fatalf("after confirmation and finish replays, MainBuildIntents = %+v, %v", intents, err)
	}
}

// A landing that a member left owes its main build only at its end. Until then the release before this
// one can take the landing over: it reads no departure, merges that member too, and confirms it.
func TestALandingThatAMemberLeftOwesItsMainBuildAtItsEnd(t *testing.T) {
	t.Parallel()
	s, _ := openStore(t)
	for _, tc := range []struct {
		name       string
		mergeFirst bool
	}{{"the last member leaves", true}, {"a member leaves before the last merge", false}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			g := pushedBuildStaging(t, s, "acme/"+strings.ReplaceAll(tc.name, " ", "-"), false)
			merged, gone := g.Members[0], g.Members[1]
			if !tc.mergeFirst {
				merged, gone = gone, merged
			}
			if ok, err := s.EndStaging(ctx, g.Repo, g.ID, 2, 0, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); !ok || err != nil {
				t.Fatalf("EndStaging = %t, %v", ok, err)
			}
			merge := func(m mergebot.Member, commit, parent string) error {
				id, err := s.IntendMerge(ctx, g.Repo, g.ID, []mergebot.Member{m}, parent)
				if err != nil {
					return err
				}
				return s.ConfirmMerge(ctx, id, []mergebot.MergeLayer{{Commit: commit, Parent: parent, Tree: commit + "-tree"}}, false)
			}
			leave := func() error {
				return s.RecordLandingDeparture(ctx, []mergebot.StagingLeft{{Repo: g.Repo, Staging: g.ID, Number: gone.Number, Head: gone.Head, Reason: mergebot.LeftNotReady}}...)
			}
			steps := []func() error{func() error { return merge(merged, "landed", "original-base") }, leave}
			if !tc.mergeFirst {
				slices.Reverse(steps)
			}
			for _, step := range steps {
				if err := step(); err != nil {
					t.Fatal(err)
				}
			}
			if intents, err := s.MainBuildIntents(ctx, g.Repo, g.ID); err != nil || len(intents) != 0 {
				t.Fatalf("before the landing's end, MainBuildIntents = %+v, %v; want none", intents, err)
			}
			want := "landed"
			if tc.mergeFirst {
				if err := merge(gone, "landed-too", "landed"); err != nil {
					t.Fatalf("a build that reads no departure cannot confirm the member's merge: %v", err)
				}
				want = "landed-too"
			}
			if ok, err := s.FinishLanding(ctx, g.Repo, g.ID); !ok || err != nil {
				t.Fatalf("FinishLanding = %t, %v", ok, err)
			}
			if intents, err := s.MainBuildIntents(ctx, g.Repo, g.ID); err != nil || len(intents) != 1 || intents[0].MainCommit != want {
				t.Fatalf("at the landing's end, MainBuildIntents = %+v, %v; want one of %s", intents, err, want)
			}
		})
	}
}

// A last merge that names no tree has no main build to record. FinishLanding then answers false, and the
// landing ends as failed, not with the same error at each pass.
func TestALandingWhoseLastMergeNamesNoTreeDoesNotFinish(t *testing.T) {
	t.Parallel()
	s, _ := openStore(t)
	ctx := t.Context()
	g := pushedBuildStaging(t, s, "acme/widgets", false)
	if ok, err := s.EndStaging(ctx, g.Repo, g.ID, 2, 0, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); !ok || err != nil {
		t.Fatalf("EndStaging = %t, %v", ok, err)
	}
	id, err := s.IntendMerge(ctx, g.Repo, g.ID, g.Members[:1], g.BaseSHA)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ConfirmMerge(ctx, id, []mergebot.MergeLayer{{Commit: "landed", Parent: "original-base"}}, false); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordLandingDeparture(ctx, []mergebot.StagingLeft{{Repo: g.Repo, Staging: g.ID, Number: 2, Head: "head-2", Reason: mergebot.LeftNotReady}}...); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.FinishLanding(ctx, g.Repo, g.ID); ok || err != nil {
		t.Fatalf("FinishLanding = %t, %v; want false, nil", ok, err)
	}
}

func TestMainBuildJournalRequiresLandBuildAndPush(t *testing.T) {
	t.Parallel()
	s, p := openStore(t)
	for _, tc := range []struct {
		name, sql         string
		finishWithoutMain bool
	}{
		{"stage-mode", `update merge_bot_stagings set started_mode='stage' where repo=$1 and id=$2`, true},
		{"stage-end-mode", `update merge_bot_stagings set ended_mode='stage' where repo=$1 and id=$2`, true},
		{"github-tester", `update merge_bot_stagings set tester='github' where repo=$1 and id=$2`, true},
		{"no-group-push", `delete from merge_bot_staging_pushes where repo=$1 and staging=$2`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			g := pushedBuildStaging(t, s, "acme/"+tc.name, true)
			id := intendBuildLanding(t, s, g)
			if _, err := p.Exec(ctx, tc.sql, g.Repo, g.ID); err != nil {
				t.Fatal(err)
			}
			if err := s.ConfirmMerge(ctx, id, buildLandingLayers(), true); err != nil {
				t.Fatal(err)
			}
			if ok, err := s.FinishLanding(ctx, g.Repo, g.ID); ok != tc.finishWithoutMain || err != nil {
				t.Fatalf("FinishLanding = %t, %v; want %t, nil", ok, err, tc.finishWithoutMain)
			}
			var ended bool
			if err := p.QueryRow(ctx, `select ended_at is not null from merge_bot_stagings where repo=$1 and id=$2`, g.Repo, g.ID).Scan(&ended); ended != tc.finishWithoutMain || err != nil {
				t.Fatalf("staging ended = %t, %v; want %t, nil", ended, err, tc.finishWithoutMain)
			}
			if got, err := s.MainBuildIntents(ctx, g.Repo, g.ID); len(got) != 0 || err != nil {
				t.Fatalf("MainBuildIntents = %+v, %v", got, err)
			}
		})
	}
}

func TestConfirmMergeWaitsForAllPinnedMembers(t *testing.T) {
	t.Parallel()
	s, _ := openStore(t)
	ctx := t.Context()
	g := pushedBuildStaging(t, s, "acme/widgets", false)
	if ok, err := s.EndStaging(ctx, g.Repo, g.ID, 2, 0, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); !ok || err != nil {
		t.Fatalf("EndStaging = %t, %v", ok, err)
	}
	for _, i := range []int{1, 0} {
		id, err := s.IntendMerge(ctx, g.Repo, g.ID, g.Members[i:i+1], g.BaseSHA)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.ConfirmMerge(ctx, id, buildLandingLayers()[i:i+1], false); err != nil {
			t.Fatal(err)
		}
		intents, err := s.MainBuildIntents(ctx, g.Repo, g.ID)
		want := 1 - i
		if err != nil || len(intents) != want {
			t.Fatalf("after confirming member %d, MainBuildIntents = %+v, %v; want %d", i+1, intents, err, want)
		}
	}
	intent, found, err := s.NextMainBuild(ctx, g.Repo)
	if err != nil || !found || intent.MainCommit != "last-landed" || intent.MainBase != "first-landed" || intent.MainTree != "tested-tree" {
		t.Fatalf("after all confirmations, NextMainBuild = %+v, %t, %v", intent, found, err)
	}
}

// TestALandingFinishesWithoutAMemberThatLeftItAlone: a member that left its landing alone needs no
// merge. The landing finishes on the other member's merge, and the full run on main runs at that
// merge. Where main then holds another tree than the tested tree, the group's own failures do not
// go on main's record; where it holds the tested tree, they do, also where the other member merged
// outside the landing. Where the landing fails after that merge, the departure stands and the full
// run on main stays. A member that was not ready ends the landing, so it counts: nothing finishes
// and nothing runs on main.
func TestALandingFinishesWithoutAMemberThatLeftItAlone(t *testing.T) {
	t.Parallel()
	s, p := openStore(t)
	for _, departed := range []int{1, 2} {
		for _, end := range []string{"finished", "same-tree", "failed-after-merge", "merged-outside", "not-ready"} {
			if end == "not-ready" && departed == 1 {
				continue
			}
			name := fmt.Sprintf("member-%d-%s", departed, end)
			t.Run(name, func(t *testing.T) {
				ctx := t.Context()
				g := pushedBuildStaging(t, s, "acme/"+name, false)
				ref := mergebot.BuildRunRef{Staging: g.ID, Push: 2}
				if err := s.AppendBuildEvent(ctx, mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: ref.Push, Kind: mergebot.BuildResult, Result: "failed", Bound: true}); err != nil {
					t.Fatal(err)
				}
				cause := &mergebot.Cause{Complete: true, Targets: []mergebot.CauseTarget{{Label: "//pkg:red_test"}}}
				if _, err := s.RecordBuildCause(ctx, mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: ref.Push, Cause: cause}); err != nil {
					t.Fatal(err)
				}
				if ok, err := s.EndStaging(ctx, g.Repo, g.ID, ref.Push, 0, mergebot.StagingLands, nil, nil, mergebot.ModeLand); !ok || err != nil {
					t.Fatalf("EndStaging = %t, %v", ok, err)
				}
				left, stays := g.Members[departed-1], g.Members[2-departed]
				reason := "check_not_proven"
				if end == "not-ready" {
					reason = mergebot.LeftNotReady
				}
				if err := s.RecordLandingDeparture(ctx, mergebot.StagingLeft{Repo: g.Repo, Staging: g.ID, Number: left.Number, Head: left.Head,
					Reason: reason, Test: "c-exact"}); err != nil {
					t.Fatal(err)
				}
				id, err := s.IntendMerge(ctx, g.Repo, g.ID, []mergebot.Member{stays}, g.BaseSHA)
				if err != nil {
					t.Fatal(err)
				}
				if err := s.PostedSuccess(ctx, id); err != nil {
					t.Fatal(err)
				}
				tree := "untested-tree"
				if end == "same-tree" {
					tree = "tested-tree"
				}
				if end == "merged-outside" {
					// The other member merged, with the tested tree, but not as the bot's merge lands it.
					outside := []mergebot.MergeLayer{{Number: stays.Number, Head: stays.Head, Commit: "outside-landed", Parent: g.BaseSHA, Tree: "tested-tree"}}
					if _, err := p.Exec(ctx, `update merge_bot_merges set action='failure_posted',refused_kind=$2,refused_reason='unconfirmed merge: no trailers',
						refused_at=now(),failure_posted_at=now(),layers=$3::jsonb where id=$1`, id, mergebot.RefusedMergedOutside, outside); err != nil {
						t.Fatal(err)
					}
				} else if err := s.ConfirmMerge(ctx, id, []mergebot.MergeLayer{{Commit: "only-landed", Parent: g.BaseSHA, Tree: tree}}, false); err != nil {
					t.Fatal(err)
				}
				if end == "failed-after-merge" || end == "merged-outside" {
					reason := "main moved past the group's last merge"
					if err := s.FailLanding(ctx, g.Repo, g.ID, reason); err != nil {
						t.Fatal(err)
					}
					if ok, err := s.DiscardStaging(ctx, g.Repo, g.ID, reason); !ok || err != nil {
						t.Fatalf("DiscardStaging = %t, %v", ok, err)
					}
				}
				want := map[int]string{left.Number: left.Head}
				if end == "not-ready" {
					want = map[int]string{}
				}
				if got, err := s.LandingDepartures(ctx, g.Repo, g.ID); err != nil || !maps.Equal(got, want) {
					t.Fatalf("LandingDepartures = %v, %v; want %v", got, err, want)
				}
				finished, err := s.FinishLanding(ctx, g.Repo, g.ID)
				intents, intentsErr := s.MainBuildIntents(ctx, g.Repo, g.ID)
				switch end {
				case "not-ready", "merged-outside":
					if finished || err != nil || len(intents) != 0 || intentsErr != nil {
						t.Fatalf("FinishLanding = %t, %v, MainBuildIntents = %+v, %v; want no finish and no full run on main with no confirmed merge", finished, err, intents, intentsErr)
					}
				default:
					if finished == (end == "failed-after-merge") || err != nil || intentsErr != nil || len(intents) != 1 || intents[0].MainCommit != "only-landed" ||
						intents[0].MainBase != g.BaseSHA || intents[0].MainTree != tree {
						t.Fatalf("FinishLanding = %t, %v, MainBuildIntents = %+v, %v; want the full run on main at #%d's merge, and the landing finished only where it did not fail",
							finished, err, intents, intentsErr, stays.Number)
					}
				}
				if end == "failed-after-merge" {
					if next, found, err := s.NextMainBuild(ctx, g.Repo); err != nil || !found || next.Staging != g.ID || next.MainCommit != "only-landed" {
						t.Fatalf("NextMainBuild after the failed landing = %+v, %t, %v; want the full run on main at #%d's merge", next, found, err, stays.Number)
					}
				}
				batches, err := s.PendingMainFailureRecords(ctx, g.Repo, 0, 5)
				switch end {
				case "same-tree", "merged-outside":
					commit := map[string]string{"same-tree": "only-landed", "merged-outside": "outside-landed"}[end]
					if err != nil || len(batches) != 1 || batches[0].Main || batches[0].Group != g.Group || batches[0].Commit != commit || batches[0].Tree != "tested-tree" {
						t.Fatalf("PendingMainFailureRecords = %+v, %v; want one group failure batch at %s, which holds the tested tree", batches, err, commit)
					}
				default:
					if err != nil || len(batches) != 0 {
						t.Fatalf("PendingMainFailureRecords = %+v, %v; want no group failure on a main whose tree the group did not test", batches, err)
					}
				}
			})
		}
	}
}

func TestMainBuildJournalRequiresExactPersistedConfirmations(t *testing.T) {
	t.Parallel()
	s, p := openStore(t)
	for _, tc := range []struct {
		name, layer, field string
	}{
		{"first-head", "0", "head"},
		{"last-number", "1", "number"},
		{"last-head", "1", "head"},
		{"last-commit", "1", "commit"},
		{"last-parent", "1", "parent"},
		{"last-tree", "1", "tree"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			g := confirmedBuildLanding(t, s, "acme/"+tc.name)
			if next, found, err := s.NextMainBuild(ctx, g.Repo); err != nil || !found || next.Staging != g.ID {
				t.Fatalf("before changing the persisted confirmation, NextMainBuild = %+v, %t, %v", next, found, err)
			}
			if _, err := p.Exec(ctx, `update merge_bot_merges set layers=jsonb_set(layers,$3::text[],'"9"') where repo=$1 and staging=$2`,
				g.Repo, g.ID, []string{tc.layer, tc.field}); err != nil {
				t.Fatal(err)
			}
			if next, found, err := s.NextMainBuild(ctx, g.Repo); err != nil || found {
				t.Fatalf("NextMainBuild with mismatched confirmation = %+v, %t, %v", next, found, err)
			}
			if err := s.AppendBuildEvent(ctx, mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: 3, Kind: mergebot.BuildResult,
				Result: "passed", Bound: true, MainCommit: "last-landed", MainBase: "first-landed", MainTree: "tested-tree"}); err != nil {
				t.Fatal(err)
			}
			if got, err := s.MainBuildRunsAt(ctx, g.Repo, "last-landed"); err != nil || len(got) != 0 {
				t.Fatalf("MainBuildRunsAt with mismatched confirmation = %+v, %v", got, err)
			}
		})
	}
}

func TestRecordBuildCauseUsesTheReboundResult(t *testing.T) {
	t.Parallel()
	s, _ := openStore(t)
	ctx := t.Context()
	event := mergebot.BuildEvent{Repo: "acme/widgets", Staging: newID(t), Push: 1, Kind: mergebot.BuildResult, Result: "passed"}
	if err := s.AppendBuildEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	legacy := mergebot.BuildEvent{Repo: event.Repo, Staging: event.Staging, Push: event.Push, Kind: mergebot.BuildEvidence,
		Cause: &mergebot.Cause{Unknown: "legacy cause"}}
	if err := s.AppendBuildEvent(ctx, legacy); err != nil {
		t.Fatal(err)
	}
	event.Result, event.Bound = "failed", true
	if err := s.AppendBuildEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	event.Cause = &mergebot.Cause{Unknown: "bound cause"}
	got, err := s.RecordBuildCause(ctx, event)
	if err != nil || got.Unknown != event.Cause.Unknown {
		t.Fatalf("RecordBuildCause = %+v, %v; want %q", got, err, event.Cause.Unknown)
	}
}

func TestConfirmMergeRequiresExactExistingMainIntent(t *testing.T) {
	t.Parallel()
	s, _ := openStore(t)
	for _, tc := range []struct {
		name, commit, parent, tree string
		want                       bool
	}{
		{"exact", "last-landed", "first-landed", "tested-tree", true},
		{"other-commit", "other-commit", "first-landed", "tested-tree", false},
		{"other-parent", "last-landed", "other-parent", "tested-tree", false},
		{"other-tree", "last-landed", "first-landed", "other-tree", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			g := pushedBuildStaging(t, s, "acme/"+tc.name, true)
			id := intendBuildLanding(t, s, g)
			e := mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: 3, Kind: mergebot.BuildMainIntent,
				MainCommit: tc.commit, MainBase: tc.parent, MainTree: tc.tree}
			if err := s.AppendBuildEvent(ctx, e); err != nil {
				t.Fatal(err)
			}
			if next, found, err := s.NextMainBuild(ctx, g.Repo); err != nil || found {
				t.Fatalf("NextMainBuild without confirmation = %+v, %t, %v", next, found, err)
			}
			if err := s.ConfirmMerge(ctx, id, buildLandingLayers(), true); tc.want && err != nil {
				t.Fatalf("ConfirmMerge with an exact existing intent = %v", err)
			} else if !tc.want && (err == nil || !strings.Contains(err.Error(), "different subject")) {
				t.Fatalf("ConfirmMerge with a conflicting intent = %v; want a subject mismatch", err)
			}
			merges, err := s.Merges(ctx, g.Repo, g.ID)
			if err != nil || len(merges) != 1 || (!merges[0].ConfirmedAt.IsZero()) != tc.want {
				t.Fatalf("Merges = %+v, %v; want confirmed %t", merges, err, tc.want)
			}
			if got, err := s.MainBuildIntents(ctx, g.Repo, g.ID); err != nil || len(got) != 1 ||
				got[0].MainCommit != tc.commit || got[0].MainBase != tc.parent || got[0].MainTree != tc.tree {
				t.Fatalf("MainBuildIntents = %+v, %v; want just the original intent", got, err)
			}
			if next, found, err := s.NextMainBuild(ctx, g.Repo); err != nil || found != tc.want || (found && next.Staging != g.ID) {
				t.Fatalf("NextMainBuild after confirmation = %+v, %t, %v; want pending %t", next, found, err, tc.want)
			}
		})
	}
}

func TestConfirmMergeRequiresImmutableMainSubject(t *testing.T) {
	t.Parallel()
	s, _ := openStore(t)
	for _, tc := range []struct {
		name   string
		change func(*mergebot.MergeLayer)
	}{
		{"missing-parent", func(l *mergebot.MergeLayer) { l.Parent = "" }},
		{"missing-tree", func(l *mergebot.MergeLayer) { l.Tree = "" }},
		{"self-parent", func(l *mergebot.MergeLayer) { l.Parent = l.Commit }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			g := pushedBuildStaging(t, s, "acme/"+tc.name, true)
			id := intendBuildLanding(t, s, g)
			layers := buildLandingLayers()
			tc.change(&layers[1])
			if err := s.ConfirmMerge(ctx, id, layers, true); err == nil {
				t.Fatal("ConfirmMerge accepted an incomplete or invalid main subject")
			}
			merges, err := s.Merges(ctx, g.Repo, g.ID)
			if err != nil || len(merges) != 1 || !merges[0].ConfirmedAt.IsZero() {
				t.Fatalf("Merges after the invalid subject = %+v, %v", merges, err)
			}
			if got, err := s.MainBuildIntents(ctx, g.Repo, g.ID); err != nil || len(got) != 0 {
				t.Fatalf("MainBuildIntents after the invalid subject = %+v, %v", got, err)
			}
			if err := s.ConfirmMerge(ctx, id, buildLandingLayers(), true); err != nil {
				t.Fatal(err)
			}
			if next, found, err := s.NextMainBuild(ctx, g.Repo); err != nil || !found || next.Staging != g.ID || next.Push != 3 {
				t.Fatalf("NextMainBuild after confirming with the actual subject = %+v, %t, %v", next, found, err)
			}
		})
	}
}

func TestMainBuildRunsAtRequiresFirstBoundTerminalResult(t *testing.T) {
	t.Parallel()
	s, p := openStore(t)
	cause := &mergebot.Cause{Complete: true, Targets: []mergebot.CauseTarget{{Label: "//pkg:red_test"}}}
	for _, tc := range []struct {
		name     string
		change   func(*mergebot.BuildEvent)
		accepted bool
	}{
		{name: "accepted-red", accepted: true},
		{"accepted-green", func(e *mergebot.BuildEvent) { e.Result, e.Cause = "passed", nil }, true},
		{"legacy-red", func(e *mergebot.BuildEvent) { e.Bound = false }, false},
		{"legacy-then-bound", func(e *mergebot.BuildEvent) { e.Result, e.Bound, e.Cause = "passed", false, nil }, true},
		{"other-repo", func(e *mergebot.BuildEvent) { e.Repo = "acme/other" }, false},
		{"other-commit", func(e *mergebot.BuildEvent) { e.MainCommit = "different-commit" }, false},
		{"other-base", func(e *mergebot.BuildEvent) { e.MainBase = "different-base" }, false},
		{"other-tree", func(e *mergebot.BuildEvent) { e.MainTree = "different-tree" }, false},
		{"missing-tree", func(e *mergebot.BuildEvent) { e.MainTree = "" }, false},
		{"other-staging", func(e *mergebot.BuildEvent) { e.Staging = newID(t) }, false},
		{"group-result-only", func(e *mergebot.BuildEvent) { e.Push = 2 }, false},
		{name: "stage-only"},
		{name: "missing-intent"},
		{"first-unmarked", func(e *mergebot.BuildEvent) { e.MainCommit, e.MainBase, e.MainTree = "", "", "" }, false},
		{"first-lost", func(e *mergebot.BuildEvent) { e.Result = "none" }, false},
		{name: "result-before-intent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			g := pushedBuildStaging(t, s, "acme/"+tc.name, true)
			id := intendBuildLanding(t, s, g)
			ref := mergebot.BuildRunRef{Staging: g.ID, Push: 3}
			event := mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: 3, Kind: mergebot.BuildResult, Result: "failed",
				Bound: true, MainCommit: "last-landed", MainBase: "first-landed", MainTree: "tested-tree", Cause: cause}
			first := event
			if tc.change != nil {
				tc.change(&first)
			}
			if tc.name == "result-before-intent" {
				if err := s.AppendBuildEvent(ctx, first); err != nil {
					t.Fatal(err)
				}
			}
			if tc.name == "missing-intent" {
				if _, err := p.Exec(ctx, `update merge_bot_stagings set tester='github' where repo=$1 and id=$2`, g.Repo, g.ID); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.ConfirmMerge(ctx, id, buildLandingLayers(), true); err != nil {
				t.Fatal(err)
			}
			if tc.name == "missing-intent" {
				if _, err := p.Exec(ctx, `update merge_bot_stagings set tester='build' where repo=$1 and id=$2`, g.Repo, g.ID); err != nil {
					t.Fatal(err)
				}
				if ok, err := s.FinishLanding(ctx, g.Repo, g.ID); ok || err != nil {
					t.Fatalf("FinishLanding with confirmation but no intent = %t, %v", ok, err)
				}
				if _, err := p.Exec(ctx, `update merge_bot_stagings set ended_at=clock_timestamp() where repo=$1 and id=$2`, g.Repo, g.ID); err != nil {
					t.Fatal(err)
				}
			} else if ok, err := s.FinishLanding(ctx, g.Repo, g.ID); !ok || err != nil {
				t.Fatalf("FinishLanding = %t, %v", ok, err)
			}
			if tc.name == "stage-only" {
				if _, err := p.Exec(ctx, `update merge_bot_stagings set started_mode='stage', ended_mode='stage' where repo=$1 and id=$2`, g.Repo, g.ID); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.AppendBuildEvent(ctx, first); err != nil {
				t.Fatal(err)
			}
			if tc.name == "first-unmarked" || tc.name == "legacy-then-bound" {
				if err := s.AppendBuildEvent(ctx, event); err != nil {
					t.Fatal(err)
				}
			}
			wantNext := tc.name == "other-repo" || tc.name == "other-staging" || tc.name == "group-result-only"
			if next, found, err := s.NextMainBuild(ctx, g.Repo); err != nil || found != wantNext || (found && next.Staging != g.ID) {
				t.Fatalf("NextMainBuild = %+v, %t, %v; want pending %t", next, found, err, wantNext)
			}
			var want []mergebot.BuildRunRef
			if tc.accepted {
				want = []mergebot.BuildRunRef{ref}
			}
			got, err := s.MainBuildRunsAt(ctx, g.Repo, "last-landed")
			if err != nil || !slices.Equal(got, want) {
				t.Fatalf("MainBuildRunsAt = %+v, %v; want %+v", got, err, want)
			}
			if tc.name == "first-lost" {
				other := mergebot.Staging{
					Repo: g.Repo, ID: newID(t), Group: newID(t), BaseSHA: event.MainCommit,
					Members:     []mergebot.Member{{Number: 3, Head: "head-3"}, {Number: 4, Head: "head-4", Lower: 3}},
					StartedMode: mergebot.ModeLand, Tester: mergebot.TesterBuild,
				}
				pushBuildStagingFixture(t, s, other)
				layers := []mergebot.MergeLayer{
					{Commit: "later-first", Parent: event.MainCommit, Tree: "later-first-tree"},
					{Commit: "later-last", Parent: "later-first", Tree: "later-last-tree"},
				}
				if err := s.ConfirmMerge(ctx, intendBuildLanding(t, s, other), layers, true); err != nil {
					t.Fatal(err)
				}
				if next, found, err := s.NextMainBuild(ctx, g.Repo); err != nil || !found || next.Staging != other.ID || next.Push != 3 ||
					next.MainCommit != "later-last" || next.MainBase != "later-first" || next.MainTree != "later-last-tree" {
					t.Fatalf("after the first run was lost, NextMainBuild = %+v, %t, %v; want the later squash of staging %s",
						next, found, err, other.ID)
				}
				if err := s.AppendBuildEvent(ctx, event); err != nil {
					t.Fatal(err)
				}
				if got, err := s.MainBuildRunsAt(ctx, g.Repo, event.MainCommit); err != nil || len(got) != 0 {
					t.Fatalf("a later result replaced the lost first result: MainBuildRunsAt = %+v, %v", got, err)
				}
			}
			if got, err := s.MainBuildRunsAt(ctx, g.Repo, "stage-tip"); len(got) != 0 || err != nil {
				t.Fatalf("MainBuildRunsAt for the staging tip = %+v, %v", got, err)
			}
			wantRed := 0
			if tc.name == "accepted-red" || tc.name == "legacy-then-bound" {
				wantRed = 1
			}
			batches, err := s.PendingMainFailureRecords(ctx, g.Repo, 0, 5)
			if err != nil || len(batches) != wantRed {
				t.Fatalf("PendingMainFailureRecords = %+v, %v; want %d", batches, err, wantRed)
			}
			if wantRed == 0 {
				if err := s.AcknowledgeMainFailureRecord(ctx, g.Repo, ref); !errors.Is(err, pgx.ErrNoRows) {
					t.Fatalf("acknowledge run without bound red result = %v", err)
				}
				if tc.name == "missing-intent" {
					if err := s.ConfirmMerge(ctx, id, buildLandingLayers(), true); err != nil {
						t.Fatal(err)
					}
					if got, err := s.MainBuildIntents(ctx, g.Repo, g.ID); err != nil || len(got) != 1 || got[0].MainTree != "tested-tree" {
						t.Fatalf("MainBuildIntents after replaying the exact receipt = %+v, %v", got, err)
					}
				}
				return
			}
			if batch := batches[0]; !batch.Main || batch.Run != ref || batch.Group != g.Group || batch.Commit != "last-landed" {
				t.Fatalf("pending failure batch = %+v", batch)
			}
			resultAt := 1
			if tc.name == "legacy-then-bound" {
				resultAt = 2
			}
			events, err := s.BuildEvents(ctx, g.Repo, ref.Staging, ref.Push)
			if err != nil || len(events) != resultAt+1 {
				t.Fatalf("BuildEvents = %+v, %v; want an intent and %d result events", events, err, resultAt)
			}
			if resultAt == 2 && (events[1].Bound || events[1].Kind != mergebot.BuildResult || events[1].Result != "passed") {
				t.Fatalf("legacy receipt = %+v; want the saved unbound pass", events[1])
			}
			result := events[resultAt]
			if result.Kind != mergebot.BuildResult || result.Result != "failed" || !result.Bound ||
				result.MainCommit != "last-landed" || result.MainBase != "first-landed" || result.MainTree != "tested-tree" {
				t.Fatalf("BuildEvents = %+v, %v", events, err)
			}
			for range 2 {
				if err := s.AcknowledgeMainFailureRecord(ctx, g.Repo, ref); err != nil {
					t.Fatal(err)
				}
			}
			if got, err := s.PendingMainFailureRecords(ctx, g.Repo, 0, 5); len(got) != 0 || err != nil {
				t.Fatalf("pending after acknowledgement = %+v, %v", got, err)
			}
			events, err = s.BuildEvents(ctx, g.Repo, ref.Staging, ref.Push)
			if err != nil || len(events) != resultAt+2 || !events[resultAt+1].MainFailureWritten {
				t.Fatalf("journal after repeated acknowledgement = %+v, %v", events, err)
			}
		})
	}
}

func TestMainFailureRecordsKeepGroupAndMainRunsSeparate(t *testing.T) {
	t.Parallel()
	s, _ := openStore(t)
	ctx := t.Context()
	g := confirmedBuildLanding(t, s, "acme/widgets")
	if ok, err := s.FinishLanding(ctx, g.Repo, g.ID); !ok || err != nil {
		t.Fatalf("FinishLanding = %t, %v", ok, err)
	}
	cause := &mergebot.Cause{Complete: true, Targets: []mergebot.CauseTarget{{Label: "//pkg:red_test"}}}
	for _, e := range []mergebot.BuildEvent{
		{Repo: g.Repo, Staging: g.ID, Push: 2, Kind: mergebot.BuildResult, Result: "failed", Bound: true},
		{Repo: g.Repo, Staging: g.ID, Push: 2, Kind: mergebot.BuildEvidence, Cause: cause},
		{Repo: g.Repo, Staging: g.ID, Push: 3, Kind: mergebot.BuildResult, Result: "failed",
			Bound: true, MainCommit: "last-landed", MainBase: "first-landed", MainTree: "tested-tree", Cause: cause},
	} {
		if err := s.AppendBuildEvent(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	batches, err := s.PendingMainFailureRecords(ctx, g.Repo, 0, 1)
	if err != nil || len(batches) != 1 || batches[0].Main || batches[0].Run.Push != 2 || batches[0].Tree != "tested-tree" {
		t.Fatalf("first failure page = %+v, %v", batches, err)
	}
	if err := s.AcknowledgeMainFailureRecord(ctx, g.Repo, batches[0].Run); err != nil {
		t.Fatal(err)
	}
	batches, err = s.PendingMainFailureRecords(ctx, g.Repo, batches[0].ID, 1)
	if err != nil || len(batches) != 1 || !batches[0].Main || batches[0].Run.Push != 3 || batches[0].Commit != "last-landed" {
		t.Fatalf("second failure page = %+v, %v", batches, err)
	}
}

// The first bound terminal result of a run decides its verdict (acceptedMainBuildResult orders by
// id and takes one row), so a second result for the SAME repository, staging and push cannot change
// what was already accepted. The neighbouring table proves a run is not accepted when the result
// names a different subject; this proves the other direction, which is the one an operator or a
// retrying caller can reach: appending a contradicting verdict to a run that already has one.
func TestMainBuildRunsAtKeepsTheFirstResultOfTheSameRun(t *testing.T) {
	t.Parallel()
	s, _ := openStore(t)
	cause := &mergebot.Cause{Complete: true, Targets: []mergebot.CauseTarget{{Label: "//pkg:red_test"}}}
	for _, tc := range []struct {
		name          string
		first, second string
		wantRed       int
	}{
		{name: "failed-then-passed", first: "failed", second: "passed", wantRed: 1},
		{name: "passed-then-failed", first: "passed", second: "failed", wantRed: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			g := pushedBuildStaging(t, s, "acme/"+tc.name, true)
			id := intendBuildLanding(t, s, g)
			ref := mergebot.BuildRunRef{Staging: g.ID, Push: 3}
			result := func(verdict string) mergebot.BuildEvent {
				e := mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: ref.Push, Kind: mergebot.BuildResult,
					Result: verdict, Bound: true, MainCommit: "last-landed", MainBase: "first-landed", MainTree: "tested-tree"}
				if verdict == "failed" {
					e.Cause = cause
				}
				return e
			}
			if err := s.ConfirmMerge(ctx, id, buildLandingLayers(), true); err != nil {
				t.Fatal(err)
			}
			if ok, err := s.FinishLanding(ctx, g.Repo, g.ID); !ok || err != nil {
				t.Fatalf("FinishLanding = %t, %v", ok, err)
			}
			if err := s.AppendBuildEvent(ctx, result(tc.first)); err != nil {
				t.Fatal(err)
			}
			if got, err := s.MainBuildRunsAt(ctx, g.Repo, "last-landed"); err != nil || !slices.Equal(got, []mergebot.BuildRunRef{ref}) {
				t.Fatalf("control: the first result was not accepted: MainBuildRunsAt = %+v, %v", got, err)
			}
			if err := s.AppendBuildEvent(ctx, result(tc.second)); err != nil {
				t.Fatal(err)
			}
			// Both results are journalled; only the first decides. A store that refused the second
			// write instead would pass the verdict checks below while losing the contradiction.
			events, err := s.BuildEvents(ctx, g.Repo, ref.Staging, ref.Push)
			if err != nil || len(events) != 3 || events[1].Result != tc.first || events[2].Result != tc.second {
				t.Fatalf("BuildEvents = %+v, %v; want the intent and both results in order", events, err)
			}
			if got, err := s.MainBuildRunsAt(ctx, g.Repo, "last-landed"); err != nil || !slices.Equal(got, []mergebot.BuildRunRef{ref}) {
				t.Fatalf("MainBuildRunsAt after the second result = %+v, %v", got, err)
			}
			batches, err := s.PendingMainFailureRecords(ctx, g.Repo, 0, 5)
			if err != nil || len(batches) != tc.wantRed {
				t.Fatalf("PendingMainFailureRecords = %+v, %v; want %d, decided by the first result %q",
					batches, err, tc.wantRed, tc.first)
			}
		})
	}
}

func TestGroupMainFailureRecordsRequireSuccessfulLanding(t *testing.T) {
	t.Parallel()
	s, _ := openStore(t)
	for _, tc := range []struct {
		name    string
		label   string
		confirm bool
		end     string
		want    bool
	}{
		{name: "success_posted", label: "//pkg:red_test"},
		{name: "confirmed_open", label: "//pkg:red_test", confirm: true},
		{name: "successful_terminal", label: "//pkg:red_test", confirm: true, end: "finished", want: true},
		{name: "failed_and_discarded", label: "//pkg:red_test", confirm: true, end: "discarded"},
		{name: "wrong_tree_finished", label: "//pkg:red_test", confirm: true, end: "wrong-tree"},
		{name: "empty_target_label", confirm: true, end: "finished"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			wrongTree := tc.end == "wrong-tree"
			g := pushedBuildStaging(t, s, "acme/"+tc.name, !wrongTree)
			ref := mergebot.BuildRunRef{Staging: g.ID, Push: 2}
			if err := s.AppendBuildEvent(ctx, mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: ref.Push, Kind: mergebot.BuildResult, Result: "failed", Bound: true}); err != nil {
				t.Fatal(err)
			}
			cause := &mergebot.Cause{Complete: true, Targets: []mergebot.CauseTarget{{Label: tc.label}}}
			if _, err := s.RecordBuildCause(ctx, mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: ref.Push, Cause: cause}); err != nil {
				t.Fatal(err)
			}
			if ok, err := s.EndStaging(ctx, g.Repo, g.ID, ref.Push, 0, mergebot.StagingLands, nil, nil, mergebot.ModeLand); !ok || err != nil {
				t.Fatalf("EndStaging = %t, %v", ok, err)
			}
			unit, layers, mainBefore := g.Members, buildLandingLayers(), g.BaseSHA
			wantBase, wantTree := "first-landed", "tested-tree"
			if wrongTree {
				first, err := s.IntendMerge(ctx, g.Repo, g.ID, unit[:1], mainBefore)
				if err != nil {
					t.Fatal(err)
				}
				if err := s.ConfirmMerge(ctx, first, layers[:1], false); err != nil {
					t.Fatal(err)
				}
				mainBefore, unit, layers = layers[0].Commit, unit[1:], layers[1:]
				wantBase, wantTree = "outside-main", "actual-tree"
				layers[0].Parent, layers[0].Tree = wantBase, wantTree
			}
			id, err := s.IntendMerge(ctx, g.Repo, g.ID, unit, mainBefore)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.PostedSuccess(ctx, id); err != nil {
				t.Fatal(err)
			}
			if tc.confirm {
				if err := s.ConfirmMerge(ctx, id, layers, false); err != nil {
					t.Fatal(err)
				}
			}
			switch tc.end {
			case "finished":
				if ok, err := s.FinishLanding(ctx, g.Repo, g.ID); !ok || err != nil {
					t.Fatalf("FinishLanding = %t, %v", ok, err)
				}
			case "wrong-tree":
				if ok, err := s.FinishLanding(ctx, g.Repo, g.ID); !ok || err != nil {
					t.Fatalf("FinishLanding with another tree = %t, %v; the tree difference stops nothing", ok, err)
				}
			case "discarded":
				reason := "main moved past the group's last merge"
				if err := s.FailLanding(ctx, g.Repo, g.ID, reason); err != nil {
					t.Fatal(err)
				}
				if ok, err := s.DiscardStaging(ctx, g.Repo, g.ID, reason); !ok || err != nil {
					t.Fatalf("DiscardStaging = %t, %v", ok, err)
				}
			}
			batches, err := s.PendingMainFailureRecords(ctx, g.Repo, 0, 5)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.want {
				if len(batches) != 0 {
					t.Fatalf("PendingMainFailureRecords = %+v; want no group failure batch", batches)
				}
				if tc.end == "discarded" || wrongTree {
					if err := s.AcknowledgeMainFailureRecord(ctx, g.Repo, ref); !errors.Is(err, pgx.ErrNoRows) {
						t.Fatalf("acknowledging failure evidence from the discarded staging push = %v", err)
					}
					intent, found, err := s.NextMainBuild(ctx, g.Repo)
					if err != nil || !found || intent.Staging != g.ID || intent.Push != 3 || intent.MainCommit != "last-landed" ||
						intent.MainBase != wantBase || intent.MainTree != wantTree {
						t.Fatalf("NextMainBuild after discard = %+v, %t, %v", intent, found, err)
					}
					result := mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: 3, Kind: mergebot.BuildResult, Result: "failed",
						Bound: true, MainCommit: "last-landed", MainBase: wantBase, MainTree: wantTree, Cause: cause}
					if err := s.AppendBuildEvent(ctx, result); err != nil {
						t.Fatal(err)
					}
					main := mergebot.BuildRunRef{Staging: g.ID, Push: 3}
					if got, err := s.MainBuildRunsAt(ctx, g.Repo, "last-landed"); err != nil || !slices.Equal(got, []mergebot.BuildRunRef{main}) {
						t.Fatalf("MainBuildRunsAt after discard = %+v, %v", got, err)
					}
					got, err := s.PendingMainFailureRecords(ctx, g.Repo, 0, 5)
					if err != nil || len(got) != 1 || !got[0].Main || got[0].Run != main || got[0].Commit != "last-landed" || got[0].Tree != wantTree {
						t.Fatalf("after the full main result, PendingMainFailureRecords = %+v, %v", got, err)
					}
					if err := s.AcknowledgeMainFailureRecord(ctx, g.Repo, main); err != nil {
						t.Fatal(err)
					}
				}
				return
			}
			if len(batches) != 1 || batches[0].Main || batches[0].Group != g.Group || batches[0].Run != ref ||
				batches[0].Commit != "last-landed" || batches[0].Tree != "tested-tree" {
				t.Fatalf("PendingMainFailureRecords = %+v; want one group failure batch at last-landed", batches)
			}
		})
	}
}

// requireMainBuildIntent: the landing of staging g owes the main build of the squash want, at the
// push after its last one, and NextMainBuild gives it; where want names no commit, it owes none.
func requireMainBuildIntent(t *testing.T, s *mergebotstore.Store, g mergebot.Staging, want mergebot.MergeLayer) {
	t.Helper()
	ctx := t.Context()
	intents, err := s.MainBuildIntents(ctx, g.Repo, g.ID)
	next, found, nextErr := s.NextMainBuild(ctx, g.Repo)
	if want.Commit == "" {
		if err != nil || len(intents) != 0 || nextErr != nil || found {
			t.Fatalf("MainBuildIntents = %+v, %v; NextMainBuild = %+v, %t, %v; want none", intents, err, next, found, nextErr)
		}
		return
	}
	if err != nil || len(intents) != 1 || intents[0].Push != 3 || intents[0].MainCommit != want.Commit ||
		intents[0].MainBase != want.Parent || intents[0].MainTree != want.Tree {
		t.Fatalf("MainBuildIntents = %+v, %v; want one at push 3 of %s on %s with %s", intents, err, want.Commit, want.Parent, want.Tree)
	}
	if nextErr != nil || !found || next.Staging != g.ID || next.Push != 3 || next.MainCommit != want.Commit ||
		next.MainBase != want.Parent || next.MainTree != want.Tree {
		t.Fatalf("NextMainBuild = %+v, %t, %v; want the main build of %s on %s with %s", next, found, nextErr, want.Commit, want.Parent, want.Tree)
	}
}

// A landing that fails or drains after some of its members merged ends discarded, and owes the main
// build of its last merge all the same (spec R6: the full run tests the new main after the last
// merge). Its last merge may be the lower layer of a stack that GitHub merged only in part, on the
// row of the stack's failure. The intent waits until no merge of the landing waits for GitHub's
// answer, since a merge that GitHub still makes moves main past it. A landing that merged nothing
// owes none, and so does one whose last merge GitHub made outside the landing, as a commit that is
// no squash: no tested squash is the main after it.
func TestADiscardedLandingOwesTheMainBuildOfItsLastMerge(t *testing.T) {
	t.Parallel()
	s, _ := openStore(t)
	const reason = "a later member failed"
	landed := mergebot.MergeLayer{Commit: "landed", Parent: "original-base", Tree: "landed-tree"}
	for _, tc := range []struct {
		name string
		// merge is how #1 merged before the landing ended: "confirmed"; "unanswered", a squash sent
		// whose answer the bot confirms after the end; "in part", the lower layer of the stack of
		// #1 and #2, whose failure the bot posts after the end; or "outside", confirmed, and then
		// #2 merged outside the landing. stacked puts #2 on #1.
		merge   string
		stacked bool
		drain   bool
	}{
		{name: "fails after a merge", merge: "confirmed"},
		{name: "drains after a merge", merge: "confirmed", drain: true},
		{name: "fails while a merge waits for its answer", merge: "unanswered"},
		{name: "fails after a stack merged in part", merge: "in part", stacked: true},
		{name: "fails after a merge outside the landing", merge: "outside"},
		{name: "fails with no merge"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			g := pushedBuildStaging(t, s, "acme/"+strings.ReplaceAll(tc.name, " ", "-"), tc.stacked)
			if ok, err := s.EndStaging(ctx, g.Repo, g.ID, 2, 0, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); !ok || err != nil {
				t.Fatalf("EndStaging = %t, %v", ok, err)
			}
			var id int64
			if tc.merge != "" {
				unit := g.Members[:1]
				if tc.stacked {
					unit = g.Members
				}
				var err error
				if id, err = s.IntendMerge(ctx, g.Repo, g.ID, unit, g.BaseSHA); err != nil {
					t.Fatal(err)
				}
			}
			switch tc.merge {
			case "confirmed", "outside":
				if err := s.ConfirmMerge(ctx, id, []mergebot.MergeLayer{landed}, false); err != nil {
					t.Fatal(err)
				}
				if tc.merge == "outside" {
					outside, err := s.IntendMerge(ctx, g.Repo, g.ID, g.Members[1:], landed.Commit)
					if err != nil {
						t.Fatal(err)
					}
					if err := s.RefuseMerge(ctx, outside, mergebot.RefusedMergedOutside, "unconfirmed merge: #2's merge is not one commit on landed"); err != nil {
						t.Fatal(err)
					}
					if err := s.PostedFailure(ctx, outside, []mergebot.MergeLayer{{Commit: "outside", Parent: landed.Commit, Tree: "outside-tree"}}); err != nil {
						t.Fatal(err)
					}
				}
			case "unanswered":
				if err := s.PostedSuccess(ctx, id); err != nil {
					t.Fatal(err)
				}
			case "in part":
				if err := s.RecordLayerMerges(ctx, id, []mergebot.MergeLayer{landed, {}}); err != nil {
					t.Fatal(err)
				}
				if _, err := s.PlanFailure(ctx, id, []mergebot.MergeLayer{{}, {}}, reason); err != nil {
					t.Fatal(err)
				}
				if err := s.AcknowledgeFailurePost(ctx, id, 0, 901); err != nil {
					t.Fatal(err)
				}
			}
			requireMainBuildIntent(t, s, g, mergebot.MergeLayer{})
			if !tc.drain {
				if err := s.FailLanding(ctx, g.Repo, g.ID, reason); err != nil {
					t.Fatal(err)
				}
			}
			if ok, err := s.DiscardStaging(ctx, g.Repo, g.ID, reason); !ok || err != nil {
				t.Fatalf("DiscardStaging = %t, %v", ok, err)
			}
			switch tc.merge {
			case "unanswered":
				requireMainBuildIntent(t, s, g, mergebot.MergeLayer{})
				if err := s.ConfirmMerge(ctx, id, []mergebot.MergeLayer{landed}, false); err != nil {
					t.Fatal(err)
				}
			case "in part":
				requireMainBuildIntent(t, s, g, mergebot.MergeLayer{})
				if err := s.PostedFailure(ctx, id, []mergebot.MergeLayer{{}, {}}); err != nil {
					t.Fatal(err)
				}
			}
			want := landed
			if tc.merge == "" || tc.merge == "outside" {
				want = mergebot.MergeLayer{}
			}
			requireMainBuildIntent(t, s, g, want)
		})
	}
}

// A landing whose last member leaves, with no merge after #1's, owes the main build of #1's merge:
// NextMainBuild gives nothing before the landing ends, and then #1's exact squash, parent and tree.
func TestALandingWhoseLastMemberLeftOwesTheMainBuildOfTheMergeBefore(t *testing.T) {
	t.Parallel()
	s, _ := openStore(t)
	ctx := t.Context()
	g := pushedBuildStaging(t, s, "acme/widgets", false)
	if ok, err := s.EndStaging(ctx, g.Repo, g.ID, 2, 0, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); !ok || err != nil {
		t.Fatalf("EndStaging = %t, %v", ok, err)
	}
	id, err := s.IntendMerge(ctx, g.Repo, g.ID, g.Members[:1], g.BaseSHA)
	if err != nil {
		t.Fatal(err)
	}
	landed := mergebot.MergeLayer{Commit: "landed", Parent: "original-base", Tree: "landed-tree"}
	if err := s.ConfirmMerge(ctx, id, []mergebot.MergeLayer{landed}, false); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordLandingDeparture(ctx, []mergebot.StagingLeft{{Repo: g.Repo, Staging: g.ID, Number: 2, Head: "head-2", Reason: mergebot.LeftNotReady}}...); err != nil {
		t.Fatal(err)
	}
	requireMainBuildIntent(t, s, g, mergebot.MergeLayer{})
	if ok, err := s.FinishLanding(ctx, g.Repo, g.ID); !ok || err != nil {
		t.Fatalf("FinishLanding = %t, %v", ok, err)
	}
	requireMainBuildIntent(t, s, g, landed)
}
