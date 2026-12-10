package mergebotstore_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func stagingFixture(t *testing.T) (*mergebotstore.Store, *store.Pool, mergebot.Staging) {
	t.Helper()
	s, p := openStore(t)
	g := mergebot.Staging{Repo: "acme/widgets", ID: newID(t), Group: newID(t), BaseSHA: "base", Members: []mergebot.Member{{Number: 1, Head: "head-1"}, {Number: 2, Head: "head-2", Lower: 1}}}
	if ok, err := s.StartStaging(t.Context(), g); !ok || err != nil {
		t.Fatalf("StartStaging = %v, %v", ok, err)
	}
	return s, p, g
}
func builtStaging(t *testing.T) (*mergebotstore.Store, *store.Pool, mergebot.Staging) {
	t.Helper()
	s, p, g := stagingFixture(t)
	if ok, err := s.RecordStagingBuild(t.Context(), g.Repo, g.ID, "sha", "tree", []string{"c1", "sha"}); !ok || err != nil {
		t.Fatalf("build = %v, %v", ok, err)
	}
	return s, p, g
}
func pushStaging(t *testing.T) (*mergebotstore.Store, *store.Pool, mergebot.Staging) {
	t.Helper()
	s, p, g := builtStaging(t)
	if ok, err := s.IntendPush(t.Context(), g.Repo, g.ID, 0, 0, mergebot.StagingPush{N: 1, Ref: "automation/merge-bot/" + g.ID.String() + "/1", Reason: mergebot.PushFirst}); !ok || err != nil {
		t.Fatalf("IntendPush = %v, %v", ok, err)
	}
	if ok, err := s.MarkPushSent(t.Context(), g.Repo, g.ID, 1); !ok || err != nil {
		t.Fatalf("MarkPushSent = %v, %v", ok, err)
	}
	if ok, err := s.RecordStagingRun(t.Context(), g.Repo, g.ID, 1, 101); !ok || err != nil {
		t.Fatalf("RecordStagingRun = %v, %v", ok, err)
	}
	return s, p, g
}
func TestStartStagingAllowsOnlyOneInFlight(t *testing.T) {
	t.Parallel()
	s, _, g := stagingFixture(t)
	g.ID = newID(t)
	if ok, err := s.StartStaging(t.Context(), g); ok || err != nil {
		t.Fatalf("second staging = %v, %v", ok, err)
	}
}
func TestStagingRoundTripKeepsMembersAndDatabaseTime(t *testing.T) {
	t.Parallel()
	s, _, g := pushStaging(t)
	got, now, ok, err := s.InFlightStaging(t.Context(), g.Repo)
	if err != nil || !ok {
		t.Fatalf("read = %v %v", ok, err)
	}
	if !reflect.DeepEqual(got.Members, g.Members) || got.SHA != "sha" || len(got.Pushes) != 1 || got.Pushes[0].Run != 101 || now.Before(got.StartedAt) {
		t.Fatalf("round trip = %+v, dbNow %v", got, now)
	}
	rows, err := s.DayStagings(t.Context(), g.Repo, now)
	if err != nil || len(rows) != 1 {
		t.Fatalf("day = %+v %v", rows, err)
	}
}
func TestIntendPushRefusesAStalePushOrRun(t *testing.T) {
	t.Parallel()
	s, _, g := pushStaging(t)
	for _, x := range []struct {
		n int
		r int64
	}{{0, 0}, {1, 102}} {
		if ok, err := s.IntendPush(t.Context(), g.Repo, g.ID, x.n, x.r, mergebot.StagingPush{N: 2, Ref: "automation/merge-bot/" + g.ID.String() + "/2", Reason: mergebot.PushOutsideCancel}); ok || err != nil {
			t.Fatalf("stale intent = %v %v", ok, err)
		}
	}
}
func TestObserveCancelsCountsEachWorkOnce(t *testing.T) {
	t.Parallel()
	s, _, g := pushStaging(t)
	for range 2 {
		counts, ok, err := s.ObserveCancels(t.Context(), g.Repo, g.ID, 1, 101, []string{"shard (x86-64-3)", "shard (x86-64-3)"})
		if err != nil || !ok || counts["shard (x86-64-3)"] != 1 {
			t.Fatalf("observe = %v %v %v", counts, ok, err)
		}
	}
	ok, err := s.IntendPush(t.Context(), g.Repo, g.ID, 1, 101, mergebot.StagingPush{N: 2, Ref: "automation/merge-bot/" + g.ID.String() + "/2", Reason: mergebot.PushOutsideCancel})
	if !ok || err != nil {
		t.Fatal(ok, err)
	}
	if counts, ok, err := s.ObserveCancels(t.Context(), g.Repo, g.ID, 1, 101, []string{"old"}); ok || err != nil || len(counts) != 0 {
		t.Fatalf("stale cancel = %v %v %v", counts, ok, err)
	}
}
func TestObserveCancelsRefusesTheNewestPushWithAnotherRun(t *testing.T) {
	t.Parallel()
	s, p, g := pushStaging(t)
	counts, ok, err := s.ObserveCancels(t.Context(), g.Repo, g.ID, 1, 102, []string{"shard (x86-64-3)"})
	if err != nil || ok || len(counts) != 0 {
		t.Fatalf("another run cancel = %v %v %v", counts, ok, err)
	}
	var n int
	if err := p.QueryRow(t.Context(), `select count(*) from merge_bot_staging_cancels`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("cancel rows = %d %v", n, err)
	}
	counts, ok, err = s.ObserveCancels(t.Context(), g.Repo, g.ID, 1, 101, []string{"shard (x86-64-3)"})
	if err != nil || !ok || counts["shard (x86-64-3)"] != 1 {
		t.Fatalf("matching run control = %v %v %v", counts, ok, err)
	}
}
func TestEndStagingRefusesStaleStateAndRollsBackLeftFailure(t *testing.T) {
	t.Parallel()
	s, p, g := pushStaging(t)
	for _, x := range []struct {
		n int
		r int64
	}{{0, 0}, {1, 102}} {
		if ok, err := s.EndStaging(t.Context(), g.Repo, g.ID, x.n, x.r, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); ok || err != nil {
			t.Fatalf("stale end = %v %v", ok, err)
		}
	}
	if _, err := p.Exec(t.Context(), `alter table merge_bot_staging_left add constraint planted_failure check (number <> 1)`); err != nil {
		t.Fatal(err)
	}
	left := []mergebot.StagingLeft{{Repo: g.Repo, Staging: g.ID, Number: 1, Head: "head-1", Reason: mergebot.LeftOwnFailure, Run: 101, Test: "//pkg:x_test"}}
	if ok, err := s.EndStaging(t.Context(), g.Repo, g.ID, 1, 101, mergebot.StagingLeaves, left, nil, mergebot.ModeLand); ok || err == nil {
		t.Fatalf("planted left insert failure = %v %v", ok, err)
	}
	state, _, ok, err := s.InFlightStaging(t.Context(), g.Repo)
	if err != nil || !ok || state.Verdict != "" {
		t.Fatalf("partial end persisted: %+v %v %v", state, ok, err)
	}
	if _, err := p.Exec(t.Context(), `alter table merge_bot_staging_left drop constraint planted_failure`); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.EndStaging(t.Context(), g.Repo, g.ID, 1, 101, mergebot.StagingLeaves, left, nil, mergebot.ModeLand); !ok || err != nil {
		t.Fatalf("end control = %v %v", ok, err)
	}
	excluded, err := s.ExcludedHeads(t.Context(), g.Repo, g.Members)
	if err != nil || !reflect.DeepEqual(excluded[1], []string{"head-1"}) {
		t.Fatalf("exclusions = %v %v", excluded, err)
	}
	untold, err := s.UntoldLeft(t.Context(), g.Repo, 10)
	if err != nil || len(untold) != 1 {
		t.Fatalf("untold = %v %v", untold, err)
	}
}
func TestMarkPushSentKeepsTheFirstDatabaseTime(t *testing.T) {
	t.Parallel()
	s, _, g := pushStaging(t)
	a, _, _, _ := s.InFlightStaging(t.Context(), g.Repo)
	if ok, err := s.MarkPushSent(t.Context(), g.Repo, g.ID, 1); ok || err != nil {
		t.Fatal(ok, err)
	}
	b, _, _, err := s.InFlightStaging(t.Context(), g.Repo)
	if err != nil || !a.Pushes[0].SentAt.Equal(b.Pushes[0].SentAt) {
		t.Fatalf("sent timestamp changed %v %v", a, b)
	}
}
func TestRecordFirstFailureKeepsTheOriginalGitHubAttempt(t *testing.T) {
	t.Parallel()
	s, _, g := pushStaging(t)
	at := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	a, err := s.RecordFirstFailure(t.Context(), g.Repo, g.ID, 101, 1, at)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.RecordFirstFailure(t.Context(), g.Repo, g.ID, 102, 2, at.Add(time.Hour))
	if err != nil || a != b || a.Run != 101 || !a.StartedAt.Equal(at) {
		t.Fatalf("failure changed: %+v %+v %v", a, b, err)
	}
}
func TestStagingRefsKeepUsesDatabaseTime(t *testing.T) {
	t.Parallel()
	s, p, g := pushStaging(t)
	if ok, err := s.EndStaging(t.Context(), g.Repo, g.ID, 1, 101, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); !ok || err != nil {
		t.Fatal(ok, err)
	}
	rows, err := s.StagingRefsToDelete(t.Context(), g.Repo, time.Hour)
	if err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
	if _, err := p.Exec(t.Context(), `update merge_bot_stagings set ended_at = now()-interval '2 hours' where id=$1`, g.ID); err != nil {
		t.Fatal(err)
	}
	rows, err = s.StagingRefsToDelete(t.Context(), g.Repo, time.Hour)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	if err := s.RecordStagingRefsDeleted(t.Context(), g.Repo, g.ID); err != nil {
		t.Fatal(err)
	}
	rows, err = s.StagingRefsToDelete(t.Context(), g.Repo, time.Hour)
	if err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
}

func TestGroupRoundTripKeepsTheLowerLayer(t *testing.T) {
	t.Parallel()
	s, p := openStore(t)
	g := group(t, p, "acme/widgets", day)
	g.Members[1].Lower = g.Members[0].Number
	record(t, s, g)
	got, ok, err := s.LastGroup(t.Context(), g.Repo)
	if err != nil || !ok || got.Members[1].Lower != 7 {
		t.Fatalf("lower layer lost: %+v %v %v", got, ok, err)
	}
}
