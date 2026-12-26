package store

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestGenerateOrdinaryRequestPolicyMigration(t *testing.T) {
	database := openTestStore(t)
	tx := relationshipProbeTransaction(t, database)
	graphRelationshipExec(t, tx, `set transaction isolation level repeatable read`)
	graphRelationshipExec(t, tx, `set local search_path = pg_catalog, public`)
	var major int
	if err := tx.QueryRow(t.Context(), `select current_setting('server_version_num')::integer / 10000`).Scan(&major); err != nil {
		t.Fatal(err)
	}
	if major != 18 {
		t.Fatalf("ordinary policy generation requires PostgreSQL 18, got %d", major)
	}
	catalog, err := readKeyCatalog(t.Context(), tx)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]RowSecurityTable{}
	for _, name := range slices.Sorted(maps.Keys(catalog)) {
		if name == "events_reader" {
			continue
		}
		table, _, known := effectiveRowSecurityTable(RowSecurityClasses, catalog, name)
		if !known {
			t.Fatalf("public.%s has no canonical class", name)
		}
		if table.View {
			continue
		}
		if table.Class == RowSecurityNone || table.Class == RowSecurityServer {
			names[name] = table
		}
	}
	for name, table := range RowSecurityClasses {
		if table.View || table.Class != RowSecurityNone && table.Class != RowSecurityServer {
			continue
		}
		if catalog[name] == nil && !retirablePartitionParentHeld(RowSecurityClasses, catalog, name) {
			t.Fatalf("public.%s (%s) is absent from the migrated catalog", name, table.Class)
		}
	}
	type addition struct {
		Table    string
		Class    RowSecurityClass
		Requests bool
		SQL      string
	}
	var additions []addition
	var sql strings.Builder
	sql.WriteString("-- Ordinary request policies preserve canonical unrestricted and server-only boundaries.\n")
	for _, name := range slices.Sorted(maps.Keys(names)) {
		classes := RowSecurityClasses
		if _, registered := classes[name]; !registered {
			classes = maps.Clone(classes)
			classes[name] = names[name]
		}
		metadata, err := RowSecurityMetadataFor(classes, name)
		if err != nil {
			t.Fatal(err)
		}
		missing, err := missingRequestPolicySQL(t.Context(), tx, name, metadata.Policies)
		if err != nil {
			t.Fatalf("public.%s: %v", name, err)
		}
		if missing == "" {
			continue
		}
		sql.WriteString(missing)
		additions = append(additions, addition{Table: name, Class: names[name].Class, Requests: names[name].Requests, SQL: missing})
	}
	var observed time.Time
	var databaseName, snapshot, postgres string
	var applied json.RawMessage
	if err := tx.QueryRow(t.Context(), `select clock_timestamp(), current_database(), pg_current_snapshot()::text,
		current_setting('server_version'), (select jsonb_agg(to_jsonb(m) order by m.version) from public.schema_migrations m)`).
		Scan(&observed, &databaseName, &snapshot, &postgres, &applied); err != nil {
		t.Fatal(err)
	}
	if out := os.Getenv("LEGION_GO_JOB_ARTIFACTS"); out != "" {
		if err := os.MkdirAll(out, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(out, "ordinary_request_policies.up.sql"), []byte(sql.String()), 0o600); err != nil {
			t.Fatal(err)
		}
		data, err := json.MarshalIndent(struct {
			ObservedAt  time.Time
			Database    string
			Snapshot    string
			Postgres    string
			Migrations  json.RawMessage
			Relations   int
			Additions   []addition
			Enforcement string
		}{observed, databaseName, snapshot, postgres, applied, len(names), additions,
			"Generated only; caller and preceding-build compatibility must qualify before enforcement."}, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(out, "ordinary_request_policies.json"), append(data, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("observed %d ordinary relations; %d need canonical policy installation; no public policy changed", len(names), len(additions))
}

func TestEveryOrdinaryRelationCarriesItsRequestPolicies(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	catalog := readCatalogRelations(t, database)
	tx := relationshipProbeTransaction(t, database)
	for _, name := range slices.Sorted(maps.Keys(RowSecurityClasses)) {
		table := RowSecurityClasses[name]
		if table.View || table.Class != RowSecurityNone && table.Class != RowSecurityServer {
			continue
		}
		if _, held := catalog[name]; !held {
			t.Errorf("%s (%s) is absent from the migrated catalog", name, table.Class)
			continue
		}
		metadata, err := RowSecurityMetadataFor(RowSecurityClasses, name)
		if err != nil {
			t.Errorf("%s (%s): %v", name, table.Class, err)
			continue
		}
		missing, err := missingRequestPolicySQL(t.Context(), tx, name, metadata.Policies)
		if err != nil {
			t.Fatalf("%s (%s): %v", name, table.Class, err)
		}
		if missing != "" {
			t.Errorf("%s (%s) lacks canonical request policies; its migration needs:\n%s", name, table.Class, missing)
		}
	}
}

func TestMissingRequestPoliciesKeepInstalledDefinitionsAndRefuseConflicts(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	const name = "backlink_counts"
	metadata, err := RowSecurityMetadataFor(RowSecurityClasses, name)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, change string
		conflict     string
		restored     bool
	}{
		{name: "installed"},
		{name: "one policy absent", change: `drop policy dispatch_row_security on public.backlink_counts`, restored: true},
		{name: "every policy absent", change: `drop policy dispatch_row_security on public.backlink_counts;
			drop policy dispatch_other_roles on public.backlink_counts`, restored: true},
		{name: "row security disabled", change: `alter table public.backlink_counts disable row level security`, restored: true},
		{name: "broadened policy", change: `alter policy dispatch_row_security on public.backlink_counts using (true)`, conflict: "dispatch_row_security"},
		{name: "unlisted policy", change: `create policy probe_extra on public.backlink_counts to dispatch_app using (true)`, conflict: "probe_extra"},
	} {
		t.Run(test.name, func(t *testing.T) {
			tx := relationshipProbeTransaction(t, database)
			if test.change != "" {
				graphRelationshipExec(t, tx, test.change)
			}
			missing, err := missingRequestPolicySQL(t.Context(), tx, name, metadata.Policies)
			if test.conflict != "" {
				if err == nil || !strings.Contains(err.Error(), test.conflict) {
					t.Fatalf("missing policies = %q, %v; want a refusal that names %s", missing, err, test.conflict)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if test.restored != (missing != "") {
				t.Fatalf("missing policies = %q, want some=%t", missing, test.restored)
			}
			if missing != "" {
				graphRelationshipExec(t, tx, missing)
			}
			again, err := missingRequestPolicySQL(t.Context(), tx, name, metadata.Policies)
			if err != nil || again != "" {
				t.Fatalf("after its missing policies are installed, %s still lacks %q (%v)", name, again, err)
			}
		})
	}
}

func missingRequestPolicySQL(ctx context.Context, tx pgx.Tx, name string, canonical []RowSecurityPolicy) (string, error) {
	relation, clone := pgx.Identifier{"public", name}, pgx.Identifier{"pg_temp", name}
	if _, err := tx.Exec(ctx, "create temporary table "+clone.Sanitize()+" (like "+relation.Sanitize()+") on commit drop"); err != nil {
		return "", err
	}
	normalize, err := rowSecurityPoliciesSQL(clone, canonical)
	if err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, normalize); err != nil {
		return "", fmt.Errorf("normalize canonical policies: %w", err)
	}
	want, err := readContentPolicies(ctx, tx, clone.Sanitize())
	if err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, "drop table "+clone.Sanitize()); err != nil {
		return "", err
	}
	held, err := readContentPolicies(ctx, tx, relation.Sanitize())
	if err != nil {
		return "", err
	}
	var enabled bool
	if err := tx.QueryRow(ctx, `select relrowsecurity from pg_catalog.pg_class where oid = $1::regclass`, relation.Sanitize()).Scan(&enabled); err != nil {
		return "", err
	}
	named := func(policies []RowSecurityPolicy, policy string) int {
		return slices.IndexFunc(policies, func(p RowSecurityPolicy) bool { return p.Name == policy })
	}
	for _, policy := range held {
		if slices.Contains([]string{readLoginPolicy, readLoginPermit, readDumpPolicy}, policy.Name) {
			continue
		}
		index := named(want, policy.Name)
		if index < 0 {
			return "", fmt.Errorf("installed policy %s has no canonical definition", policy.Name)
		}
		expected := want[index]
		if policy.Command != expected.Command || policy.Permissive != expected.Permissive || !slices.Equal(policy.Roles, expected.Roles) ||
			policy.Using != expected.Using || policy.WithCheck != expected.WithCheck {
			return "", fmt.Errorf("installed policy %s differs from its canonical definition: installed %+v, canonical %+v", policy.Name, policy, expected)
		}
	}
	missing := slices.DeleteFunc(slices.Clone(canonical), func(policy RowSecurityPolicy) bool { return named(held, policy.Name) >= 0 })
	if enabled && len(missing) == 0 {
		return "", nil
	}
	return rowSecurityPoliciesSQL(relation, missing)
}
