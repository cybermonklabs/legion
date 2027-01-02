//go:build testhooks

package store

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func oddRows(t *testing.T, database *Store, child string) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select attname::text, format_type(atttypid, atttypmod) from pg_attribute
		where attrelid = ('public.' || $1)::regclass and attnum > 0 and not attisdropped`, child)
	if err != nil {
		t.Fatal(err)
	}
	columns := map[string]string{}
	var column, kind string
	if _, err := pgx.ForEachRow(rows, []any{&column, &kind}, func() error { columns[column] = kind; return nil }); err != nil {
		t.Fatal(err)
	}
	kinds := map[string][]string{"": {""}}
	if child == "events" {
		kinds = map[string][]string{"type": append([]string{batchEvent}, copiedEventTypes...)}
	}
	var odd []string
	for _, values := range []struct{ word, document string }{
		{"", `null`}, {"x", `"x"`}, {"007", `8`}, {"99999999999999999999", `[]`}, {"-8", `{}`}, {"8.5", `[8, "x", null, [8], {}]`},
		{"refs/heads/gh-readonly-queue/main/pr-99999999999999999999-x", `[{"number": "x", "lower": {"number": 8}, "entries": 8}, {"number": 1e30, "lower": null, "entries": "x"}, {"number": [8], "entries": [8, null]}]`},
		{"8", `{"id": "x", "group": "x", "number": "x", "repo": 8, "lending": "x"}`}, {"8", `{"id": {}, "group": [], "number": 1e30, "repo": null, "lending": [8, {"lower": "x"}]}`},
	} {
		record := map[string]any{}
		for column, kind := range columns {
			switch kind {
			case "text":
				record[column] = values.word
			case "jsonb":
				record[column] = json.RawMessage(values.document)
			case "integer", "bigint":
				record[column] = 8
			}
		}
		for column, names := range kinds {
			for _, name := range names {
				if column != "" {
					record[column] = name
				}
				encoded, err := json.Marshal(record)
				if err != nil {
					t.Fatal(err)
				}
				odd = append(odd, string(encoded))
			}
		}
	}
	return odd
}

func TestNoConditionOfARepositoryRowFailsOnAnOddRow(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	const parent = `{"repo": "acme/free", "number": 8}`
	fails := func(child, table, condition string, rows []string) error {
		t.Helper()
		for _, row := range rows {
			var holds *bool
			if err := database.Pool.QueryRow(t.Context(), "select ("+condition+") from (select (jsonb_populate_record(null::public."+child+", $1)).*) t, (select (jsonb_populate_record(null::public."+
				table+", $2)).*) p", json.RawMessage(row), json.RawMessage(parent)).Scan(&holds); err != nil {
				return fmt.Errorf("%s: %w", row, err)
			}
		}
		return nil
	}
	lookups := 0
	for _, child := range []string{"events", "merge_window_stack_lending"} {
		rows := oddRows(t, database, child)
		for _, edge := range RowSecurityClasses[child].Targets {
			if !RowSecurityClasses[edge.Table].SourceRule {
				continue
			}
			if err := fails(child, edge.Table, edge.On, rows); err != nil {
				t.Errorf("a write of %s fails where it takes %s by %s: %v", child, edge.Table, edge.On, err)
			}
			if edge.Lookup == "" {
				continue
			}
			lookups++
			if err := fails(child, edge.Table, edge.Lookup, rows); err != nil {
				t.Errorf("a change of %s fails on a row of %s by %s: %v", edge.Table, child, edge.Lookup, err)
			}
		}
	}
	if lookups == 0 {
		t.Error("no edge of a repository's rows has a lookup")
	}
	if fails("events", "pull_request_items", "(t.payload ->> 'number')::bigint = p.number", oddRows(t, database, "events")) == nil {
		t.Error("the check passes a condition that casts a word that is no number")
	}
}

func TestListedPullRequestNumbersAcceptOnlyCanonicalPositiveInt32(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, tc := range []struct {
		name, number string
		want         int
	}{
		{"minimum", "1", 1},
		{"nine-digits", "999999999", 999999999},
		{"ten-digits", "1000000000", 1000000000},
		{"maximum", "2147483647", 2147483647},
		{"overflow", "2147483648", 0},
		{"very-long", strings.Repeat("9", 1024), 0},
		{"zero", "0", 0},
		{"negative", "-1", 0},
		{"string", `"1000000000"`, 0},
		{"plus", `"+1000000000"`, 0},
		{"leading-zero", `"01000000000"`, 0},
		{"leading-space", `" 1000000000"`, 0},
		{"trailing-space", `"1000000000 "`, 0},
		{"fraction", "1000000000.0", 0},
		{"exponent-text", `"1e9"`, 0},
		{"null", "null", 0},
		{"object", `{"number":1000000000}`, 0},
		{"array", "[1000000000]", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got *int
			if err := database.Pool.QueryRow(t.Context(), "select "+listedPullRequestNumber+
				" from (select $1::jsonb as number) listed", json.RawMessage(tc.number)).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if tc.want == 0 {
				if got != nil {
					t.Errorf("listed %s names %d, want no pull request", tc.number, *got)
				}
			} else if got == nil || *got != tc.want {
				t.Errorf("listed %s does not name pull request %d", tc.number, tc.want)
			}
		})
	}
}
