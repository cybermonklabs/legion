package mergebotstore_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
)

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

func journaledKind(t *testing.T, s *mergebotstore.Store, run mergebot.BuildEvent, kind string) []mergebot.BuildEvent {
	t.Helper()
	events, err := s.BuildEvents(t.Context(), run.Repo, run.Staging, run.Push)
	if err != nil {
		t.Fatal(err)
	}
	var out []mergebot.BuildEvent
	for _, e := range events {
		if e.Kind == kind && (kind != mergebot.BuildEvidence || e.Cause != nil) {
			out = append(out, e)
		}
	}
	return out
}

// TestRecordBuildResultKeepsTheRunsFirstResult: a run's result is recorded once. The first
// replayable result is recorded and answered true; a later one is not, whatever it says, so each
// step acts on the first. A legacy unbound pass is no replayable result, so a bound one after it is
// recorded, and a result no step can replay is refused.
func TestRecordBuildResultKeepsTheRunsFirstResult(t *testing.T) {
	t.Parallel()
	s, _ := openStore(t)
	ctx := t.Context()
	run := mergebot.BuildEvent{Repo: "acme/widgets", Staging: newID(t), Push: 1, Kind: mergebot.BuildResult}
	legacy := run
	legacy.Result = "passed"
	if err := s.AppendBuildEvent(ctx, legacy); err != nil {
		t.Fatal(err)
	}
	if recorded, err := s.RecordBuildResult(ctx, legacy); err == nil || recorded {
		t.Fatalf("an unbound pass: recorded %t, %v; want a refusal", recorded, err)
	}
	none, failed := run, run
	none.Result, none.Reason = "none", "the run ended without a result"
	failed.Result, failed.Bound = "failed", true
	if recorded, err := s.RecordBuildResult(ctx, none); err != nil || !recorded {
		t.Fatalf("the run's first replayable result: recorded %t, %v; want it recorded", recorded, err)
	}
	if recorded, err := s.RecordBuildResult(ctx, failed); err != nil || recorded {
		t.Fatalf("a second result: recorded %t, %v; want it left out", recorded, err)
	}
	results := journaledKind(t, s, run, mergebot.BuildResult)
	if len(results) != 2 || results[0].Result != "passed" || results[1].Result != "none" || results[1].Reason != none.Reason {
		t.Fatalf("results journaled %+v; want the legacy pass and the first replayable result alone", results)
	}
}

// TestRecordBuildCauseKeepsTheFirstCauseAfterTheFirstResult: two failed results can stand in a
// run's journal from before results were recorded once. The run's cause is the first one recorded
// after the first result, whoever records it, and every later call gets that cause back.
func TestRecordBuildCauseKeepsTheFirstCauseAfterTheFirstResult(t *testing.T) {
	t.Parallel()
	s, _ := openStore(t)
	ctx := t.Context()
	result := mergebot.BuildEvent{Repo: "acme/widgets", Staging: newID(t), Push: 1, Kind: mergebot.BuildResult, Result: "failed", Bound: true}
	for range 2 {
		if err := s.AppendBuildEvent(ctx, result); err != nil {
			t.Fatal(err)
		}
	}
	causeOf := func(reader string) mergebot.BuildEvent {
		return mergebot.BuildEvent{Repo: result.Repo, Staging: result.Staging, Push: result.Push, Cause: &mergebot.Cause{Unknown: "the cause " + reader + " read"}}
	}
	want := causeOf("the first step").Cause.Unknown
	for _, reader := range []string{"the first step", "a later step"} {
		if got, err := s.RecordBuildCause(ctx, causeOf(reader)); err != nil || got.Unknown != want {
			t.Fatalf("the cause %s recorded = %+v, %v; want the first one, %q", reader, got, err, want)
		}
	}
	if causes := journaledKind(t, s, result, mergebot.BuildEvidence); len(causes) != 1 || causes[0].Cause.Unknown != want {
		t.Fatalf("causes journaled %+v; want the first one alone", causes)
	}
}

