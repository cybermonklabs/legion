package mergebotstore_test

import (
	"reflect"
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
	staging := mergebot.Staging{Repo: "acme/widgets", ID: uuid.Must(uuid.NewV7()), Group: uuid.Must(uuid.NewV7()), BaseSHA: "base", Members: members}
	if ok, err := st.StartStaging(t.Context(), staging, 1); err != nil || !ok {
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
	var at time.Time
	if err := database.Pool.QueryRow(t.Context(), `insert into merge_bot_queue_reads(repo,read_at,groups)
 values($1,clock_timestamp(),'[{"group_sha":"first","entries":[{"number":7,"head":"first"}]},{"group_sha":"second","entries":[{"number":8,"head":"second"}]}]') returning read_at`, staging.Repo).Scan(&at); err != nil {
		t.Fatal(err)
	}
	exact, prefix, hasExact, hasPrefix, err := st.PassedStagingFor(t.Context(), staging.Repo, members, at)
	if err != nil || !hasExact || hasPrefix || exact.ID != staging.ID || exact.Tree != "tree" || !reflect.DeepEqual(exact.Members, members) {
		t.Fatalf("exact staging = %+v, found=%t prefix=%+v found=%t err=%v; want %s with full member metadata", exact, hasExact, prefix, hasPrefix, err, staging.ID)
	}
	if !exact.EndedAt.IsZero() || !exact.TestedAt.Equal(tested) {
		t.Fatalf("in-flight exact candidate ended %v and passed %v; want no end and passed %v", exact.EndedAt, exact.TestedAt, tested)
	}
	_, prefix, hasExact, hasPrefix, err = st.PassedStagingFor(t.Context(), staging.Repo, members[:1], at)
	if err != nil || hasExact || !hasPrefix || prefix.ID != staging.ID || !reflect.DeepEqual(prefix.Members, members) {
		t.Fatalf("prefix staging = %+v, exact=%t prefix=%t err=%v", prefix, hasExact, hasPrefix, err)
	}
	if !prefix.EndedAt.IsZero() || !prefix.TestedAt.Equal(tested) {
		t.Fatalf("in-flight prefix candidate ended %v and passed %v; want no end and passed %v", prefix.EndedAt, prefix.TestedAt, tested)
	}
	read, found, err := st.Staging(t.Context(), staging.Repo, staging.ID)
	if err != nil || !found || !reflect.DeepEqual(read.Members, members) {
		t.Fatalf("round-trip members = %+v, found=%t err=%v", read.Members, found, err)
	}
	if !read.EndedAt.IsZero() || !read.TestedAt.Equal(tested) {
		t.Fatalf("staging read ended %v and passed %v; want no end and passed %v", read.EndedAt, read.TestedAt, tested)
	}
}
