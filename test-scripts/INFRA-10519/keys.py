# keys.py <database migrated by the head> <main's function>: the keys of events by the head's stamp and by main's, side by side
import subprocess,sys,json
U="postgres://legion_test@127.0.0.1:5544/"; src,fn=sys.argv[1:3]; H,M=src+"_keys_head",src+"_keys_main"
def q(db,sql,f=None):
    r=subprocess.run(["psql",U+db,"-XAtq","-v","ON_ERROR_STOP=1"]+(["-f",f] if f else ["-c",sql]),capture_output=True,text=True)
    if r.returncode: sys.exit(db+": "+r.stderr[:900])
    return r.stdout.strip()
for d in (H,M): q("postgres","drop database if exists "+d); q("postgres",f"create database {d} template {src}")
q(M,None,fn)
C="11111111-1111-4111-8111-11111111111"
seed=f"""insert into comments(id,issue_key,author,body) select ('{C}'||n)::uuid,'WDG-1','{{"kind":"user","id":"ada@example.com"}}'::jsonb,'words '||n from generate_series(1,2) n;
insert into comment_deliveries(comment_id,target,attempt,delivery,session_id,state) values ('{C}1','session:tst-session-1',1,'aside','tst-session-1','sent'),('{C}1','session:tst-session-2',1,'aside','tst-session-2','sent');
set session_replication_role=replica; update comment_deliveries set target_project_keys='{{OTH}}',target_owner_required=true,target_parties='{{login:bea@example.com}}' where target='session:tst-session-2'; set session_replication_role=origin;"""
cases=[(t,w,p) for t in ('comment.delivery','comment.accepted','comment.withdrawn') for w,p in (('its delivery is stored',{"comment_id":C+"1","attempt":"1","target":"session:tst-session-1"}),('its delivery has keys of its own',{"comment_id":C+"1","attempt":"1","target":"session:tst-session-2"}),('no delivery stored',{"comment_id":C+"2","attempt":"1","target":"session:tst-session-1"}),('the payload names none',{}))]
cases+=[('issue.deployed','on an issue',{"repo":"acme/widgets"}),('issue.closed','on an issue',{}),('comment.created','on an issue',{"id":C+"1","comment_id":C+"1"}),('no.such_type','on an issue',{})]
K="subject_project owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties".split()
out={}
for d in (H,M):
    q(d,seed); out[d]=[]
    for i,(t,w,p) in enumerate(cases):
        out[d].append(json.loads(q(d,f"""insert into events(issue_key,seq,type,actor,payload,notify) values ('WDG-1',{900000+i},'{t}','{{"kind":"agent","id":"tst-session-1"}}','{json.dumps(p)}',false) returning json_build_object({','.join(f"'{k}',{k}" for k in K)})""")))
bad=0
for i,(t,w,p) in enumerate(cases):
    a,b=out[H][i],out[M][i]; s=lambda o:' '.join(f"{k}={json.dumps(o[k])}" for k in K if o[k] is not None); same=a==b; bad+=not same
    print(('same  ' if same else 'DIFFER'),t,'|',w,'\n    head:',s(a),*([] if same else ['\n    main:',s(b)]))
print('differences:',bad)
for d in (H,M): q("postgres","drop database "+d)
