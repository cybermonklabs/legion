import subprocess,sys,json,urllib.parse
repo,rev,d=sys.argv[1:4]
want=sys.argv[4:]
names=subprocess.run(['git','-C',repo,'ls-tree','-r','--name-only',rev,'--',d+'/paths'],capture_output=True,text=True,check=True).stdout.split('\n')
idx={urllib.parse.unquote(n[len(d+'/paths/'):-5]):n for n in names if n.endswith('.json')}
for w in want:
    me,p=w.split(' ',1); n=idx.get(p)
    if not n: print('NO  ',w); continue
    o=json.loads(subprocess.run(['git','-C',repo,'show',rev+':'+n],capture_output=True,text=True,check=True).stdout)
    op=o.get(me.lower())
    if not op: print('NO  ',w,'(has',[k for k in o if k in('get','put','post','patch','delete')],')'); continue
    ps=[x.get('name') or x.get('$ref','').rsplit('/',1)[-1] for x in op.get('parameters',[])+o.get('parameters',[])]
    print('YES ',w,'params',ps)
