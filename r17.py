import re,subprocess
def g(*a): return subprocess.run(['git',*a],capture_output=True,text=True,check=True).stdout
src=open('/legion/scratch/tmp/rec/g5/resolve.py').read()
exec(src[:src.index("D='packages")])
i=src.index('def dep(o,t):'); exec(src[i:src.index("hunks('packages/envoy/checks")])
D='packages/envoy/internal/dispatch/delivery/'; S='packages/envoy/internal/dispatch/store/'
hunks('packages/envoy/checks/subject-order/depguard.yml',[dep,dep])
hunks('packages/dispatch/e2e/two-builds.multiprocess.e2e.ts',[lambda o,t:'  const priorityIssuesPage = hasChunk(dist, "PriorityIssuesPage");\n'])
hunks('packages/envoy/internal/dispatch/api/tests/issues/display_trees_routes_test.go',[lambda o,t:'\t"github.com/sjawhar/envoy/internal/dispatch/checkinreport"\n'])
hunks(D+'head_attribution.go',[lambda o,t:''])
hunks(D+'intake.go',[lambda o,t:'\t\t\tfailed(partAuthority, in.applyGitHubAuthority(ctx, envelope))\n\t\t\treturn failures\n'])
heads=open('/legion/scratch/tmp/rec/t17_heads.go').read()
a=heads.index('// The row\'s triggers also write rows'); b=heads.index("// effect, the event appends and the unpark of the owed link read.\n",a)+len("// effect, the event appends and the unpark of the owed link read.\n")
comment=heads[a:b]
def third(o,t):
    return t.replace('before.source','string(sourceNone)')
def last(o,t):
    k=t.index('\tif applied {\n\t\tif err := storeReadWords'); return t[k:]
hunks(D+'pull_request_heads.go',[lambda o,t:comment,lambda o,t:'',third,last])
sub(D+'pull_request_heads.go',('\tvar before creditBefore\n\tvar err error\n\tif !stored {\n','\tvar err error\n\tif !stored {\n'))
hunks(D+'xid_window_test.go',[lambda o,t:t,lambda o,t:t])
gone=('settings_cache','linear_history_test','reconcile_jobs_final','link_write_beside_head_XX')
import os
def build(o,t):
    names=sorted(set(re.findall(r'"([^"]+)"',o+t)))
    return ''.join(f'        "{n}",\n' for n in names if os.path.exists(D+n))
hunks(D+'BUILD.bazel',[build]*7)
hunks(S+'advisorystore/README.md',[lambda o,t:t])
hunks(S+'storetest/outside_turn.txt',[lambda o,t:''])
def classes(o,t):
    return ''.join(l for l in o.splitlines(True) if '"delivery_' in l)+''.join(l for l in t.splitlines(True) if '"doc_' in l)
hunks(S+'row_security_classes.go',[classes])
