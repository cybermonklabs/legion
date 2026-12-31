"""mkmk.py: mkrec.py for the join, from gen3's: head, tree, base, archives from the logs' names. Times and counts that a run gives anew become @TOKENS@."""
import re,os,glob,sys
J=os.path.dirname(os.path.abspath(__file__)); G=J+'/../gen3'; x=sys.argv[1]; H,B=open(J+'/head').read().split()[:2]
tree=os.popen(f'git -C {J}/src rev-parse {H}^{{tree}}').read()[:8]
s=open(G+'/mkrec.py').read()
M={'446c':'pos-outbox-race','cc28':'pos-outbox-plain','7aad':'pos-rest','b04a':'pos-cmd','1b21':'roll','47a8':'labels','dcbc':'drive%s-old-listener','924d':'drive%s-new-form','f94e':'drive%s-base-new-form','f6fe':'pos-extra','acc0':'labels','6df3':'ctl-bus','474d':'ctl-cmd','30e0':'ctl-ob1','fc41':'ctl-ob2','ba12':'ctl-late','b107':'s4','fba5':'ctl-his1','58c2':'ctl-his2'}
miss=[]
def run(m):
    n=M[m[2]]; f=J+'/logs/'+(n%x if '%s' in n else n+x)
    for e in ('.log','.launch'):
        if os.path.exists(f+e):
            t=re.findall(r'\d{8}T\d{6}Z-[0-9a-f]{12}-[0-9a-f]+',open(f+e,errors='replace').read())
            if t: return t[-1]
    miss.append(n); return '@RUN-'+n+'@'
s=re.sub(r'(\d{8}T\d{6}Z-[0-9a-f]{12}-)([0-9a-f]{4})',run,s)
s=s.replace('eaad6933cf6e0f559ad1ea8d6157136c74d6f2e4',H).replace('35dea827',tree).replace('dade9a53',B[:8]).replace('cases-18690-eaad6933-md','cases-18690-'+H[:8]+'-md').replace('eaad6933',H[:8])
open(J+'/mkrec-draft.py','w').write(s); print('tree',tree,'base',B[:8],'runs not there yet',sorted(set(miss)))
