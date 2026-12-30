"""snapshot.py : moves the cases into the package's test files (once) and writes v46/box.patch from my tree."""
import re,subprocess
G='/legion/scratch/tmp/core62/gaps/'; T='/legion/scratch/tmp/infra9024-r12.Vz7asB/box'; K=T+'/packages/envoy/nativeclient/'
s=open(G+'v46/record_cases_test.go').read(); body=s[s.index(')\n')+2:].strip('\n')
funcs=re.split(r'\n\n(?=func )',body)
core=[f for f in funcs if 'func TestMailCore_' in f]; box=[f for f in funcs if f not in core]
for name,part in (('inbox_cases_test.go',box),('mailcore_test.go',core)):
    t=open(K+name).read()
    if part and part[0].split('(t *testing.T)')[0] not in t: open(K+name,'w').write(t.rstrip('\n')+'\n\n'+'\n\n'.join(part)+'\n')
subprocess.run(['gofmt','-l','-w',K],check=True)
new='packages/envoy/nativeclient/messages.go'
d=subprocess.run(['git','-C',T,'--no-optional-locks','diff'],capture_output=True,text=True,check=True).stdout
d+=subprocess.run(['git','--no-optional-locks','diff','--no-index','/dev/null',new],cwd=T,capture_output=True,text=True).stdout
open(G+'v46/box.patch','w').write(d); print(len(box),'mailbox cases,',len(core),'join case;',d.count('\n'),'lines')
