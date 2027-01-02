import os,re,glob
R='/legion/scratch/tmp/w2refs/packages/envoy/'; S=R+'internal/dispatch/store/'; M=S+'migrations/'
def sub(p,*pairs,n=1):
    t=open(p).read()
    for a,b in pairs:
        assert t.count(a)==n,(p,t.count(a),a[:90]); t=t.replace(a,b)
    open(p,'w').write(t)
files=sorted(glob.glob(M+'202701040500*.up.sql')); assert len(files)==11
for f in files: os.rename(f,f.replace('/2027010405','/2027010204'))
for p in glob.glob(M+'202701020400*.up.sql')+[S+x for x in ('migration_locks_test.go','migrations_written_once_test.go','refs_forms_owed_key_migration_test.go')]+['/legion/scratch/tmp/w2/mig.py']:
    t=open(p).read(); open(p,'w').write(t.replace('2027010405','2027010204'))
p=S+'queue_trigger_owners_test.go'
sub(p,('inQueueTx(t *testing.T, database *Store, queues []string, before string,','inQueueTx(t *testing.T, database *Store, before string,'),('range deleteEach(queues) {','range deleteEach(queueTables) {'))
sub(p,('inQueueTx(t, database, queueTables, test.before,','inQueueTx(t, database, test.before,'),n=2)
sub(S+'refs_forms_owed_key_migration_test.go',('inQueueTx(t, database, queueTables, test.before,','inQueueTx(t, database, test.before,'))
p=S+'refs_forms_owed_rule_migrations_test.go'
sub(p,('inQueueTx(t, database, queuesOfTheReleaseBefore, test.before,','inEarlierQueueTx(t, database, test.before,'),('inQueueTx(t, database, queuesOfTheReleaseBefore, "",','inEarlierQueueTx(t, database, "",'),
('''func storedQueueRows(''','''func inEarlierQueueTx(t *testing.T, database *Store, before string, run func(pgx.Tx)) {
	t.Helper()
	inQueueTx(t, database, strings.Join(append([]string{before}, deleteEach(queuesOfTheReleaseBefore)...), ";\\n"), run)
}

func storedQueueRows('''))
