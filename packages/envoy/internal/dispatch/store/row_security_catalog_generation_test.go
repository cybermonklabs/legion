package store

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type rowSecurityCatalogDatabase interface {
	Queryer
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

func TestGenerateRowSecurityCatalog(t *testing.T) {
	expected := generateCanonicalRowSecurityCatalog(t)
	data, err := json.MarshalIndent(expected, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeRowSecurityCatalog(string(data), expected.Source); err != nil {
		t.Fatal(err)
	}
	out := os.Getenv("LEGION_GO_JOB_ARTIFACTS")
	if out == "" {
		return
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	jsonPath := filepath.Join(out, "row_security_catalog_pg18.json")
	if err := os.WriteFile(jsonPath, append(data, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	goPath := filepath.Join(out, "row_security_catalog_pg18.go")
	goSource := "package store\n\nimport _ \"embed\"\n\n//go:embed row_security_catalog_pg18.json\nvar embeddedRowSecurityCatalogData string\n\nfunc init() {\n\trowSecurityCatalogData = embeddedRowSecurityCatalogData\n}\n"
	if err := os.WriteFile(goPath, []byte(goSource), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("generated source=%s relations=%d search_path=%q JSON=%s Go=%s", expected.Source, len(expected.Relations), expected.SearchPath, jsonPath, goPath)
}

func generateCanonicalRowSecurityCatalog(t *testing.T) *rowSecurityCatalog {
	t.Helper()
	database := openTestStore(t)
	ctx := context.Background()
	inputs, source, err := rowSecurityCatalogInputs(RowSecurityClasses)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.FillKeys(ctx, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal(err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "set local search_path = pg_catalog, public"); err != nil {
		t.Fatal(err)
	}
	before, err := readKeyCatalog(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkKeyGenerationCensus(RowSecurityClasses, before); err != nil {
		t.Fatal(err)
	}
	for _, name := range slices.Sorted(maps.Keys(inputs)) {
		if RowSecurityClasses[name].View {
			continue
		}
		for _, policy := range inputs[name].Metadata.Policies {
			if _, exists := before[name].policies[policy.Name]; !exists {
				t.Fatalf("public.%s: migrated canonical request policy %s is absent", name, policy.Name)
			}
		}
	}
	if err := installCandidateReaderCatalog(ctx, tx, RowSecurityClasses, before); err != nil {
		t.Fatal(err)
	}
	keyFills := rowSecurityKeyFills()
	fills := make([]string, len(keyFills))
	for i, fill := range keyFills {
		fills[i] = fill.table
		if fill.progress != "" {
			fills[i] = fill.progress
		}
	}
	slices.Sort(fills)
	if err := checkRequiredKeyFills(ctx, tx, fills); err != nil {
		t.Fatal(err)
	}
	expected, err := generateRowSecurityCatalog(ctx, tx, RowSecurityClasses, inputs, source, fills)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range slices.Sorted(maps.Keys(inputs)) {
		if RowSecurityClasses[name].View {
			continue
		}
		for _, policy := range inputs[name].Metadata.Policies {
			held := before[name].policies[policy.Name]
			want := expected.Relations[name].Policies[policy.Name]
			if !sameCatalogPolicy(held, want) {
				t.Fatalf("public.%s: migrated request policy %s differs from canonical metadata", name, policy.Name)
			}
		}
	}
	catalog, err := readKeyCatalog(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkRowSecurityKeys(RowSecurityClasses, catalog, expected); err != nil {
		t.Fatalf("canonical actual catalog does not satisfy its generated contract: %v", err)
	}
	return expected
}

func TestEmbeddedRowSecurityCatalogMatchesCanonicalPostgreSQL(t *testing.T) {
	generated := generateCanonicalRowSecurityCatalog(t)
	embedded, err := canonicalRowSecurityCatalog()
	if err != nil {
		t.Fatal(err)
	}
	held, err := json.Marshal(embedded)
	if err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(generated)
	if err != nil {
		t.Fatal(err)
	}
	if string(held) != string(want) {
		t.Fatal("embedded catalog differs from offline PostgreSQL 18 generation for this canonical source")
	}
}

func installCandidateReaderCatalog(ctx context.Context, q rowSecurityCatalogDatabase, classes RowSecurityList, before keyCatalog) error {
	if _, err := q.Exec(ctx, `do $$ begin
		if not exists (select 1 from pg_catalog.pg_roles where rolname = 'dispatch_row_limited') then
			create role dispatch_row_limited nologin nobypassrls;
		end if;
		if not exists (select 1 from pg_catalog.pg_roles where rolname = 'dispatch_dump_reader') then
			create role dispatch_dump_reader nologin nobypassrls;
		end if;
	end $$`); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(classes)) {
		if classes[name].View {
			continue
		}
		for _, policy := range []string{readLoginPolicy, readLoginPermit, readDumpPolicy} {
			if _, err := q.Exec(ctx, "drop policy if exists "+pgx.Identifier{policy}.Sanitize()+" on public."+pgx.Identifier{name}.Sanitize()); err != nil {
				return err
			}
		}
	}
	ddl, err := readLoginSQL(classes, nil)
	if err != nil {
		return err
	}
	if _, err := q.Exec(ctx, ddl); err != nil {
		return err
	}
	if _, err := q.Exec(ctx, "drop view if exists public.events_reader"); err != nil {
		return err
	}
	view, err := readerMaskDefinition(classes)
	if err != nil {
		return err
	}
	if _, err := q.Exec(ctx, view); err != nil {
		return err
	}
	after, err := readKeyCatalog(ctx, q)
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(classes)) {
		if classes[name].View {
			continue
		}
		for _, policy := range []string{readLoginPolicy, readLoginPermit, readDumpPolicy} {
			if original, exists := before[name].policies[policy]; exists && !sameCatalogPolicy(original, after[name].policies[policy]) {
				return keyNotHeld(name, "migrated reader policy "+policy+" differs from canonical reader DDL")
			}
		}
	}
	if original := before["events_reader"]; original != nil {
		if original.viewDefinition != after["events_reader"].viewDefinition || !slices.Equal(original.viewOptions, after["events_reader"].viewOptions) {
			return keyNotHeld("events_reader", "migrated view differs from canonical reader DDL")
		}
	}
	return nil
}

func sameCatalogPolicy(a, b keyPolicy) bool {
	return a.Command == b.Command && a.Permissive == b.Permissive && slices.Equal(a.Roles, b.Roles) && a.Using == b.Using && a.Check == b.Check
}

func checkKeyGenerationCensus(classes RowSecurityList, catalog keyCatalog) error {
	if err := checkKeyCensus(classes, catalog); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(classes)) {
		relation := catalog[name]
		if relation == nil {
			return keyNotHeld(name, "fresh migration catalog relation is absent")
		}
		if relation.partitionOf != classes[name].PartitionOf {
			return keyNotHeld(name, "fresh migration partition attachment differs from its class")
		}
	}
	return nil
}

func generateRowSecurityCatalog(ctx context.Context, q rowSecurityCatalogDatabase, classes RowSecurityList, inputs map[string]rowSecurityCatalogInput, source string, fills []string) (*rowSecurityCatalog, error) {
	var major int
	if err := q.QueryRow(ctx, `select current_setting('server_version_num')::integer / 10000`).Scan(&major); err != nil {
		return nil, fmt.Errorf("read catalog generator PostgreSQL version: %w", err)
	}
	if major != 18 {
		return nil, fmt.Errorf("catalog generation requires PostgreSQL 18, got %d", major)
	}
	catalog, err := readKeyCatalog(ctx, q)
	if err != nil {
		return nil, err
	}
	if err := checkKeyGenerationCensus(classes, catalog); err != nil {
		return nil, err
	}
	if len(inputs) != len(classes) {
		return nil, fmt.Errorf("catalog generator requires metadata for every canonical relation")
	}
	expected := &rowSecurityCatalog{
		Format: rowSecurityCatalogFormat, PostgresMajor: major, SearchPath: rowSecurityCatalogSearchPath,
		Source: source, Fills: slices.Clone(fills), Relations: make(map[string]rowSecurityExpectedRelation, len(classes)+1),
	}
	for _, name := range slices.Sorted(maps.Keys(classes)) {
		relation := catalog[name]
		table := classes[name]
		input, hasInput := inputs[name]
		if !hasInput {
			return nil, keyNotHeld(name, "canonical generator metadata is absent")
		}
		want := rowSecurityExpectedRelation{
			Kind: relation.kind, PartitionOf: relation.partitionOf, RowSecurity: relation.rowSecurity,
			ForceRowSecurity: relation.forceRowSecurity, ViewDefinition: relation.viewDefinition, ViewOptions: slices.Clone(relation.viewOptions),
			Columns: map[string]rowSecurityExpectedColumn{}, Policies: map[string]keyPolicy{}, ForeignKeys: map[string]rowSecurityExpectedForeignKey{},
		}
		if table.View {
			expected.Relations[name] = want
			continue
		}
		if table.Keyed() {
			if err := checkKeyColumns(classes, name, name, relation); err != nil {
				return nil, err
			}
			if len(input.Metadata.Columns) == 0 || len(input.Metadata.Policies) == 0 || strings.TrimSpace(input.Metadata.Complete) == "" {
				return nil, keyNotHeld(name, "canonical protection metadata is incomplete")
			}
			for _, column := range input.Metadata.Columns {
				held := relation.columns[column.Name]
				want.Columns[column.Name] = rowSecurityExpectedColumn{held.typeSchema, held.typeName, held.typeModifier}
			}
			if table.PartitionOf == "" {
				if input.CheckName == "" || len(input.CheckName) > pgMaxIdentifierBytes || strings.TrimSpace(input.CheckSource) == "" {
					return nil, keyNotHeld(name, "canonical key CHECK name or source is absent or invalid")
				}
				want.CheckName, want.CheckSource = input.CheckName, input.CheckSource
			}
		}
		allowed := map[string]bool{readLoginPolicy: true, readLoginPermit: true, readDumpPolicy: true}
		for _, policy := range input.Metadata.Policies {
			allowed[policy.Name] = true
		}
		for policy := range relation.policies {
			if !allowed[policy] {
				return nil, keyNotHeld(name, "migrated policy "+policy+" has no canonical metadata")
			}
		}
		if len(input.Metadata.Policies) != 0 {
			if err := installCatalogPolicies(ctx, q, name, input.Metadata.Policies); err != nil {
				return nil, err
			}
		}
		if table.PartitionOf == "" {
			foreignKeys, err := deriveCatalogForeignKeys(ctx, q, name, relation, catalog, input.ForeignKeys)
			if err != nil {
				return nil, err
			}
			want.ForeignKeys = foreignKeys
		}
		expected.Relations[name] = want
	}
	for _, name := range slices.Sorted(maps.Keys(expected.Relations)) {
		want := expected.Relations[name]
		if want.CheckName == "" {
			continue
		}
		if _, exists := catalog[name].constraints[want.CheckName]; exists {
			if _, err := q.Exec(ctx, "alter table public."+pgx.Identifier{name}.Sanitize()+" drop constraint "+pgx.Identifier{want.CheckName}.Sanitize()); err != nil {
				return nil, err
			}
		}
		if _, err := q.Exec(ctx, "alter table public."+pgx.Identifier{name}.Sanitize()+" add constraint "+pgx.Identifier{want.CheckName}.Sanitize()+" check ("+want.CheckSource+")"); err != nil {
			return nil, fmt.Errorf("derive canonical completeness CHECK for public.%s: %w", name, err)
		}
	}
	if relation := catalog["events_reader"]; relation != nil {
		expected.Relations["events_reader"] = rowSecurityExpectedRelation{
			Kind: relation.kind, ViewDefinition: relation.viewDefinition, ViewOptions: slices.Clone(relation.viewOptions),
		}
	}
	catalog, err = readKeyCatalog(ctx, q)
	if err != nil {
		return nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(expected.Relations)) {
		want := expected.Relations[name]
		relation := catalog[name]
		want.RowSecurity, want.ForceRowSecurity = relation.rowSecurity, relation.forceRowSecurity
		want.Policies = maps.Clone(relation.policies)
		table := classes[name]
		if table.PartitionOf != "" && table.Keyed() {
			root := name
			for depth := range len(catalog) {
				if catalog[root].partitionOf == "" {
					break
				}
				root = catalog[root].partitionOf
				if depth == len(catalog)-1 {
					return nil, keyNotHeld(name, "partition attachment cycle")
				}
			}
			rootExpected, exists := expected.Relations[root]
			if !exists || rootExpected.CheckName == "" {
				return nil, keyNotHeld(name, "partition root has no generated key CHECK")
			}
			want.CheckName, want.CheckSource = rootExpected.CheckName, rootExpected.CheckSource
		}
		if want.CheckName != "" {
			check, exists := relation.constraints[want.CheckName]
			if !exists || !check.Validated || !check.Enforced || check.Kind != "c" || check.NoInherit {
				return nil, keyNotHeld(name, "canonical generated CHECK is absent or not validated, enforced and inheritable")
			}
			want.Check = &check
		}
		for fkName, fk := range want.ForeignKeys {
			if !fk.Metadata.Eligible {
				continue
			}
			composite, exists := relation.constraints[fk.CompositeName]
			if !exists || !composite.Validated || !composite.Enforced {
				return nil, keyNotHeld(name, "generated composite foreign key "+fk.CompositeName+" is absent or unvalidated")
			}
			fk.Composite = &composite
			want.ForeignKeys[fkName] = fk
		}
		if relation.kind == "p" && table.PartitionOf == "" {
			templates, err := deriveCatalogPolicyTemplates(ctx, q, name, relation.policies)
			if err != nil {
				return nil, err
			}
			want.PolicyTemplates = templates
		}
		expected.Relations[name] = want
	}
	for _, name := range slices.Sorted(maps.Keys(catalog)) {
		if catalog[name].partitionOf == "" {
			continue
		}
		root := name
		for depth := range len(catalog) {
			if catalog[root].partitionOf == "" {
				break
			}
			root = catalog[root].partitionOf
			if depth == len(catalog)-1 {
				return nil, keyNotHeld(name, "partition attachment cycle")
			}
		}
		rootExpected, exists := expected.Relations[root]
		if !exists {
			return nil, keyNotHeld(name, "partition root has no generated expectation")
		}
		want := bindExpectedPolicies(catalog[name].identifier, rootExpected)
		if err := checkExpectedPolicies(name, catalog[name], want); err != nil {
			return nil, fmt.Errorf("prove partition policy binding: %w", err)
		}
	}
	return expected, nil
}

func installCatalogPolicies(ctx context.Context, q rowSecurityCatalogDatabase, name string, policies []RowSecurityPolicy) error {
	relation := pgx.Identifier{"public", name}.Sanitize()
	if _, err := q.Exec(ctx, "alter table only "+relation+" enable row level security"); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, policy := range policies {
		if policy.Name == "" || len(policy.Name) > pgMaxIdentifierBytes || seen[policy.Name] || len(policy.Roles) == 0 {
			return keyNotHeld(name, "canonical policy name or roles are absent or invalid")
		}
		seen[policy.Name] = true
		command, err := catalogPolicyCommand(policy.Command)
		if err != nil {
			return keyNotHeld(name, err.Error())
		}
		if _, err := q.Exec(ctx, "drop policy if exists "+pgx.Identifier{policy.Name}.Sanitize()+" on "+relation); err != nil {
			return err
		}
		roles := make([]string, len(policy.Roles))
		for i, role := range policy.Roles {
			roles[i] = pgx.Identifier{role}.Sanitize()
			if role == "public" {
				roles[i] = "public"
			}
		}
		kind := "restrictive"
		if policy.Permissive {
			kind = "permissive"
		}
		sql := "create policy " + pgx.Identifier{policy.Name}.Sanitize() + " on " + relation + " as " + kind + " for " + command + " to " + strings.Join(roles, ", ")
		if policy.Using != "" {
			sql += " using (" + policy.Using + ")"
		}
		if policy.WithCheck != "" {
			sql += " with check (" + policy.WithCheck + ")"
		}
		if _, err := q.Exec(ctx, sql); err != nil {
			return fmt.Errorf("derive canonical policy public.%s.%s: %w", name, policy.Name, err)
		}
	}
	return nil
}

func catalogPolicyCommand(command string) (string, error) {
	switch strings.ToUpper(command) {
	case "*", "ALL":
		return "all", nil
	case "R", "SELECT":
		return "select", nil
	case "A", "INSERT":
		return "insert", nil
	case "W", "UPDATE":
		return "update", nil
	case "D", "DELETE":
		return "delete", nil
	default:
		return "", fmt.Errorf("unknown canonical policy command %q", command)
	}
}

func deriveCatalogForeignKeys(ctx context.Context, q rowSecurityCatalogDatabase, name string, relation *keyRelation, catalog keyCatalog, metadata []RowSecurityForeignKey) (map[string]rowSecurityExpectedForeignKey, error) {
	result := make(map[string]rowSecurityExpectedForeignKey, len(metadata))
	known := make(map[string]bool, len(metadata)*2)
	for _, edge := range metadata {
		if edge.Table != name || edge.Name == "" || edge.Parent == "" || len(edge.Columns) == 0 || len(edge.Columns) != len(edge.ParentColumns) {
			return nil, keyNotHeld(name, "canonical foreign key identity metadata is incomplete")
		}
		if _, exists := result[edge.Name]; exists {
			return nil, keyNotHeld(name, "duplicate canonical foreign key "+edge.Name)
		}
		known[edge.Name] = true
		original, exists := relation.constraints[edge.Name]
		if !exists || original.Kind != "f" || !original.Enforced || original.ParentSchema != "public" ||
			original.Parent != edge.Parent || !slices.Equal(original.Columns, edge.Columns) || !slices.Equal(original.ParentColumns, edge.ParentColumns) ||
			original.OnUpdate != edge.OnUpdate || original.OnDelete != edge.OnDelete || original.Match != edge.Match ||
			original.Deferrable != edge.Deferrable || original.Deferred != edge.InitiallyDeferred || original.Validated != edge.Validated {
			return nil, keyNotHeld(name, "original foreign key "+edge.Name+" is absent or disagrees with canonical identity, action or validation metadata")
		}
		fk := rowSecurityExpectedForeignKey{Metadata: edge, Original: original}
		if !edge.Eligible {
			if strings.TrimSpace(edge.Reason) == "" {
				return nil, keyNotHeld(name, "excluded foreign key "+edge.Name+" has no exclusion reason")
			}
			result[edge.Name] = fk
			continue
		}
		if !original.Validated || len(edge.ProtectionColumns) == 0 || len(edge.ProtectionColumns) != len(edge.ParentProtectionColumns) {
			return nil, keyNotHeld(name, "eligible foreign key "+edge.Name+" is unvalidated or has incomplete protection metadata")
		}
		composite := original
		// MATCH SIMPLE leaves optional parent identities optional when stored protection is present.
		composite.Match = "s"
		composite.Columns, composite.ParentColumns = slices.Clone(original.Columns), slices.Clone(original.ParentColumns)
		parent := catalog[edge.Parent]
		if parent == nil {
			return nil, keyNotHeld(name, "foreign key parent "+edge.Parent+" is absent")
		}
		for i, column := range edge.ProtectionColumns {
			parentColumn := edge.ParentProtectionColumns[i]
			if _, exists := relation.columns[column]; !exists {
				return nil, keyNotHeld(name, "foreign key child protection column "+column+" is absent")
			}
			if _, exists := parent.columns[parentColumn]; !exists {
				return nil, keyNotHeld(edge.Parent, "foreign key parent protection column "+parentColumn+" is absent")
			}
			childIndex, parentIndex := slices.Index(composite.Columns, column), slices.Index(composite.ParentColumns, parentColumn)
			if childIndex >= 0 || parentIndex >= 0 {
				if childIndex < 0 || childIndex != parentIndex {
					return nil, keyNotHeld(name, "foreign key protection columns overlap incompatible identity positions")
				}
				continue
			}
			composite.Columns = append(composite.Columns, column)
			composite.ParentColumns = append(composite.ParentColumns, parentColumn)
		}
		fk.CompositeName = edge.Name + "_row_security_fkey"
		if len(fk.CompositeName) > pgMaxIdentifierBytes {
			return nil, keyNotHeld(name, "composite foreign key name exceeds PostgreSQL identifier limit: "+fk.CompositeName)
		}
		known[fk.CompositeName] = true
		var err error
		fk.UniqueIndexName, err = parentUniqueIndexName(edge.Parent, composite.ParentColumns)
		if err != nil {
			return nil, err
		}
		fk.AddSQL, err = renderCompositeFKAddSQL(name, fk.CompositeName, composite)
		if err != nil {
			return nil, err
		}
		if !hasUniqueColumnSet(parent.uniqueColumns, composite.ParentColumns) {
			if parent.kind == "p" {
				return nil, keyNotHeld(edge.Parent, "partitioned parent requires its migration-owned unique index before catalog generation")
			}
			if _, err := q.Exec(ctx, "create unique index "+pgx.Identifier{fk.UniqueIndexName}.Sanitize()+" on public."+pgx.Identifier{edge.Parent}.Sanitize()+" ("+keyIdentifiers(composite.ParentColumns)+")"); err != nil {
				return nil, fmt.Errorf("derive composite parent uniqueness for public.%s: %w", name, err)
			}
			parent.uniqueColumns = append(parent.uniqueColumns, slices.Clone(composite.ParentColumns))
		}
		if held, exists := relation.constraints[fk.CompositeName]; exists {
			if err := checkHeldKeyConstraint(name, fk.CompositeName, held, composite, false); err != nil {
				return nil, err
			}
		} else if _, err := q.Exec(ctx, fk.AddSQL); err != nil {
			return nil, fmt.Errorf("derive composite foreign key public.%s.%s: %w", name, fk.CompositeName, err)
		}
		if _, err := q.Exec(ctx, "alter table public."+pgx.Identifier{name}.Sanitize()+" validate constraint "+pgx.Identifier{fk.CompositeName}.Sanitize()); err != nil {
			return nil, err
		}
		result[edge.Name] = fk
	}
	for _, constraintName := range slices.Sorted(maps.Keys(relation.constraints)) {
		if relation.constraints[constraintName].Kind == "f" && !known[constraintName] {
			return nil, keyNotHeld(name, "foreign key "+constraintName+" has no canonical eligibility or exclusion metadata")
		}
	}
	return result, nil
}

func deriveCatalogPolicyTemplates(ctx context.Context, q rowSecurityCatalogDatabase, name string, original map[string]keyPolicy) (map[string]keyPolicyTemplate, error) {
	const sentinelA = "dispatch_catalog_binding_probe_a"
	const sentinelB = "dispatch_catalog_binding_probe_b"
	readRenamed := func(from, to string) (map[string]keyPolicy, error) {
		if _, err := q.Exec(ctx, "alter table public."+pgx.Identifier{from}.Sanitize()+" rename to "+pgx.Identifier{to}.Sanitize()); err != nil {
			return nil, err
		}
		catalog, err := readKeyCatalog(ctx, q)
		if err != nil {
			return nil, err
		}
		return catalog[to].policies, nil
	}
	a, err := readRenamed(name, sentinelA)
	if err != nil {
		return nil, err
	}
	b, err := readRenamed(sentinelA, sentinelB)
	if err != nil {
		return nil, err
	}
	restored, err := readRenamed(sentinelB, name)
	if err != nil {
		return nil, err
	}
	var ident string
	if err := q.QueryRow(ctx, `select pg_catalog.quote_ident($1::text)`, name).Scan(&ident); err != nil {
		return nil, err
	}
	result := make(map[string]keyPolicyTemplate, len(original))
	for _, policyName := range slices.Sorted(maps.Keys(original)) {
		initial := original[policyName]
		if !sameCatalogPolicy(initial, restored[policyName]) {
			return nil, keyNotHeld(name, "restoring table name changed canonical policy "+policyName)
		}
		if a[policyName].Command != initial.Command || b[policyName].Command != initial.Command ||
			a[policyName].Permissive != initial.Permissive || b[policyName].Permissive != initial.Permissive ||
			!slices.Equal(a[policyName].Roles, initial.Roles) || !slices.Equal(b[policyName].Roles, initial.Roles) {
			return nil, keyNotHeld(name, "renaming a relation changed policy attributes")
		}
		using, err := deriveCatalogExpressionTemplate(initial.Using, a[policyName].Using, b[policyName].Using, ident, sentinelA, sentinelB)
		if err != nil {
			return nil, keyNotHeld(name, "derive policy "+policyName+" USING binding: "+err.Error())
		}
		check, err := deriveCatalogExpressionTemplate(initial.Check, a[policyName].Check, b[policyName].Check, ident, sentinelA, sentinelB)
		if err != nil {
			return nil, keyNotHeld(name, "derive policy "+policyName+" WITH CHECK binding: "+err.Error())
		}
		if len(using) > 1 || len(check) > 1 {
			result[policyName] = keyPolicyTemplate{Using: using, Check: check}
		}
	}
	return result, nil
}

func deriveCatalogExpressionTemplate(original, a, b, ident, sentinelA, sentinelB string) ([]string, error) {
	partsA, partsB := strings.Split(a, sentinelA), strings.Split(b, sentinelB)
	if !slices.Equal(partsA, partsB) || strings.Join(partsA, ident) != original {
		return nil, fmt.Errorf("PostgreSQL rename changed more than the root relation identifier")
	}
	for _, part := range partsA[:len(partsA)-1] {
		if strings.HasSuffix(part, "'") || strings.HasSuffix(part, "\"") {
			return nil, fmt.Errorf("PostgreSQL rename did not isolate an unquoted relation identifier")
		}
	}
	for _, part := range partsA[1:] {
		if !strings.HasPrefix(part, ".") {
			return nil, fmt.Errorf("PostgreSQL rename binding is not a relation qualifier")
		}
	}
	if len(partsA) == 1 {
		return nil, nil
	}
	return partsA, nil
}
