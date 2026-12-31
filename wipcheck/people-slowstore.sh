#!/usr/bin/env bash
# people-slowstore.sh: where the three slow store tests spend their time, each in a process of its own, then all three beside each other
set -uo pipefail; cd packages/envoy || exit 90; S=internal/dispatch/store
python3 -I - <<'X'
import re
S='internal/dispatch/store/'
p=S+'store_test.go'; s=open(p).read()
a='	store := openTemplateCopy(t, admin, template)\n'; assert s.count(a)==1
s=s.replace(a,'	t.Logf("TIME template %d ready after %s", version, time.Since(started))\n'+a)
a='	admin := adminDatabaseURL(t)\n	template := migratedTemplates.template(t, admin, version)\n'; assert s.count(a)==1
s=s.replace(a,'	started := time.Now()\n'+a); open(p,'w').write(s)
def around(f,call,name):
    s=open(S+f).read(); assert s.count(call)==1,(f,call,s.count(call))
    s=s.replace(call,'	{ from := time.Now(); defer func() { _ = from }() }\n	timed%s := time.Now()\n'%name+call)
    i=s.index(call); j=s.index('\n	}\n',i)+3; s=s[:j]+'	t.Logf("TIME %s took %%s", time.Since(timed%s))\n'%(name,name)+s[j:]
    if '"time"' not in s: s=s.replace('import (\n','import (\n	"time"\n',1)
    open(S+f,'w').write(s)
around('question_map_revision_triggers_test.go','	if err := firstText.Migrate(ctx); err != nil {','ReplayToTheHead')
around('user_threads_migrations_test.go','	if err := store.Migrate(ctx); err != nil {\n		t.Fatalf("migrate: %v", err)','ReplayToTheHead') if open(S+'user_threads_migrations_test.go').read().count('	if err := store.Migrate(ctx); err != nil {\n		t.Fatalf("migrate: %v", err)')==1 else print('user_threads: several Migrate calls')
X
go test -c -tags testhooks -o /tmp/store.test ./$S || exit 91
cd $S; A=TestTheQuestionMapRevisionTriggersAreOneMigrationForEachTable B=TestUserThreadsSeedStartsReadAndTriggersKeepEachRow C=TestTheSpecTriggersFilesKeepTheRightsOfItsFunction
for t in $A $B $C "$A|$B|$C"; do echo "#### $t"; /tmp/store.test -test.v -test.timeout 20m -test.run "^($t)\$" 2>&1 | grep -E 'TIME|^ *--- |^(ok|FAIL|PASS|panic)' | cut -c1-200; done; echo SLOWSTORE_EXIT 0
