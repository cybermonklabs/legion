import subprocess,sys,ast
G='/legion/repos/github.com/cybermonklabs/legion/.git'
rev,base=sys.argv[1],"3a536aa47c"
fs=subprocess.run(['git','-C',G,'diff','--name-only','--diff-filter=d',base,rev],capture_output=True,text=True,check=True).stdout.split('\n')
n=0
for f in fs:
    if f.endswith('BUILD.bazel') or f.endswith('.bzl'):
        n+=1
        s=subprocess.run(['git','-C',G,'show',f'{rev}:{f}'],capture_output=True,text=True,check=True).stdout
        try: t=ast.parse(s)
        except SyntaxError as e: print('SYNTAX',f,e); continue
        for c in ast.walk(t):
            if isinstance(c,ast.Call):
                k=[a.arg for a in c.keywords if a.arg]
                if len(k)!=len(set(k)): print('DUPKW',f,k)
                for a in c.keywords:
                    if isinstance(a.value,ast.List):
                        v=[x.value for x in a.value.elts if isinstance(x,ast.Constant)]
                        if len(v)!=len(set(v)): print('DUPITEM',f,a.arg,[x for x in v if v.count(x)>1])
            if isinstance(c,ast.Call) and isinstance(c.func,ast.Constant): print('CALLCONST',f,c.lineno)
    if f.endswith('.json'):
        import json
        s=subprocess.run(['git','-C',G,'show',f'{rev}:{f}'],capture_output=True,check=True).stdout
        try: json.loads(s,object_pairs_hook=lambda ps:(print('DUPKEY',f,[k for k,_ in ps if [q for q,_ in ps].count(k)>1]) if len({k for k,_ in ps})!=len(ps) else None) or dict(ps))
        except Exception as e:print('JSON',f,e)
    s=None
print(n,'build files read of',len(fs))
m=subprocess.run(['git','-C',G,'grep','-lE','^(<<<<<<<|>>>>>>>|[|]{7}) ',rev,'--',*[f for f in fs if f]],capture_output=True,text=True).stdout
print('markers:',m)
