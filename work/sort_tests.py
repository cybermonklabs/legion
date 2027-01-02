import re,collections,subprocess,glob
L='/legion/scratch/tmp/i8593/legion/packages/envoy/cmd/listener/'
# surviving production names
names=set()
for f in glob.glob(L+'*.go'):
    if f.endswith('_test.go'): continue
    t=open(f).read()
    names|=set(re.findall(r'^func (\w+)[\[(]',t,re.M))
common={'main','writeJSON','writeJSONError','writeOutage','storeRequestWait','storeRequestWaitOr','listenerInstance','closedWithin','listenerBuildDuration','open','close','clk','run','wait','take','Write','WriteHeader','Unwrap','refused','list','store','listenerDeps','listenerParts','err','count','report','Error','log','admit','fold','serving','follow','verify','release','describe','account','configured','origins','bind','retry','stop','record','options','missingBuckets','Close','Read','Next','observe','admitted','warn','origin','enabled','newStartingGate','openV1Routes','registerV1Routes','newHTTPServer','exitListener','listenerRedialOptions','hookListenerKVWatchers','rewatchListenerKVWatchers','kvCache','listenerCache','brokerCaller','withBrokerCaller','verifiedPrincipal','withVerifiedPrincipal','listenerAPIAuth','v1API','apiAuth','newBrokerTokens','brokerTokens','newSpentProofs','stopListener','shutdownListener','watchErr','classify','forgetPassed','logFailure','waitOut','ahead','route','refuse','nativeWriter','callerText','requestPath'}
surv=names-common
src={}
def text(f,t):
    if f not in src: src[f]=open(L+f).read()
    m=re.search(r'^func '+re.escape(t)+r'\(.*?^}\n',src[f],re.S|re.M)
    return m.group(0) if m else ''
out=[]
for l in open('tests.txt'):
    m=re.match(r'lost (\S+) (\S+): (.*)',l)
    if not m: continue
    f,t,why=m.groups()
    b=text(f,t)
    used=sorted({w for w in re.findall(r'\b\w+\b',b) if w in surv})
    if used: out.append((f,t,used,sorted(set(re.findall(r'type error: (.*?) ##',why)))))
print(len(out))
for f,t,u,w in out: print(f,t,'USES',','.join(u)[:110],'|MISS',' ; '.join(w)[:230])
