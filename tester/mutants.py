"""Break the repaired rule in one place at a time; the change's own tests have to fail."""
import os, subprocess, sys, re
R=sys.argv[1]; D=R+'/packages/envoy/internal/dispatch/'; G=D+'statements/kinds.go'; K=D+'statements/kinds.txt'; S=D+'store/type_statements_test.go'
env={**os.environ,'DISPATCH_TEST_DATABASE_URL':os.environ['LEGION_TEST_PG_DSN']}
def sub(p,a,b):
    def f():
        t=open(p).read(); assert t.count(a)==1,(a,t.count(a)); open(p,'w').write(t.replace(a,b))
    return f
st=('./internal/dispatch/statements/','.'); ty=('./internal/dispatch/store/','TestEveryNodeTypeSaysWhatItIs'); gk=('./internal/dispatch/graphstore/','TestEveryDeclaredKindSaysWhatItIs')
row=lambda n: next(l for l in open(K).read().split('\n') if l.startswith('node/'+n+' '))
M={
 'a kind-only name passes as a type':(sub(G,'if kinds.kindOf[nodeType] != "" && !slices.Contains(kinds.types, nodeType) {','if false {'),[st,ty]),
 'a type that is gone is not looked for':(sub(G,'if !slices.Contains(schema, nodeType) {','if false {'),[st,ty]),
 'each pair whose two names stand passes':(sub(G,'if of == node.Kind {','if of != "" && kinds.isKind(node.Kind) {'),[st]),
 'one wrong pair passes: block/step':(sub(G,'if of == node.Kind {','if of == node.Kind || node.Kind == "block" && node.Type == "step" {'),[st]),
 'a type passes as a kind':(sub(G,'if of := kinds.kindOf[kind]; of != "" && of != kind {','if of := kinds.kindOf[kind]; false && of != kind {'),[st]),
 'step/step is refused':(sub(G,'if of == node.Kind {','if of == node.Kind && slices.Contains(kinds.types, node.Type) {'),[st]),
 'each line counts as a type':(sub(G,'if statement.Kind != "" {\n\t\t\t\tkinds.types','if true {\n\t\t\t\tkinds.types'),[st,ty]),
 'a declared pair gets another kind in the file':(lambda: sub(K,row('decision'),row('decision').replace('kind block','kind page'))(),[st,gk]),
 'a type of the schema that no code declares gets another kind in the file':(lambda: sub(K,row('callout'),row('callout').replace('kind block','kind page'))(),[st,gk,ty]),
 'control: nothing is changed':(lambda: None,[st,gk,ty]),
}
for name,(f,tests) in M.items():
    subprocess.run(['git','checkout','-q','--','packages'],cwd=R,check=True); f(); said=[]
    for pkg,t in tests:
        x=subprocess.run(['go','test','-count=1','-run',t,pkg],cwd=R+'/packages/envoy',env=env,capture_output=True,text=True); o=x.stdout+x.stderr
        said.append(pkg.split('/')[-2]+': '+('pass' if x.returncode==0 else 'FAIL '+', '.join(sorted(set(re.findall(r'--- FAIL: (\w+)',o)))) or o[-200:]))
    print(name,'|',' ; '.join(said),flush=True)
subprocess.run(['git','checkout','-q','--','packages'],cwd=R,check=True)
