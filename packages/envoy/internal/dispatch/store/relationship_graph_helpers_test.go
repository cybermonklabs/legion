package store

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func relationshipSeed(t *testing.T, database *Store, names []string) {
	t.Helper()
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `
		insert into people (email) values ('surface@example.com'), ('party@example.com') on conflict do nothing;
		insert into projects (key, name, default_assignee, visibility) values
			('SURFACE', 'Surface', 'surface@example.com', 'public'),
			('SECRET', 'Secret', 'surface@example.com', 'public')
		on conflict do nothing;
	`); err != nil {
		t.Fatalf("seed relationship projects: %v", err)
	}
	conn := connectForTest(t, ctx, database)
	tables, err := seedTables(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	needed := map[string]bool{}
	var include func(string)
	include = func(name string) {
		if needed[name] || tables[name] == nil {
			return
		}
		needed[name] = true
		for _, key := range tables[name].keys {
			if key.parent != name && seedWritesKey(tables[name], key) {
				include(key.parent)
			}
		}
		for _, parent := range slices.Concat(RowSecurityClasses[name].Parents, RowSecurityClasses[name].Targets) {
			if parent.Table != name {
				include(parent.Table)
			}
		}
	}
	for _, name := range names {
		include(name)
	}
	order, err := seedOrder(tables)
	if err != nil {
		t.Fatal(err)
	}
	pending := map[string]*seedTable{}
	for _, table := range order {
		if needed[table.name] {
			pending[table.name] = table
		}
	}
	for len(pending) != 0 {
		before := len(pending)
		failures := map[string]error{}
		for _, table := range order {
			if pending[table.name] == nil {
				continue
			}
			if err := seedRows(ctx, conn, table, t.Logf); err != nil {
				failures[table.name] = err
			} else {
				delete(pending, table.name)
			}
		}
		if len(pending) == before {
			var blocked []string
			for _, name := range slices.Sorted(maps.Keys(failures)) {
				blocked = append(blocked, fmt.Sprintf("%s: %v", name, failures[name]))
			}
			t.Fatalf("canonical relationship fixtures could not seed:\n%s", strings.Join(blocked, "\n"))
		}
	}
	for _, name := range names {
		if RowSecurityClasses[name].View {
			continue
		}
		var count int
		if err := conn.QueryRow(ctx, `select count(*) from `+pgx.Identifier{"public", name}.Sanitize()).Scan(&count); err != nil || count == 0 {
			t.Fatalf("allocated relation %s has no positive fixture: count=%d error=%v", name, count, err)
		}
	}
}

func relationshipCatalog(t *testing.T, database *Store, names []string) {
	t.Helper()
	for _, name := range names {
		table := RowSecurityClasses[name]
		var kind string
		var enabled, forced, invoker, policy, others bool
		err := database.Pool.QueryRow(t.Context(), `
			select c.relkind::text, c.relrowsecurity, c.relforcerowsecurity,
				coalesce(c.reloptions && array['security_invoker=on', 'security_invoker=true'], false),
				exists(select from pg_policy p where p.polrelid = c.oid and p.polname = $2
					and p.polcmd = '*' and 'dispatch_app'::regrole::oid = any(p.polroles)
					and p.polqual is not null and p.polwithcheck is not null),
				exists(select from pg_policy p where p.polrelid = c.oid and p.polname = 'dispatch_other_roles')
			from pg_class c join pg_namespace n on n.oid = c.relnamespace
			where n.nspname = 'public' and c.relname = $1`, name, RowSecurityPolicyName).
			Scan(&kind, &enabled, &forced, &invoker, &policy, &others)
		if err != nil {
			t.Fatalf("allocated relation %s is absent from the live catalog: %v", name, err)
		}
		if table.View {
			if kind != "v" || !invoker {
				t.Errorf("%s is kind=%s security_invoker=%t", name, kind, invoker)
			}
			continue
		}
		if table.Class == RowSecurityNone {
			continue
		}
		if !enabled || forced || !policy || !others || table.Unkeyed && !table.TargetOnly {
			t.Errorf("%s: RLS=%t FORCE=%t request-policy=%t staged-other-login-policy=%t unkeyed=%t",
				name, enabled, forced, policy, others, table.Unkeyed)
		}
	}
}

type relationshipPolicyCase struct {
	name                string
	project             string
	owner               string
	target              string
	targetOwnerRequired bool
	readerPerson        string
	// sourceRule is "" for a row that its own words claim, "required" for one that the source rule protects, and "<null>"
	// for one whose source-rule keys are not filled.
	sourceRule string
	person     string
	open       bool
	unset      bool
	want       int
}

