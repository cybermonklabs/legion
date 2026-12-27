package store

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
)

const (
	readLoginPolicy = "dispatch_read_public"
	readLoginPermit = "dispatch_read_permit"
	readDumpPolicy  = "dispatch_read_export"
	readLimitedRole = "dispatch_row_limited"
)

// ReadLoginSQL renders final migration DDL for the named canonical tables, or all tables when nil.
// It refuses classes whose stored keys have not been supplied by their owning migration.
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
	for _, name := range tables {
		table, ok := classes[name]
		if !ok {
			return "", fmt.Errorf("read login: unclassified relation public.%s", name)
		}
		if table.View {
			return "", fmt.Errorf("read login: public.%s is a view, not a policy table", name)
		}
		predicate, err := readerPredicate(classes, name, "")
		if err != nil {
			return "", err
		}
		relation := pgx.Identifier{"public", name}.Sanitize()
		fmt.Fprintf(&sql, "alter table %s enable row level security;\n", relation)
		fmt.Fprintf(&sql, "create policy %s on %s as restrictive for select to %s using (pg_catalog.pg_has_role(current_user, '%s', 'USAGE') or (%s));\n", readLoginPolicy, relation, readLimitedRole, readDumpRole, predicate)
		fmt.Fprintf(&sql, "create policy %s on %s as permissive for select to %s using (true);\n", readLoginPermit, relation, readLimitedRole)
		fmt.Fprintf(&sql, "create policy %s on %s as permissive for select to %s using (true);\n", readDumpPolicy, relation, readDumpRole)
	}
	return sql.String(), nil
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
	if name == "projects" {
		column := pgx.Identifier{"visibility"}.Sanitize()
		if alias != "" {
			column = pgx.Identifier{alias, "visibility"}.Sanitize()
		}
		return column + " = 'public'", nil
	}
	predicate, err := RowSecurityPredicate(classes, name, alias, RowSecurityViewer{
		Projects:  "array(select reader_project.key from public.projects reader_project where reader_project.visibility = 'public')",
		Open:      "false",
		Parties:   "array[]::text[]",
		Anonymous: true,
	})
	if err != nil {
		return "", fmt.Errorf("read login: public.%s: %w", name, err)
	}
	return predicate, nil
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
