package mergebotstore_test

import (
	"maps"
	"testing"
)

func TestTestedBasesKeepsOnlyRequestedGitHubGroupEvidence(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	ctx := t.Context()
	_, err := pool.Exec(ctx, `
		insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha, destroyed_at) values
		('acme/widgets', 'known', 'queue/known', 'base-a', null),
		('acme/widgets', 'historical', 'queue/historical', 'base-b', now()),
		('acme/widgets', 'ended 71 hours ago', 'queue/ended', 'base-d', now() - interval '71 hours'),
		('acme/widgets', 'ended 73 hours ago', 'queue/ended', 'base-e', now() - interval '73 hours'),
		('acme/widgets', 'fallback', '', 'current-default', null),
		('acme/widgets', 'empty', 'queue/empty', '', null),
		('acme/widgets', 'not-requested', 'queue/other', 'base-c', null),
		('another/repo', 'known', 'queue/known', 'another-base', null)`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.TestedBases(ctx, "acme/widgets", []string{"known", "historical", "ended 71 hours ago", "ended 73 hours ago", "fallback", "empty", "absent"})
	want := map[string]string{"known": "base-a", "historical": "base-b", "ended 71 hours ago": "base-d"}
	if err != nil || !maps.Equal(got, want) {
		t.Fatalf("TestedBases = %v, %v; want only %v", got, err, want)
	}
	for _, heads := range [][]string{nil, {}} {
		got, err := s.TestedBases(ctx, "acme/widgets", heads)
		if err != nil || len(got) != 0 {
			t.Errorf("TestedBases(%v) = %v, %v; want no bases", heads, got, err)
		}
	}
}