func relationshipSourceRuleCases(table RowSecurityTable) []relationshipPolicyCase {
	cases := []relationshipPolicyCase{
		{name: "source-rule/full", target: "SURFACE", sourceRule: "required", person: "reader", open: true, want: 1},
		{name: "source-rule/limited", target: "SURFACE", sourceRule: "required", person: "reader"},
		{name: "source-rule/unset-viewer", target: "SURFACE", sourceRule: "required", unset: true},
		{name: "unfilled-source-rule/full", target: "SURFACE", sourceRule: "<null>", person: "reader", open: true, want: 1},
		{name: "unfilled-source-rule/limited", target: "SURFACE", sourceRule: "<null>", person: "reader"},
	}
	if len(table.Targets) == 0 {
		return cases
	}
	return append(cases,
		relationshipPolicyCase{name: "claimed/visible-target", target: "SURFACE", person: "reader", want: 1},
		relationshipPolicyCase{name: "claimed/hidden-target", target: "SECRET", person: "reader"},
		relationshipPolicyCase{name: "claimed/unset-viewer", target: "SURFACE", unset: true},
		relationshipPolicyCase{name: "claimed/no-target-full", person: "reader", open: true, want: 1},
		relationshipPolicyCase{name: "claimed/no-target-limited", person: "reader"},
		relationshipPolicyCase{name: "null-target/full", target: "<null>", person: "reader", open: true, want: 1},
		relationshipPolicyCase{name: "null-target/limited", target: "<null>", person: "reader"},
		relationshipPolicyCase{name: "target-owner/full", target: "SURFACE", targetOwnerRequired: true, person: "reader", open: true, want: 1},
		relationshipPolicyCase{name: "target-owner/party", target: "SURFACE", targetOwnerRequired: true, person: "party", want: 1},
		relationshipPolicyCase{name: "target-owner/nonparty", target: "SURFACE", targetOwnerRequired: true, person: "reader"},
	)
}

func relationshipPolicyCases(table RowSecurityTable, owns bool) []relationshipPolicyCase {
	if table.sourceRuled() {
		return relationshipSourceRuleCases(table)
	}
	cases := []relationshipPolicyCase{
		{name: "visible-project", project: "SURFACE", target: "SURFACE", person: "reader", want: 1},
		{name: "hidden-source", project: "SECRET", target: "SURFACE", person: "reader"},
		{name: "unset-viewer", project: "SURFACE", target: "SURFACE", unset: true},
		{name: "unfilled-full", target: "SURFACE", person: "reader", open: true, want: 1},
		{name: "unfilled-limited", target: "SURFACE", person: "reader"},
	}
	if table.HasTargets() {
		cases = append(cases,
			relationshipPolicyCase{name: "hidden-target", project: "SURFACE", target: "SECRET", person: "reader"},
			relationshipPolicyCase{name: "null-target-full", project: "SURFACE", target: "<null>", person: "reader", open: true, want: 1},
			relationshipPolicyCase{name: "null-target-limited", project: "SURFACE", target: "<null>", person: "reader"},
			relationshipPolicyCase{name: "no-project-target", project: "SURFACE", person: "reader", want: 1},
			relationshipPolicyCase{name: "unfilled-source-hidden-target-full", target: "SECRET", person: "reader", open: true},
			relationshipPolicyCase{name: "target-owner/full", project: "SURFACE", targetOwnerRequired: true, person: "reader", open: true, want: 1},
			relationshipPolicyCase{name: "target-owner/party", project: "SURFACE", targetOwnerRequired: true, person: "party", want: 1},
			relationshipPolicyCase{name: "target-owner/nonparty", project: "SURFACE", targetOwnerRequired: true, person: "reader"},
		)
	}
	if owns {
		for _, owner := range []string{"deployment", "session:surface-session", "person:party"} {
			cases = append(cases,
				relationshipPolicyCase{name: owner + "/full", owner: owner, target: "SURFACE", person: "reader", open: true, want: 1},
				relationshipPolicyCase{name: owner + "/nonparty", owner: owner, target: "SURFACE", person: "reader"},
			)
			if owner != "deployment" {
				cases = append(cases, relationshipPolicyCase{name: owner + "/party", owner: owner, target: "SURFACE", person: "party", want: 1})
				if table.HasTargets() {
					cases = append(cases,
						relationshipPolicyCase{name: owner + "/no-project-target-party", owner: owner, person: "party", want: 1},
						relationshipPolicyCase{name: owner + "/no-project-target-nonparty", owner: owner, person: "reader"},
					)
				}
			}
			if table.HasTargets() {
				cases = append(cases,
					relationshipPolicyCase{name: owner + "/hidden-target-party", owner: owner, target: "SECRET", person: "party"},
					relationshipPolicyCase{name: owner + "/hidden-target-full", owner: owner, target: "SECRET", person: "reader", open: true},
				)
			}
		}
	}
	if table.Reader {
		cases = append(cases,
			relationshipPolicyCase{name: "author-only/author", project: "SURFACE", target: "SURFACE", readerPerson: "party", person: "party", want: 1},
			relationshipPolicyCase{name: "author-only/other-full", project: "SURFACE", target: "SURFACE", readerPerson: "party", person: "reader", open: true},
		)
	}
	return cases
}

