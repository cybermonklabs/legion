"""resent.py <in> <out>: the two-process test without the rows whose room now loads again, and the test of such an edit."""
import sys
S='/legion/scratch/tmp/edit-size.EMSQLO/join47/'
t=open(sys.argv[1]).read()
lines=t.split('\n'); kept=[l for l in lines if not ('pageRetypes: awaitedID' in l or 'pageRetypes: replacedID' in l)]
assert len(lines)-len(kept)==6,len(lines)-len(kept); t='\n'.join(kept)
def one(a,b):
    global t
    assert t.count(a)==1,(t.count(a),a[:80]); t=t.replace(a,b)
one('''		awaitedID      = "the id of the agent's heading"
		replacedID     = "another id for the agent's heading"
''','')
one('[]string{awaited, awaitedID, replacedID, awaitedBold, awaitedRemoval}','[]string{awaited, awaitedBold, awaitedRemoval}')
one('''			if c.pageRetypes == awaitedID || c.pageRetypes == replacedID {
				agentsEdit = model.EditOp{Op: "insert", After: "end", Markdown: "## Agent's plan"}
			}
''','')
a=t.index('			case awaitedID:\n'); b=t.index('			case derived:\n',a); t=t[:a]+t[b:]
one('''			parts := int64(1)
			if c.pageRetypes == replacedID {
				parts = 2
			}
''','')
one('''			var rows int64
			if err := database.Pool.QueryRow(ctx, `
				select count(*), coalesce(bool_and(content_changed), false) from doc_updates
				where artifact_id = $1 and version between $2 and $3
			`, document, stored+1, stored+parts).Scan(&rows, &changed); err != nil || rows != parts {
				t.Fatalf("read the page's stored edit: %d row(s) (%v), want %d", rows, err, parts)
			}
''','''			if err := database.Pool.QueryRow(ctx, `
				select content_changed from doc_updates where artifact_id = $1 and version = $2
			`, document, stored+1).Scan(&changed); err != nil {
				t.Fatalf("read the page's stored edit: %v", err)
			}
''')
one('func transactedEdit(t *testing.T',open(S+'resent.go.txt').read()+'func transactedEdit(t *testing.T')
one('	"encoding/json"\n	"fmt"\n','	"encoding/json"\n	"errors"\n	"fmt"\n')
one('	"github.com/sjawhar/envoy/internal/testwait"\n','	"github.com/sjawhar/envoy/internal/testcleanup"\n	"github.com/sjawhar/envoy/internal/testwait"\n')
open(sys.argv[2],'w').write(t)
