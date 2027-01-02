import os,re,subprocess,sys
H=sys.argv[1]; R='r/'; E='packages/envoy/'; D=E+'internal/dispatch/store/'
def show(p): return subprocess.run(['git','show',H+':'+p],check=True,capture_output=True,text=True).stdout
def put(p,s):
    os.makedirs(os.path.dirname(R+p),exist_ok=True); open(R+p,'w').write(s)
def sub(p,*pairs):
    s=show(p)
    for a,b in pairs:
        assert s.count(a)==1,(p,a,s.count(a)); s=s.replace(a,b)
    put(p,s)
for f in sorted(os.listdir('m')): put(D+'migrations/'+f,open('m/'+f).read())
LOCKS=[f for f in sorted(os.listdir('m')) if 'lock table' in open('m/'+f).read()]
sub(D+'testdata/lock_form_migrations.txt',('20270102031000_architecture_sources_read_without_enabled.up.sql\n','20270102031000_architecture_sources_read_without_enabled.up.sql\n'+''.join(f+'\n' for f in LOCKS)))
def lines(p,*starts):
    s=show(p).splitlines(True)
    for a in starts:
        n=[i for i,l in enumerate(s) if l.startswith(a)]; assert len(n)==1,(p,a,n); del s[n[0]]
    put(p,''.join(s))
lines(D+'table_statements.txt','component_facts duty','spec_sources setting')
lines(D+'row_security_classes.go','\t"component_facts": ','\t"spec_sources": ')
lines(D+'sqlfunctions_generated.go','\t"component_facts_mirror"','\t"components_drop_facts"','\t"components_mirror_facts"')
lines(D+'owner_run_functions_test.go','\t"component_facts_mirror"','\t"components_drop_facts"','\t"components_mirror_facts"','\t"components_take_facts"')
sub(D+'row_security_migrations.go',('var droppedTables = RowSecurityList{\n\t"search_builtin_ranking": {','var droppedTables = RowSecurityList{\n\t"component_facts":        {Class: RowSecurityProject, Placed: projectsOwn, Surface: "content", Activated: true},\n\t"search_builtin_ranking": {'),
 ('\t"word_records_cursor":    {','\t"spec_sources":           {Class: RowSecurityProject, Placed: projectsOwn, Surface: "content", Activated: true},\n\t"word_records_cursor":    {'))
sub(D+'row_security_content.go',('"component_depends", "component_facts", "components"','"component_depends", "components"'),('"issue_sessions", "spec_sources", "near_copy_checks"','"issue_sessions", "near_copy_checks"'))
sub(D+'row_security_content_test.go',('components component_facts component_depends issue_components issue_component_members spec_sources"','components component_depends issue_components issue_component_members"'))
s=show(D+'content_surface_test.go')
for a,b in [('"component_depends", "component_facts", "components"','"component_depends", "components"'),('"spec_check_run_reads", "spec_sources"}','"spec_check_run_reads"}')]:
    assert s.count(a)==1,(a,s.count(a)); s=s.replace(a,b)
s=s.replace('''			if slices.Contains(tables, "component_facts") {
				written = map[string]string{"components": `{"digest":"writer update"}`}
			}
''','')
s=''.join(l for l in s.splitlines(True) if not l.startswith(('\t"component_facts": ','\t"spec_sources": ','\t\t"spec_sources": ')))
assert 'component_facts' not in s and 'spec_sources' not in s
put(D+'content_surface_test.go',s)
A=E+'internal/dispatch/architecture/'
s=show(A+'owed_test.go')
i=s.index('// The column enabled holds true on every row, for the releases before this one.'); j=s.index('func saveArchitectureSourceAsOldReplica(')
s=s[:i]+s[j:]
for a,b in [('(project_key, repo, branch, enabled, installation_id, created_by)\n\t\tvalues ($1, $2, $3, true, $4, $5)','(project_key, repo, branch, installation_id, created_by)\n\t\tvalues ($1, $2, $3, $4, $5)'),('\t\t\tenabled = true,\n','')]:
    assert s.count(a)==1,a; s=s.replace(a,b)
put(A+'owed_test.go',s)
sub(A+'importer_hooks_test.go',('where enabled and lower(repo)','where lower(repo)'))
sub(E+'internal/dispatch/api/tests/checks/architecture_source_test.go',
('''	// No write or read of a source needs the column enabled, which holds true on every row for the releases before this one.
	if _, err := database.Pool.Exec(t.Context(), `alter table architecture_sources drop column enabled`); err != nil {
		t.Fatalf("drop architecture_sources.enabled: %v", err)
	}
''',''),
('''// recorded for the removed components go with them, in component_facts too, which the release before
// reads; the other source's stay. A source that is added again brings its components new times.
''','''// recorded for the removed components go with them, and the other source's stay. A source that is added
// again brings its components new times.
'''),
('''	recorded := func(table string) []times {
		t.Helper()
		rows, err := database.Pool.Query(context.Background(),
			`select id, digest, made_at, changed_at from `+table+` where project_key = 'CORE' order by id`)
		if err != nil {
			t.Fatalf("read the times in %s: %v", table, err)
		}
		found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[times])
		if err != nil {
			t.Fatalf("read the times in %s: %v", table, err)
		}
		return found
	}
''',''),
('''		found := recorded("components")
		if older := recorded("component_facts"); !reflect.DeepEqual(older, found) {
			t.Fatalf("%s, component_facts holds %+v and components %+v, want the same", step, older, found)
		}
''','''		rows, err := database.Pool.Query(context.Background(),
			`select id, digest, made_at, changed_at from components where project_key = 'CORE'`)
		if err != nil {
			t.Fatalf("%s, read the times: %v", step, err)
		}
		found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[times])
		if err != nil {
			t.Fatalf("%s, read the times: %v", step, err)
		}
'''))
sub(E+'cmd/dispatch/twobuild_component_times_test.go',
('''				if left := migrateRead[[]string](t, b.database, `
					select array_agg(held order by held) from (
						select 'components ' || id as held from components where project_key = '`+componentTimesProject+`'
						union all select 'component_facts ' || id from component_facts where project_key = '`+componentTimesProject+`') both_tables`,
				); !slices.Equal(left, []string{"component_facts queue", "components queue"}) {
					t.Fatalf("%s, the two tables hold %q, want the other source's queue alone", when, left)
				}
''','''				if left := migrateRead[[]string](t, b.database, `select array_agg(id order by id) from components where project_key = '`+componentTimesProject+`'`); !slices.Equal(left, []string{"queue"}) {
					t.Fatalf("%s, components holds %q, want the other source's queue alone", when, left)
				}
'''))
for f in ('architecture_drops_migration_test.go',): put(D+f,open(f).read())
put(E+'.changes/unreleased/INFRA-10507-architecture-tables-Removed-20270102-032000.yaml',open('change.yaml').read())
