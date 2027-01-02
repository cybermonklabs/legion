import subprocess,sys
new,head=sys.argv[1:3]
G="/legion/repos/github.com/cybermonklabs/legion"; W="/legion/workspaces/cybermonklabs/legion/infra-10507.ref-queues/"
P="packages/envoy/internal/dispatch/store/migration_locks_test.go"
at=lambda c: subprocess.check_output(["git","-C",G,"show",f"{c}:{P}"]).decode()
mine=at(head); i=mine.index('\t\t"20270101050000_refs_forms_owed_rule": {\n'); last='\t\t"20270101050009_drop_asks_grammar_triggers": {\n\t\t\t"asks": {"AccessExclusiveLock"},\n\t\t},\n'
j=mine.index(last)+len(last); block=mine[i:j]; assert block.count('\t\t"202701010500')==10
t=at(new); a='\twantAboveAccessRead := map[string]map[string][]string{\n'; assert t.count(a)==1 and "refs_forms_owed_rule" not in t
open(W+P,"w").write(t.replace(a,a+block))
