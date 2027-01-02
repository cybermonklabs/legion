import difflib
W="/legion/scratch/tmp/impl/w-log/"
OUT="/legion/scratch/tmp/impl/login-log/faults/"
N="packages/envoy/internal/cipher/natscallout/"
L,C=N+"decision_log.go",N+"callout.go"
CLEAR='	rights.ID, rights.Issuer, rights.Type, rights.Version = "", "", "", 0\n'
ONE,EACH="TestASignedAndAnUnsignedAnswerHaveOneHash","TestEachRightChangesTheHash"
faults={
"nats-line-hash-keeps-the-type":(L,CLEAR,'	rights.ID, rights.Issuer, rights.Version = "", "", 0\n',[ONE,EACH]),
"nats-line-hash-keeps-the-version":(L,CLEAR,'	rights.ID, rights.Issuer, rights.Type = "", "", ""\n',[ONE,EACH]),
"nats-line-labels-hash-holds-the-list":(L,"			list = label\n","			list = label\n			rest = append(rest, label)\n",[EACH]),
"nats-line-written-before-the-answer":(C,"	sent := a.send(msg, req, user, refused, serverXKey)\n","	if a.deps.Program != \"\" {\n		a.logAt(slog.LevelInfo, signinlog.Message, signinlog.Member, a.line(req, user, decision, refused, received, a.clock.Now()))\n	}\n	sent := a.send(msg, req, user, refused, serverXKey)\n",["TestALogThatStandsStillHoldsUpNobody","TestEachAnswerHasItsLine/not_sent"]),
"nats-line-holds-the-reason":(L,"line.Answer, line.Undecided = refused.Label,","line.Answer, line.Undecided = refused.Reason,",["TestEachAnswerHasItsLine/another_list","TestEachAnswerHasItsLine/past_the_waiting_bound"]),
"nats-line-unreachable-issuer-decides":(L,"		return errors.Is(refused.Cause, oidc.ErrIssuerUnavailable)\n","		return errors.Is(refused.Cause, oidc.ErrIssuerUnavailable) && false\n",["TestEachLabelSaysWhetherItDecided","TestEachAnswerHasItsLine/an_issuer_that_cannot_be_reached"]),
}
import os
os.makedirs(OUT+N+"testdata/mutants",exist_ok=True)
for name,(path,old,new,fails) in faults.items():
    a=open(W+path).read(); assert a.count(old)==1,(name,a.count(old)); b=a.replace(old,new)
    if name=="nats-line-written-before-the-answer":
        for o,n in [("		a.decisions.add(a.line(req, user, decision, said, received, answered))\n","		_ = said\n"),
                    ('	"github.com/sjawhar/envoy/internal/cipher/config"\n','	"github.com/sjawhar/envoy/internal/cipher/config"\n	"github.com/sjawhar/envoy/internal/cipher/signinlog"\n')]:
            assert b.count(o)==1,o; b=b.replace(o,n)
    head="# %s: planted once by hand.\n# package: ./internal/cipher/natscallout/\n"%name+"".join("# must fail: %s\n"%f for f in fails)
    open(OUT+N+"testdata/mutants/"+name+".patch","w").write(head+"".join(difflib.unified_diff(a.splitlines(True),b.splitlines(True),"a/"+path,"b/"+path)))
    print(name)
