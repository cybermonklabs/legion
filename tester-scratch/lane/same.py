"""same.py <full head> <full earlier head> <directory of its list> <directory to write>: the labels of an earlier head's list whose package has the same BUILD file at the head, with the three tag files."""
import os,subprocess,sys
W=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); H,A,O,D=sys.argv[1:]; C=W+'/trial'; os.makedirs(D,exist_ok=True)
def tree(r):
    o={}
    for l in subprocess.run(['git','-C',C,'ls-tree','-r',r],capture_output=True,text=True,check=True).stdout.split('\n'):
        if l: m,f=l.split('\t',1); o[f]=m.split()[2]
    return o
a,b=tree(A),tree(H); L=[x.strip() for x in open(O+'/tests.txt')]
f=lambda p:next((g for g in((p+'/' if p else '')+'BUILD.bazel',(p+'/' if p else '')+'BUILD') if g in a),None)
same={x for x in L if f(x[2:].split(':')[0]) and a[f(x[2:].split(':')[0])]==b.get(f(x[2:].split(':')[0]))}; rest=[x for x in L if x not in same]
for k in('requires-docker','requires-userns','exclusive'):
    s=[x.strip() for x in open(f'{O}/{k}.txt') if x.strip()]; open(f'{D}/{k}.txt','w').write(''.join(x+'\n' for x in s if x in same)); print(k,len(s),'here',sum(x in same for x in s))
open(D+'/rest.txt','w').write(''.join(x+'\n' for x in rest)); open(D+'/tests.txt','w').write(''.join(x+'\n' for x in L if x in same))
print('same',len(same),'other',len(rest),'in',len({x.split(':')[0] for x in rest}),'packages; macros that differ',[g for g in b if g.endswith('.bzl') and a.get(g)!=b[g]])
