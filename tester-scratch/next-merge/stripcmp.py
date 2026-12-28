"""stripcmp.py <repo> <a> <b>: non-test Go files under packages/envoy that differ between a and b in code, comments set aside."""
import subprocess,sys,re
r,a,b=sys.argv[1:]
g=lambda *x:subprocess.run(['git','-C',r,*x],capture_output=True,text=True,errors='replace')
fs=[f for f in g('diff','--name-only',a,b,'--','packages/envoy').stdout.split('\n') if f.endswith('.go') and not f.endswith('_test.go')]
tok=re.compile(r'`[^`]*`|"(?:\\.|[^"\\\n])*"|\'(?:\\.|[^\'\\\n])*\'|//(?!go:)[^\n]*|/\*.*?\*/',re.S)
def strip(s): 
    s=tok.sub(lambda m:'' if m[0].startswith(('//','/*')) else m[0],s); return re.sub(r'\s+',' ',s)
code=[]
for f in fs:
    x,y=(g('show',f'{c}:{f}').stdout for c in(a,b))
    if strip(x)!=strip(y): code.append(f)
print(len(fs),'non-test Go files differ,',len(code),'in code'); print('\n'.join(code))