// TestALegacyBuildRowWithAWriterStillReads: rows written while results carried a writer token hold
// a "Writer" key. They still read, and their result and cause still stand.
func TestALegacyBuildRowWithAWriterStillReads(t *testing.T) {
	t.Parallel()
	s, p := openStore(t)
	ctx := t.Context()
	run := mergebot.BuildEvent{Repo: "acme/widgets", Staging: newID(t), Push: 1}
	for _, row := range []struct{ kind, payload string }{
		{"result", `{"Kind":"result","Result":"failed","bound":true,"Writer":"a"}`},
		{"evidence", `{"Kind":"evidence","Cause":{"Unknown":"writer a's cause"},"Writer":"a"}`},
	} {
		if _, err := p.Exec(ctx, `insert into merge_bot_build_journal(repo,staging,push,kind,job,payload) values($1,$2,$3,$4,'',$5::jsonb)`,
			run.Repo, run.Staging, run.Push, row.kind, row.payload); err != nil {
			t.Fatal(err)
		}
	}
	results := journaledKind(t, s, run, mergebot.BuildResult)
	if len(results) != 1 || results[0].Result != "failed" || !results[0].Bound {
		t.Fatalf("legacy results read %+v; want the bound failure", results)
	}
	failed := run
	failed.Kind, failed.Result, failed.Bound = mergebot.BuildResult, "failed", true
	if recorded, err := s.RecordBuildResult(ctx, failed); err != nil || recorded {
		t.Fatalf("a result after the legacy one: recorded %t, %v; want the legacy result kept", recorded, err)
	}
	later := run
	later.Cause = &mergebot.Cause{Unknown: "a later cause"}
	if got, err := s.RecordBuildCause(ctx, later); err != nil || got.Unknown != "writer a's cause" {
		t.Fatalf("RecordBuildCause after legacy rows = %+v, %v; want the legacy cause", got, err)
	}
}

// TestAGroupMainFailureIsOwedOnceForTheFirstCauseAfterTheFirstResult: a push's journal can hold two
// failed results and two causes from before results were recorded once. A landed group owes the
// main failure of the first cause recorded after the push's first result, and owes it once.
func TestAGroupMainFailureIsOwedOnceForTheFirstCauseAfterTheFirstResult(t *testing.T) {
	t.Parallel()
	s, p := openStore(t)
	ctx := t.Context()
	g := pushedBuildStaging(t, s, "acme/widgets", true)
	ref := mergebot.BuildRunRef{Staging: g.ID, Push: 2}
	result := mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: ref.Push, Kind: mergebot.BuildResult, Result: "failed", Bound: true}
	causeOf := func(label string) mergebot.BuildEvent {
		return mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: ref.Push, Kind: mergebot.BuildEvidence,
			Cause: &mergebot.Cause{Complete: true, Targets: []mergebot.CauseTarget{{Label: label}}}}
	}
	for _, e := range []mergebot.BuildEvent{result, result, causeOf("//pkg:first_test"), causeOf("//pkg:later_test")} {
		if err := s.AppendBuildEvent(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	if ok, err := s.EndStaging(ctx, g.Repo, g.ID, ref.Push, 0, mergebot.StagingLands, nil, nil, mergebot.ModeLand); !ok || err != nil {
		t.Fatalf("EndStaging = %t, %v", ok, err)
	}
	id, err := s.IntendMerge(ctx, g.Repo, g.ID, g.Members, g.BaseSHA)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PostedSuccess(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := s.ConfirmMerge(ctx, id, buildLandingLayers(), false); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.FinishLanding(ctx, g.Repo, g.ID); !ok || err != nil {
		t.Fatalf("FinishLanding = %t, %v", ok, err)
	}
	var firstCause int64
	if err := p.QueryRow(ctx, `select min(id) from merge_bot_build_journal
		where repo=$1 and staging=$2 and push=$3 and kind='evidence' and payload ? 'Cause'`, g.Repo, g.ID, ref.Push).Scan(&firstCause); err != nil {
		t.Fatal(err)
	}
	batches, err := s.PendingMainFailureRecords(ctx, g.Repo, 0, 5)
	if err != nil || len(batches) != 1 || batches[0].ID != firstCause || batches[0].Run != ref || batches[0].Main {
		t.Fatalf("PendingMainFailureRecords = %+v, %v; want one group failure, of the first cause (journal row %d)", batches, err, firstCause)
	}
}
