package mergebotstore_test

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type buildHistory struct {
	st      *mergebotstore.Store
	pool    *store.Pool
	staging mergebot.Staging
	left    mergebot.StagingLeft
	before  time.Time
}

func newBuildHistory(t *testing.T) buildHistory {
	t.Helper()
	database := storetest.Open(t)
	h := buildHistory{st: mergebotstore.New(database.Pool), pool: database.Pool}
	members := []mergebot.Member{
		{Number: 1, Head: "head-1"},
		{Number: 2, Head: "head-2", Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "PRIV-2", Project: "PRIV", BoardRank: "B"}},
		{Number: 3, Head: "head-3"},
	}
	h.staging = mergebot.Staging{Repo: "acme/widgets", ID: uuid.Must(uuid.NewV7()), Group: uuid.Must(uuid.NewV7()), BaseSHA: "base", Members: members, StartedMode: mergebot.ModeStage}
	if ok, err := h.st.StartStaging(t.Context(), h.staging, nil); err != nil || !ok {
		t.Fatalf("start = %t, %v", ok, err)
	}
	if err := h.pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&h.before); err != nil {
		t.Fatal(err)
	}
	h.left = mergebot.StagingLeft{Repo: h.staging.Repo, Staging: h.staging.ID, Number: 2, Head: "head-2", Reason: mergebot.LeftConflict, Test: "a.txt"}
	if ok, err := h.st.RecordStagingBuild(t.Context(), h.staging.Repo, h.staging.ID, "commit", "tree", []string{"one", "commit"}, h.left); err != nil || !ok {
		t.Fatalf("build = %t, %v", ok, err)
	}
	return h
}

// The build journals the end of the group of each member it leaves out, at the build's time, which
// the staging records, so the merge window decides that member again at once. The members it
// keeps stay in their group.
func TestStagingBuildJournalsTheGroupEndOfEachMemberItLeavesOut(t *testing.T) {
	t.Parallel()
	h := newBuildHistory(t)
	rows, err := h.pool.Query(t.Context(), `select number,head,event_at from merge_window_events
		where repo=$1 and kind='group_ended' and source='dispatch' and source_id=$2 order by number`, h.staging.Repo, h.staging.ID.String())
	if err != nil {
		t.Fatal(err)
	}
	type ended struct {
		number int
		head   string
		at     time.Time
	}
	var got []ended
	for rows.Next() {
		var e ended
		if err := rows.Scan(&e.number, &e.head, &e.at); err != nil {
			t.Fatal(err)
		}
		got = append(got, e)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].number != 2 || got[0].head != "head-2" {
		t.Fatalf("group_ended rows = %+v; want one for #2 at head-2", got)
	}
	var built *time.Time
	if err := h.pool.QueryRow(t.Context(), `select built_at from merge_bot_stagings where repo=$1 and id=$2`, h.staging.Repo, h.staging.ID).Scan(&built); err != nil {
		t.Fatal(err)
	}
	if built == nil || !built.After(h.before) || !got[0].at.Equal(*built) {
		t.Fatalf("built_at = %v, group_ended at %v; want the same time, after %v", built, got[0].at, h.before)
	}
}

// A read of the stagings active before the build finds each member the staging started with, and
// a read after it finds the members of its commit.
func TestActiveStagingsBeforeABuildHoldTheMembersTheStagingStartedWith(t *testing.T) {
	t.Parallel()
	h := newBuildHistory(t)
	var after time.Time
	if err := h.pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		at   time.Time
		want []mergebot.Member
	}{
		{"before the build", h.before, h.staging.Members},
		{"after the build", after, []mergebot.Member{h.staging.Members[0], h.staging.Members[2]}},
	} {
		active, err := h.st.ActiveStagingsAt(t.Context(), h.staging.Repo, tc.at)
		if err != nil || len(active) != 1 {
			t.Fatalf("%s: active stagings = %+v, %v; want the staging", tc.name, active, err)
		}
		if !reflect.DeepEqual(active[0].Members, tc.want) {
			t.Fatalf("%s: members = %+v; want %+v", tc.name, active[0].Members, tc.want)
		}
	}
}

// The departure of a member the build left out keeps the rank that its staging recorded, also
// where no group row holds it: that rank decides who reads the departure.
func TestABuildDepartureKeepsTheRankItsStagingRecorded(t *testing.T) {
	t.Parallel()
	h := newBuildHistory(t)
	left, err := h.st.DayStagingLeft(t.Context(), h.staging.Repo, h.before)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(left, func(l mergebot.StagingLeftTold) bool { return l.Number == 2 })
	if i < 0 {
		t.Fatalf("departures = %+v; want #2", left)
	}
	if want := h.staging.Members[1].Rank; left[i].StagedRank == nil || !reflect.DeepEqual(*left[i].StagedRank, want) {
		t.Fatalf("staged rank = %+v; want %+v", left[i].StagedRank, want)
	}
}

// The first readiness history, which a repair of first readiness reads again after a newer
// judgement displaces the group that first saw a pull request, sees each staging at its start with
// the members it started with: a member that the staging's build left out, which no group saw,
// keeps the staging's start as its first readiness.
func TestTheFirstReadinessHistorySeesAMemberTheBuildLeftOutAtItsStagingsStart(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	st := mergebotstore.New(database.Pool)
	staging := mergebot.Staging{Repo: "acme/widgets", ID: uuid.Must(uuid.NewV7()), Group: uuid.Must(uuid.NewV7()), BaseSHA: "base",
		Members: []mergebot.Member{{Number: 1, Head: "head-1"}, {Number: 20, Head: "head-20"}}, StartedMode: mergebot.ModeStage}
	if ok, err := st.StartStaging(t.Context(), staging, nil); err != nil || !ok {
		t.Fatalf("start = %t, %v", ok, err)
	}
	left := mergebot.StagingLeft{Repo: staging.Repo, Staging: staging.ID, Number: 20, Head: "head-20", Reason: mergebot.LeftConflict, Files: []string{"a.txt"}}
	if ok, err := st.RecordStagingBuild(t.Context(), staging.Repo, staging.ID, "commit", "tree", []string{"commit"}, left); err != nil || !ok {
		t.Fatalf("build = %t, %v", ok, err)
	}
	var started time.Time
	var readyAt *time.Time
	var readyStaging *uuid.UUID
	if err := database.Pool.QueryRow(t.Context(), `select s.started_at,h.first_ready_at,h.first_ready_staging from merge_bot_stagings s
		left join merge_bot_first_readiness_history(s.repo,array[20]) h on true where s.repo=$1 and s.id=$2`, staging.Repo, staging.ID).Scan(&started, &readyAt, &readyStaging); err != nil {
		t.Fatal(err)
	}
	if readyAt == nil || !readyAt.Equal(started) || readyStaging == nil || *readyStaging != staging.ID {
		t.Fatalf("history of #20 = ready at %v in staging %v; want the start of staging %s at %v", readyAt, readyStaging, staging.ID, started)
	}
}
