package store

import "testing"

func TestTitleOnlyKeysAreInvalidatedByLegacyTitleWrites(t *testing.T) {
	t.Parallel()
	pool := openMigratedTestStore(t, 20261222235000).Pool
	ctx := t.Context()
	if _, err := pool.Exec(ctx, `
		insert into delivery_pull_requests (repo, number, title, url, author, merged_at,
			attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys,
			attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_head_repo, attribution_title_only_keys)
		values ('acme/widgets', 1, 'ATTR-1: original title', 'https://github.com/acme/widgets/pull/1',
			'octocat', now(), array['ATTR-1'], '{}', '{}', '{}', '{}', '{}', 'acme/widgets', array['ATTR-1']);
	`); err != nil {
		t.Fatalf("seed a pull request with title-only keys: %v", err)
	}

	for _, tc := range []struct{ name, set, want string }{
		{"old build replays the same title", `title = 'ATTR-1: original title'`, "ATTR-1"},
		{"new build replaces the title and its keys", `title = 'ATTR-2: edited title',
			attribution_title_keys = array['ATTR-2'], attribution_title_only_keys = array['ATTR-2']`, "ATTR-2"},
		{"old build replaces the title but cannot replace its keys", `title = 'Edited title',
			attribution_title_keys = array['ATTR-2']`, ""},
	} {
		var keys []string
		if err := pool.QueryRow(ctx, `update delivery_pull_requests set `+tc.set+`
			where repo = 'acme/widgets' and number = 1 returning attribution_title_only_keys`,
		).Scan(&keys); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if tc.want == "" {
			if keys != nil {
				t.Errorf("%s: title-only keys = %#v, want NULL so the stored pass waits for backfill", tc.name, keys)
			}
		} else if len(keys) != 1 || keys[0] != tc.want {
			t.Errorf("%s: title-only keys = %#v, want [%s]", tc.name, keys, tc.want)
		}
	}
}
