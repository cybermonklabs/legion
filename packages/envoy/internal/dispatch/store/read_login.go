package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
)

const (
	readLoginPolicy = "dispatch_read_public"
	readLimitedRole = "dispatch_row_limited"
)

// ReadLoginSQL renders what restricts the read login on the named tables, or on all of them when nil. A table with
// policies gets one more, which only narrows what the login reads. A table of the server's own work without row
// security is taken from the login: to switch row security on there would hide its rows from every request too. So is
// each of readerWithheld. The dump login may still hold the limited role from an older grants Job, so the policy lets it
// through. Neither login's role has to exist, since the grants Job makes them. ReadLoginSQL refuses any other table that
// no migration has given its keys.
func ReadLoginSQL(tables []string) (string, error) {
	return readLoginSQL(RowSecurityClasses, tables)
}

func readLoginSQL(classes RowSecurityList, tables []string) (string, error) {
	if tables == nil {
		for name, table := range classes {
			if !table.View {
				tables = append(tables, name)
			}
		}
	} else {
		tables = slices.Clone(tables)
	}
	sort.Strings(tables)
	var sql strings.Builder
	if keyed := classes.claimKeyed(); slices.ContainsFunc(tables, func(name string) bool { return slices.Contains(keyed, name) }) {
		sql.WriteString(classes.unsettledSQL())
	}
	if slices.Contains(tables, "ask_followers") || slices.Contains(tables, "graph_tuples") {
		sql.WriteString(readerFollowersSQL())
	}
	var withheld []string
	for _, name := range tables {
		table, ok := classes[name]
		if !ok {
			return "", fmt.Errorf("read login: unclassified relation public.%s", name)
		}
		if table.View {
			return "", fmt.Errorf("read login: public.%s is a view, not a policy table", name)
		}
		relation := pgx.Identifier{"public", name}.Sanitize()
		if slices.Contains(readerWithheld, name) {
			withheld = append(withheld, relation)
			continue
		}
		predicate, err := readerPredicate(classes, name, "")
		if err != nil {
			return "", err
		}
		switch {
		case classes.policied(name):
			fmt.Fprintf(&sql, "create policy %s on %s as restrictive for select to %s\n\tusing ((select coalesce(pg_catalog.pg_has_role(current_user, pg_catalog.to_regrole('%s')::oid, 'USAGE'), false)) or (%s));\n", readLoginPolicy, relation, readLimitedRole, readDumpRole, predicate)
		case table.Class == RowSecurityServer:
			withheld = append(withheld, relation)
		case table.Class != RowSecurityNone:
			return "", fmt.Errorf("read login: public.%s holds keys and has no policies", name)
		}
	}
	if len(withheld) > 0 {
		fmt.Fprintf(&sql, "do $$ begin\n\tif pg_catalog.to_regrole('%[1]s') is not null then\n\t\trevoke select on %[2]s from %[1]s;\n\tend if;\nend $$;\n", readRole, strings.Join(withheld, ", "))
	}
	return sql.String(), nil
}

// readerWithheld are the tables that the login loses although their class gives them keys. One row of the merge bot's two
// lists the pull requests of many projects, so no key can say who may read it, and it stores none. The two of the pull
// request items hold what the server works out other rows' keys from, for no reader.
var readerWithheld = []string{"merge_bot_groups", "merge_bot_queue_reads", "pull_request_item_heads", "pull_request_items"}

// readerWithheldEvent is the type of the events that copy a row of merge_bot_groups. The package that writes them imports
// this one, so the name stands here too.
const readerWithheldEvent = "merge_bot.group_recorded"

// readerNamedNodes lists the columns by which a row names a graph node, by kind and id. A row of graph_nodes names itself.
var readerNamedNodes = map[string][][2]string{
	"ask_block_refs":     {{"to_kind", "to_id"}},
	"block_refs":         {{"to_kind", "to_id"}},
	"comment_block_refs": {{"to_kind", "to_id"}},
	"graph_nodes":        {{"kind", "id"}},
	"graph_tuples":       {{"from_kind", "from_id"}, {"to_kind", "to_id"}},
	"message_block_refs": {{"to_kind", "to_id"}},
	"refs":               {{"from_kind", "from_id"}, {"to_kind", "to_id"}},
	"workflow_tuples":    {{"to_kind", "to_id"}},
	"write_suggestions":  {{"suggested_kind", "suggested_id"}},
}

// commandBarTable says whether a table is one of the command bar's own. Every question to it is a node that its author
// keeps, so the login reads none of its rows.
func commandBarTable(name string) bool { return strings.HasPrefix(name, "going_") }

// readerKeptPredicate leaves out a node that its author keeps from everybody else, and each row that names one. It asks
// for the node that may be read, and not whether a kept one exists: the login's own policy hides a kept node, so that
// question always answers no. The graph stores a lens's finding as a block whose id starts with the lens's, and a
// reference to it says lens_block.
func readerKeptPredicate(name string, column func(string) string) string {
	if name == "graph_nodes" {
		return " and " + column("visibility") + " <> 'author'"
	}
	var predicate strings.Builder
	for _, node := range readerNamedNodes[name] {
		kind, id := column(node[0]), column(node[1])
		fmt.Fprintf(&predicate, " and (%[1]s <> all (array['constraint', 'interaction', 'lens', 'lens_block', 'risk']) and (%[1]s <> 'block' or %[2]s not like 'lens/%%')"+
			" or exists (select from public.graph_nodes named where named.kind = case %[1]s when 'lens_block' then 'block' else %[1]s end"+
			" and named.id = %[2]s and named.visibility <> 'author'))", kind, id)
	}
	return predicate.String()
}

