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
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestPassedStagingLookupFindsMembersAndTimesWrittenThroughTheStore(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	st := mergebotstore.New(database.Pool)
	members := []mergebot.Member{
		{Number: 7, Head: "first", Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "TEST-7", Project: "TEST", BoardRank: "A"}},
		{Number: 8, Head: "second", Lower: 7},
	}
	staging := mergebot.Staging{Repo: "acme/widgets", ID: uuid.Must(uuid.NewV7()), Group: uuid.Must(uuid.NewV7()), BaseSHA: "base", Members: members, StartedMode: mergebot.ModeLand}
	if ok, err := st.StartStaging(t.Context(), staging, nil); err != nil || !ok {
		t.Fatalf("start = %t, %v", ok, err)
	}
	if ok, err := st.RecordStagingBuild(t.Context(), staging.Repo, staging.ID, "commit", "tree", []string{"one", "commit"}); err != nil || !ok {
		t.Fatalf("build = %t, %v", ok, err)
	}
	if ok, err := st.EndStaging(t.Context(), staging.Repo, staging.ID, 0, 0, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); err != nil || !ok {
		t.Fatalf("end = %t, %v", ok, err)
	}
	var tested time.Time
	if err := database.Pool.QueryRow(t.Context(), `select tested_at from merge_bot_stagings where repo=$1 and id=$2`, staging.Repo, staging.ID).Scan(&tested); err != nil {
		t.Fatal(err)
	}
	read, found, err := st.Staging(t.Context(), staging.Repo, staging.ID)
	if err != nil || !found || !reflect.DeepEqual(read.Members, members) {
		t.Fatalf("round-trip members = %+v, found=%t err=%v", read.Members, found, err)
	}
	if !read.EndedAt.IsZero() || !read.TestedAt.Equal(tested) {
		t.Fatalf("staging read ended %v and passed %v; want no end and passed %v", read.EndedAt, read.TestedAt, tested)
	}
}

func TestTheMembersOfADeparturesStagingAreItsOwn(t *testing.T) {
	t.Parallel()
	s, p, g := stagingFixture(t)
	left := []mergebot.StagingLeft{{Number: 1, Head: "head-1", Reason: mergebot.LeftNotReady}}
	if ok, err := s.EndStaging(t.Context(), g.Repo, g.ID, 0, 0, mergebot.StagingNotReady, left, nil, mergebot.ModeLand); err != nil || !ok {
		t.Fatalf("end = %t, %v", ok, err)
	}
	other := mergebot.Staging{Repo: g.Repo, ID: newID(t), Group: newID(t), BaseSHA: "base", Members: []mergebot.Member{{Number: 7, Head: "head-7"}}, StartedMode: mergebot.ModeLand}
	if ok, err := s.StartStaging(t.Context(), other, nil); err != nil || !ok {
		t.Fatalf("start = %t, %v", ok, err)
	}
	tx, err := p.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	for staging, want := range map[uuid.UUID][]int{g.ID: {1, 2}, other.ID: {7}} {
		members, err := mergebotstore.StagingMembersTx(t.Context(), tx, mergebot.StagingLeft{Repo: g.Repo, Staging: staging, Number: want[0]})
		if err != nil || !slices.Equal(members, want) {
			t.Errorf("the members are %v, %v; want %v", members, err, want)
		}
	}
	if members, err := mergebotstore.StagingMembersTx(t.Context(), tx, mergebot.StagingLeft{Repo: g.Repo, Staging: newID(t)}); err == nil {
		t.Errorf("a staging that is not stored has the members %v, want an error", members)
	}
}
