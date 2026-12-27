package api

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

const searchOwnerReplacement = "/* replace stored search protection: "

func searchCallArguments(sql string, open int) ([]string, int) {
	start, depth, brackets, quoted := open+1, 1, 0, false
	var args []string
	for at := open + 1; at < len(sql); at++ {
		c := sql[at]
		if c == '\'' {
			if quoted && at+1 < len(sql) && sql[at+1] == '\'' {
				at++
				continue
			}
			quoted = !quoted
			continue
		}
		if quoted {
			continue
		}
		switch c {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return append(args, strings.TrimSpace(sql[start:at])), at + 1
			}
		case '[':
			brackets++
		case ']':
			brackets--
		case ',':
			if depth == 1 && brackets == 0 {
				args = append(args, strings.TrimSpace(sql[start:at]))
				start = at + 1
			}
		}
	}
	return nil, 0
}

func bindSearchStatement(sql string, args []string) string {
	var bound strings.Builder
	quoted := false
	for at := 0; at < len(sql); {
		if sql[at] == '\'' {
			bound.WriteByte(sql[at])
			at++
			if quoted && at < len(sql) && sql[at] == '\'' {
				bound.WriteByte(sql[at])
				at++
				continue
			}
			quoted = !quoted
			continue
		}
		if !quoted && sql[at] == '$' {
			end := at + 1
			for end < len(sql) && sql[end] >= '0' && sql[end] <= '9' {
				end++
			}
			if end > at+1 {
				n, _ := strconv.Atoi(sql[at+1 : end])
				if n > 0 && n <= len(args) {
					bound.WriteString("(" + args[n-1] + ")")
					at = end
					continue
				}
			}
		}
		bound.WriteByte(sql[at])
		at++
	}
	return bound.String()
}

const (
	searchLabelReplacement = "/* replace the project label: "
	searchProjectLabel     = "(cardinality($3) = 0 or s.project_key = any($3))"
)

func searchReplacement(t testing.TB, sql, marker string) (string, bool) {
	t.Helper()
	at := strings.Index(sql, marker)
	if at < 0 {
		return "", false
	}
	replacement, _, closed := strings.Cut(sql[at+len(marker):], " */")
	if !closed {
		t.Fatalf("unterminated replacement after %q", marker)
	}
	return replacement, true
}

func replaceSearchProtection(t testing.TB, bound, policy, replacement string) string {
	t.Helper()
	if !strings.Contains(bound, policy) {
		t.Fatal("candidate statement has no canonical protection for the control")
	}
	return strings.Replace(bound, policy, replacement, 1)
}

const (
	searchManyIDs = "(cardinality($10) = 1 or s.id = any($10))"
	searchOneID   = "(cardinality($10) <> 1 or s.id = ($10)[1])"
)

// The function is planned with its arguments' values, which settle both tests before an index is chosen. An expansion
// names its caller's columns there, so it settles them by the argument's form.
func settleSearchIDs(inner, ids string) string {
	if strings.HasPrefix(ids, "array[") && !strings.Contains(ids, ",") {
		return strings.NewReplacer(searchManyIDs, "true", searchOneID, "s.id = ($10)[1]").Replace(inner)
	}
	return strings.NewReplacer(searchManyIDs, "s.id = any($10)", searchOneID, "true").Replace(inner)
}

