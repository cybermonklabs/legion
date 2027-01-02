package store

import (
	"strings"
	"testing"
)

// viewHeadRepositoryKeysSQL reads the body that PostgreSQL prints for pull_request_head_repository
// (20270101233006) and the text it prints for the view ci_repair_needs (20270101233007).
const viewHeadRepositoryKeysSQL = `select pg_get_function_sqlbody('public.pull_request_head_repository(text, text, text)'::regprocedure),
	pg_get_viewdef('public.ci_repair_needs'::regclass)`

// TestCIRepairNeedsKeysAHeadAsPullRequestHeadRepositoryDoes: the view ci_repair_needs keys a head by its head
// repository with the body of pull_request_head_repository written out, not with a call, because the planner
// expands a call again at each use of the view's CTEs. So no dependency joins the two, and the rules of the looks
// (lookRules) no longer reach the function through the view. A change of the function must change the view too:
// the test puts the view's columns for the function's parameters in the body that PostgreSQL prints, and counts
// that key in the view's printed text (askable twice, quiet_heads twice). A change of the function alone fails it.
func TestCIRepairNeedsKeysAHeadAsPullRequestHeadRepositoryDoes(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	columns := strings.NewReplacer(
		"pull_request_head_repository.p_head_repo", "h.head_repo", "pull_request_head_repository.p_read_via", "h.read_via",
		"pull_request_head_repository.p_repo", "h.repo",
		"p_head_repo", "h.head_repo", "p_read_via", "h.read_via", "p_repo", "h.repo")
	for _, state := range []struct {
		name, change string
		want         int
	}{
		{"as released", ``, 4},
		{"with the function changed and the view not", `create or replace function public.pull_request_head_repository(p_repo text, p_head_repo text, p_read_via text)
			returns text language sql immutable parallel safe
			return coalesce(nullif(p_read_via, ''), nullif(p_head_repo, ''), p_repo)`, 0},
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
			if err := tx.QueryRow(t.Context(), viewHeadRepositoryKeysSQL).Scan(&body, &view); err != nil {
				t.Fatal(err)
			}
			expression, ok := strings.CutPrefix(body, "RETURN ")
			if !ok {
				t.Fatalf("pull_request_head_repository's body is %q, want one RETURN expression", body)
			}
			key := "lower(" + columns.Replace(expression) + ")"
			if got := strings.Count(view, key); got != state.want {
				t.Errorf("ci_repair_needs holds %s %d times, want %d:\n%s", key, got, state.want, view)
			}
		})
	}
}
