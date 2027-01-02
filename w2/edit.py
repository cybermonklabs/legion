import re
R='/legion/scratch/tmp/w2refs/packages/envoy/'
S='internal/dispatch/store/'
nine=['refs_grammar_owed','block_grammar_owed','refs_decisions_forms_owed','refs_decisions_forms_seed_owed','refs_store_forms_owed','refs_result_forms_owed','refs_one_source_owed','refs_one_source_seed_owed','refs_one_source_seed_cursor']
def rd(p): return open(R+p).read()
def wr(p,t): open(R+p,'w').write(t)
def sub(p,*pairs):
    t=rd(p)
    for a,b in pairs:
        assert t.count(a)==1,(p,t.count(a),a[:90])
        t=t.replace(a,b)
    wr(p,t)
def droplines(p,want,pred):
    l=rd(p).split('\n'); k=[x for x in l if not pred(x)]
    assert len(l)-len(k)==want,(p,len(l)-len(k)); wr(p,'\n'.join(k))
names=set(nine)
droplines(S+'row_security_classes.go',9,lambda x:(m:=re.match(r'\t"(\w+)":',x)) and m[1] in names)
sub(S+'row_security_content.go',('\t"block_grammar_owed", "check_state_pull_scope_owed"','\t"check_state_pull_scope_owed"'))
sub(S+'row_security_content_test.go',('"block_grammar_owed check_state_pull_scope_owed','"check_state_pull_scope_owed'))
sub(S+'row_security_open_role_test.go',('\t"pull_request_texts", "refs_one_source_seed_cursor",\n','\t"pull_request_texts",\n'))
idx=names|{n+'_enqueued' for n in nine}
droplines(S+'store_test.go',17,lambda x:(m:=re.fullmatch(r'\t\t"(\w+)",',x)) and m[1] in idx)
droplines(S+'table_statements.txt',9,lambda x:x.split(' ')[0] in names)
droplines(S+'testdata/standing_tables.txt',9,lambda x:x in names)
droplines(S+'sqlfunctions_generated.go',1,lambda x:'"refs_decisions_forms_owe_inserted_comment_block_refs"' in x)
sub(S+'migration_locks_test.go',('''		"20270101050001_refs_scopes_owe_both_queues": {},
''','''		"20270101050001_refs_scopes_owe_both_queues":              {},
		"20270104050000_refs_forms_owed_functions_name_no_columns": {},
		"20270104050001_refs_forms_owed_key_holds_the_rule": {
			"refs_forms_owed": {"AccessExclusiveLock"},
		},
'''))
W='"function refs_grammar_owe_'
t=rd(S+'migrations_written_once_test.go')
a='''// writtenAgainBy names a file that writes many of them again'''; assert t.count(a)==1
t=re.sub(r'(writtenAgainBy = map\[string\]string\{\n(?:\t"[^\n]+\n)+)',lambda m:m[1]+'\t"20270104050000_refs_forms_owed_functions_name_no_columns.up.sql": "the first forms owe the same texts by a statement that names the key of refs_forms_owed, which 20270104050001 makes wider",\n',t,count=1)
assert '20270104050000' in t; wr(S+'migrations_written_once_test.go',t)
# queue tests
p=S+'queue_trigger_owners_test.go'; t=rd(p)
a=t[t.index('var queueTables = []string{'):t.index('type queueWrite struct')]
t=t.replace(a,'''var queueTables = []string{"refs_forms_owed"}

''')
t=t.replace(' grammar:scope:d1 grammar:scope:d2','').replace(' grammar:comment:c3 grammar:comment:c4 grammar:comment:c5','').replace(' grammar:scope:d1','')
assert 'grammar:' not in t
a=t[t.index('func inQueueTx('):t.index('func queueExec(')]
t=t.replace(a,'''func inQueueTx(t *testing.T, database *Store, queues []string, before string, run func(pgx.Tx)) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	if before != "" {
		queueExec(t, tx, before)
	}
	for _, statement := range deleteEach(queues) {
		queueExec(t, tx, statement)
	}
	run(tx)
}

''')
a=t[t.index('func queueRows('):t.index('func closeQueueTables(')]
t=t.replace(a,'''func queueRows(t *testing.T, tx pgx.Tx, queues []string) string {
	t.Helper()
	reads := make([]string, len(queues))
	for i, queue := range queues {
		label := strings.TrimSuffix(strings.TrimPrefix(queue, "refs_"), "_owed")
		reads[i] = "select '" + label + ":' || kind || ':' || right(id::text, 2) as entry from " + queue
	}
	var stored string
	if err := tx.QueryRow(t.Context(), `select coalesce(string_agg(entry, ' ' order by entry collate "C"), '') from (`+
		strings.Join(reads, " union all ")+`) stored`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	return stored
}

''')
assert t.count('inQueueTx(t, database, test.before,')==2 and t.count('queueRows(t, tx);')==2
t=t.replace('inQueueTx(t, database, test.before,','inQueueTx(t, database, queueTables, test.before,').replace('queueRows(t, tx);','queueRows(t, tx, queueTables);')
wr(p,t)
p=S+'refs_forms_owed_rule_migrations_test.go'; t=rd(p)
for a,b in [
 ('	refsFormsOwedTakesWaitingRows = 20270101050002\n','	refsFormsOwedTakesWaitingRows = 20270101050002\n	refsTextsLeaveGrammarQueues   = 20270101050009\n'),
 ('''func storedQueueRows(''','''var queuesOfTheReleaseBefore = []string{"refs_forms_owed", "refs_grammar_owed", "refs_decisions_forms_owed"}

func storedQueueRows('''),
 ('	earlier, current := openMigratedTestStore(t, beforeTheRefsFormsRule), openTestStore(t)\n	facts.LoadHandWrittenRows(t, current.Pool)\n','	earlier, current := openMigratedTestStore(t, beforeTheRefsFormsRule), openMigratedTestStore(t, refsTextsLeaveGrammarQueues)\n'),
 ('	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"\n',''),
 ('inQueueTx(t, database, test.before,','inQueueTx(t, database, queuesOfTheReleaseBefore, test.before,'),
 ('stored[database] = queueRows(t, tx)','stored[database] = queueRows(t, tx, queuesOfTheReleaseBefore)'),
 ('inQueueTx(t, database, "",','inQueueTx(t, database, queuesOfTheReleaseBefore, "",'),
 ('stored := queueRows(t, tx);','stored := queueRows(t, tx, queuesOfTheReleaseBefore);'),
]:
    assert t.count(a)==1,(a,t.count(a)); t=t.replace(a,b)
