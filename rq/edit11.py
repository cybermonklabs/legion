import re
s=open('merge10.py').read()
a=s.index("def mine_short"); b=s.index("assert sorted(fixed)==conf")
new='''S='packages/envoy/cmd/dispatch-seed/'
RULE="""	return withRuleColumn(ctx, database, func() error {
		_, err := seed(ctx, database, options.Sizes, out)
		return err
	})
}

// withRuleColumn runs fill on a schema that holds refs_forms_owed.rule. Where the schema lacks the
// column, it adds the column before fill and drops it afterwards.
func withRuleColumn(ctx context.Context, database *store.Store, fill func() error) (err error) {
	var held bool
	if err := database.Pool.QueryRow(ctx, `select exists (select from pg_attribute
		where attrelid = to_regclass('public.refs_forms_owed') and attname = 'rule' and not attisdropped)`).Scan(&held); err != nil {
		return fmt.Errorf("look for the column rule of refs_forms_owed: %w", err)
	}
	if held {
		return fill()
	}
	if _, err := database.Pool.Exec(ctx, `alter table public.refs_forms_owed add column rule bigint not null default 1`); err != nil {
		return fmt.Errorf("add the column rule to refs_forms_owed for the seed: %w", err)
	}
	defer func() {
		dropping, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if _, dropErr := database.Pool.Exec(dropping, `alter table public.refs_forms_owed drop column rule`); dropErr != nil {
			err = errors.Join(err, fmt.Errorf("drop the seed's column rule of refs_forms_owed: %w", dropErr))
		}
	}()
	return fill()
"""
DOC="""// this tool, and that release's schema may hold none of the indexes this release builds
// (TestSeedWithoutMigratingBuildsNoSearchIndex). That schema must be the one of
// legion-envoy-v88.0.0 or a later release: v88.0.0 is the first that holds each table, column and
// function that this release's writers need, but for refs_forms_owed.rule (withRuleColumn).
"""
def doc(a,b):
    assert b.count('\\n')==4 and 'v88.0.0' in b,b; return DOC
def rule(a,b):
    assert b=='\\t_, err = seed(ctx, database, options.Sizes, out)\\n\\treturn err\\n',b; return RULE
conflict(S+'main.go',doc,rule)
def once(t,old,new):
    assert t.count(old)==1,(t.count(old),old); return t.replace(old,new)
t=fixed[S+'main.go']; t=once(t,'\\t"slices"\\n',''); t=re.sub(r'\\t"github.com/sjawhar/envoy/[a-z/]*pgmigrate"\\n','',t); fixed[S+'main.go']=t
def theirs_empty(a,b):
    assert b=='',b; return b
conflict(S+'seed_test.go',theirs_empty)
t=fixed[S+'seed_test.go']
t=once(t,"""	if _, err := database.Pool.Exec(t.Context(), `
		drop trigger search_text_versions_end_kept""","""	if _, err := database.Pool.Exec(t.Context(), `
		alter table refs_forms_owed drop column rule;
		drop trigger search_text_versions_end_kept""")
t=once(t,'what 20261230191500 and 20270101105524 made','what 20261230191500, 20270101050000 and 20270101105524 made')
t=once(t,"""		t.Fatalf("drop what 20261230191500, 20270101050000 and 20270101105524 made: %v", err)
	}
	seedAtOnce(t, pairScale, database)
""","""		t.Fatalf("drop what 20261230191500, 20270101050000 and 20270101105524 made: %v", err)
	}
	if err := Seed(t.Context(), Options{DatabaseURL: databaseURLOf(t, database), Sizes: newSizes(pairScale)}); err != nil {
		t.Fatal(err)
	}
	requireNoRuleColumn(t, database)
""")
t=once(t,"func TestTheSeedsReportCountsTheRowsItWrote(","""func requireNoRuleColumn(t *testing.T, database *store.Store) {
	t.Helper()
	var held bool
	if err := database.Pool.QueryRow(t.Context(), `select exists (select from pg_attribute
		where attrelid = 'refs_forms_owed'::regclass and attname = 'rule' and not attisdropped)`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if held {
		t.Error("the seed left the column rule in a schema that lacked it")
	}
}

func TestTheSeedsReportCountsTheRowsItWrote(""")
fixed[S+'seed_test.go']=t
p=S+'stored_questions.go'; t=show(T,p)
t=once(t,"""then lacks objects that this command needs, which it makes and drops again (laterObjects).""","""then lacks a column that this command needs, which it adds and drops again (withRuleColumn).""")
t=once(t,'withLaterObjects(','withRuleColumn('); fixed[p]=t
p=S+'write_stored_questions_test.go'; t=show(T,p)
t=once(t,"""language plpgsql as $$ begin raise exception 'this database has no window slots'; end $$`)
""","""language plpgsql as $$ begin raise exception 'this database has no window slots'; end $$`)
	exec("drop the column rule", `alter table refs_forms_owed drop column rule`)
""")
t=once(t,"""want them owed, of the cut", owed, windows)
	}

""","""want them owed, of the cut", owed, windows)
	}
	requireNoRuleColumn(t, database)

	exec("put the column rule back", `alter table refs_forms_owed add column rule bigint not null default 1`)
""")
fixed[p]=t
def warm(a,b):
    return """			not exists(select from refs_forms_owed) and not exists(select from search_items_queue),
			exists(select from text_tree_rebuild where version=$1 and done)`, pmdoc.DisplayTreeVersionNow()).Scan(&queues, &tree); err != nil {
			return err
		}
		legacySettled, err := h.legacyCoverageSettled(ctx)
		if err != nil {
			return err
		}
		queues = queues && legacySettled
		probes["refs_and_search_queues_empty"], probes["current_display_tree_done"] = queues, tree
"""
conflict(D+'hnswfreeze/freezetest/seed.go',warm)
conflict(D+'store/block_index_migrations_test.go',theirs_empty,theirs_empty)
def forms(a,b):
    assert b=='',b
    a=once(a,"""const (
	beforeRefsForms      = 20261115182525
	lastRefsFormsTrigger = 20261117025904
)

""",''); i=a.index('func TestTheRefsFormsSeedOwesTextStoredBeforeIt('); return a[:i]
conflict(D+'store/refs_forms_migrations_test.go',forms)
deleted=[D+'store/refs_%s_migrations_test.go'%n for n in ('decisions_forms','grammar','one_source')]
extra=[S+'stored_questions.go',S+'write_stored_questions_test.go']
'''
s=s[:a]+new+s[b:]
s=s.replace("conf=sorted(set(re.findall(r'^CONFLICT .* in (\\S+)$',out,re.M)))","conf=sorted(set(re.findall(r'^CONFLICT \\(content\\).* in (\\S+)$',out,re.M))|set(re.findall(r'^CONFLICT \\(modify/delete\\): (\\S+) deleted in',out,re.M)))")
s=s.replace("assert sorted(fixed)==conf,(set(conf)^set(fixed))","assert set(fixed)|set(deleted)==set(conf)|set(extra),(set(conf)^set(fixed))")
s=s.replace("tree=git('write-tree'","for p in deleted: git('update-index','--force-remove',p,env=env)\ntree=git('write-tree'")
i=s.index("msg='''"); j=s.index("Omp-Session"); s=s[:i]+"""msg='''Merge main into legion/INFRA-10507.ref-queues

Both sides stand. main deleted the tests of the old migrations, and the seed of
a measurement now takes the schema of v88.0.0 or later. That schema lacks the
column refs_forms_owed.rule, so the seed adds the column and drops it again.

"""+s[j:]
open('merge11.py','w').write(s)
