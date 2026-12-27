package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// ErrKeysNotHeld refuses a private project or restricted member while the catalog cannot prove every row's protection.
var ErrKeysNotHeld = errors.New("row security keys are not held by the database")

const pgMaxIdentifierBytes = 63

// RowSecurityUniqueIndexDDL describes one non-transactional parent unique index migration required
// before a composite row-security foreign key can be added.
type RowSecurityUniqueIndexDDL struct {
	Table   string
	Name    string
	Columns []string
	SQL     string
}

type keyCatalog map[string]*keyRelation

type keyRelation struct {
	kind             string
	identifier       string
	partitionOf      string
	rowSecurity      bool
	forceRowSecurity bool
	securityInvoker  bool
	viewDefinition   string
	viewOptions      []string
	columns          map[string]keyColumn
	constraints      map[string]keyConstraint
	policies         map[string]keyPolicy
	uniqueColumns    [][]string
}

type keyColumn struct {
	typeName     string
	typeSchema   string
	typeModifier int32
}

type keyConstraint struct {
	Kind          string
	Validated     bool
	Enforced      bool
	NoInherit     bool
	Deferrable    bool
	Deferred      bool
	Expression    string
	Columns       []string
	ParentSchema  string
	Parent        string
	ParentColumns []string
	Match         string
	OnUpdate      string
	OnDelete      string
}

type keyPolicy struct {
	Command    string
	Permissive bool
	Roles      []string
	Using      string
	Check      string
}

// CheckRowSecurityKeys reads the live public catalog and refuses while any expected relation,
// key column, completed key fill, validated key CHECK constraint, required original or composite
// foreign key, view setting, or row-security policy is absent, unvalidated, or differs from the
// generated PostgreSQL 18 catalog expectations for canonical RowSecurityClasses. It also refuses
// while a mark is open for a row whose keys are still to be repaired.
func CheckRowSecurityKeys(ctx context.Context, q Queryer) error {
	expected, err := canonicalRowSecurityCatalog()
	if err != nil {
		return err
	}
	catalog, err := readKeyCatalog(ctx, q)
	if err != nil {
		return err
	}
	if err := checkRowSecurityKeys(RowSecurityClasses, catalog, expected); err != nil {
		return err
	}
	if _, hasMask := expected.Relations["events_reader"]; hasMask {
		if err := checkReaderMask(ctx, q, expected.Relations["events_reader"]); err != nil {
			return fmt.Errorf("%w: public.events_reader: %w", ErrKeysNotHeld, err)
		}
	}
	return checkRequiredKeyFills(ctx, q, expected.Fills)
}

// RowSecurityParentUniqueIndexSQL renders the standalone non-transactional CREATE UNIQUE INDEX
// CONCURRENTLY statements needed on parent tables before RowSecurityKeyValidationSQL can add
// composite row-security foreign keys. It executes no DDL.
func RowSecurityParentUniqueIndexSQL(ctx context.Context, q Queryer) ([]RowSecurityUniqueIndexDDL, error) {
	expected, err := canonicalRowSecurityCatalog()
	if err != nil {
		return nil, err
	}
	catalog, err := readKeyCatalog(ctx, q)
	if err != nil {
		return nil, err
	}
	return renderParentUniqueIndexSQL(RowSecurityClasses, catalog, expected)
}

// RowSecurityKeyValidationSQL renders separate committed transactional migration phases
// (ADD CONSTRAINT ... NOT VALID in one transaction, then VALIDATE CONSTRAINT in the next) for every
// missing or unvalidated key CHECK and composite foreign key across canonical RowSecurityClasses.
// It executes no DDL.
// The result is a standalone script, not a body for an already-open transaction.
func RowSecurityKeyValidationSQL(ctx context.Context, q Queryer) (string, error) {
	expected, err := canonicalRowSecurityCatalog()
	if err != nil {
		return "", err
	}
	catalog, err := readKeyCatalog(ctx, q)
	if err != nil {
		return "", err
	}
	if err := checkRequiredKeyFills(ctx, q, expected.Fills); err != nil {
		return "", err
	}
	return renderKeyValidationSQL(RowSecurityClasses, catalog, expected)
}

