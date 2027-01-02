# usage: report.py <head> "<what CI shows at this head>" [extra note]
import json,sys
head=sys.argv[1]
how=("The implementer recorded no pass of the six checks at this head: its latest passes stand at b1fcddedd96e, 1eecbb7781de and 33750b9a145f. "
"The architect ruled in comment ecd4f371-bb6f-4065-b28e-a826f41fa3f8 that the tester's runs count instead. This says nothing against the change: "
"I ran all six afresh at e085f9c16bf4, which this head only joins with main, each check with controls that broke it, there or at its first parent, and carried them.")
note=(sys.argv[2].strip()+" "
"None of the six runs the tests of internal/rolestore or packages/claude-envoy: read CI for them. "
"Known limits: comments 86c040da, afac12eb and c382eb05 on INFRA-8535, and lc-v-private's result. "
"Three texts are wrong, for the next change: \"stays taken for other words\" in packages/envoy/ARCHITECTURE.md and the change note INFRA-8535-lost-id hold only for a session or a daemon, and the comment of Send in rolelease/send.go says that Dispatch takes key_taken for stored. "
"Before the first group moves, INFRA-8537's parts of comment 42a37d82 are needed, and Dispatch has to take the end notice as final. lc-v-move and lc-v-production are due after the merge. ")
note+=" ".join(sys.argv[3:])
assert len(note)<=1000,len(note)
r={"head":head,"implementerProof":{"verdict":"rejected","how":how},"failures":[],"failed":0,"note":note.strip()}
print(len(note)); open('/legion/scratch/tmp/t8535b/report.json','w').write(json.dumps(r))
