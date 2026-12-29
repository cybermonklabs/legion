"""late.py <full head> <directory of the merger's list at it>: the names of that list that no part and no GitHub group holds, as parts L1.. of at most 260 (docker and userns ones into gh5.lst); and each name of a part that the list does not hold."""
import glob,os,sys
W=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); H,O=sys.argv[1:3]; D=f'{W}/lane/{H[:8]}'; rl=lambda f:[x.strip() for x in open(f) if x.strip()]
T=set(rl(O+'/tests.txt')); have={x:os.path.basename(f)[:-4] for f in glob.glob(D+'/parts/*.txt') for x in rl(f)}; gh={x for i in(1,2,3,4) for x in open(f'{D}/gh{i}.lst').read().split()}
extra={x:p for x,p in have.items() if x not in T and x!='//packages/envoy:go_vet_linux'}; print('list',len(T),'in parts',len(have),'on GitHub',len(gh),'| held but not in the list',extra,sorted(gh-T))
m=sorted(T-set(have)-gh); special=set(rl(O+'/requires-docker.txt'))|set(rl(O+'/requires-userns.txt')); g=[x for x in m if x in special]; m=[x for x in m if x not in special]
open(D+'/gh5.lst','w').write(' '.join(g)); print('late',len(m),'| late on GitHub',g)
if m and '--dry' not in sys.argv:
    n=-(-len(m)//260)
    for i in range(n): open(f'{D}/parts/L{i+1}.txt','w').write('\n'.join(m[i::n])+'\n')
    f=open(D+'/order','a'); f.write(''.join(f'L{i+1}\n' for i in range(n))); f.close(); print('added',n)
