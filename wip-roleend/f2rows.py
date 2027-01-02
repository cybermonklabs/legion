R='/legion/scratch/tmp/impl/roleend/'
p=R+'wt/packages/claude-envoy/tests/harness-two-processes.test.ts'
s=open(p).read(); L=open(R+'two-large.ts').read()
k='describe("a start after envoy-agent, which saves its whole new list while another process follows a topic", () => {\n'
def cut(t,x,y):
    i=t.index(x,t.index(k)); return t[i:t.index(y,i)]
fn='  async function startAfterEnvoyAgent('; afterfn='    let askedAt = 0\n'
new=cut(L,fn,afterfn); old=cut(s,fn,afterfn); s=s.replace(old,new)
r1='  test("leaves the topic in both where the other process was asked for it after the start read the saved list", async () => {\n'
r2='  test("leaves the topic in both where it was saved before that, and the listener\'s row does not hold it yet", async () => {\n'
s=s.replace(cut(s,r1,r2),cut(L,r1,r2))
open(p,'w').write(s)
