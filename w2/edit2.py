import re
R='/legion/scratch/tmp/w2refs/packages/envoy/'
def rd(p): return open(R+p).read()
def wr(p,t): open(R+p,'w').write(t)
def sub(p,*pairs):
    t=rd(p)
    for a,b in pairs:
        assert t.count(a)==1,(p,t.count(a),a[:90])
        t=t.replace(a,b)
    wr(p,t)
sub('cmd/dispatch-seed/main.go',
('''// legion-envoy-v88.0.0 or a later release: v88.0.0 is the first that holds each table, column and
// function that this release's writers need, but for refs_forms_owed.rule (withRuleColumn).
''','''// legion-envoy-vNEXT or a later release, the first that holds each table, column and function that
// this release's writers need.
'''),
('''	if held, err := schemaCarriesTable(ctx, database, "event_delivery_state"); err != nil {
		return err
	} else if !held {
		return errors.New("the database has no table event_delivery_state, in which the seed writes when each event was published; " +
			"migrate it to legion-envoy-v88.0.0 or later, or seed it without --no-migrate")
	}
''','''	var held bool
	if err := database.Pool.QueryRow(ctx, `select exists (select from pg_attribute
		where attrelid = to_regclass('public.refs_forms_owed') and attname = 'rule' and not attisdropped)`).Scan(&held); err != nil {
		return fmt.Errorf("look for the column rule of refs_forms_owed: %w", err)
	}
	if !held {
		return errors.New("the database has no column refs_forms_owed.rule, by which the seed takes the texts that it indexed out of that queue; " +
			"migrate it to legion-envoy-vNEXT or later, or seed it without --no-migrate")
	}
'''))
t=rd('cmd/dispatch-seed/refusal_test.go')
for a,b in [('`drop table event_delivery_state cascade`','`alter table refs_forms_owed drop column rule cascade`'),('run on a schema without event_delivery_state','run on a schema without refs_forms_owed.rule'),('"dispatch-seed: the database has no table event_delivery_state"','"dispatch-seed: the database has no column refs_forms_owed.rule"')]:
    assert t.count(a)==1,a; t=t.replace(a,b)
wr('cmd/dispatch-seed/refusal_test.go',t)
t=rd('cmd/dispatch-seed/seed_test.go')
for a,b in [('		alter table refs_forms_owed drop column rule;\n',''),('20261230191500, 20270101050000 and 20270101105524','20261230191500 and 20270101105524'),('	requireNoRuleColumn(t, database)\n','')]:
    assert t.count(a)==1,a; t=t.replace(a,b)
i=t.index('\nfunc requireNoRuleColumn('); j=t.index('\n}\n',i)+3; t=t[:i]+t[j:]
wr('cmd/dispatch-seed/seed_test.go',t)
sub('cmd/dispatch-seed/write_stored_questions_test.go',('	exec("drop the column rule", `alter table refs_forms_owed drop column rule`)\n',''),('	requireNoRuleColumn(t, database)\n',''),('	exec("put the column rule back", `alter table refs_forms_owed add column rule bigint not null default 1`)\n',''))
sub('cmd/dispatch-seed/stored_questions.go',('''// serves the database writes them. That Dispatch can be older than this command, and its database
// then lacks a column that this command needs, which it adds and drops again (withRuleColumn).
''','''// serves the database writes them.
'''),('''	stored := 0
	err = withRuleColumn(ctx, database, func() (err error) {
		stored, err = storeQuestions(ctx, database, r)
		return err
	})
	return stored, err
''','''	return storeQuestions(ctx, database, r)
'''))
p='cmd/dispatch/twobuild_reference_queue_test.go'; t=rd(p)
i=t.index('\nfunc TestTextsThatWaitInThePreviousBuildsQueueAreReadAgain('); t=t[:i]
for pkg in ('docs','fmt','maps','http','url','slices','strings','model','testwait'):
    if not re.search(r'\b'+pkg+r'\.',t): print('unused import',pkg); t=re.sub(r'\t"[^"\n]*\b'+pkg+r'"\n','',t,count=1)
wr(p,t)
sub('cmd/dispatch/twobuild_excerpts_test.go',('''		var owedQueues []string
		for _, queue := range []string{
			"refs_forms_owed",
			"refs_decisions_forms_owed",
			"refs_store_forms_owed",
			"refs_result_forms_owed",
			"refs_one_source_owed",
		} {
			if hasTable(t, side.database, queue) {
				owedQueues = append(owedQueues, queue)
			}
		}
''',''),('''			for _, queue := range owedQueues {
				if _, err := tx.Exec(ctx, `delete from `+queue+` where kind = 'artifact' and id = $1::uuid`, docID); err != nil {
					return err
				}
			}
''','''			if _, err := tx.Exec(ctx, `delete from refs_forms_owed where kind = 'artifact' and id = $1::uuid`, docID); err != nil {
				return err
			}
'''),('''		for _, queue := range owedQueues {
			var owedCount int
			if err := side.database.Pool.QueryRow(ctx, `select count(*) from `+queue+` where kind = 'artifact' and id = $1::uuid`, docID).Scan(&owedCount); err != nil || owedCount != 0 {
				t.Fatalf("%s: behind.md %s count = %d (%v), want 0", side.name, queue, owedCount, err)
			}
		}
''','''		var owedCount int
		if err := side.database.Pool.QueryRow(ctx, `select count(*) from refs_forms_owed where kind = 'artifact' and id = $1::uuid`, docID).Scan(&owedCount); err != nil || owedCount != 0 {
			t.Fatalf("%s: behind.md refs_forms_owed count = %d (%v), want 0", side.name, owedCount, err)
		}
'''))
