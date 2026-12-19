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

func TestPassedStagingLookupFindsMembersWrittenThroughTheStore(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	st := mergebotstore.New(database.Pool)
	members := []mergebot.Member{
		{Number: 7, Head: "first", Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "TEST-7", Project: "TEST", BoardRank: "A"}},
		{Number: 8, Head: "second", Lower: 7},
	}
	staging := mergebot.Staging{Repo: "acme/widgets", ID: uuid.Must(uuid.NewV7()), Group: uuid.Must(uuid.NewV7()), BaseSHA: "base", Members: members}
	if ok, err := st.StartStaging(t.Context(), staging); err != nil || !ok {
		t.Fatalf("start = %t, %v", ok, err)
	}
	if ok, err := st.RecordStagingBuild(t.Context(), staging.Repo, staging.ID, "commit", "tree", []string{"one", "commit"}); err != nil || !ok {
		t.Fatalf("build = %t, %v", ok, err)
	}
	if ok, err := st.EndStaging(t.Context(), staging.Repo, staging.ID, 0, 0, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); err != nil || !ok {
		t.Fatalf("end = %t, %v", ok, err)
	}
	var at time.Time
	if err := database.Pool.QueryRow(t.Context(), `insert into merge_bot_queue_reads(repo,read_at,groups)
 values($1,clock_timestamp(),'[{"group_sha":"first","entries":[{"number":7,"head":"first","position":1}]},{"group_sha":"second","entries":[{"number":8,"head":"second","position":2}]}]') returning read_at`, staging.Repo).Scan(&at); err != nil {
		t.Fatal(err)
	}
	exact, prefix, hasExact, hasPrefix, err := st.PassedStagingFor(t.Context(), staging.Repo, members, at)
	if err != nil || !hasExact || hasPrefix || exact.ID != staging.ID || exact.Tree != "tree" || !reflect.DeepEqual(exact.Members, members) {
		t.Fatalf("exact staging = %+v, found=%t prefix=%+v found=%t err=%v; want %s with full member metadata", exact, hasExact, prefix, hasPrefix, err, staging.ID)
	}
	_, prefix, hasExact, hasPrefix, err = st.PassedStagingFor(t.Context(), staging.Repo, members[:1], at)
	if err != nil || hasExact || !hasPrefix || prefix.ID != staging.ID || !reflect.DeepEqual(prefix.Members, members) {
		t.Fatalf("prefix staging = %+v, exact=%t prefix=%t err=%v", prefix, hasExact, hasPrefix, err)
	}
	read, found, err := st.Staging(t.Context(), staging.Repo, staging.ID)
	if err != nil || !found || !reflect.DeepEqual(read.Members, members) {
		t.Fatalf("round-trip members = %+v, found=%t err=%v", read.Members, found, err)
	}
}
