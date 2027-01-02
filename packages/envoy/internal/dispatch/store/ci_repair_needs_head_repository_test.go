package store

import (
	"strings"
	"testing"
)

// viewHeadRepositoryKeysSQL reads the body that PostgreSQL prints for pull_request_head_repository
// (20270101233006), whether it is STRICT, the names of its parameters in their order, and the text PostgreSQL
// prints for the view ci_repair_head_need_rows, the rows of the needs 1 to 9 (20270101233007). It finds the function
// with to_regprocedure, which runs at each execution: the pool keeps this statement prepared on its connection, and
// the plan of a '...'::regprocedure constant keeps the OID of the function that was there when it was planned, so it
// finds no row once a case drops the function and creates it again.
const viewHeadRepositoryKeysSQL = `select pg_get_function_sqlbody(p.oid), p.proisstrict, p.proargnames::text[],
		pg_get_viewdef('public.ci_repair_head_need_rows'::regclass)
	from pg_proc p where p.oid = to_regprocedure('public.pull_request_head_repository(text, text, text)')`

// TestCIRepairNeedsKeysAHeadAsPullRequestHeadRepositoryDoes: the view ci_repair_needs keys a head by its head
// repository in ci_repair_head_need_rows, with the body of pull_request_head_repository written out, not with a call,
// because the planner expands a call again at each use of the view's CTEs. So no dependency joins the two, and the
// rules of the looks (lookRules) no longer reach the function through the view. A change of the function must
// change the view too: the test puts the view's columns for the function's parameters, by their places in the call
// pull_request_head_repository(h.repo, h.head_repo, h.read_via), in the body that PostgreSQL prints, and counts
// that key in the view's printed text (askable twice, quiet_heads twice). A STRICT function gives null where an
// argument is null and the written-out key does not, so a STRICT function counts 0. A change of the function alone
// fails it.
func TestCIRepairNeedsKeysAHeadAsPullRequestHeadRepositoryDoes(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, state := range []struct {
		name, change string
		want         int
	}{
		{"as released", ``, 4},
		{"with the function changed and the view not", `create or replace function public.pull_request_head_repository(p_repo text, p_head_repo text, p_read_via text)
			returns text language sql immutable parallel safe
			return coalesce(nullif(p_read_via, ''), nullif(p_head_repo, ''), p_repo)`, 0},
		{"with the function made strict and the view not", `alter function public.pull_request_head_repository(text, text, text) strict`, 0},
		{"with the parameters in another order and the view not", `drop function public.pull_request_head_repository(text, text, text);
			create function public.pull_request_head_repository(p_head_repo text, p_read_via text, p_repo text)
			returns text language sql immutable parallel safe
			return coalesce(nullif(p_head_repo, ''), nullif(p_read_via, ''), p_repo)`, 0},
	} {
		t.Run(state.name, func(t *testing.T) {
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context())
			if state.change != "" {
				if _, err := tx.Exec(t.Context(), state.change); err != nil {
					t.Fatal(err)
				}
			}
			var body, view string
			var strict bool
			var names []string
			if err := tx.QueryRow(t.Context(), viewHeadRepositoryKeysSQL).Scan(&body, &strict, &names, &view); err != nil {
				t.Fatal(err)
			}
			expression, ok := strings.CutPrefix(body, "RETURN ")
			if !ok {
				t.Fatalf("pull_request_head_repository's body is %q, want one RETURN expression", body)
			}
			places := []string{"h.repo", "h.head_repo", "h.read_via"}
			if len(names) != len(places) {
				t.Fatalf("pull_request_head_repository's parameters are %q, want %d", names, len(places))
			}
			var pairs []string
			for i, column := range places {
				pairs = append(pairs, "pull_request_head_repository."+names[i], column)
			}
			for i, column := range places {
				pairs = append(pairs, names[i], column)
			}
			key := "lower(" + strings.NewReplacer(pairs...).Replace(expression) + ")"
			got := strings.Count(view, key)
			if strict {
				got = 0
			}
			if got != state.want {
				t.Errorf("ci_repair_head_need_rows holds %s %d times (strict %t), want %d:\n%s", key, got, strict, state.want, view)
			}
		})
	}
}

// headNeedsFinalSQL reads the text PostgreSQL prints for ci_repair_head_needs and for ci_repair_needs (20270101233007).
const headNeedsFinalSQL = `select pg_get_viewdef('public.ci_repair_head_needs'::regclass), pg_get_viewdef('public.ci_repair_needs'::regclass)`

// TestCIRepairHeadNeedsIsTheFinalSelectOfCIRepairNeeds: a look at a group of commits reads ci_repair_head_needs, and
// the rules of the looks (lookRules) hash the text that they reach from ci_repair_needs, which names
// ci_repair_head_need_rows but not ci_repair_head_needs. Both views put the same final select over their rows, so a
// change of the one must change the other, and the rules change with it: the test names the rows of ci_repair_needs
// (needs) in ci_repair_head_needs' printed text and wants ci_repair_needs' printed text to end with it, right after
// the ")" that closes its WITH clause. pg_get_viewdef with one argument puts a join in parentheses, as the baseline's
// "FROM (needs n" shows. Controls: each view changed alone, in a transaction that is rolled back, fails it.
func TestCIRepairHeadNeedsIsTheFinalSelectOfCIRepairNeeds(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	const rows, needs = "FROM (ci_repair_head_need_rows n", "FROM (needs n"
	for _, state := range []struct {
		name, view string
		same       bool
	}{
		{"as released", "", true},
		{"with ci_repair_head_needs changed alone", "ci_repair_head_needs", false},
		{"with ci_repair_needs changed alone", "ci_repair_needs", false},
	} {
		t.Run(state.name, func(t *testing.T) {
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context())
			if state.view != "" {
				var text string
				if err := tx.QueryRow(t.Context(), `select pg_get_viewdef($1::regclass)`, "public."+state.view).Scan(&text); err != nil {
					t.Fatal(err)
				}
				// The final select ends the printed text, so the last "n.origin IS NOT NULL" is its own.
				const filter = "n.origin IS NOT NULL"
				text = strings.TrimSuffix(strings.TrimSpace(text), ";")
				at := strings.LastIndex(text, filter)
				if at < 0 {
					t.Fatalf("%s's printed text holds no %q:\n%s", state.view, filter, text)
				}
				changed := text[:at] + filter + " AND n.need <> 5" + text[at+len(filter):]
				if _, err := tx.Exec(t.Context(), "create or replace view public."+state.view+" with (security_invoker = on) as "+changed); err != nil {
					t.Fatalf("change %s: %v", state.view, err)
				}
			}
			var head, whole string
			if err := tx.QueryRow(t.Context(), headNeedsFinalSQL).Scan(&head, &whole); err != nil {
				t.Fatal(err)
			}
			if strings.Count(head, rows) != 1 {
				t.Fatalf("ci_repair_head_needs' printed text holds %q %d times, want once:\n%s", rows, strings.Count(head, rows), head)
			}
			final := strings.TrimSpace(strings.Replace(head, rows, needs, 1))
			// The ")" ties the final select to the end of the WITH clause, so an arm of a union put before it fails too.
			if got := strings.HasSuffix(strings.TrimSpace(whole), ")\n "+final); got != state.same {
				t.Errorf("ci_repair_needs ends with ci_repair_head_needs' final select: %t, want %t\nci_repair_head_needs:\n%s\nci_repair_needs:\n%s",
					got, state.same, head, whole)
			}
		})
	}
}
