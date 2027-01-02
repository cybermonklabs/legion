"""narrow2.py <block_index_comparison_test.go>: the comparison works out the stated tuples of a document from the copy of the document's own rows.
StatedRowsSQL works out a block's rows from stored rows of the same block alone, and the copy holds all of those, so the answer is the same. Over the whole
table it works out the placement of every block of the graph first. Each read by the document's blocks goes block by block (no hash or merge join)."""
import sys
f = sys.argv[1]; s = open(f).read()
def one(a, b):
    global s
    assert s.count(a) == 1, (a, s.count(a)); s = s.replace(a, b)
one('''			keep("stated_tuples", "("+storetest.StatedRowsSQL+") stated", rows.where)''',
    '''			own := keptTable(name, rows.table)
			read := strings.ReplaceAll(storetest.StatedRowsSQL, "from graph_tuples ", "from "+own+" ")
			if strings.Count(read, "from "+own+" ") != 4 || strings.Contains(read, "from graph_tuples") {
				t.Fatalf("the read of the stated tuples has another form now: %s", read)
			}
			fmt.Fprintf(&statements, "create index on %s (from_id, kind, seq);\\n", own)
			keep("stated_tuples", "("+read+") stated", "true")''')
one('''	storetest.PastTheTriggersWithoutTimeout(t, database, strings.ReplaceAll(statements, "$1", "'"+document+"'"))''',
    '''	began := time.Now()
	storetest.PastTheTriggersWithoutTimeout(t, database, "set local enable_hashjoin = off; set local enable_mergejoin = off; set local enable_seqscan = off;\\n"+strings.ReplaceAll(statements, "$1", "'"+document+"'"))
	fmt.Printf("LOCK TICK keep or restore took %s, ended %s\\n", time.Since(began).Round(time.Millisecond), time.Now().Format(time.TimeOnly))''')
if '\n\t"time"\n' not in s: one('\t"testing"\n', '\t"testing"\n\t"time"\n')
open(f, "w").write(s)
