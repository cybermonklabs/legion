package store

import (
	"slices"
	"strings"
	"testing"
)

func TestAnAnonymousViewerReadsACopiedEventOnlyWithBothKeys(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	viewer := RowSecurityViewer{Projects: "'{VISA}'::text[]", Open: "false", Parties: "'{}'::text[]", Anonymous: true}
	const rows = `(select name, type, '{"repo":"acme/free"}'::jsonb as payload, 'VISA' as subject_project, null::text as owner, null::text[] as parties,
			targets::text[] as target_project_keys, false as target_owner_required, '{}'::text[] as target_parties, required as source_rule_required, unread as words_unread
		from (values
			('claimed', 'deploy.written', '{VISA}', false, false),
			('hidden', 'deploy.written', '{HIDE}', false, false),
			('null source rule', 'deploy.written', '{VISA}', null::boolean, false),
			('null words', 'deploy.written', '{VISA}', false, null::boolean),
			('ordinary', 'issue.updated', '{}', null, null),
			('source rule', 'deploy.written', '{VISA}', true, false)
		) kept(name, type, targets, required, unread)) t`
	rule, err := RowSecurityPredicate(RowSecurityClasses, "events", "t", viewer)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rule, "public.") {
		t.Errorf("the rule of an event calls a function that an anonymous viewer may not run: %s", rule)
	}
	nullPasses := strings.NewReplacer(`"source_rule_required" is false`, `"source_rule_required" is not true`, `"words_unread" is false`, `"words_unread" is not true`).Replace(rule)
	for _, read := range []struct {
		what, rule string
		want       []string
	}{
		{"by its rule", rule, []string{"claimed", "ordinary"}},
		{"where a null key passes", nullPasses, []string{"claimed", "null source rule", "null words", "ordinary"}},
	} {
		var got []string
		if err := database.Pool.QueryRow(t.Context(), `select array(select t.name from `+rows+` where `+read.rule+` order by t.name)`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, read.want) {
			t.Errorf("%s an anonymous viewer reads %q, want %q", read.what, got, read.want)
		}
	}
}

func TestAnAnonymousViewerReadsOnlyAClaimedReadPullRequestsRow(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	viewer := RowSecurityViewer{Projects: "'{VISA}'::text[]", Open: "false", Parties: "'{}'::text[]", Anonymous: true}
	const rows = `(values
		('claimed', 'acme/free', '{VISA}'::text[], false, '{}'::text[], false, false),
		('hidden', 'acme/free', '{HIDE}', false, '{}', false, false),
		('source rule', 'acme/free', '{VISA}', false, '{}', true, false),
		('null source rule', 'acme/free', '{VISA}', false, '{}', null::boolean, false),
		('null words', 'acme/free', '{VISA}', false, '{}', false, null::boolean),
		('no repository', null, '{VISA}', false, '{}', true, true),
		('no repository and no target', null, '{}', false, '{}', true, true)
	) t (name, repo, target_project_keys, target_owner_required, target_parties, source_rule_required, words_unread)`
	for _, read := range []struct {
		what, table string
		change      func(string) string
		want        []string
	}{
		{"a review", "pull_request_reviews", nil, []string{"claimed"}},
		{"a review where a null flag passes", "pull_request_reviews", func(predicate string) string {
			return strings.NewReplacer(`"source_rule_required" is false`, `"source_rule_required" is not true`, `"words_unread" is false`, `"words_unread" is not true`).Replace(predicate)
		}, []string{"claimed", "null source rule", "null words"}},
		{"a delivery change", "delivery_changes", nil, []string{"claimed", "no repository"}},
		{"a repository", "merge_window_repositories", nil, nil},
	} {
		predicate, err := RowSecurityPredicate(RowSecurityClasses, read.table, "t", viewer)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(predicate, "public.") {
			t.Errorf("the rule of %s calls a function that an anonymous viewer may not run: %s", read.table, predicate)
		}
		if read.change != nil {
			predicate = read.change(predicate)
		}
		var got []string
		if err := database.Pool.QueryRow(t.Context(), `select array(select t.name from `+rows+` where `+predicate+` order by t.name)`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, read.want) {
			t.Errorf("an anonymous viewer reads %q of %s, want %q", got, read.what, read.want)
		}
	}
}
