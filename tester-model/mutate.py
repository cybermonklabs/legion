"""mutate.py <root> <name>: one planted fault in the models runner. Exits 3 where the code it changes is not there exactly once."""
import re,sys,pathlib
root,name=pathlib.Path(sys.argv[1]),sys.argv[2]; D=root/'tools/models/internal/runner'
def sub(f,pat,rep):
    p=D/f; s=p.read_text(); n=len(re.findall(pat,s,re.S))
    if n!=1: print(f'MUTATE {name}: {n} matches in {f} for {pat}'); sys.exit(3)
    p.write_text(re.sub(pat,rep,s,count=1,flags=re.S))
M={
 # each fault is handed the unpatched program
 'fault-unpatched':lambda:sub('fault.go',r'(runDeclaredGoTest\([^\n]*?)declared\.Faults\[f\.Name\]\)',r'\1declared.Binary)'),
 # the call starts the unpatched program whatever it is handed
 'binary-ignored':lambda:sub('go.go',r'argv = append\(argv, binary,','_ = binary\n\targv = append(argv, declared.Binary,'),
 # a fault's own program is never used: each builds its patched tree from source
 'faults-dropped':lambda:sub('fault.go',r'declared != nil && declared\.Faults\[f\.Name\] != ""','declared != nil && false'),
 # a fault's run goes through the case wrapper and overwrites the run's own cases
 'fault-wrapped':lambda:sub('go.go',r'runner != "" && row\.Fault == ""','runner != ""'),
 # a fault's Go events join the run's own
 'fault-events':lambda:sub('go.go',r's\.options\.Report != "" && row\.Fault == ""(\n\tvar events \[\]string\n[^\n]*declared\.expected)',r's.options.Report != ""\1'),
 # an incomplete faults object is not refused
 'faults-unchecked':lambda:sub('go.go',r'if declared\.Faults != nil \{','if false {'),
 # main's part: the Lean program is not passed on
 'exe-dropped':lambda:sub('go.go',r'(func \(s \*session\) runDeclaredGoTest\([^\n]*\{\n(?:[^\n]*\n)??)(\t+env := s\.goEnv\(m, s\.Root, )exe,',r'\1\t_ = exe\n\2"",'),
 # main's part: a linked Lean model takes the declared binary
 'cgo-unguarded':lambda:sub('go.go',r'm\.Lean\.Cgo \|\| ',''),
 # the resolution's part: a Lean model's fault runs its mapped program
 'lean-fault-prebuilt':lambda:sub('fault.go',r'if m\.Kind == "quint" && declared != nil','if declared != nil'),
 # the rejected condition: a mapped fault runs its program unless the Lean model is rebuilt
 'gate-rejected':lambda:sub('fault.go',r'\tif m\.Kind == "quint" && declared != nil && declared\.Faults\[f\.Name\] != "" \{','\tgatePaths, gateErr := manifest.PatchPaths(filepath.Join(s.Root, f.Patch))\n\tif gateErr != nil {\n\t\treturn faultError(row, gateErr.Error())\n\t}\n\tif declared != nil && declared.Faults[f.Name] != "" && !(exe != "" && m.RebuildsLean(s.options.Depth, gatePaths)) {'),
 # a fault's result is not turned into a fault's verdict
 'verdict-spoilt':lambda:sub('fault.go',r'ran\.Verdict = verdict\.Fault\(ran\.Verdict\)','_ = verdict.Fault'),
 # our old rule: only a quint model takes it
 'quint-only':lambda:sub('go.go',r'm\.Lean\.Cgo \|\| ','m.Kind != "quint" || '),
}
if name=='list': print(' '.join(M)); sys.exit()
M[name](); print('MUTATE',name,'applied')
