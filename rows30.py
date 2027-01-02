import subprocess,re,sys
G,M=sys.argv[1],sys.argv[2]
B='fcb281e9559d46700e44935c8c62b2bf130b4bff'; H='08fbc59b973abee3062f54d3e23bce039e1f3abe'
A='packages/envoy/internal/dispatch/store/advisorystore/'
def show(r,p): return subprocess.run(['git','--git-dir='+G,'show',r+':'+p],check=True,capture_output=True,text=True).stdout
base,ours=show(B,A+'rows.go'),show(H,A+'rows.go')
fam,sta,rows=show(M,A+'families.go'),show(M,A+'statements.go'),show(M,A+'rows.go')
def block(s,name):
    m=re.search(r'(?:^\t//[^\n]*\n)*^\t'+name+r' = Row\{\n.*?^\t\}\n',s,flags=re.S|re.M); assert m,name; return m.group(0)
for n in ('DeliverySessionGroups','DeliveryChangeLog','DeployProgram','RepositoryDefaultBranch','PullRequestLinkRead'):
    b,f=block(base,n),block(fam,n)
    print(n,'same as the base' if b==f else 'CHANGED BY MAIN')
    if b!=f:
        import difflib; print(''.join(difflib.unified_diff(b.splitlines(1),f.splitlines(1),n=0))[:3000])
    fam=fam.replace(f,'' if n=='DeliverySessionGroups' else block(ours,n))
for k in ('deliverySessionGroupsSQL','deliveryChangeLogSQL'):
    sta,n=re.subn(r'^\t'+k+r'\b[^\n]*\n','',sta,flags=re.M); print(k,n); assert n==1
assert rows.count(' &DeliverySessionGroups,')==1; rows=rows.replace(' &DeliverySessionGroups,','')
open(A+'families.go','w').write(fam); open(A+'statements.go','w').write(sta); open(A+'rows.go','w').write(rows)
p='packages/envoy/internal/dispatch/api/usecases/request_key_sight.go'; s=show(M,p)
s,n=re.subn(r'^\t"PUT /settings/delivery":[^\n]*\n','',s,flags=re.M); assert n==1; open(p,'w').write(s)
p='packages/envoy/internal/dispatch/store/retired_indexes_test.go'; s=open(p).read()
new='''var listedRetiredIndexes = append(slices.Concat([]string{retiredGraph, "public.embeddings_window_embedded", "public.embeddings_window_unembedded", "public.delivery_run_jobs_failed"},
	recordIndexes, []string{"public.issues_in_flight"}, narrowIndexes, repeatKeyIndexes),
	"public.embeddings_pending", "public.embeddings_window_unembedded_since", "public.embeddings_window_embedded_since", "public.embeddings_dead_model",
	"public.ci_merged_head_runs_pull_request")
'''
s,n=re.subn(r'<<<<<<< conflict.*?>>>>>>> conflict 1 of 1 ends\n',lambda m:new,s,flags=re.S); assert n==1; open(p,'w').write(s)
