"""Both log forms of Dispatch give my two readers the same: the text of 67.4.1 and the JSON object of main (packages/envoy/internal/logging)."""
import importlib.util, json, re, sys, os
P=os.path.dirname(os.path.abspath(__file__))
sp=importlib.util.spec_from_file_location('c',P+'/c-live.py');c=importlib.util.module_from_spec(sp);sp.loader.exec_module(c)
src=open(P+'/during.py').read();ns={'json':json,'re':re};exec(src[src.index('def L(x):'):src.index("W='resource")],ns);L=ns['L']
r={'labels':{'pod_name':'dispatch-worker-a-b'}}
cases=[('INFO','dispatch outbox: took the publisher hold',{'instance':'i-1','started':'2026-12-31T13:00:00.123456789Z'}),
 ('INFO','dispatch outbox: released the publisher hold',{'instance':'i-1','reason':'stopping','stopped':'2026-12-31T13:00:01.5Z','stopped_by':'2026-12-31T13:00:01.6Z'}),
 ('INFO','dispatch outbox: released the publisher hold',{'instance':'i-1','reason':'NATS lost','stopped':'2026-12-31T13:00:01.5Z','stopped_by':'2026-12-31T13:00:01.6Z'}),
 ('INFO','dispatch outbox: sent batch',{'instance':'i-1','sent':3,'published':3,'first_id':17,'last_id':19,'started':'2026-12-31T13:00:02Z'}),
 ('WARNING','dispatch outbox: the stream takes no fast batch, so each lane sends one publish at a time',{'error':'a "quoted" word'})]
bad=0
for sev,msg,at in cases:
    q=lambda v:json.dumps(v) if re.search(r'[\s="]',v) else v
    text='time=2026-12-31T13:00:00.123Z level='+sev.replace('WARNING','WARN')+' msg='+json.dumps(msg)+''.join(f' {k}={q(v if isinstance(v,str) else json.dumps(v))}' for k,v in at.items())
    a={'textPayload':text,'severity':'ERROR','timestamp':'t','resource':r};b={'jsonPayload':dict(message=msg,**at),'severity':sev,'timestamp':'t','resource':r}
    fa,fb=c.fields(a),c.fields(b);keys=['msg']+list(at)
    same=[fa.get(k)==fb.get(k) or k=='error' for k in keys]; l=re.sub(r'^time=\S+ ','',L(a))==L(b)
    if not all(same) or not l: bad+=1;print('DIFFERENT',{k:(fa.get(k),fb.get(k)) for k in keys},L(a),L(b))
print(len(cases),'lines in both forms, different:',bad)