func readKeyCatalog(ctx context.Context, q Queryer) (keyCatalog, error) {
	if err := requireKeyCatalogSearchPath(ctx, q); err != nil {
		return nil, err
	}
	catalog := keyCatalog{}
	rows, err := q.Query(ctx, `
		select c.relname::text, pg_catalog.quote_ident(c.relname::text), c.relkind::text, c.relrowsecurity, c.relforcerowsecurity,
			coalesce('security_invoker=true' = any(c.reloptions), false),
			coalesce((select p.relname::text from pg_catalog.pg_inherits i
				join pg_catalog.pg_class p on p.oid = i.inhparent
				where i.inhrelid = c.oid and c.relispartition), ''),
			case when c.relkind = 'v' then pg_catalog.pg_get_viewdef(c.oid, false) else '' end,
			coalesce(array(select opt from unnest(c.reloptions) opt order by opt collate "C"), '{}'::text[])
		from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relkind in ('r', 'p', 'v', 'm', 'f')
			and not exists (
				select 1 from pg_catalog.pg_depend d
				where d.classid = 'pg_catalog.pg_class'::regclass and d.objid = c.oid
					and d.refclassid = 'pg_catalog.pg_extension'::regclass and d.deptype = 'e'
			)
		order by c.relname collate "C"`)
	if err != nil {
		return nil, fmt.Errorf("read row security relations: %w", err)
	}
	for rows.Next() {
		var name string
		relation := &keyRelation{columns: map[string]keyColumn{}, constraints: map[string]keyConstraint{}, policies: map[string]keyPolicy{}}
		if err := rows.Scan(&name, &relation.identifier, &relation.kind, &relation.rowSecurity, &relation.forceRowSecurity,
			&relation.securityInvoker, &relation.partitionOf, &relation.viewDefinition, &relation.viewOptions); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read row security relations: %w", err)
		}
		catalog[name] = relation
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read row security relations: %w", err)
	}
	rows.Close()
	rows, err = q.Query(ctx, `
		select c.relname::text, a.attname::text, tn.nspname::text, t.typname::text, a.atttypmod
		from pg_catalog.pg_attribute a join pg_catalog.pg_class c on c.oid = a.attrelid
		join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		join pg_catalog.pg_type t on t.oid = a.atttypid
		join pg_catalog.pg_namespace tn on tn.oid = t.typnamespace
		where n.nspname = 'public' and c.relkind in ('r', 'p', 'v', 'm', 'f')
			and a.attnum > 0 and not a.attisdropped`)
	if err != nil {
		return nil, fmt.Errorf("read row security columns: %w", err)
	}
	for rows.Next() {
		var table, name string
		var column keyColumn
		if err := rows.Scan(&table, &name, &column.typeSchema, &column.typeName, &column.typeModifier); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read row security columns: %w", err)
		}
		if relation := catalog[table]; relation != nil {
			relation.columns[name] = column
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read row security columns: %w", err)
	}
	rows.Close()
	rows, err = q.Query(ctx, `
		select r.relname::text, c.conname::text, c.contype::text,
			c.convalidated, c.conenforced, c.connoinherit, c.condeferrable, c.condeferred,
			coalesce(pg_catalog.pg_get_expr(c.conbin, c.conrelid, false), ''),
			array(select a.attname::text from unnest(c.conkey) with ordinality k(num, pos)
				join pg_catalog.pg_attribute a on a.attrelid = c.conrelid and a.attnum = k.num order by k.pos),
			coalesce(pn.nspname::text, ''), coalesce(p.relname::text, ''),
			array(select a.attname::text from unnest(c.confkey) with ordinality k(num, pos)
				join pg_catalog.pg_attribute a on a.attrelid = c.confrelid and a.attnum = k.num order by k.pos),
			c.confmatchtype::text, c.confupdtype::text, c.confdeltype::text
		from pg_catalog.pg_constraint c join pg_catalog.pg_class r on r.oid = c.conrelid
		join pg_catalog.pg_namespace n on n.oid = r.relnamespace
		left join pg_catalog.pg_class p on p.oid = c.confrelid
		left join pg_catalog.pg_namespace pn on pn.oid = p.relnamespace
		where n.nspname = 'public' and (c.contype = 'c' or c.contype = 'f' and c.conparentid = 0)`)
	if err != nil {
		return nil, fmt.Errorf("read row security constraints: %w", err)
	}
	for rows.Next() {
		var table, name string
		var constraint keyConstraint
		if err := rows.Scan(&table, &name, &constraint.Kind, &constraint.Validated, &constraint.Enforced,
			&constraint.NoInherit, &constraint.Deferrable, &constraint.Deferred, &constraint.Expression,
			&constraint.Columns, &constraint.ParentSchema, &constraint.Parent, &constraint.ParentColumns,
			&constraint.Match, &constraint.OnUpdate, &constraint.OnDelete); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read row security constraints: %w", err)
		}
		if relation := catalog[table]; relation != nil {
			relation.constraints[name] = constraint
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read row security constraints: %w", err)
	}
	rows.Close()
	rows, err = q.Query(ctx, `
		select c.relname::text, p.polname::text, p.polcmd::text, p.polpermissive,
			array(select role_name from (
				select case when role_oid = 0 then 'public' else pg_catalog.pg_get_userbyid(role_oid)::text end as role_name
				from unnest(p.polroles) role_oid
			) roles order by role_name collate "C"),
			coalesce(pg_catalog.pg_get_expr(p.polqual, p.polrelid, false), ''),
			coalesce(pg_catalog.pg_get_expr(p.polwithcheck, p.polrelid, false), '')
		from pg_catalog.pg_policy p join pg_catalog.pg_class c on c.oid = p.polrelid
		join pg_catalog.pg_namespace n on n.oid = c.relnamespace where n.nspname = 'public'`)
	if err != nil {
		return nil, fmt.Errorf("read row security policies: %w", err)
	}
	for rows.Next() {
		var table, name string
		var policy keyPolicy
		if err := rows.Scan(&table, &name, &policy.Command, &policy.Permissive, &policy.Roles, &policy.Using, &policy.Check); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read row security policies: %w", err)
		}
		if relation := catalog[table]; relation != nil {
			relation.policies[name] = policy
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read row security policies: %w", err)
	}
	rows.Close()
	rows, err = q.Query(ctx, `
		select c.relname::text,
			array(select a.attname::text from unnest(i.indkey) with ordinality k(num, pos)
				join pg_catalog.pg_attribute a on a.attrelid = i.indrelid and a.attnum = k.num
				where k.pos <= i.indnkeyatts order by k.pos)
		from pg_catalog.pg_index i join pg_catalog.pg_class c on c.oid = i.indrelid
		join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and i.indisunique and i.indisvalid and i.indisready and i.indislive
			and i.indimmediate and i.indpred is null and i.indexprs is null`)
	if err != nil {
		return nil, fmt.Errorf("read row security parent unique indexes: %w", err)
	}
	for rows.Next() {
		var table string
		var columns []string
		if err := rows.Scan(&table, &columns); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read row security parent unique indexes: %w", err)
		}
		if relation := catalog[table]; relation != nil {
			relation.uniqueColumns = append(relation.uniqueColumns, columns)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read row security parent unique indexes: %w", err)
	}
	rows.Close()
	return catalog, nil
}

