# searchbase.sh: today's world and judge of the topics on the library of 68e798c9.
R=/legion/scratch/tmp/infra9024-r12.Vz7asB/topics/packages/envoy; T=/legion/scratch/tmp/core62/topics; O=$T/r2; rm -f $O/sb.test
python3 - "$R" "$T" <<'P'
import json,os,sys
R,T=sys.argv[1:]; N=R+'/nativeclient/'; O=T+'/r2/'; rep={}
for n in os.listdir(T+'/v45base'):
    if n.endswith('.go') and n not in ('follows_test.go','mailcore_loop_test.go'): rep[N+n]=T+'/v45base/'+n
for n in os.listdir(N):
    if n.endswith('.go') and not os.path.exists(T+'/v45base/'+n): rep[N+n]=''
s=open(N+'follows_test.go').read(); a='func (w ownWish) explains(present bool) bool { return present && w.follows || !present && w.ends }\n'; assert s.count(a)==1
open(O+'zz_sb_test.go','w').write(s.replace(a,'')); rep[N+'follows_test.go']=O+'zz_sb_test.go'; rep[N+'zz_heard_test.go']=O+'heard_test.go'; rep[N+'zz_trace_test.go']=O+'sbtrace_test.go'
json.dump({'Replace':rep},open(O+'sb.json','w'))
P
cd $R; ( flock 8; GOWORK=off GOFLAGS=-p=2 GOMEMLIMIT=2GiB go test -c -vet=off -overlay $O/sb.json -o $O/sb.test ./nativeclient 8>&- 2>&1 | head -30 ) 8>/legion/scratch/tmp/infra9024-compile6.lock
cd nativeclient; $O/sb.test -test.run 'TestFollows_(EveryOrder|RandomOrders)' -slow-follow-orders 40000 -test.timeout 15m -test.v > $O/sb.log 2>&1; grep -E '^\s*--- FAIL|_test.go:[0-9]+: [^0-9]|^(PASS|FAIL|panic)' $O/sb.log | cut -c1-330
$O/sb.test -test.run 'TestMailCore_EN4_ASignInThatIsStoredAfterTheEnd' -test.v 2>&1 | tee $O/n4-base.log | grep -E '^\s*--- |_test.go:' | cut -c1-240
