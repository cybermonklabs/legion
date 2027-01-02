import re,sys
B='packages/daemon/internal/daemon/'
def hunks(s):
    return re.compile(r'<<<<<<< [^\n]*\n(.*?)\|\|\|\|\|\|\| [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',re.S)
def v2(s): return s.replace('/api/v1/','/api/v2/')
import os
os.chdir(sys.argv[1])
files=[l.strip() for l in os.popen("grep -rl '^<<<<<<< ' "+B)]
for f in files:
    s=open(f).read(); n=os.path.basename(f); i=[0]
    def r(m):
        ours,base,theirs=m.groups(); i[0]+=1
        if n=='check_states_live_github_test.go':
            return ours.replace('!statesPullCIRead.MatchString(path)','!statesPullCIRead.MatchString(path) &&\n\t\t!statesCIResultsState.MatchString(path)')
        if n=='dispatch_broker_controller_live_test.go': return theirs
        if n=='composed_workflows_live_test.go': return ours
        if n=='composed_workflows_outside_live_test.go':
            return ours.replace('''MethodPut, "/api/v1/projects/"+rig.cfg.Project+"/gated-steps",
		map[string]any{"steps": []string{"spec"}}''','''MethodPatch, "/api/v2/projects/"+rig.cfg.Project,
		map[string]any{"gated_steps": []string{"spec"}}''')
        if n=='outbox_scratch_dispatch_test.go':
            return ours.replace('var comments []struct {','var comments wholeList[struct {')
        if n=='step_records_rig_test.go':
            return v2(ours).replace('map[string]string{"project"','map[string]any{"force": true, "project"')
        return v2(ours)
    s=hunks(s).sub(r,s)
    assert '<<<<<<< ' not in s or n in('tools_test.go',),f
    open(f,'w').write(s); print(n,i[0])