func expandSearchCandidateStatements(t testing.TB, ctx context.Context, q searchQuerier, sql string) string {
	t.Helper()
	const call = "public.dispatch_search_items("
	var policy string
	if err := q.QueryRow(ctx, `select public.dispatch_search_items_policy()`).Scan(&policy); err != nil {
		t.Fatal(err)
	}
	replacement, replaced := searchReplacement(t, sql, searchOwnerReplacement)
	label, relabelled := searchReplacement(t, sql, searchLabelReplacement)
	for from := 0; ; {
		at := strings.Index(sql[from:], call)
		if at < 0 {
			break
		}
		at += from
		args, end := searchCallArguments(sql, at+len(call)-1)
		if len(args) != 14 || end == 0 {
			t.Fatalf("invalid candidate call: %s", sql[at:])
		}
		mode, index := strings.Trim(args[0], "'"), strings.Trim(args[9], "'")
		var inner string
		if err := q.QueryRow(ctx, `select public.dispatch_search_items_statement($1, $2, $3, $4)`, mode, index,
			!strings.HasPrefix(args[11], "null"), !strings.HasPrefix(args[12], "null")).Scan(&inner); err != nil {
			t.Fatal(err)
		}
		if relabelled {
			if labels := strings.Count(inner, searchProjectLabel); labels != 1 {
				t.Fatalf("the %s candidate statement tests the project label %d times, want once:\n%s", mode, labels, inner)
			}
			// PostgreSQL gives a parameter that nothing names no type, so the replacement names the searched projects too.
			inner = strings.Replace(inner, searchProjectLabel, "(("+label+") and $3 is not null)", 1)
		}
		bindings := []string{args[1], args[2], args[3], args[4], args[5], args[6], args[7], args[8], args[11], args[12], args[13], args[10]}
		bound := bindSearchStatement(settleSearchIDs(inner, args[12]), bindings)
		if replaced {
			bound = replaceSearchProtection(t, bound, policy, replacement)
		}
		if mode == "status" {
			bound = strings.NewReplacer(`"s".`, `"status_item".`, "s.", "status_item.", "public.search_items s where", "public.search_items status_item where").Replace(bound)
		}
		sql = sql[:at] + "(" + bound + ")" + sql[end:]
		from = at + len(bound) + 2
	}
	if replaced {
		return expandSearchConditionWords(t, ctx, q, sql, policy, replacement)
	}
	return sql
}

func expandSearchConditionWords(t testing.TB, ctx context.Context, q searchQuerier, sql, policy, replacement string) string {
	t.Helper()
	const call = "public." + searchConditionWordsFunction + "("
	at := strings.Index(sql, call)
	if at < 0 {
		return sql
	}
	args, end := searchCallArguments(sql, at+len(call)-1)
	if len(args) != 4 || end == 0 {
		t.Fatalf("invalid condition words call: %s", sql[at:])
	}
	var inner string
	if err := q.QueryRow(ctx, `select public.dispatch_search_items_statement('condition_words', '', false, false)`).Scan(&inner); err != nil {
		t.Fatal(err)
	}
	bound := bindSearchStatement(inner, []string{"''", args[0], "'{}'::text[]", "'{}'::text[]", "''", "''",
		"null::timestamptz", "null::timestamptz", "null::tid[]", "null::text[]", args[3], args[1]})
	return sql[:at] + "(select s.kind, s.item from (" + replaceSearchProtection(t, bound, policy, replacement) + ") s)" + sql[end:]
}

func searchTestViewerFromArguments(t testing.TB, ctx context.Context, tx pgx.Tx, arguments []any) {
	t.Helper()
	for _, argument := range arguments {
		var raw string
		switch value := argument.(type) {
		case []byte:
			raw = string(value)
		case string:
			raw = value
		}
		if !strings.Contains(raw, `"sees"`) {
			continue
		}
		if _, err := tx.Exec(ctx, `select set_config('dispatch.viewer_sees', case when coalesce(($1::jsonb->>'all')::boolean, false)
			then coalesce((select string_agg(key, ',') from public.projects), '')
			else coalesce((select string_agg(value, ',') from jsonb_array_elements_text($1::jsonb->'sees')), '') end, true),
			set_config('dispatch.viewer_open', case when coalesce(($1::jsonb->>'all')::boolean, false) then 'true' else coalesce($1::jsonb->>'open', 'false') end, true),
			set_config('dispatch.viewer_person', coalesce($1::jsonb->>'person', ''), true),
			set_config('dispatch.viewer_session', coalesce($1::jsonb->>'session', ''), true)`, raw); err != nil {
			t.Fatal(err)
		}
		return
	}
}
