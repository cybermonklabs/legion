"""narrow.py <block_index_comparison_test.go>: the comparison reads the stated tuples of the document's blocks block by block.
StatedRowsSQL filtered from outside works out the placement of every block of the graph, minutes for each keep on the filled database. The rows are the same."""
import sys
f = sys.argv[1]; s = open(f).read()
def one(a, b):
    global s
    assert s.count(a) == 1, (a, s.count(a)); s = s.replace(a, b)
one('''keep("stated_tuples", "("+storetest.StatedRowsSQL+") stated", rows.where)''',
    '''keep("stated_tuples", "(select s.* from (select distinct id from "+idsOfHeld+" ids (id)) one cross join lateral (select * from ("+storetest.StatedRowsSQL+
				") every where every.from_kind = '"+refs.BlockNodeKind+"' and every.from_id = one.id) s) stated", "true")''')
one('''	storetest.PastTheTriggersWithoutTimeout(t, database, strings.ReplaceAll(statements, "$1", "'"+document+"'"))''',
    '''	began := time.Now()
	storetest.PastTheTriggersWithoutTimeout(t, database, "set local enable_seqscan = off;\\n"+strings.ReplaceAll(statements, "$1", "'"+document+"'"))
	fmt.Printf("LOCK TICK keep or restore took %s\\n", time.Since(began).Round(time.Millisecond))''')
if '\n\t"time"\n' not in s: one('\t"testing"\n', '\t"testing"\n\t"time"\n')
open(f, "w").write(s)