func requireKeyCatalogSearchPath(ctx context.Context, q Queryer) error {
	var schemas []string
	if err := q.QueryRow(ctx, `select array(select schema_name::text
		from unnest(pg_catalog.current_schemas(true)) with ordinality schemas(schema_name, position)
		where schema_name !~ '^pg_temp_' order by position)`).Scan(&schemas); err != nil {
		return fmt.Errorf("read row security search_path: %w", err)
	}
	if !slices.Equal(schemas, []string{"pg_catalog", "public"}) {
		return fmt.Errorf("%w: catalog read requires search_path %q, got schemas %v", ErrKeysNotHeld, rowSecurityCatalogSearchPath, schemas)
	}
	return nil
}

func keyNotHeld(table, property string) error {
	return fmt.Errorf("%w: public.%s: %s", ErrKeysNotHeld, table, property)
}

func effectiveRowSecurityTable(classes RowSecurityList, catalog keyCatalog, name string) (RowSecurityTable, string, bool) {
	if table, ok := classes[name]; ok {
		return table, name, true
	}
	relation := catalog[name]
	if relation == nil || relation.partitionOf == "" {
		return RowSecurityTable{}, "", false
	}
	current := relation.partitionOf
	for range len(catalog) {
		parentRel := catalog[current]
		if parentRel == nil || parentRel.kind != "p" {
			return RowSecurityTable{}, "", false
		}
		if parent, ok := classes[current]; ok && parent.PartitionOf == "" {
			if parent.View {
				return RowSecurityTable{}, "", false
			}
			inherited := parent
			inherited.PartitionOf = relation.partitionOf
			return inherited, current, true
		}
		if parentRel.partitionOf == "" {
			return RowSecurityTable{}, "", false
		}
		current = parentRel.partitionOf
	}
	return RowSecurityTable{}, "", false
}

func retirablePartitionParentHeld(classes RowSecurityList, catalog keyCatalog, name string) bool {
	table, known := classes[name]
	if !known || !table.Retirable || table.PartitionOf == "" || table.View || table.Unkeyed {
		return false
	}
	parentName := table.PartitionOf
	for range len(classes) {
		parent, exists := classes[parentName]
		relation := catalog[parentName]
		if !exists || parent.View || parent.Unkeyed || parent.Class != table.Class ||
			!slices.Equal(RowSecurityColumns(classes, parentName), RowSecurityColumns(classes, name)) ||
			relation == nil || relation.kind != "p" || relation.partitionOf != parent.PartitionOf {
			return false
		}
		if parent.PartitionOf == "" {
			return !parent.Retirable
		}
		parentName = parent.PartitionOf
	}
	return false
}

