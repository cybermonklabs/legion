# twopass.py <object_nodes_test.go>: gives each of the two passes a pool of its own and shortens the time for which it gives way.
import sys
p=sys.argv[1]; s=open(p).read()
def r(a,b):
    global s
    assert s.count(a)==1,a; s=s.replace(a,b)
r('''	"github.com/jackc/pgx/v5"
''','''	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
''')
r('''					process := blockIndexProcess(t, database, "")
					go func() {
''','''					process := blockIndexProcess(t, storetest.Reopened(t, database, func(*pgxpool.Config) {}), "")
					// The second pass must stand in the lock's queue before the first one's hold ends.
					quickRounds(process)
					go func() {
''')
open(p,'w').write(s)
