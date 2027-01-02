
import re,sys
what=sys.argv[1]
S='packages/envoy/internal/dispatch/store/turn_order_test.go'; D='packages/envoy/internal/dispatch/docs/block_index_pass.go'
def one(s,a,b):
    assert s.count(a)==1,(a[:60],s.count(a)); return s.replace(a,b)
if what=='model':
    s=open(S).read()
    s=one(s,'for seed := range uint64(150) {','over, worstStep, worstWrite, at := 0, 0, 0, uint64(0)\n\tfor seed := range uint64(20000) {')
    i=s.index('		if p.mostWaited > 30 || p.stepWaited > 30 {'); j=s.index('\n\t\t}\n',i)+4
    s=s[:i]+'''		if p.stepWaited > 30 {
			over++
		}
		if p.stepWaited > worstStep {
			worstStep, at = p.stepWaited, seed
		}
		worstWrite = max(worstWrite, p.mostWaited)
'''+s[j:]
    k=s.index('func TestAWriteThatLoadsItsDocumentHoldsUpTheNextStepOfTheItemAndNoWrite')
    e=s.rindex('\n}\n',0,k)
    s=s[:e]+'\n\tt.Logf("MODEL seeds over 30: %d, longest step %d at seed %d, longest write %d", over, worstStep, at, worstWrite)'+s[e:]
    open(S,'w').write(s)
else:
    s=open(D).read()
    s=one(s,'	err = s.store.Pool.InBackground(ctx, store.BackgroundStep{\n		Name: "block-index", Subject: artifactID,','	asked, got := time.Now(), time.Time{}\n	defer func() {\n		fmt.Printf("BATCH waited %d ms, held %d ms, outcome %v, writes %d, err %v\\n", got.Sub(asked).Milliseconds(), time.Since(got).Milliseconds(), result.outcome, result.writes, err)\n	}()\n	err = s.store.Pool.InBackground(ctx, store.BackgroundStep{\n		Name: "block-index", Subject: artifactID,')
    s=one(s,'			owner, _, err = lockArtifactOwner(ctx, fenced, artifactID)\n','			owner, _, err = lockArtifactOwner(ctx, fenced, artifactID)\n			got = time.Now()\n')
    if '\t"fmt"\n' not in s: s=one(s,'import (\n','import (\n\t"fmt"\n')
    open(D,'w').write(s)
