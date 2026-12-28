import json,os,sys
D=os.path.dirname(os.path.abspath(__file__))
R=os.environ['REPO']+'/packages/envoy/'
S='natscred/session.go'; C='internal/cipherclient/brokerclient.go'; T='internal/cipherclient/tokenfile.go'
M=[
('wait-for-half-life','./natscred','TestASessionAsksForATokenAtItsSecondRefusalOnceUntilItIsAdmitted|TestARefusedFirstConnection',S,'''	if drop {
		c.drop(refused)
	}''','''	_ = drop'''),
('ask-at-each-refusal','./natscred','TestASessionAsksForATokenAtItsSecondRefusalOnceUntilItIsAdmitted|TestARefusedFirstConnection',S,'''	if r.count < refusalsBeforeDrop || r.dropped {
		return false
	}''',''''''),
('ask-at-each-second-refusal','./natscred','TestASessionAsksForATokenAtItsSecondRefusalOnceUntilItIsAdmitted',S,'r.count < refusalsBeforeDrop || r.dropped','r.count < refusalsBeforeDrop'),
('admission-resets-nothing','./natscred','TestASessionAsksForATokenAtItsSecondRefusalOnceUntilItIsAdmitted',S,'	c.refusals = sessionRefusals{}\n',''),
('first-refusal-untold','./natscred','TestARefusedFirstConnection',S,'	if unanswered {','	if false && unanswered {'),
('try-again-dropped','./natscred','TestARefusedTokenToTryAgain',S,'''	if refused.PathProblem == cipherclient.PathTryAgain {
		return false
	}
''',''),
('failed-ask-at-each-redial','./natscred','TestAnAskThatFailed',S,'if failed != nil && c.now().Before(again) {','if false && c.now().Before(again) {'),
('try-again-cuts-connection','./natscred','TestTheSessionKeeperMovesNo',S,'''		if token.PathProblem == cipherclient.PathTryAgain {
			return nil
		}
''',''),
('admission-untold','./natscred','TestAnAdmissionEnds',S,'	c.admitted()\n',''),
('try-again-at-half-life','./internal/cipherclient','TestATokenToTryAgain|TestTheRenewalLoopAsks',C,'token.PathProblem == PathTryAgain && again.Before(at)','false && again.Before(at)'),
('failed-trade-repeated','./internal/cipherclient','TestATokenToTryAgain|TestTheRenewalLoopAsks',C,'			later.renewsAt = c.now().Add(PathAskEvery)\n',''),
('loop-asks-beside-caller','./internal/cipherclient','TestTheRenewalLoopTakes',C,'if last != nil && last.PathProblem == PathTryAgain {','if false {'),
('paths-always-sent','./internal/cipherclient','TestATradeWithoutThePath|TestTheWireCorpus',C,'	if c.paths != "" {','	if true {'),
('replaces-after-admission','./internal/cipherclient','TestReplacedSessions',C,'c.replaces != "" && !c.admitted.Load()','c.replaces != ""'),
('file-drops-problem','./internal/cipherclient','TestATokenFileHandsOn',T,', PathProblem: file.PathProblem}','}'),
]
names=sys.argv[1:]
for name,pkg,run,f,a,b in M:
    if names and name not in names: continue
    s=open(R+f).read()
    assert s.count(a)==1,(name,s.count(a))
    out=f'{D}/mutants/{name}.go'
    open(out,'w').write(s.replace(a,b))
    json.dump({"Replace":{R+f:out}},open(f'{D}/mutants/{name}.json','w'))
    print(name,pkg,run,sep='\t')