func checkKeyCensus(classes RowSecurityList, catalog keyCatalog) error {
	if len(classes) == 0 {
		return fmt.Errorf("%w: no row security inventory", ErrKeysNotHeld)
	}
	for _, name := range slices.Sorted(maps.Keys(catalog)) {
		relation := catalog[name]
		if name == "events_reader" && classes[name].Class == "" {
			if relation.kind != "v" {
				return keyNotHeld(name, "relation kind differs from approved mask view")
			}
			continue
		}
		table, classKey, ok := effectiveRowSecurityTable(classes, catalog, name)
		if !ok {
			return keyNotHeld(name, "relation has no row security class")
		}
		if relation.kind != "r" && relation.kind != "p" && relation.kind != "v" || table.View != (relation.kind == "v") {
			return keyNotHeld(name, "relation kind differs from its class")
		}
		if table.Unkeyed {
			return keyNotHeld(name, "key expansion is absent")
		}
		current := name
		for depth := range len(catalog) {
			parentName := catalog[current].partitionOf
			if parentName == "" {
				break
			}
			parent := catalog[parentName]
			if depth == len(catalog)-1 || parent == nil || parent.kind != "p" {
				return keyNotHeld(name, "partition has no compatible catalog root")
			}
			if parentClass, exists := classes[parentName]; exists &&
				(parentClass.View || parentClass.Class != table.Class ||
					!slices.Equal(RowSecurityColumns(classes, parentName), RowSecurityColumns(classes, classKey))) {
				return keyNotHeld(name, "partition class or protection columns differ from its parent")
			}
			current = parentName
		}
	}
	for _, name := range slices.Sorted(maps.Keys(classes)) {
		table := classes[name]
		if table.Retirable && !retirablePartitionParentHeld(classes, catalog, name) {
			return keyNotHeld(name, "retirable partition has no required partitioned parent")
		}
		relation := catalog[name]
		switch table.Class {
		case RowSecurityProject, RowSecurityOwned, RowSecurityLink, RowSecurityServer, RowSecurityNone:
		default:
			return keyNotHeld(name, "unknown row security class")
		}
		if table.Unkeyed {
			return keyNotHeld(name, "key expansion is absent")
		}
		if relation == nil {
			if table.Retirable {
				continue
			}
			return keyNotHeld(name, "expected relation is absent")
		}
		if table.View != (relation.kind == "v") || relation.kind != "r" && relation.kind != "p" && relation.kind != "v" {
			return keyNotHeld(name, "relation kind differs from its class")
		}
		if relation.partitionOf != table.PartitionOf && !(table.Retirable && relation.partitionOf == "") {
			return keyNotHeld(name, "partition attachment differs from its class")
		}
	}
	return nil
}

func expectedRelationFor(catalog keyCatalog, expected *rowSecurityCatalog, name, classKey string) (rowSecurityExpectedRelation, bool) {
	if relation, exists := expected.Relations[name]; exists {
		return relation, true
	}
	live := catalog[name]
	if classKey != "" && classKey != name && live != nil && live.partitionOf != "" {
		relation, exists := expected.Relations[classKey]
		if !exists {
			return rowSecurityExpectedRelation{}, false
		}
		if live.identifier == "" && len(relation.PolicyTemplates) != 0 {
			return rowSecurityExpectedRelation{}, false
		}
		return bindExpectedPolicies(live.identifier, relation), true
	}
	return rowSecurityExpectedRelation{}, false
}

func checkRowSecurityKeys(classes RowSecurityList, catalog keyCatalog, expected *rowSecurityCatalog) error {
	if expected == nil || len(expected.Relations) == 0 {
		return fmt.Errorf("%w: generated PostgreSQL 18 row security catalog is absent", ErrKeysNotHeld)
	}
	if err := checkKeyCensus(classes, catalog); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(expected.Relations)) {
		if catalog[name] == nil && !retirablePartitionParentHeld(classes, catalog, name) {
			return keyNotHeld(name, "expected relation is absent")
		}
	}
	for _, name := range slices.Sorted(maps.Keys(catalog)) {
		relation := catalog[name]
		if name == "events_reader" && classes[name].Class == "" {
			want, ok := expected.Relations[name]
			if !ok {
				return keyNotHeld(name, "generated catalog expectation is absent")
			}
			if err := checkExpectedView(name, relation, want, false); err != nil {
				return err
			}
			continue
		}
		table, classKey, ok := effectiveRowSecurityTable(classes, catalog, name)
		if !ok {
			return keyNotHeld(name, "relation has no row security class")
		}
		want, ok := expectedRelationFor(catalog, expected, name, classKey)
		if !ok {
			return keyNotHeld(name, "generated catalog expectation is absent")
		}
		if table.View {
			if err := checkExpectedView(name, relation, want, table.Keyed() || table.Class == RowSecurityServer); err != nil {
				return err
			}
			continue
		}
		if relation.partitionOf == "" && relation.kind != want.Kind {
			return keyNotHeld(name, "relation kind differs from generated catalog expectation")
		}
		if err := checkExpectedPolicies(name, relation, want); err != nil {
			return err
		}
		if table.PartitionOf == "" {
			if err := checkExpectedForeignKeys(name, relation, catalog, want, true); err != nil {
				return err
			}
		}
		if !table.Keyed() {
			continue
		}
		if err := checkExpectedColumns(classes, classKey, name, relation, want); err != nil {
			return err
		}
		if want.Check == nil || want.CheckName == "" {
			return keyNotHeld(name, "generated key CHECK expectation is absent")
		}
		heldCheck, exists := relation.constraints[want.CheckName]
		if !exists {
			return keyNotHeld(name, "constraint "+want.CheckName+" is absent")
		}
		if err := checkHeldKeyConstraint(name, want.CheckName, heldCheck, *want.Check, true); err != nil {
			return err
		}
	}
	return nil
}