wr(p,t)
sub(S+'refs_forms_migrations_test.go',('''
	assertOwedIn(t, store, "refs_grammar_owed", scope)
	assertOwedIn(t, store, "block_grammar_owed")
''',''))
sub('ARCHITECTURE.md',('  The scopes of documents go to `refs_grammar_owed` too, where the release before this queue held them looks for them; this build writes that queue and never reads it.\n','  The rule is part of the key, so a write owes its text for the present rule beside what a later rule owes for it.\n'))
p='internal/dispatch/asks/answer_event_test.go'; droplines(p,4,lambda x:re.match(r"\t\tunion all select 'refs_(decisions|store|result)_forms_owed'|\t\tunion all select 'refs_one_source_owed'",x))
sub('internal/dispatch/api/apitest/object_node_address.go',("	`with grammar as (delete from refs_grammar_owed where id = $1::uuid)\n	 delete from refs_forms_owed","	`delete from refs_forms_owed"))
t=rd('internal/dispatch/sidebyside/generate/names_test.go'); assert t.count('"refs_store_forms_owed"')==3
wr('internal/dispatch/sidebyside/generate/names_test.go',t.replace('"refs_store_forms_owed"','"search_items_queue"'))
sub('loadtest/job/ask-comparison-run.sh',('''  sql_dispatch -c 'truncate refs_grammar_owed, refs_forms_owed, refs_decisions_forms_owed, refs_decisions_forms_seed_owed,
    refs_store_forms_owed, refs_result_forms_owed, refs_one_source_owed, refs_one_source_seed_owed' >/dev/null ||
    fail "could not empty the queues of the texts whose references the seed indexed"
''','''  sql_dispatch -c 'truncate refs_forms_owed' >/dev/null ||
    fail "could not empty the queue of the texts whose references the seed indexed"
'''))
sub('cmd/dispatch-seed/settle.go',('''	if _, err := r.database.Pool.Exec(ctx, `delete from block_grammar_owed`); err != nil {
		return fmt.Errorf("empty the block grammar queue: %w", err)
	}
''',''),('	       (select count(*) from block_grammar_owed),\n',''),
 ('	var blocks, grammar, items,','	var blocks, items,'),('.Scan(&blocks, &grammar, &items,','.Scan(&blocks, &items,'),('blocks|grammar|items','blocks|items'),
 ('%d bodies owed a grammar pass, ',''),('			blocks, grammar, items,','			blocks, items,'))
p='cmd/dispatch-seed/main.go'; t=rd(p)
a=t[t.index('// withRuleColumn runs fill'):t.index('func flagSizes(')]; t=t.replace(a,'')
a='''	return withRuleColumn(ctx, database, func() error {
		_, err := seed(ctx, database, options.Sizes, out)
		return err
	})
'''; assert t.count(a)==1; t=t.replace(a,'''	_, err = seed(ctx, database, options.Sizes, out)
	return err
'''); wr(p,t)
p='cmd/dispatch/twobuild_documents_test.go'
sub(p,('''refs_forms_owed o
			                 where o.id = $1::uuid and (o.kind <> 'scope'
			                   or exists (select from refs_grammar_owed g where g.kind = o.kind and g.id = o.id))), '')''','''refs_forms_owed o
			                 where o.id = $1::uuid), '')'''))
