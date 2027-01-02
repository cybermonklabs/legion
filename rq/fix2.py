import subprocess
W = "/legion/workspaces/cybermonklabs/legion/infra-10507.ref-queues/"
G = "/legion/repos/github.com/cybermonklabs/legion"
for path in ("packages/envoy/cmd/dispatch-seed/settle.go", "packages/envoy/cmd/dispatch-seed/seed_test.go"):
    text = subprocess.run(["git", "-C", G, "show", "26230e3df2de~1:" + path], check=True, capture_output=True, text=True).stdout
    open(W + path, "w").write(text)

def sub(path, pairs):
    text = open(W + path).read()
    for old, new in pairs:
        assert text.count(old) == 1, (path, text.count(old), old)
        text = text.replace(old, new)
    open(W + path, "w").write(text)

sub("packages/envoy/cmd/dispatch-seed/main.go", [
    ("""// need and such a schema lacks (laterObjects), the seed makes and drops again. Of a function's
// migration it runs that function's own statements alone, since the rest can refuse an older schema.
""", """// need and such a schema lacks (laterObjects), the seed makes and drops again. Of the migration of a
// function or a column it runs the object's own statements alone, since the rest can refuse an older schema.
"""),
    ("""	{"function", "public.embedding_queue_windows", "(text, text)", 20261230225300},
}
""", """	{"function", "public.embedding_queue_windows", "(text, text)", 20261230225300},
	{"column", "refs_forms_owed", "rule", 20270101050000},
}
"""),
    ("""	if o.kind == "view" {
		return schemaCarriesTable(ctx, database, o.name)
	}
	var held bool
""", """	var held bool
	switch o.kind {
	case "view":
		return schemaCarriesTable(ctx, database, o.name)
	case "column":
		if err := database.Pool.QueryRow(ctx, `select exists (select from pg_attribute
			where attrelid = $1::regclass and attname = $2 and not attisdropped)`, o.name, o.arguments).Scan(&held); err != nil {
			return false, fmt.Errorf("look for the column %s of %s: %w", o.arguments, o.name, err)
		}
		return held, nil
	}
"""),
    ("""	var own []string
	for _, statement := range pgmigrate.Statements(text) {
		if strings.HasPrefix(statement, "create function "+o.name+"(") || strings.HasPrefix(statement, "revoke execute on function "+o.name+"(") {
			own = append(own, statement)
		}
	}
	if len(own) != 2 {
		return "", fmt.Errorf("migration %d makes %s and takes it from PUBLIC in %d statements, want 2", o.migration, o.name, len(own))
	}
	return strings.Join(own, ";\\n"), nil
}
""", """	prefixes := []string{"create function " + o.name + "(", "revoke execute on function " + o.name + "("}
	if o.kind == "column" {
		prefixes = []string{"alter table " + o.name + " add column " + o.arguments + " "}
	}
	var own []string
	for _, statement := range pgmigrate.Statements(text) {
		if slices.ContainsFunc(prefixes, func(prefix string) bool { return strings.HasPrefix(statement, prefix) }) {
			own = append(own, statement)
		}
	}
	if len(own) != len(prefixes) {
		return "", fmt.Errorf("migration %d holds %d statements that make the %s %s, want %d", o.migration, len(own), o.kind, o.name, len(prefixes))
	}
	return strings.Join(own, ";\\n"), nil
}

func (o laterObject) drop() string {
	if o.kind == "column" {
		return "alter table " + o.name + " drop column " + o.arguments
	}
	return "drop " + o.kind + " " + o.name + o.arguments
}
"""),
    ("database.Pool.Exec(dropping, `drop `+object.kind+` `+object.name+object.arguments)", "database.Pool.Exec(dropping, object.drop())"),
    ('	"os/signal"\n	"strings"\n', '	"os/signal"\n	"slices"\n	"strings"\n'),
])
sub("packages/envoy/internal/dispatch/store/migrations/20270101050001_refs_scopes_owe_both_queues.down.sql", [
    ("""  insert into refs_grammar_owed (kind, id, enqueued_at) values ('artifact', new.artifact_id, now()), ('scope', new.artifact_id, now())
""", """  insert into refs_grammar_owed (kind, id, enqueued_at)
  select owed.kind, new.artifact_id, now() from unnest(array['artifact', 'scope']) as owed(kind)
"""),
])
sub("packages/envoy/internal/dispatch/store/refs_forms_owed_rule_migrations_test.go", [
    ("`update comments set artifact_id = '@d1' where id = '@c1'`", "`update comments set issue_key = null, artifact_id = '@d1' where id = '@c1'`"),
    ("""	database := openMigratedTestStore(t, refsScopesOweBothQueues)
	fixture := writeOwedTexts(t, database)
""", """	database := openMigratedTestStore(t, refsScopesOweBothQueues)
	seedCoreWithADefaultAssignee(t, database)
	fixture := writeOwedTexts(t, database)
"""),
])
sub("packages/envoy/internal/dispatch/store/refs_forms_migrations_test.go", [
    ("""	const index = "refs_forms_owed_enqueued"
	read := `""", """	const index = "refs_forms_owed_enqueued"
	setup := []string{
		`insert into refs_forms_owed (kind, id, enqueued_at)
			select 'comment', gen_random_uuid(), '2026-02-01T00:00:00Z'::timestamptz + n * interval '1 second' from generate_series(1, 5000) n`,
		`analyze refs_forms_owed`,
	}
	read := `"""),
    ("	plan := explainWithoutSeqScan(t, store, read)\n	if !strings.Contains(plan, index) || strings.Contains(plan, \"Sort\") {\n		t.Errorf(\"the owed read's plan does not read",
     "	plan := explainWithoutSeqScan(t, store, read, setup...)\n	if !strings.Contains(plan, index) || strings.Contains(plan, \"Sort\") {\n		t.Errorf(\"the owed read's plan does not read"),
    ("	plan = explainWithoutSeqScan(t, store, past)\n	if !strings.Contains(plan, index) || strings.Contains(plan, \"Sort\") ||\n		!strings.Contains(plan, \"Index Cond: (ROW(enqueued_at, kind, id)\")",
     "	plan = explainWithoutSeqScan(t, store, past, setup...)\n	if !strings.Contains(plan, index) || strings.Contains(plan, \"Sort\") ||\n		!strings.Contains(plan, \"Index Cond: (ROW(enqueued_at, kind, id)\")"),
])
