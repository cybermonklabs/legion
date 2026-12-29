package mergebotstore_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/google/uuid"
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
