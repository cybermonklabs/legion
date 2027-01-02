E='/legion/workspaces/cybermonklabs/legion/infra-10516.talks/packages/envoy/'
T='internal/dispatch/api/tests/'
S='/legion/scratch/tmp/talks/patch/'
class F:
    def __init__(s,p): s.p=E+p; s.s=open(s.p).read()
    def rep(s,a,b,n=1):
        assert s.s.count(a)==n,(s.p,s.s.count(a),a)
        s.s=s.s.replace(a,b); return s
    def cut(s,a,b,new):
        i=s.s.index(a); j=s.s.index(b,i); s.s=s.s[:i]+new+s.s[j:]; return s
    def save(s): open(s.p,'w').write(s.s)

F(T+'inbox/inbox_counts_test.go').rep('core.LockPersonMarksForTest(t.Context(), held.Tx, "bob", core.MarksAloneForTest)','core.LockPersonMarksForTest(t.Context(), held.Tx, "bob")').rep('select pg_advisory_xact_lock_shared(%d, hashtext($1))','select pg_advisory_xact_lock(%d, hashtext($1))').save()

import glob
def holding(pattern, name):
    for p in glob.glob(E+pattern):
        if name in open(p).read(): return p[len(E):]
    raise SystemExit(name)
f=F(holding(T+'conversations/*_test.go','func TestRepliesReadByIDThatAReadMarkPassedRecordNothing'))
f.rep('''// Reading by id a reply the session's read mark has already passed changes nothing: no row comes
// back for the mark to delete again, and no event goes out.''','''// Reading by id a reply the session's read mark has already passed changes nothing, and no event goes out.''')
f.rep('''	if got := readByIDRows(t, database); len(got) != 0 {
		t.Fatalf("after a read mark through the answer: rows %v, want none", got)
	}
''','')
f.rep('''	if got := readByIDRows(t, database); len(got) != 0 {
		t.Fatalf("after reading by id an answer the mark passed: rows %v, want none", got)
	}
''','')
f.save()
f=F(holding(T+'conversations/*_test.go','func TestAReadMarkDeletesTheRowsOfRepliesItPasses'))
f.cut('// A reply at or before the session\'s read mark is read whatever user_agent_reply_read holds, so\n','func TestAReadMarkDeletesTheRowsOfRepliesItPasses','''// A reply at or before the session's read mark is read, and one that the person read by its id stays
// read while the mark has not reached it and after the mark passed it. The mark of one session says
// nothing of another session, and one person's mark nothing of another person's. The login is
// mixed-case, so a mark keyed on another spelling would leave a reply unread.
''')
f.rep('func TestAReadMarkDeletesTheRowsOfRepliesItPasses','func TestAReadMarkLeavesNothingUnreadThatItPasses')
i=f.s.index('func readByIDRows('); j=f.s.index('\n}\n',i)+3
k=f.s.rfind('\n\n',0,i)+2
f.s=f.s[:k]+f.s[j:].lstrip('\n')
f.save()

f=F(T+'access/access_log_test.go')
f.rep('''			dismissPID := apitest.AwaitInboxRowAttempt(t, trace, inbox.InboxDismissLockAgentRootsForTest)
			if queued, err := storetest.QueuedBehind(t.Context(), hold.Tx, dismissPID); err != nil || queued {
				t.Fatalf("the Dismiss's backend waits behind the reply: %t, error: %v; want a nonblocking attempt", queued, err)
			}
''','''			apitest.AwaitMarkTurnPlaces(t, database, nil, 1, 0, dismiss)
''')
f.rep('{"the second Dismiss", secondAnswer, 1}','{"the second Dismiss", secondAnswer, 0}')
f.rep('''			trace := &apitest.StatementTrace{}
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Tracer: trace})
			root, sessionReply''','''			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
			root, sessionReply''')
f.save()

r=open(S+'conversation_writes_test.go').read()
p=E+T+'inbox/conversation_reads_test.go'
s=open(p).read().rstrip('\n')+'\n'+r
s=s.replace('''	"slices"
	"strings"
	"testing"

''','''	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

''',1).replace('''	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
''','''	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
''',1).replace('''	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
''','''	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
''',1)
open(p,'w').write(s)
