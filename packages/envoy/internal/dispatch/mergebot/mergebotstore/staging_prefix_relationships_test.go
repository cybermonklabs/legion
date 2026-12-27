package mergebotstore_test

import (
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestStagingMemberPrefixesFindOnlyABuiltStaging(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	staging := mergebot.Staging{
		Repo: "acme/widgets", ID: uuid.Must(uuid.NewV7()), Group: uuid.Must(uuid.NewV7()), BaseSHA: "base",
		Members: []mergebot.Member{{Number: 7, Head: "first"}, {Number: 8, Head: "second"}, {Number: 9, Head: "third"}},
	}
	if started, err := s.StartStaging(t.Context(), staging, nil); err != nil || !started {
		t.Fatalf("start staging: %t, %v", started, err)
	}
	var prefixes []string
	if err := pool.QueryRow(t.Context(), `select merge_bot_member_keys(members) from merge_bot_stagings where repo=$1 and id=$2`, staging.Repo, staging.ID).Scan(&prefixes); err != nil {
		t.Fatal(err)
	}
	want := []string{`[[7, "first"]]`, `[[7, "first"], [8, "second"]]`, `[[7, "first"], [8, "second"], [9, "third"]]`}
	if !slices.Equal(prefixes, want) {
		t.Fatalf("staging prefixes = %v; want %v", prefixes, want)
	}
	const lookup = `select count(*) from merge_bot_stagings where repo=$1 and merge_bot_member_keys(members) @> $2::text[] and sha is not null`
	var matched int
	if err := pool.QueryRow(t.Context(), lookup, staging.Repo, prefixes[1:2]).Scan(&matched); err != nil || matched != 0 {
		t.Fatalf("unbuilt staging matches = %d, %v; want none", matched, err)
	}
	if built, err := s.RecordStagingBuild(t.Context(), staging.Repo, staging.ID, "commit", "tree", nil); err == nil || built {
		t.Fatalf("empty staging build = %t, %v; want refusal", built, err)
	}
	if built, err := s.RecordStagingBuild(t.Context(), staging.Repo, staging.ID, "commit", "tree", []string{"one", "two", "commit"}); err != nil || !built {
		t.Fatalf("build staging: %t, %v", built, err)
	}
	if err := pool.QueryRow(t.Context(), lookup, staging.Repo, prefixes[1:2]).Scan(&matched); err != nil || matched != 1 {
		t.Fatalf("built staging matches = %d, %v; want one", matched, err)
	}
	if err := pool.QueryRow(t.Context(), `select count(*) from merge_bot_stagings where repo=$1 and sha is not null
		and merge_bot_member_keys(members) @> array[(merge_bot_member_keys('[{"number":8,"head":"second"},{"number":7,"head":"first"}]'::jsonb))[2]]`, staging.Repo).Scan(&matched); err != nil || matched != 0 {
		t.Fatalf("reordered member matches = %d, %v; want none", matched, err)
	}
	var empty []string
	if err := pool.QueryRow(t.Context(), `select merge_bot_member_keys('[]'::jsonb)`).Scan(&empty); err != nil || len(empty) != 0 {
		t.Fatalf("empty member prefixes = %v, %v; want none", empty, err)
	}
}
