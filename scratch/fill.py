import os,sys
t=os.environ['TMPDIR']; s=open(t+'/pr-body.md').read()
head=sys.argv[1]; final=sys.argv[2]=='final'
proven="""`TestAnEndedRouteAnswersAProgramAsADeletedOne` starts production's program and the tests' program, each on a database of its own. It sends each of eight callers' requests to the four ended routes, and `HEAD` and `OPTIONS` too. Production answers all of them as it answers a deleted route, and the tests' program gives only a marked request the old handler. `e2e/ended-route.e2e.ts` does the same with a real page in Chromium: its `fetch` and its picture get `410`. In [a trial](https://dispatch.theorem.dev/issues/INFRA-10590/comments/6028efca-fe5f-447b-b04d-59dd068a4806) the real `dispatch` command, a plugin, the daemon's client, the broker's reader, `merge-bot-check` and `legion rank-readers` got `410` from both programs."""
notproven="""The trial with the real programs ran before the merge with `main` at `fc89d94b`, and it is no test in the repository. Of the browser tests only one shard ran. Of the daemon's tests that send requests to Dispatch, one ran against an ended route, with the mark: INFRA-10568 marks the others. Nothing has run in the deployed Dispatch yet."""
ver=open(t+('/verification-section.md' if final else '/verification-section.draft.md')).read().strip()
for k,v in {"PROVEN":proven,"NOTPROVEN":notproven}.items():
    pass
s=s.replace("**Proven by:** PROVEN","**Proven by:** "+proven).replace("**Not proven:** NOTPROVEN","**Not proven:** "+notproven)
s=s.replace("\nVERIFICATION\n","\n"+ver+"\n").replace("ROUTES_LABEL","routes_test")
checks=f"Checks: `dispatch results --issue INFRA-10590` at `{head}`." if final else "Checks: written when the last runs at the head have ended."
s=s.replace("CHECKS_LINE",checks)
open(t+'/pr-body-out.md','w').write(s)
import re
print(re.findall(r"\b[A-Z]{6,}(?:_[A-Z]+)*\b",s)[:0]); print([k for k in ("PROVEN","VERIFICATION","ROUTES_LABEL","CHECKS_LINE","TRIAL_URL") if k in s])
