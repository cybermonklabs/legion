import os,sys
head,tick,fault=sys.argv[1:4]
p=os.environ["TMPDIR"]+"/og/slow-body.md"; s=open(p).read()
def sub(o,n):
    global s
    assert s.count(o)==1,(o[:70],s.count(o)); s=s.replace(o,n)
i=s.index(" The head adds only a merge of `main`"); j=s.index("\n",i)
s=s[:i]+" The commits after that one merge `main` and repair tests; "+tick+s[j:]
sub("It waits until the outbox has tried each row, five times. Every case stays.","It waits until the outbox has tried each row, five times, and applies a tick of the controller itself before it looks. Every case stays. #22383 has since split this test on `main` into `TestAWaitWhoseTimeComesReachesAStoppedWorkerOnceItIsRetried`, `TestAWaitWhoseBlockerFinishesReachesAStoppedWorkerOnceItIsRetried`, `TestAWaitWhoseTimeComesReachesAWorkerStoppedAroundItsWordOnceItIsRetried` and `TestAWaitWhoseBlockerFinishesReachesAWorkerStoppedAroundItsWordOnceItIsRetried`. All four go through the helpers that this change makes faster.\n  - `TestARoleWritesEveryKindWithItsOwnToken` takes a 304 as the answer to a read, and to nothing else.")
sub("fail the same cases in the old and the new test.\n","fail the same cases in the old and the new test."+fault+"\n  - With `main` merged (`a863df28498b`), the four tests of #22383 and the three of the custom roles pass in 6 to 11 s each: run `20270102T065803Z-a863df28498b-8ef3`.\n")
i=s.index("  - Dispatch answers a caller with a token and the current tag with a 304"); j=s.index("\n",i)
s=s[:i]+"  - A real Dispatch answers the daemon's client with a 304, and the launch goes through: `//scripts:dispatch_broker_role_test`, run `20270102T070116Z-4e4583eed2bd-c47a`. At `ee29c610563d`, which still wanted a 2xx for each read, the same test failed on exactly those four requests ([job](https://github.com/cybermonklabs/legion/actions/runs/53261714979/job/164942035994))."+s[j:]
sub("  - No run read a 304 between this daemon and a real Dispatch.\n","")
i=s.index("**Checks:**"); s=s[:i]+f"**Checks:** `dispatch results --issue INFRA-10514`, head `{head}`.\n"
open(os.environ["TMPDIR"]+"/og/slow-body-final.md","w").write(s)
