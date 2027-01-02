import sys
d=sys.argv[1]
p=d+'/packages/envoy-client/src/host/'
s=open(p+'session-mail-host.test.ts').read()
a='''  describe("a topic of which a follow is open", () => {'''
assert s.count(a)==1, s.count(a)
play=open('/legion/scratch/tmp/reviewer/t/zz-audit.play').read()
open(p+'zz-audit.test.ts','w').write(s.replace(a,play+a))
