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
	readDumpRole    = "dispatch_dump_reader"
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

// CheckReadLogin checks the complete public catalog and the effective role and grant routes of reader.
// The caller supplies a stable catalog snapshot with search_path set to pg_catalog, public.
func CheckReadLogin(ctx context.Context, q Queryer, reader string) error {
	expected, err := canonicalRowSecurityCatalog()
	if err != nil {
		return err
	}
	return checkReadLogin(ctx, q, RowSecurityClasses, reader, expected)
}

func checkReadLogin(ctx context.Context, q Queryer, classes RowSecurityList, reader string, expected *rowSecurityCatalog) error {
	if expected == nil || len(expected.Relations) == 0 {
		return fmt.Errorf("read login: generated catalog expectations are absent")
	}
	catalog, err := readKeyCatalog(ctx, q)
	if err != nil {
		return err
	}
	if err := CheckPolicyRole(ctx, q); err != nil {
		return err
	}
	var bad, limited bool
	err = q.QueryRow(ctx, `with recursive reachable(oid) as (
		select oid from pg_catalog.pg_roles where rolname=$1
		union select m.roleid from pg_catalog.pg_auth_members m join reachable r on r.oid=m.member
	) select not exists(select 1 from reachable)
		or exists(select 1 from reachable join pg_catalog.pg_roles r using(oid)
			where r.rolsuper or r.rolbypassrls or r.rolcreaterole or r.rolcreatedb or r.rolreplication or r.rolname=$2)
		or exists(select 1 from pg_catalog.pg_shdepend d join reachable r on d.refobjid=r.oid
			where d.refclassid='pg_catalog.pg_authid'::regclass and d.deptype='o'),
		coalesce((select pg_catalog.pg_has_role($1,oid,'USAGE') from pg_catalog.pg_roles where rolname=$3),false)`, reader, readDumpRole, readLimitedRole).Scan(&bad, &limited)
	if err != nil {
		return fmt.Errorf("read login: inspect reader role paths: %w", err)
	}
	if bad || !limited {
		return fmt.Errorf("read login: %s has an unsafe role/ownership path or does not inherit %s", reader, readLimitedRole)
	}
	var ownerFunction bool
	if err := q.QueryRow(ctx, `with recursive reachable(oid) as (
		select oid from pg_catalog.pg_roles where rolname=$1
		union select m.roleid from pg_catalog.pg_auth_members m join reachable r on r.oid=m.member
	) select exists(select 1 from pg_catalog.pg_proc p cross join reachable r
		where p.prosecdef and pg_catalog.has_function_privilege(r.oid,p.oid,'EXECUTE'))`, reader).Scan(&ownerFunction); err != nil {
		return fmt.Errorf("read login: inspect owner-run functions: %w", err)
	}
	if ownerFunction {
		return fmt.Errorf("read login: %s can execute an owner-run function", reader)
	}
	metadata, err := readerReadMetadata(ctx, q, classes)
	if err != nil {
		return err
	}
	for _, relation := range metadata {
		if relation.MaskView != "" {
			if err := checkReaderMask(ctx, q, expected.Relations[relation.MaskView]); err != nil {
				return err
			}
		}
		table, classKey, known := effectiveRowSecurityTable(classes, catalog, relation.Name)
		if relation.Name != "events_reader" && !known {
			return keyNotHeld(relation.Name, "relation has no row security class")
		}
		if relation.Name != "events_reader" && !table.View {
			want, exists := expectedRelationFor(catalog, expected, relation.Name, classKey)
			if !exists {
				return keyNotHeld(relation.Name, "generated policy expectations are absent")
			}
			if err := checkExpectedPolicies(relation.Name, catalog[relation.Name], want); err != nil {
				return err
			}
		}
		var unsafeGrant bool
		if err := q.QueryRow(ctx, `with recursive reachable(oid) as (
			select oid from pg_catalog.pg_roles where rolname=$1
			union select m.roleid from pg_catalog.pg_auth_members m join reachable r on r.oid=m.member
		) select exists(select 1 from reachable r where
			pg_catalog.has_table_privilege(r.oid,$2::oid,'INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
			or pg_catalog.has_any_column_privilege(r.oid,$2::oid,'INSERT,UPDATE,REFERENCES')
			or exists(select 1 from pg_catalog.pg_attribute a where a.attrelid=$2::oid and a.attnum>0 and not a.attisdropped
				and (a.attname=any($3::text[]) or $4) and pg_catalog.has_column_privilege(r.oid,$2::oid,a.attnum,'SELECT')))`, reader, relation.oid, relation.WithheldColumns, table.View || table.Class == RowSecurityServer).Scan(&unsafeGrant); err != nil {
			return fmt.Errorf("read login: inspect grants on public.%s: %w", relation.Name, err)
		}
		if unsafeGrant {
			return fmt.Errorf("read login: unsafe effective grants on public.%s", relation.Name)
		}
	}
	var unsafeSchema bool
	if err := q.QueryRow(ctx, `with recursive reachable(oid) as (
		select oid from pg_catalog.pg_roles where rolname=$1
		union select m.roleid from pg_catalog.pg_auth_members m join reachable r on r.oid=m.member
	) select exists(select 1 from reachable r cross join pg_catalog.pg_namespace n
		where n.nspname !~ '^pg_' and n.nspname <> 'information_schema' and pg_catalog.has_schema_privilege(r.oid,n.oid,'CREATE'))`, reader).Scan(&unsafeSchema); err != nil {
		return fmt.Errorf("read login: inspect schema grants: %w", err)
	}
	if unsafeSchema {
		return fmt.Errorf("read login: %s can create schema objects", reader)
	}
	return nil
}
