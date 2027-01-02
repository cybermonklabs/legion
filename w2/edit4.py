import re,os,glob
R='/legion/scratch/tmp/w2refs/packages/envoy/'
def sub(p,*pairs):
    t=open(R+p).read()
    for a,b in pairs:
        assert t.count(a)==1,(p,t.count(a),a[:90]); t=t.replace(a,b)
    open(R+p,'w').write(t)
old,new='refs_forms_owed_functions_name_no_columns','refs_forms_owe_by_any_key'
M=R+'internal/dispatch/store/migrations/'
os.rename(M+'20270104050000_'+old+'.up.sql',M+'20270104050000_'+new+'.up.sql')
for p in ('/legion/scratch/tmp/w2/mig.py',R+'internal/dispatch/store/migration_locks_test.go',R+'internal/dispatch/store/migrations_written_once_test.go'):
    t=open(p).read(); assert old in t,p; open(p,'w').write(t.replace(old,new))
names=['refs_grammar_owed','refs_decisions_forms_owed','refs_decisions_forms_seed_owed','refs_result_forms_owed','refs_store_forms_owed','block_grammar_owed','refs_one_source_owed','refs_one_source_seed_owed','refs_one_source_seed_cursor']
sub('scripts/card_questions.py',
('''after it, and the seed's artifact cursor is ended, or that release's server would seed the
    loaded documents. --one-source-tables names those tables the database has, since an older
    build migrates none."""
''','''after it, and the seed's artifact cursor is ended, or that release's server would seed the
    loaded documents. --earlier-queues names the tables of this kind that the database has: a
    build drops them once no release reads them."""
'''),
('''        for queue in ("refs_grammar_owed", "refs_forms_owed", "refs_decisions_forms_owed", "refs_decisions_forms_seed_owed",
                      "refs_result_forms_owed", "refs_store_forms_owed", "block_grammar_owed"):
            out.append''','''        cursor = "refs_one_source_seed_cursor"
        for queue in ["refs_forms_owed"] + [table for table in args.earlier_queues if table != cursor]:
            out.append'''),
('''        for queue in ("refs_one_source_owed", "refs_one_source_seed_owed"):
            if queue in args.one_source_tables:
                out.append("delete from %s where kind = 'artifact' and id = any(%s);" % (queue, ids))
        if "refs_one_source_seed_cursor" in args.one_source_tables:
            out.append("update refs_one_source_seed_cursor set done_at = coalesce(done_at, now()) where kind = 'artifact';")
''','''        if cursor in args.earlier_queues:
            out.append("update %s set done_at = coalesce(done_at, now()) where kind = 'artifact';" % cursor)
'''),
('"--one-source-tables"','"--earlier-queues"'))
q=lambda l: ', '.join("'%s'"%n for n in l)
sub('scripts/card-questions.sh',
('    one_source="$(pg_url_run','    earlier_queues="$(pg_url_run'),
('''      "select t.name from unnest(array['refs_one_source_owed', 'refs_one_source_seed_owed', 'refs_one_source_seed_cursor']) as t(name)
       where to_regclass('public.' || t.name) is not null" 2>"${workdir}/one-source.err")" ||
      { cat "${workdir}/one-source.err" >&2; unknown "the read of which one-source tables the database has failed"; }
    # shellcheck disable=SC2086 # one_source is a list of table names, one argument each
''','''      "select t.name from unnest(array['''+q(names[:3])+''',
         '''+q(names[3:6])+''',
         '''+q(names[6:])+''']) with ordinality as t(name, place)
       where to_regclass('public.' || t.name) is not null order by t.place" 2>"${workdir}/earlier-queues.err")" ||
      { cat "${workdir}/earlier-queues.err" >&2; unknown "the read of which queues of an earlier build the database has failed"; }
    # shellcheck disable=SC2086 # earlier_queues is a list of table names, one argument each
'''),
('--one-source-tables $one_source','--earlier-queues $earlier_queues'))
t=open(R+'scripts/card_questions_launcher_test.py').read()
i=t.index('ONE_SOURCE_READ = ('); j=t.index('\n)\n',i)+3
t=t[:i]+'''EARLIER_QUEUES_READ = (
    "select t.name from unnest(array['''+q(names[:2])+''', "
    "'''+q(names[2:3])+''',\\n"
    "         '''+q(names[3:6])+''',\\n"
    "         '''+q(names[6:8])+''', "
    "'''+q(names[8:])+''']) with ordinality as t(name, place)\\n"
    "       where to_regclass('public.' || t.name) is not null order by t.place"
)
'''+t[j:]
t=t.replace('ONE_SOURCE_READ','EARLIER_QUEUES_READ') if 'ONE_SOURCE_READ]' in t else t
t=t.replace('one_source, accessor, prepared','earlier_queues, accessor, prepared').replace('self.assertEqual(one_source[-2:]','self.assertEqual(earlier_queues[-2:]')
assert 'ONE_SOURCE' not in t and 'one_source,' not in t; open(R+'scripts/card_questions_launcher_test.py','w').write(t)
