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

// A build that leaves members out takes them out of the staging's members, keeping each other
// member as it was, and records each departure, in one transaction. A departure of a number that
// is no member of the staging records nothing.
func TestStagingBuildTakesOutTheMembersItLeavesOut(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	st := mergebotstore.New(database.Pool)
	kept := mergebot.Member{Number: 9, Head: "third", Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "TEST-9", Project: "TEST", BoardRank: "B"}}
	members := []mergebot.Member{{Number: 7, Head: "first"}, {Number: 8, Head: "second", Lower: 7}, kept}
	staging := mergebot.Staging{Repo: "acme/widgets", ID: uuid.Must(uuid.NewV7()), Group: uuid.Must(uuid.NewV7()), BaseSHA: "base", Members: members, StartedMode: mergebot.ModeStage}
	if ok, err := st.StartStaging(t.Context(), staging, nil); err != nil || !ok {
		t.Fatalf("start = %t, %v", ok, err)
	}
	left := []mergebot.StagingLeft{
		{Repo: staging.Repo, Staging: staging.ID, Number: 7, Head: "first", IssueKey: "TEST-7", Reason: mergebot.LeftConflict, Test: "a.txt"},
		{Repo: staging.Repo, Staging: staging.ID, Number: 8, Head: "second", Reason: mergebot.LeftLayerBelow, Test: "#7", Named: []int{7}},
	}
	stranger := mergebot.StagingLeft{Repo: staging.Repo, Staging: staging.ID, Number: 99, Head: "other", Reason: mergebot.LeftConflict, Test: "a.txt"}
	if ok, err := st.RecordStagingBuild(t.Context(), staging.Repo, staging.ID, "commit", "tree", []string{"commit"}, append(slices.Clone(left), stranger)...); err == nil || ok {
		t.Fatalf("a build that leaves out #99, no member, = %t, %v; want an error", ok, err)
	}
	if read, _, err := st.Staging(t.Context(), staging.Repo, staging.ID); err != nil || read.SHA != "" || !reflect.DeepEqual(read.Members, members) {
		t.Fatalf("after the refused build the staging = %+v, %v; want no commit and every member", read, err)
	}
	if ok, err := st.RecordStagingBuild(t.Context(), staging.Repo, staging.ID, "commit", "tree", []string{"commit"}, left...); err != nil || !ok {
		t.Fatalf("build = %t, %v", ok, err)
	}
	read, found, err := st.Staging(t.Context(), staging.Repo, staging.ID)
	if err != nil || !found || read.SHA != "commit" || !reflect.DeepEqual(read.Members, []mergebot.Member{kept}) {
		t.Fatalf("staging = %+v, found=%t, err=%v; want commit holding only %+v", read, found, err, kept)
	}
	rows, err := database.Pool.Query(t.Context(), `select number,head,issue_key,reason,test from merge_bot_staging_left where repo=$1 and staging=$2 order by number`, staging.Repo, staging.ID)
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		number                          int
		head, issue, reason, evidence string
	}
	var got []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.number, &r.head, &r.issue, &r.reason, &r.evidence); err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if want := []row{{7, "first", "TEST-7", mergebot.LeftConflict, "a.txt"}, {8, "second", "", mergebot.LeftLayerBelow, "#7"}}; !slices.Equal(got, want) {
		t.Fatalf("departures = %+v; want %+v", got, want)
	}
}
