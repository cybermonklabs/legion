import os,subprocess,sys,tempfile
base=sys.argv[1]; H='/legion/scratch/tmp/i10462/f/hdeploys'; P='packages/envoy/internal/dispatch'
env=dict(os.environ,GIT_INDEX_FILE=tempfile.mktemp(prefix='hdeploys-acts-',dir='/tmp'))
def g(*a,inp=None):
    r=subprocess.run(['git','-C','/legion/scratch/tmp/i10462/clone1',*a],capture_output=True,text=True,input=inp,env=env)
    if r.returncode: sys.exit(f'git {a[:3]}: {r.stderr[:500]}')
    return r.stdout
g('read-tree',base)
def put(path,text): g('update-index','--add','--cacheinfo','100644,%s,%s'%(g('hash-object','-w','--stdin',inp=text).strip(),path))
def sub(path,*pairs):
    t=g('show',base+':'+path)
    for old,new in pairs:
        if t.count(old)!=1: sys.exit(f'{path}: {t.count(old)} of {old[:90]!r}')
        t=t.replace(old,new)
    put(path,t)
mine=lambda f: open(H+'/acts/'+f).read()
put('packages/envoy/dispatchops/priorityacts/priorityacts.go',mine('priorityacts.go'))
put('packages/envoy/dispatchops/priorityacts/BUILD.bazel',mine('BUILD.bazel'))
put(P+'/api/issues/priority_act_operations.go',mine('priority_act_operations.go'))
put(P+'/app/priority_acts.go',mine('priority_acts.go'))
put(P+'/app/priority_acts_test.go',mine('priority_acts_test.go'))
put('packages/envoy/.changes/unreleased/INFRA-10462-priority-acts-on-huma-Changed-20270102-061000.yaml',open(H+'/fragment-acts.yaml').read())
g('update-index','--force-remove',P+'/api/issues/route_api_v2_priorities_{id}_acts+get.go')
v=P+'/api/issues/v2_projects.go'; t=g('show',base+':'+v)
a=t.index('type priorityActsV2Query struct {')
sub(v,(t[a:],''),('\t"github.com/sjawhar/envoy/internal/dispatch/prioritystore"\n\n\t"github.com/sjawhar/envoy/internal/dispatch/texttrees"\n','\t"github.com/sjawhar/envoy/internal/dispatch/prioritystore"\n'),
 ('\ts.patchPriorityFrom(w, r, core.V2Body[patchPriorityInput](r))\n}\n\n' if False else '\ts.patchPriorityFrom(w, r, core.V2Body[patchPriorityInput](r))\n','\ts.patchPriorityFrom(w, r, core.V2Body[patchPriorityInput](r))\n'))
t=g('show',':'+v); put(v,t.rstrip('\n')+'\n')
sub(P+'/api/issues/BUILD.bazel',('        "priorities.go",\n','        "priorities.go",\n        "priority_act_operations.go",\n'),
 ('        "route_api_v2_priorities_{id}_acts+get.go",\n',''),
 ('        "//packages/envoy/commitid",\n','        "//packages/envoy/commitid",\n        "//packages/envoy/dispatchops/priorityacts",\n'))
sub(P+'/app/BUILD.bazel',('        "openapi.go",\n','        "openapi.go",\n        "priority_acts.go",\n'),
 ('        "//packages/envoy/internal/dispatch/api/core/requestkit",\n        "//packages/envoy/internal/dispatch/app/docbuild",\n','        "//packages/envoy/internal/dispatch/api/core/requestkit",\n        "//packages/envoy/internal/dispatch/api/issues",\n        "//packages/envoy/internal/dispatch/app/docbuild",\n'),
 ('        "openapi_test.go",\n','        "openapi_test.go",\n        "priority_acts_test.go",\n'),
 ('        ":app",\n','        ":app",\n        "//packages/envoy/dispatchops/priorityacts",\n'))
sub(P+'/app/humadoc/BUILD.bazel',('    deps = [\n        "//packages/envoy/dispatchwire",\n','    deps = [\n        "//packages/envoy/dispatchops/priorityacts",\n        "//packages/envoy/dispatchwire",\n'))
sub(P+'/app/humadoc/sets.go',('import "github.com/sjawhar/envoy/internal/dispatch/platform/routing"\n','import (\n\t"github.com/sjawhar/envoy/dispatchops/priorityacts"\n\t"github.com/sjawhar/envoy/internal/dispatch/platform/routing"\n)\n'),
 ('func Sets() []*routing.Set { return nil }','func Sets() []*routing.Set { return []*routing.Set{priorityacts.Operations} }'))
sub(P+'/app/modules.go',('\t{Name: core.ModuleV1Legacy, Build: rowsOf(api.V1LegacyBindings)},\n','\t{Name: core.ModuleV1Legacy, Build: rowsOf(api.V1LegacyBindings)},\n\t{Name: "priority-acts", Build: priorityActs, Served: []string{"GET /priorities/{id}/acts"}},\n'))
sub('.dispatch/architecture/dispatch-priorities.md',('  dispatch-lib: build\n','  dispatch-lib: build\n  dispatch-model: build\n'),('paths: [','paths: [packages/envoy/dispatchops/priorityacts, '))
n=g('commit-tree',g('write-tree').strip(),'-p',base,'-F',H+'/m-acts.txt').strip(); os.remove(env['GIT_INDEX_FILE'])
open(H+'/acts.head','w').write(n+'\n'); print(n); print(g('diff','--stat=130',base,n)); print(g('diff',base,n,'--',v))
