import re,os,sys
C='/legion/scratch/tmp/w2refs/'; M=C+'packages/envoy/internal/dispatch/store/migrations/'
base=open('/legion/scratch/tmp/rq/baseline.sql').read()
N=20270102040000
def write(i,name,text): open(f'{M}{N+i}_{name}.up.sql','w').write(text)
fns=['document_blocks_owe_asks_added','document_blocks_owe_asks_gone','document_blocks_owe_asks_moved','refs_forms_owe','refs_forms_owe_version','refs_forms_owe_deleted','refs_forms_owe_deleted_block_refs','refs_forms_owe_deleted_comment_block_refs','refs_forms_owe_deleted_ask_block_refs','refs_forms_owe_deleted_message_block_refs']
out=[]
for n in fns:
    m=re.search(r'CREATE FUNCTION public\.'+n+r'\(\) RETURNS trigger\n.*?AS (\$_?\$)\n(.*?)\n\1;',base,re.S); assert m,n
    b=m.group(2)
    b,k=re.subn(r'on conflict \(kind, id\) do update','on conflict on constraint refs_forms_owed_pkey do update',b)
    b,j=re.subn(r'on conflict \(kind, id\) do nothing','on conflict do nothing',b)
    assert k+j==1,(n,k,j)
    q=m.group(1)
    out.append(f"create or replace function public.{n}() returns trigger\nlanguage plpgsql security definer set search_path = pg_catalog, public, pg_temp as {q}\n{b}\n{q};\n")
scope=open(M+'20270101050001_refs_scopes_owe_both_queues.up.sql').read()
scope=scope[scope.index('create or replace function public.refs_grammar_owe_version'):]
a='''  insert into refs_grammar_owed (kind, id, enqueued_at) values ('scope', new.artifact_id, now())
  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
'''
b='''  insert into refs_grammar_owed (kind, id, enqueued_at)
  select 'scope', id, now() from unnest(v_scopes) id
  union
  select 'comment', id, now() from unnest(v_texts) id
  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
'''
assert scope.count(a)==1 and scope.count(b)==1
out.append(scope.replace(a,'').replace(b,'').rstrip()+'\n')
write(0,'refs_forms_owe_by_any_key','''-- Each function that owes a text in refs_forms_owed names no columns of its key, so the next migration can
-- put the rule into that key. refs_grammar_owe_version and refs_grammar_owe_ask_scope owe a document's scope,
-- and the thread of an ask that moved, in refs_forms_owed alone. 20270102040002 drops refs_grammar_owed.
'''+'\n'.join(out))
write(1,'refs_forms_owed_key_holds_the_rule','''-- refs_forms_owed holds one row for each text and rule. So a write of this release, which owes rule 1,
-- leaves what a later rule owes for the same text, and a build of that rule still finds it.
--
-- Each write of a text writes this table and waits behind this file's lock, so one try waits a quarter of a
-- second at most. The runner tries again after a pause.
set local lock_timeout = '250ms';
-- squawk-ignore ban-drop-constraint, adding-serial-primary-key-field
alter table public.refs_forms_owed
  drop constraint refs_forms_owed_pkey,
  add constraint refs_forms_owed_pkey primary key (kind, id, rule);
''')
V='legion-envoy-vNEXT'
tables=[('refs_grammar_owed','Each row that it took stands in refs_forms_owed too.',''),
 ('block_grammar_owed','20270101050002 copied what waited in it into refs_forms_owed.',''),
 ('refs_decisions_forms_owed','20270101050002 copied what waited in it into refs_forms_owed.','''
-- No trigger runs this function since 20270101050004.
-- squawk-ignore ban-drop-function
drop function public.refs_decisions_forms_owe_inserted_comment_block_refs();
'''),
 ('refs_decisions_forms_seed_owed','20270101050002 copied what waited in it into refs_forms_owed.',''),
 ('refs_store_forms_owed','20270101050002 copied what waited in it into refs_forms_owed.',''),
 ('refs_result_forms_owed','20270101050002 copied what waited in it into refs_forms_owed.',''),
 ('refs_one_source_owed','20270101050002 copied what waited in it into refs_forms_owed.',''),
 ('refs_one_source_seed_owed','20270101050002 copied what waited in it into refs_forms_owed.',''),
 ('refs_one_source_seed_cursor','20270101050002 owed each text that the seed had not reached in refs_forms_owed.','')]
for i,(t,why,more) in enumerate(tables,2):
    write(i,'drop_'+t,f'''-- Drops {t}, which no server reads or writes. {why}
--
-- No .down.sql: no release at or above the rollback floor reads or writes this table.
set local lock_timeout = '1s';
-- {V} stopped using {t}.
-- squawk-ignore ban-drop-table
drop table public.{t};
{more}''')
print(sorted(f for f in os.listdir(M) if f.startswith('20270104')))
