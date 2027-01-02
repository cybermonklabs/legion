"""mount_tests.py <tree> <list>: each test that registers package api's server alone mounts the composed one."""
import re,sys,pathlib
root=pathlib.Path(sys.argv[1]); API='"github.com/sjawhar/envoy/internal/dispatch/api"'; APP='"github.com/sjawhar/envoy/internal/dispatch/app"'
KEEP={('tests/requests/server_background_test.go',),('tests/rest/split_readers_test.go',)}
changed=[]
for name in open(sys.argv[2]).read().split():
    p=root/name; t=old=p.read_text()
    if any(name.endswith(k[0]) for k in KEEP) or API not in t: print('kept',name); continue
    if name.endswith('read_only_token.go'):
        t=t.replace('core.Deps{AgentTokens: apitest.SharedAgentTokens(t, "agent-token")}, regi','app.ComposedDepsForTest(app.ModulesForTest(registries), core.Deps{AgentTokens: apitest.SharedAgentTokens(t, "agent-token")}), regi')
        print(re.findall(r'.*RegisterWithForTest.*',t))
    elif name.endswith('route_switch_test.go'):
        t=t.replace('api.RegisterWithForTest(mux, lifetime, deps, registries)','app.MountTableForTest(registries)(mux, lifetime, deps)')
    for short,new in (('push/claim_test.go','appContext'),('routes/push_subscriptions_test.go','appContext'),('routes/auth_series_test.go','githubApp')):
        if name.endswith(short):
            t=re.sub(r'(?m)^(\s*)app, ',r'\1'+new+', ',t); t=re.sub(r'New\(app, ','New('+new+', ',t)
            t=re.sub(r'(options\.App = )app$',r'\1'+new,t,flags=re.M); t=re.sub(r'(App: +)app,',r'\1'+new+',',t)
    code=[l for l in t.split('\n')]
    for i,l in enumerate(code):
        if re.search(r'"[^"]*api\.Register[^"]*"',l) or l.lstrip().startswith('//'): continue
        l=re.sub(r'\bapi\.RegisterForTest\b','app.MountForTest',l); code[i]=re.sub(r'\bapi\.Register\b','app.MountAPI',l)
    t='\n'.join(code)
    if t==old: print('same',name); continue
    body=re.sub(r'(?s)^.*?\nimport \(.*?\n\)\n','',t,count=1)
    bare=re.sub(r'(?m)//.*$','',re.sub(r'"(?:[^"\\\n]|\\.)*"','""',re.sub(r'`[^`]*`','``',body)))
    if not re.search(r'(?<![\w.])api\.',bare): t=t.replace('\t'+API+'\n','',1)
    if '\t'+APP not in t:
        head,rest=t.split('\n)\n',1); lines=head.split('\n'); at=None
        for i,l in enumerate(lines):
            m=re.match(r'\t(?:\w+ )?"(github.com/sjawhar/envoy/internal/dispatch/[^"]*)"',l)
            if m and m[1]<APP.strip('"'): at=i+1
            elif m and at is None: at=i
        if at is None:
            at=max(i for i,l in enumerate(lines) if 'github.com/sjawhar/envoy' in l)+1
        lines.insert(at,'\t'+APP); t='\n'.join(lines)+'\n)\n'+rest
    p.write_text(t); changed.append(name)
open(sys.argv[2]+'.changed','w').write('\n'.join(changed)+'\n'); print(len(changed),'changed')
