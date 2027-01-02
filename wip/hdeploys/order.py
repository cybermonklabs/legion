"""order.py <deploys head> : the same commit, where the refusal of a deploys token lists its routes by path and method, whichever module serves them."""
import os,re,subprocess,sys,tempfile
head=sys.argv[1]; H='/legion/scratch/tmp/i10462/f/hdeploys'; F='packages/envoy/internal/dispatch/api/server.go'
env=dict(os.environ,GIT_INDEX_FILE=tempfile.mktemp(prefix='hdeploys-order-',dir='/tmp'))
def g(*a,inp=None):
    r=subprocess.run(['git','-C','/legion/scratch/tmp/i10462/clone1',*a],capture_output=True,text=True,input=inp,env=env)
    if r.returncode: sys.exit(f'git {a[:3]}: {r.stderr[:500]}')
    return r.stdout
t=g('show',f'{head}:{F}')
old='''	var listed []string
	for _, route := range routes {
		if route.DeploysScope {
			listed = append(listed, route.Method+" "+route.Pattern)
		}
	}
'''
new='''	named := slices.DeleteFunc(slices.Clone(routes), func(route core.ApiRoute) bool { return !route.DeploysScope })
	slices.SortFunc(named, func(a, b core.ApiRoute) int {
		return cmp.Or(strings.Compare(a.Pattern, b.Pattern), strings.Compare(a.Method, b.Method))
	})
	listed := make([]string, len(named))
	for index, route := range named {
		listed[index] = route.Method + " " + route.Pattern
	}
'''
if t.count(old)!=1: sys.exit(f'{t.count(old)} places')
t=t.replace(old,new)
if '\t"cmp"\n' not in t: t=t.replace('import (\n','import (\n\t"cmp"\n',1); print('imports cmp')
f=subprocess.run(['gofmt','-d'],input=t,capture_output=True,text=True); print('gofmt',f.returncode,(f.stdout+f.stderr)[:400])
g('read-tree',head); g('update-index','--cacheinfo','100644,%s,%s'%(g('hash-object','-w','--stdin',inp=t).strip(),F))
base=g('rev-parse',head+'^').strip(); n=g('commit-tree',g('write-tree').strip(),'-p',base,'-F',H+'/m-policy.txt').strip(); os.remove(env['GIT_INDEX_FILE'])
open(H+'/deploys.head','w').write(n+'\n'); print('new',n); print(g('diff',head,n))
