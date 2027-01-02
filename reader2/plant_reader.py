import subprocess, time
E='internal/roleservice/'
read_old="\t\tanswer.Copies = append(answer.Copies, r.page[c.ID])\n\t}\n"
P=[
 ('as-built-scenes','nothing is planted','./rolescenarios','^TestZZ(ALateReceipt|TheLeasesAreSetBackAndTheFormer|AnHourOf)',None,None,None),
 ('as-built-detail','nothing is planted','./internal/roleservice','^TestZZAReceiptWhileOnlyADetail',None,None,None),
 ('as-built-lost-project','nothing is planted','./internal/roleservice/server','^TestALostProjectEndsWithItsLastToken$',None,None,None),
 ('hundred','a role without a lease goes to nobody for 120 s after a loss, not 30','./rolescenarios','^TestEachRoleStoreIsLostAlone$','rolelease/claim.go',"const lossWait = 30 * time.Second","const lossWait = 120 * time.Second"),
 ('wake','no role without a lease is woken','./rolescenarios','^TestEachRoleStoreIsLostAlone$','rolelease/wake.go',"\tcase running, i < 0:\n","\tcase running, i < 0, f.Lease.None():\n"),
 ('skip','a page after the first one leaves out its first copy','./rolescenarios','^TestARoleMailboxIsReadInOrder$',E+'read.go',read_old,read_old+"\tif ask.After > 0 && len(answer.Copies) > 2 {\n\t\tanswer.Copies = answer.Copies[1:]\n\t}\n"),
 ('refused','a send whose write has an unknown end is answered refused, not unavailable','./internal/roleservice','^TestEveryStoreFaultOfEveryAct$',E+'send.go',"answer = rolelease.SendAnswer{Result: rolelease.SendUnavailable, RetryAfterMs: native.RoleUnavailableRetryMS}","answer = rolelease.SendAnswer{Result: rolelease.SendRefused, Reason: rolelease.SendNotInProject}"),
]
P2=[
 ('as-built-other-stores','nothing is planted','./rolescenarios','^TestZZTheL(og|istOfPrivateProjects)IsLost$',None,None,None),
]
import sys
if sys.argv[1:]==['other']: P=P2
if sys.argv[1:]==['wakes']: P=[('as-built-wakes','nothing is planted','./rolescenarios','^TestZZTheStoppedAgentIsWokenAfterEachLoss$',None,None,None),
 ('latewakes','an agent is woken only in the first half hour of its silence','./rolescenarios','^TestZZTheStoppedAgentIsWokenAfterEachLoss$','rolelease/wake.go',"\tcase running, i < 0:\n","\tcase running, i < 0, f.Now.Sub(f.Presence.Seen) > 30*time.Minute:\n"),
 ('nevergone','a missing presence never counts as gone','./rolescenarios','^TestZZTheStoppedAgentIsWokenAfterEachLoss$/^the_presences','rolelease/held.go',"p.Seen.IsZero() && now.Sub(p.Since) <= sessiontiming.LiveWindow,","p.Seen.IsZero(),"),
 ('awayignored','nobody asks whether the read service is away','./rolescenarios','^TestZZTheStoppedAgentIsWokenAfterEachLoss$/^the_presences','rolelease/held.go',", p.WriterAway && age > sessiontiming.LiveWindow:",":")]
if sys.argv[1:]==['latewake']: P=[('latewake','an agent is woken only in the first half hour of its silence, so never after the log is lost','./rolescenarios','^TestZZTheLogIsLost$','rolelease/wake.go',"\tcase running, i < 0:\n","\tcase running, i < 0, f.Now.Sub(f.Presence.Seen) > 30*time.Minute:\n")]
if sys.argv[1:]==['expiry']: P=[('expiry','the login of a session lasts an hour longer than the token that names the project','./internal/roleservice/server','^TestALostProjectEndsWithItsLastToken$','internal/cipher/natscallout/decide.go',"\tdecision.Expires = expires\n\tdecision, err = outsideTheHold(ctx, deps, decision)\n","\tdecision.Expires = expires.Add(time.Hour)\n\tdecision, err = outsideTheHold(ctx, deps, decision)\n")]
bad=0
for n,what,pkg,run,f,o,w in P:
    if f:
        s=open(f).read()
        if s.count(o)!=1: print('DOES NOT FIT',n,s.count(o)); bad+=1; continue
        open(f,'w').write(s.replace(o,w))
    t=time.time()
    r=subprocess.run(['go','test','-tags','natslive,testhooks','-count=1','-v','-timeout','900s','-run',run,pkg],capture_output=True,text=True)
    if f: subprocess.run(['git','checkout','--',f])
    print(f"RUN {n} exit {r.returncode} in {time.time()-t:.0f}s: {what}")
    if (r.returncode==0)==bool(f): bad+=1
    for l in [l for l in (r.stdout+r.stderr).splitlines() if 'testnats:' not in l and (l.lstrip().startswith(('--- ','FAIL','ok ','#')) or '_test.go:' in l or 'Error:' in l or 'expected' in l or 'actual' in l or 'build failed' in l or 'undefined' in l)][:45]: print('  ',l[:420])
print('NOT AS EXPECTED',bad)