func relationshipProbeTransaction(t *testing.T, database *Store) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func relationshipSetViewer(t *testing.T, tx pgx.Tx, test relationshipPolicyCase) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), `set local role dispatch_app`); err != nil {
		t.Fatal(err)
	}
	if test.unset {
		return
	}
	if _, err := tx.Exec(t.Context(), `select set_config('dispatch.viewer_sees', 'SURFACE', true),
		set_config('dispatch.viewer_person', $1, true), set_config('dispatch.viewer_session', 'surface-session', true),
		set_config('dispatch.viewer_project', '', true), set_config('dispatch.viewer_open', $2, true)`,
		test.person, fmt.Sprint(test.open)); err != nil {
		t.Fatal(err)
	}
}

type relationshipTrigger struct {
	name string
	mode string
}

func relationshipDisableTriggers(t *testing.T, tx pgx.Tx, relation string) []relationshipTrigger {
	t.Helper()
	rows, err := tx.Query(t.Context(), `select tgname::text, tgenabled::text from pg_trigger where tgrelid = $1::regclass and not tgisinternal`, relation)
	if err != nil {
		t.Fatal(err)
	}
	triggers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (relationshipTrigger, error) {
		var entry relationshipTrigger
		err := row.Scan(&entry.name, &entry.mode)
		return entry, err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range triggers {
		if _, err := tx.Exec(t.Context(), `alter table `+relation+` disable trigger `+pgx.Identifier{entry.name}.Sanitize()); err != nil {
			t.Fatal(err)
		}
	}
	return triggers
}

func relationshipRestoreTriggers(t *testing.T, tx pgx.Tx, relation string, triggers []relationshipTrigger) {
	t.Helper()
	for _, entry := range triggers {
		mode := map[string]string{"O": "enable", "A": "enable always", "R": "enable replica", "D": "disable"}[entry.mode]
		if _, err := tx.Exec(t.Context(), `alter table `+relation+` `+mode+` trigger `+pgx.Identifier{entry.name}.Sanitize()); err != nil {
			t.Fatal(err)
		}
	}
}

func relationshipStageKeys(t *testing.T, tx pgx.Tx, name string, test relationshipPolicyCase) string {
	t.Helper()
	relation := pgx.Identifier{"public", name}.Sanitize()
	triggers := relationshipDisableTriggers(t, tx, relation)
	place := relationshipApplyStagedKeys(t, tx, name, relation, test)
	relationshipRestoreTriggers(t, tx, relation, triggers)
	return place
}

func relationshipStageKeysKeepingTriggersDisabled(t *testing.T, tx pgx.Tx, name string, test relationshipPolicyCase) string {
	t.Helper()
	relation := pgx.Identifier{"public", name}.Sanitize()
	relationshipDisableTriggers(t, tx, relation)
	return relationshipApplyStagedKeys(t, tx, name, relation, test)
}

func relationshipApplyStagedKeys(t *testing.T, tx pgx.Tx, name, relation string, test relationshipPolicyCase) string {
	t.Helper()
	table := RowSecurityClasses[name]
	values := map[string]any{}
	if table.sourceRuled() {
		values["source_rule_required"], values["words_unread"] = test.sourceRule == "required", false
		if test.sourceRule == "<null>" {
			values["source_rule_required"], values["words_unread"] = nil, nil
		}
		if name == "delivery_changes" {
			values["repo"] = "acme/surface"
		}
	} else {
		values[table.KeyColumn()] = nil
		if test.project != "" {
			values[table.KeyColumn()] = test.project
		}
		if RowSecurityClasses.HoldsOwner(name) {
			values["owner"], values[table.PartiesColumn()] = nil, nil
			if test.owner != "" {
				values["owner"] = test.owner
				values[table.PartiesColumn()] = []string{}
				if test.owner != "deployment" {
					values[table.PartiesColumn()] = []string{"person:party"}
				}
			}
		}
	}
	if table.HasTargets() {
		var target any = test.target
		if table.EachTarget {
			target = []string{}
			if test.target != "" {
				target = []string{test.target}
			}
		}
		if test.target == "<null>" {
			values[table.TargetColumn()] = nil
			values["target_owner_required"] = nil
			values["target_parties"] = nil
		} else {
			values[table.TargetColumn()] = target
			values["target_owner_required"] = test.targetOwnerRequired
			if test.targetOwnerRequired {
				values["target_parties"] = []string{"person:party"}
			} else {
				values["target_parties"] = []string{}
			}
		}
	}
	if table.Reader {
		if test.readerPerson != "" {
			values["reader_person"] = test.readerPerson
		} else {
			values["reader_person"] = nil
		}
	}
	data, err := json.Marshal(values)
	if err != nil {
		t.Fatal(err)
	}
	var assignments []string
	for _, column := range slices.Sorted(maps.Keys(values)) {
		quoted := pgx.Identifier{column}.Sanitize()
		assignments = append(assignments, quoted+` = (jsonb_populate_record(null::`+relation+`, $1::jsonb)).`+quoted)
	}
	var place string
	if err := tx.QueryRow(t.Context(), `update `+relation+` set `+strings.Join(assignments, ", ")+` where ctid = (select ctid from `+relation+` limit 1) returning ctid::text`, data).Scan(&place); err != nil {
		t.Fatalf("stage %s/%s: %v", name, test.name, err)
	}
	return place
}
