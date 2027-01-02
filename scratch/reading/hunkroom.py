import subprocess,sys,os,re
# hunk.py <tree> <branch> <path> : reads resolutions of each hunk from stdin separated by lines '%%'; '@o' ours, '@t' theirs, '@ot' both
G='/legion/repos/github.com/cybermonklabs/legion/.git'
tree,b,f=sys.argv[1:4]
s=subprocess.run(['git','-C',G,'show',f'{tree}:{f}'],capture_output=True,check=True).stdout.decode()
H=re.compile(r'^<<<<<<< [^\n]*\n(.*?)^\|\|\|\|\|\|\| [^\n]*\n(.*?)^=======\n(.*?)^>>>>>>> [^\n]*\n',re.S|re.M)
parts=[p.lstrip('\n') if i else p for i,p in enumerate(sys.stdin.read().split('%%'))]
it=iter(parts); n=len(H.findall(s))
assert n==len(parts),(n,len(parts))
def one(m):
    p=next(it); k=p.strip()
    return {'@o':m[1],'@t':m[3],'@ot':m[1]+m[3],'@to':m[3]+m[1]}.get(k,p)
out=f"/legion/scratch/tmp/r8402/roomres/{b.replace('/','_')}/{f}"
os.makedirs(os.path.dirname(out),exist_ok=True); open(out,'w').write(H.sub(one,s))