func checkExpectedView(name string, relation *keyRelation, want rowSecurityExpectedRelation, requireInvoker bool) error {
	if relation.kind != "v" || want.Kind != "v" {
		return keyNotHeld(name, "relation is not a view")
	}
	if requireInvoker && !relation.securityInvoker {
		return keyNotHeld(name, "view does not set security_invoker=true")
	}
	if want.ViewDefinition == "" || relation.viewDefinition != want.ViewDefinition || !slices.Equal(relation.viewOptions, want.ViewOptions) {
		return keyNotHeld(name, "view definition or options differ from generated catalog expectation")
	}
	return nil
}

func checkExpectedColumns(classes RowSecurityList, classKey, tableName string, relation *keyRelation, want rowSecurityExpectedRelation) error {
	if err := checkKeyColumns(classes, classKey, tableName, relation); err != nil {
		return err
	}
	if len(want.Columns) == 0 {
		return keyNotHeld(tableName, "generated column expectations are absent")
	}
	for _, column := range slices.Sorted(maps.Keys(want.Columns)) {
		expected := want.Columns[column]
		held, exists := relation.columns[column]
		if !exists || held.typeSchema != expected.TypeSchema || held.typeName != expected.TypeName || held.typeModifier != expected.TypeModifier {
			return keyNotHeld(tableName, "key column "+column+" differs from generated catalog expectation")
		}
	}
	return nil
}

func checkExpectedPolicies(table string, relation *keyRelation, want rowSecurityExpectedRelation) error {
	if relation.rowSecurity != want.RowSecurity || relation.forceRowSecurity != want.ForceRowSecurity {
		return keyNotHeld(table, "row level security flags differ from generated catalog expectation")
	}
	if len(relation.policies) != len(want.Policies) {
		return keyNotHeld(table, "row level security policy set differs from generated catalog expectation")
	}
	for _, name := range slices.Sorted(maps.Keys(want.Policies)) {
		expected := want.Policies[name]
		held, exists := relation.policies[name]
		if !exists {
			return keyNotHeld(table, "policy "+name+" is absent")
		}
		if held.Command != expected.Command || held.Permissive != expected.Permissive ||
			!slices.Equal(held.Roles, expected.Roles) || held.Using != expected.Using || held.Check != expected.Check {
			return keyNotHeld(table, "policy "+name+" differs from generated catalog expectation")
		}
	}
	return nil
}

