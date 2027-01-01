package store

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

const attributionReadingVersion = 20261130131127

func TestTheTextsTriggerReadsTheKeysFromTheTexts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, attributionReadingVersion)
	if _, err := store.Pool.Exec(ctx, `
		insert into pull_request_heads (repo, number, head_sha, head_ref, state)
		values ('acme/widgets', 7, 'aaaa', 'legion/acme-2-fix', 'open');
		insert into pull_request_texts (repo, number, head_sha, head_ref, head_repo, base_ref, title, body,
			commit_messages, title_keys, cited_issues)
		values ('acme/widgets', 7, 'aaaa', 'legion/acme-2-fix', 'acme/widgets', 'main', 'ACME-1: fix the widget',
			E'Fixes https://github.com/Acme/Widgets/issues/44 and #45, not https://gitlab.com/acme/widgets/issues/46.\n\nDispatch: ACME-3',
			array[E'ACME-4 the change\n\nDispatch: ACME-5', 'dispatch: ACME-6 in a subject'],
			'{OTHER-9}', '{https://github.com/acme/old/issues/1}');
	`); err != nil {
		t.Fatalf("store a head and its texts: %v", err)
	}
	want := map[string][]string{
		"title_keys":          {"ACME-1", "ACME-3"},
		"cited_issues":        {"https://github.com/acme/widgets/issues/44", "https://github.com/acme/widgets/issues/45"},
		"branch_keys":         {"ACME-2"},
		"commit_keys":         {"ACME-4", "ACME-5", "ACME-6"},
		"body_trailer_keys":   {"ACME-3"},
		"commit_trailer_keys": {"ACME-5"},
	}
	check := func(after string) {
		t.Helper()
		var lists [6][]string
		var current bool
		var reading string
		if err := store.Pool.QueryRow(ctx, `
			select title_keys, cited_issues, branch_keys, commit_keys, body_trailer_keys, commit_trailer_keys,
				reading = attribution_reading(), reading
			from pull_request_texts where repo = 'acme/widgets' and number = 7
		`).Scan(&lists[0], &lists[1], &lists[2], &lists[3], &lists[4], &lists[5], &current, &reading); err != nil {
			t.Fatalf("read the texts row after the %s: %v", after, err)
		}
		for i, column := range []string{"title_keys", "cited_issues", "branch_keys", "commit_keys", "body_trailer_keys", "commit_trailer_keys"} {
			if !slices.Equal(lists[i], want[column]) {
				t.Errorf("after the %s, %s = %v, want %v", after, column, lists[i], want[column])
			}
		}
		if !current || len(reading) != 32 {
			t.Errorf("after the %s, reading = %q, attribution_reading() matches: %v; want its 32-digit md5", after, reading, current)
		}
	}
	check("insert")

	if _, err := store.Pool.Exec(ctx, `
		update pull_request_texts set cited_issues = '{https://github.com/acme/old/issues/1}', reading = ''
		where repo = 'acme/widgets' and number = 7
	`); err != nil {
		t.Fatalf("write cited_issues: %v", err)
	}
	check("update")
}

func TestTheTextsTriggerReadsTheKeyCases(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	raw, err := os.ReadFile("../text/testdata/cases/keys.json")
	if err != nil {
		t.Fatalf("read the key cases: %v", err)
	}
	var cases []struct {
		Input  string   `json:"input"`
		AsWord []string `json:"as_word"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("read %d key cases: %v", len(cases), err)
	}
	inputs := make([]string, len(cases))
	for index, c := range cases {
		inputs[index] = c.Input
	}
	for _, path := range []struct {
		name string
		open func(*testing.T) *Store
	}{
		{"attribution_reading", func(t *testing.T) *Store {
			return openMigratedTestStore(t, attributionReadingVersion)
		}},
		{"baseline", func(t *testing.T) *Store {
			store := openEmptyTestStore(t)
			if err := store.migrateThrough(ctx, migrationFiles, 20261222175100); err != nil {
				t.Fatalf("apply the baseline to an empty database: %v", err)
			}
			return store
		}},
	} {
		t.Run(path.name, func(t *testing.T) {
			store := path.open(t)
			if _, err := store.Pool.Exec(ctx, `
				insert into pull_request_heads (repo, number, head_sha, head_ref, state)
				select 'acme/keys', number, 'bbbb', 'main', 'open' from generate_series(1, $1::int) number
			`, len(inputs)); err != nil {
				t.Fatalf("store a head for each key case: %v", err)
			}
			rows, err := store.Pool.Query(ctx, `
				insert into pull_request_texts (repo, number, head_sha, head_ref, head_repo, base_ref, title, body, commit_messages)
				select 'acme/keys', number, 'bbbb', 'main', 'acme/keys', 'main', input, 'Dispatch: ' || input, array[input]
				from unnest($1::text[]) with ordinality as written(input, number)
				returning number, title_keys, body_trailer_keys, commit_keys
			`, inputs)
			if err != nil {
				t.Fatalf("store the texts of the key cases: %v", err)
			}
			var number int
			var titleKeys, bodyTrailerKeys, commitKeys []string
			stored, err := pgx.ForEachRow(rows, []any{&number, &titleKeys, &bodyTrailerKeys, &commitKeys}, func() error {
				c := cases[number-1]
				for column, got := range map[string][]string{"title_keys": titleKeys, "body_trailer_keys": bodyTrailerKeys, "commit_keys": commitKeys} {
					if !slices.Equal(got, c.AsWord) {
						t.Errorf("the key case %q: %s = %q, want as_word %q", c.Input, column, got, c.AsWord)
					}
				}
				return nil
			})
			if err != nil || stored.RowsAffected() != int64(len(cases)) {
				t.Fatalf("read the keys of %d of %d key cases: %v", stored.RowsAffected(), len(cases), err)
			}
		})
	}
}
