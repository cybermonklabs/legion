package store

import (
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// pullRequestTables are the tables of which each row is one pull request.
func pullRequestTables() []string {
	return append(slices.Clone(pullRequestClaimRoots), "pull_request_items")
}

// claimKeyed lists the tables whose rows take keys from the claims of a pull request: each pull request, and each row
// that takes a key from one, or from a row that does.
func (l RowSecurityList) claimKeyed() []string {
	keyed := pullRequestTables()
	for found := true; found; {
		found = false
		for name, table := range l {
			if table.View || table.PartitionOf != "" || slices.Contains(keyed, name) || !slices.ContainsFunc(table.edges(), takenFrom(keyed)) {
				continue
			}
			keyed, found = append(keyed, name), true
		}
	}
	slices.Sort(keyed)
	return keyed
}

// takenFrom says whether a row follows the keys of a row of one of the tables. A copy keeps the keys that it once took.
func takenFrom(tables []string) func(RowSecurityParent) bool {
	return func(edge RowSecurityParent) bool { return !edge.Copy && slices.Contains(tables, edge.Table) }
}

// unsettledSQL renders dispatch_unsettled for each of the tables that take keys from the claims of a pull request. It
// says whether the claims of one row's pull request have changed and its keys do not hold the change yet. The marks and
// the tables between are closed to the read login, so the functions run as their owner. Each answers yes or no for one
// row, since the login can call it too: a list would name the repositories of hidden projects. The dump login may call them
// while an older grants Job leaves it the limited role: Postgres asks for that right even where the policy lets it through.
func (l RowSecurityList) unsettledSQL() string {
	const header = "language plpgsql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$\nbegin\n\treturn "
	var sql strings.Builder
	functions := []string{"public.dispatch_claims_settled()"}
	sql.WriteString("create or replace function public.dispatch_claims_settled() returns boolean\n" + header +
		"not exists (select from public.pull_request_item_claim_marks);\nend $$;\n")
	keyed := l.claimKeyed()
	for _, name := range keyed {
		held := []string{`exists (select from public.pull_request_item_claim_marks mark
		where mark.repo = regexp_replace(lower(t.repo), '\.git$', '') and mark.number = t.number)`}
		if !slices.Contains(pullRequestTables(), name) {
			held = nil
			for _, edge := range l[name].edges() {
				if takenFrom(keyed)(edge) {
					held = append(held, "exists (select from public."+edge.Table+" p where ("+edge.On+") and public.dispatch_unsettled(p))")
				}
			}
		}
		slices.Sort(held)
		row := pgx.Identifier{"public", name}.Sanitize()
		functions = append(functions, "public.dispatch_unsettled("+row+")")
		fmt.Fprintf(&sql, "create or replace function public.dispatch_unsettled(t %s) returns boolean\n%s%s;\nend $$;\n",
			row, header, strings.Join(slices.Compact(held), "\n\t\tor "))
	}
	all := strings.Join(functions, ", ")
	fmt.Fprintf(&sql, "revoke all on function %s from public;\ndo $grants$ begin\n", all)
	for _, login := range []string{readRole, readDumpRole} {
		fmt.Fprintf(&sql, "\tif pg_catalog.to_regrole('%[1]s') is not null then\n\t\tgrant execute on function %[2]s to %[1]s;\n\tend if;\n", login, all)
	}
	sql.WriteString("end $grants$;\n")
	return sql.String()
}

// readerSettledPredicate leaves out each row whose keys do not hold the present claims of its pull request, and each pull
// request whose claims nobody has worked out. The first question is asked once for a statement: marks stand for moments.
func (l RowSecurityList) readerSettledPredicate(name, relation string, column func(string) string) string {
	if !slices.Contains(l.claimKeyed(), name) {
		return ""
	}
	predicate := " and ((select public.dispatch_claims_settled()) or not public.dispatch_unsettled(" + pgx.Identifier{relation}.Sanitize() + "))"
	if slices.Contains(pullRequestTables(), name) {
		predicate += " and " + column("item_claims_unread") + " is false"
	}
	return predicate
}
