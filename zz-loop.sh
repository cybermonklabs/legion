rm -f zz-loop.sh
L=9651dcccdeaf017e421aeb5e1f34c935d0433436; git cat-file -e $L 2>/dev/null || git fetch -q --depth 1 origin $L; git worktree add -q --detach /tmp/their504 $L 2>&1 | tail -1
for d in "$PWD" /tmp/their504; do echo "######## $d"; (cd $d/packages/envoy; go test -count=1 -tags testhooks -timeout 10m ./internal/dispatch/refs -run 'TestTheWorkOfAWriteGrowsWithItsListsAlone' > /tmp/o1.log 2>&1; echo "work exit $?"; grep -E "^ *--- FAIL|^(ok|FAIL|panic)|_test.go:[0-9]+:" /tmp/o1.log | grep -v "storetest: " | sort -u | cut -c1-260 | head -14); done
git worktree remove --force /tmp/their504
cd packages/envoy; F=internal/dispatch/store/messagedrop/editions_test.go
python3 - $F <<'P'
import sys
s=open(sys.argv[1]).read()
a='''			t.Errorf("%s the copy of the editions has not ended with both places equal", when)
'''
assert s.count(a)==1
s=s.replace(a,a+'''			t.Logf("DUMP copy %s", read[string](t, database, `select coalesce(string_agg(to_jsonb(c)::text, E'\\n'), 'none') from table_copies c where copy = $1`, refs.TextEditionsCopy))
			t.Logf("DUMP open %s", read[string](t, database, `select coalesce(string_agg(to_jsonb(o)::text, E'\\n'), 'none') from table_copy_open o where copy = $1`, refs.TextEditionsCopy))
			t.Logf("DUMP items %s", read[string](t, database, `select coalesce(string_agg(o.kind || ' ' || o.id || ' ' || coalesce((select concat_ws('|', c.moved, c.created_at, c.edited_at, c.deleted_at, c.body, s.revision, s.body_sha256, (select count(*) from post_body_history h where h.comment_id = c.id)) from comments c left join comment_block_state s on s.comment_id = c.id where c.id::text = o.id::text), 'no comment'), E'\\n'), 'none') from table_copy_open o where copy = $1`, refs.TextEditionsCopy))
''')
open(sys.argv[1],'w').write(s)
P
go test -count=1 -tags testhooks -timeout 10m ./internal/dispatch/store/messagedrop -run TestTheEarlierWordingsOfAMessageKeepTheirEditions > /tmp/o2.log 2>&1; echo "editions exit $?"; grep -A14 "DUMP\|--- FAIL\|_test.go:[0-9]*:" /tmp/o2.log | grep -v "storetest: " | cut -c1-900 | head -60
git checkout -q $F