func checkExpectedForeignKeys(tableName string, relation *keyRelation, catalog keyCatalog, want rowSecurityExpectedRelation, requireComposite bool) error {
	known := make(map[string]bool, len(want.ForeignKeys)*2)
	for _, fkName := range slices.Sorted(maps.Keys(want.ForeignKeys)) {
		fk := want.ForeignKeys[fkName]
		known[fkName] = true
		heldOrig, exists := relation.constraints[fkName]
		if !exists {
			return keyNotHeld(tableName, "original foreign key "+fkName+" is absent")
		}
		if err := checkHeldKeyConstraint(tableName, fkName, heldOrig, fk.Original, false); err != nil {
			return err
		}
		if heldOrig.Validated != fk.Original.Validated {
			return keyNotHeld(tableName, "original foreign key "+fkName+" has changed validation state")
		}
		if !fk.Metadata.Eligible {
			if strings.TrimSpace(fk.Metadata.Reason) == "" {
				return keyNotHeld(tableName, "excluded foreign key "+fkName+" has no exclusion reason")
			}
			continue
		}
		if fk.Composite == nil || fk.CompositeName == "" {
			return keyNotHeld(tableName, "eligible foreign key "+fkName+" has no generated composite expectation")
		}
		known[fk.CompositeName] = true
		if !requireComposite {
			continue
		}
		parentRel := catalog[fk.Composite.Parent]
		if parentRel == nil || !hasUniqueColumnSet(parentRel.uniqueColumns, fk.Composite.ParentColumns) {
			return keyNotHeld(fk.Composite.Parent, fmt.Sprintf("missing unique index %s on (%s) required by public.%s.%s",
				fk.UniqueIndexName, strings.Join(fk.Composite.ParentColumns, ", "), tableName, fk.CompositeName))
		}
		heldComp, exists := relation.constraints[fk.CompositeName]
		if !exists {
			return keyNotHeld(tableName, "constraint "+fk.CompositeName+" is absent")
		}
		if err := checkHeldKeyConstraint(tableName, fk.CompositeName, heldComp, *fk.Composite, true); err != nil {
			return err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(relation.constraints)) {
		if relation.constraints[name].Kind == "f" && !known[name] {
			return keyNotHeld(tableName, "foreign key "+name+" is absent from generated catalog expectations")
		}
	}
	return nil
}

func renderParentUniqueIndexSQL(classes RowSecurityList, catalog keyCatalog, expected *rowSecurityCatalog) ([]RowSecurityUniqueIndexDDL, error) {
	if expected == nil || len(expected.Relations) == 0 {
		return nil, fmt.Errorf("%w: generated PostgreSQL 18 row security catalog is absent", ErrKeysNotHeld)
	}
	if err := checkKeyCensus(classes, catalog); err != nil {
		return nil, err
	}
	type uniqueTarget struct {
		table   string
		name    string
		columns []string
	}
	needed := map[string]uniqueTarget{}
	for _, name := range slices.Sorted(maps.Keys(catalog)) {
		if name == "events_reader" && classes[name].Class == "" {
			continue
		}
		table, classKey, ok := effectiveRowSecurityTable(classes, catalog, name)
		if !ok || table.View {
			continue
		}
		want, ok := expectedRelationFor(catalog, expected, name, classKey)
		if !ok {
			return nil, keyNotHeld(name, "generated catalog expectation is absent")
		}
		if table.Keyed() {
			if err := checkExpectedColumns(classes, classKey, name, catalog[name], want); err != nil {
				return nil, err
			}
		}
		if table.PartitionOf != "" {
			continue
		}
		if err := checkExpectedForeignKeys(name, catalog[name], catalog, want, false); err != nil {
			return nil, err
		}
		for _, fkName := range slices.Sorted(maps.Keys(want.ForeignKeys)) {
			fk := want.ForeignKeys[fkName]
			if !fk.Metadata.Eligible {
				continue
			}
			parentRel := catalog[fk.Composite.Parent]
			if parentRel == nil {
				return nil, keyNotHeld(fk.Composite.Parent, "referenced parent relation is absent")
			}
			if hasUniqueColumnSet(parentRel.uniqueColumns, fk.Composite.ParentColumns) {
				continue
			}
			if parentRel.kind == "p" {
				return nil, keyNotHeld(fk.Composite.Parent, "partitioned parent cannot build unique index concurrently")
			}
			sortedCols := slices.Clone(fk.Composite.ParentColumns)
			slices.Sort(sortedCols)
			key := fk.Composite.Parent + "\x00" + strings.Join(sortedCols, "\x00")
			if _, seen := needed[key]; !seen {
				needed[key] = uniqueTarget{
					table:   fk.Composite.Parent,
					name:    fk.UniqueIndexName,
					columns: slices.Clone(fk.Composite.ParentColumns),
				}
			}
		}
	}
	var result []RowSecurityUniqueIndexDDL
	for _, key := range slices.Sorted(maps.Keys(needed)) {
		target := needed[key]
		stmt := fmt.Sprintf("-- pgmigrate:non-transactional\ncreate unique index concurrently if not exists %s on public.%s (%s);",
			pgx.Identifier{target.name}.Sanitize(), pgx.Identifier{target.table}.Sanitize(), keyIdentifiers(target.columns))
		result = append(result, RowSecurityUniqueIndexDDL{
			Table:   target.table,
			Name:    target.name,
			Columns: target.columns,
			SQL:     stmt,
		})
	}
	return result, nil
}

func renderKeyValidationSQL(classes RowSecurityList, catalog keyCatalog, expected *rowSecurityCatalog) (string, error) {
	if expected == nil || len(expected.Relations) == 0 {
		return "", fmt.Errorf("%w: generated PostgreSQL 18 row security catalog is absent", ErrKeysNotHeld)
	}
	if err := checkKeyCensus(classes, catalog); err != nil {
		return "", err
	}
	var addStmts []string
	var validateStmts []string
	for _, name := range slices.Sorted(maps.Keys(catalog)) {
		relation := catalog[name]
		if name == "events_reader" && classes[name].Class == "" {
			want, ok := expected.Relations[name]
			if !ok {
				return "", keyNotHeld(name, "generated catalog expectation is absent")
			}
			if err := checkExpectedView(name, relation, want, false); err != nil {
				return "", err
			}
			continue
		}
		table, classKey, ok := effectiveRowSecurityTable(classes, catalog, name)
		if !ok {
			return "", keyNotHeld(name, "relation has no row security class")
		}
		want, ok := expectedRelationFor(catalog, expected, name, classKey)
		if !ok {
			return "", keyNotHeld(name, "generated catalog expectation is absent")
		}
		if table.View {
			if err := checkExpectedView(name, relation, want, table.Keyed() || table.Class == RowSecurityServer); err != nil {
				return "", err
			}
			continue
		}
		if err := checkExpectedPolicies(name, relation, want); err != nil {
			return "", err
		}
		if table.PartitionOf == "" {
			if err := checkExpectedForeignKeys(name, relation, catalog, want, false); err != nil {
				return "", err
			}
		}
		if !table.Keyed() {
			continue
		}
		if err := checkExpectedColumns(classes, classKey, name, relation, want); err != nil {
			return "", err
		}
		if table.PartitionOf != "" {
			continue
		}
		if want.Check == nil || want.CheckName == "" || strings.TrimSpace(want.CheckSource) == "" {
			return "", keyNotHeld(name, "generated key CHECK expectation is absent")
		}
		if held, exists := relation.constraints[want.CheckName]; exists {
			if err := checkHeldKeyConstraint(name, want.CheckName, held, *want.Check, false); err != nil {
				return "", err
			}
			if !held.Validated {
				validateStmts = append(validateStmts, fmt.Sprintf("alter table public.%s validate constraint %s;",
					pgx.Identifier{name}.Sanitize(), pgx.Identifier{want.CheckName}.Sanitize()))
			}
		} else {
			addStmts = append(addStmts, fmt.Sprintf("alter table public.%s add constraint %s check (%s) not valid;",
				pgx.Identifier{name}.Sanitize(), pgx.Identifier{want.CheckName}.Sanitize(), want.CheckSource))
			validateStmts = append(validateStmts, fmt.Sprintf("alter table public.%s validate constraint %s;",
				pgx.Identifier{name}.Sanitize(), pgx.Identifier{want.CheckName}.Sanitize()))
		}
		for _, fkName := range slices.Sorted(maps.Keys(want.ForeignKeys)) {
			fk := want.ForeignKeys[fkName]
			if !fk.Metadata.Eligible {
				continue
			}
			parentRel := catalog[fk.Composite.Parent]
			if parentRel == nil || !hasUniqueColumnSet(parentRel.uniqueColumns, fk.Composite.ParentColumns) {
				return "", keyNotHeld(fk.Composite.Parent, fmt.Sprintf("missing unique index %s on (%s) required by public.%s.%s",
					fk.UniqueIndexName, strings.Join(fk.Composite.ParentColumns, ", "), name, fk.CompositeName))
			}
			if held, exists := relation.constraints[fk.CompositeName]; exists {
				if err := checkHeldKeyConstraint(name, fk.CompositeName, held, *fk.Composite, false); err != nil {
					return "", err
				}
				if !held.Validated {
					validateStmts = append(validateStmts, fmt.Sprintf("alter table public.%s validate constraint %s;",
						pgx.Identifier{name}.Sanitize(), pgx.Identifier{fk.CompositeName}.Sanitize()))
				}
				continue
			}
			if strings.TrimSpace(fk.AddSQL) == "" {
				return "", keyNotHeld(name, "generated composite foreign key DDL is absent for "+fk.CompositeName)
			}
			addStmts = append(addStmts, fk.AddSQL)
			validateStmts = append(validateStmts, fmt.Sprintf("alter table public.%s validate constraint %s;",
				pgx.Identifier{name}.Sanitize(), pgx.Identifier{fk.CompositeName}.Sanitize()))
		}
	}
	var phases []string
	if len(addStmts) != 0 {
		phases = append(phases, "begin;\n"+strings.Join(addStmts, "\n")+"\ncommit;")
	}
	if len(validateStmts) != 0 {
		phases = append(phases, "begin;\n"+strings.Join(validateStmts, "\n")+"\ncommit;")
	}
	if len(phases) == 0 {
		return "", nil
	}
	return strings.Join(phases, "\n") + "\n", nil
}

func renderCompositeFKAddSQL(table, name string, want keyConstraint) (string, error) {
	match, err := fkMatchSQL(want.Match)
	if err != nil {
		return "", keyNotHeld(table, "foreign key "+name+": "+err.Error())
	}
	onUpdate, err := fkActionSQL(want.OnUpdate)
	if err != nil {
		return "", keyNotHeld(table, "foreign key "+name+": "+err.Error())
	}
	onDelete, err := fkActionSQL(want.OnDelete)
	if err != nil {
		return "", keyNotHeld(table, "foreign key "+name+": "+err.Error())
	}
	var b strings.Builder
	fmt.Fprintf(&b, "alter table public.%s add constraint %s foreign key (%s) references public.%s (%s) %s",
		pgx.Identifier{table}.Sanitize(),
		pgx.Identifier{name}.Sanitize(),
		keyIdentifiers(want.Columns),
		pgx.Identifier{want.Parent}.Sanitize(),
		keyIdentifiers(want.ParentColumns),
		match,
	)
	if onUpdate != "" {
		b.WriteString(" on update ")
		b.WriteString(onUpdate)
	}
	if onDelete != "" {
		b.WriteString(" on delete ")
		b.WriteString(onDelete)
	}
	if want.Deferrable {
		if want.Deferred {
			b.WriteString(" deferrable initially deferred")
		} else {
			b.WriteString(" deferrable initially immediate")
		}
	}
	b.WriteString(" not valid;")
	return b.String(), nil
}

func fkMatchSQL(code string) (string, error) {
	switch code {
	case "s":
		return "match simple", nil
	case "f":
		return "match full", nil
	default:
		return "", fmt.Errorf("unsupported match code %q", code)
	}
}

func fkActionSQL(code string) (string, error) {
	switch code {
	case "a":
		return "", nil
	case "r":
		return "restrict", nil
	case "c":
		return "cascade", nil
	default:
		return "", fmt.Errorf("unsupported action code %q", code)
	}
}

func parentUniqueIndexName(parent string, columns []string) (string, error) {
	name := parent + "_" + strings.Join(columns, "_") + "_row_security_uniq"
	if len(name) > pgMaxIdentifierBytes {
		return "", keyNotHeld(parent, "required unique index name "+name+" exceeds PostgreSQL identifier limit")
	}
	return name, nil
}

func hasUniqueColumnSet(uniqueSets [][]string, want []string) bool {
	target := slices.Clone(want)
	slices.Sort(target)
	for _, cols := range uniqueSets {
		if len(cols) != len(target) {
			continue
		}
		candidate := slices.Clone(cols)
		slices.Sort(candidate)
		if slices.Equal(candidate, target) {
			return true
		}
	}
	return false
}

func checkHeldKeyConstraint(table, name string, held, want keyConstraint, validated bool) error {
	if held.Kind != want.Kind || !held.Enforced || validated && !held.Validated ||
		held.Deferrable != want.Deferrable || held.Deferred != want.Deferred {
		return keyNotHeld(table, "constraint "+name+" has the wrong type or enforcement state")
	}
	if held.Kind == "c" {
		if held.NoInherit != want.NoInherit {
			return keyNotHeld(table, "constraint "+name+" has the wrong inheritance state")
		}
		columns, expected := slices.Clone(held.Columns), slices.Clone(want.Columns)
		slices.Sort(columns)
		slices.Sort(expected)
		if held.Expression != want.Expression || !slices.Equal(columns, expected) {
			return keyNotHeld(table, "constraint "+name+" has the wrong expression or columns")
		}
	} else if !slices.Equal(held.Columns, want.Columns) || !slices.Equal(held.ParentColumns, want.ParentColumns) ||
		held.Parent != want.Parent || held.ParentSchema != want.ParentSchema || held.Match != want.Match ||
		held.OnUpdate != want.OnUpdate || held.OnDelete != want.OnDelete {
		return keyNotHeld(table, "constraint "+name+" has the wrong parent identity or actions")
	}
	return nil
}

var keyMarkTables = []string{"live_undelivered_marks_owed"}

func checkRequiredKeyFills(ctx context.Context, q Queryer, tables []string) error {
	if len(tables) == 0 {
		return fmt.Errorf("%w: no key-fill inventory", ErrKeysNotHeld)
	}
	var done int
	if err := q.QueryRow(ctx, `select count(*) from public.key_fills where table_name = any($1) and done_at is not null`, tables).Scan(&done); err != nil {
		return fmt.Errorf("%w: read key fills: %w", ErrKeysNotHeld, err)
	}
	if done != len(tables) {
		return fmt.Errorf("%w: %d of %d key fills are complete", ErrKeysNotHeld, done, len(tables))
	}
	for _, table := range keyMarkTables {
		var open int
		if err := q.QueryRow(ctx, "select count(*) from "+pgx.Identifier{"public", table}.Sanitize()).Scan(&open); err != nil {
			return fmt.Errorf("%w: read open key marks of public.%s: %w", ErrKeysNotHeld, table, err)
		}
		if open != 0 {
			return keyNotHeld(table, fmt.Sprintf("%d open marks of rows whose keys are still to be repaired", open))
		}
	}
	return nil
}

func keyIdentifiers(columns []string) string {
	quoted := make([]string, len(columns))
	for i, column := range columns {
		quoted[i] = pgx.Identifier{column}.Sanitize()
	}
	return strings.Join(quoted, ", ")
}

func checkKeyColumns(classes RowSecurityList, classKey, tableName string, relation *keyRelation) error {
	columns := RowSecurityColumns(classes, classKey)
	if len(columns) == 0 {
		return keyNotHeld(tableName, "key columns are absent from canonical metadata")
	}
	for _, column := range columns {
		typeName, ok := canonicalKeyColumnType(column.Type)
		if !ok {
			return keyNotHeld(tableName, "key column "+column.Name+" has unsupported canonical type "+column.Type)
		}
		held, exists := relation.columns[column.Name]
		if !exists || held.typeSchema != "pg_catalog" || held.typeName != typeName || held.typeModifier != -1 {
			return keyNotHeld(tableName, "key column "+column.Name+" is absent or has the wrong type")
		}
	}
	return nil
}

func canonicalKeyColumnType(kind string) (string, bool) {
	switch kind {
	case "text":
		return "text", true
	case "text[]":
		return "_text", true
	case "boolean", "bool":
		return "bool", true
	default:
		return "", false
	}
}