func readerPredicate(classes RowSecurityList, name, alias string) (string, error) {
	table, ok := classes[name]
	if !ok {
		return "", fmt.Errorf("read login: unclassified relation public.%s", name)
	}
	if table.Unkeyed {
		return "", fmt.Errorf("read login: public.%s is unkeyed", name)
	}
	switch table.Class {
	case RowSecurityProject, RowSecurityOwned, RowSecurityLink, RowSecurityServer, RowSecurityNone:
	default:
		return "", fmt.Errorf("read login: public.%s has unknown class %q", name, table.Class)
	}
	if table.PartitionOf != "" {
		parent, ok := classes[table.PartitionOf]
		if !ok || parent.View || parent.Class != table.Class ||
			!slices.Equal(RowSecurityColumns(classes, name), RowSecurityColumns(classes, table.PartitionOf)) {
			return "", fmt.Errorf("read login: public.%s has an incompatible partition parent", name)
		}
	}
	if commandBarTable(name) {
		return "false", nil
	}
	relation := cmp.Or(alias, name)
	column := func(name string) string { return pgx.Identifier{relation, name}.Sanitize() }
	if name == "projects" {
		return column("visibility") + " = 'public'", nil
	}
	const projects = "array(select reader_project.key from public.projects reader_project where reader_project.visibility = 'public')"
	predicate, err := RowSecurityPredicate(classes, name, alias, RowSecurityViewer{
		Projects:  projects,
		Open:      "false",
		Parties:   "array[]::text[]",
		Anonymous: true,
	})
	if err != nil {
		return "", fmt.Errorf("read login: public.%s: %w", name, err)
	}
	ruled := cmp.Or(table.PartitionOf, name)
	if ruled == "events" {
		predicate += " and " + column("type") + " <> '" + readerWithheldEvent + "'"
	}
	return predicate + readerKeyPredicate(table, ruled, projects, column) + readerKeptPredicate(ruled, column) +
		readerAgentPredicate(ruled, projects, column) + readerPostPredicate(ruled, projects, column) +
		classes.readerSettledPredicate(ruled, relation, column) + readerFollowerPredicate(ruled, column), nil
}

// checkReadLoginRules refuses with ErrKeysNotHeld while a table that ReadLoginSQL rules has no rule for the read login, or
// while the login may read a table, or a partition that a server made, that neither has the rule nor is of
// RowSecurityNone. A project that turned private then would stand open to it.
func checkReadLoginRules(ctx context.Context, q Queryer, classes RowSecurityList) error {
	var ruled, open []string
	for name, table := range classes {
		switch {
		case classes.policied(name) && !slices.Contains(readerWithheld, name):
			ruled = append(ruled, name)
		case table.Class == RowSecurityNone:
			open = append(open, name)
		}
	}
	var unruled string
	err := q.QueryRow(ctx, `select c.relname::text from pg_catalog.pg_class c
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p', 'f')
			and (c.relname = any($1) or c.relname <> all($2) and pg_catalog.has_any_column_privilege(pg_catalog.to_regrole($3)::oid, c.oid, 'select'))
			and not (c.relrowsecurity and exists (select from pg_catalog.pg_policy rule where rule.polrelid = c.oid and rule.polname = $4))
		order by 1 limit 1`, ruled, open, readRole, readLoginPolicy).Scan(&unruled)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the rules of the read login: %w", err)
	}
	return fmt.Errorf("%w: %s has no row security, or lacks the policy %s, and %s may read it", ErrKeysNotHeld, unruled, readLoginPolicy, readRole)
}

// CheckPolicyRole refuses attributes, memberships, owned objects and explicit privileges on the policy-only role.
func CheckPolicyRole(ctx context.Context, q Queryer) error {
	var bad bool
	err := q.QueryRow(ctx, `select not exists (select 1 from pg_catalog.pg_roles where rolname=$1)
		or exists (select 1 from pg_catalog.pg_roles where rolname=$1 and (rolcanlogin or rolsuper or rolbypassrls or rolcreaterole or rolcreatedb or rolreplication))
		or exists (select 1 from pg_catalog.pg_auth_members m join pg_catalog.pg_roles r on r.oid=m.member where r.rolname=$1)
		or exists (select 1 from pg_catalog.pg_shdepend d join pg_catalog.pg_roles r on r.oid=d.refobjid
			where d.refclassid='pg_catalog.pg_authid'::regclass and r.rolname=$1 and d.deptype in ('o','a','i'))`, readLimitedRole).Scan(&bad)
	if err != nil {
		return fmt.Errorf("read login: inspect policy-only role: %w", err)
	}
	if bad {
		return fmt.Errorf("read login: %s must be NOLOGIN NOBYPASSRLS, own nothing, hold no role and have no explicit privilege", readLimitedRole)
	}
	return nil
}
