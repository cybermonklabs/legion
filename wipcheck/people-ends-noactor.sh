#!/usr/bin/env bash
# people-ends-noactor.sh: who closes a sign-in whose actor nobody states, and the grant fault again
set -uo pipefail
bash wipcheck/people-ends-why.sh service-end-policy-grant-takes-no-lock 2>&1 | grep -E '^(WHY|PASS|FAIL|UNKNOWN)|ENDS_FAULTS' | cut -c1-400
A=packages/envoy/internal/cipher/api
git apply packages/envoy/internal/cipher/oauth/testdata/mutants/service-end-trade-states-no-actor.patch && echo NOACTOR_APPLIED
python3 - <<'X'
import re
p='packages/envoy/internal/cipher/openanswer/openanswer.go'; s=open(p).read()
a='	r.cancel(serviceends.ErrEnded)\n'; assert s.count(a)==1
s=s.replace(a,a+'	println("NOACTOR closed", origin.Pod, origin.Account)\n')
a='func State(ctx context.Context, origins ...serviceends.Origin) {\n'; assert s.count(a)==1
s=s.replace(a,a+'	for _, o := range origins {\n		println("NOACTOR states", o.Pod, o.Account, string(debug.Stack()))\n	}\n').replace('import (\n','import (\n	"runtime/debug"\n',1)
open(p,'w').write(s)
p='packages/envoy/internal/cipher/api/service_ended_test.go'; s=open(p).read()
a='"the open answer of the ended caller to close", answered); got.err == nil {'
i=s.index('func TestTheOpenAnswerOfATradeAndOfAPaneCallClosesWithItsOrigins'); j=s.index(a,i)
k=s.index('\n',j); s=s[:k]+'\n						t.Log("NOACTOR no error")'+s[k:]
b='if ended {\n					if got := testwait.Receive(t, '; j=s.index(b,i)
s=s[:j]+'t.Log("NOACTOR ended", ended, "waiters", lockWaiters(t, r.Store.Pool, row.table), "answered", len(answered))\n				'+s[j:]
open(p,'w').write(s)
X
go -C packages/envoy test -tags testhooks -count=1 -v -timeout 60s -run 'TestTheOpenAnswerOfATradeAndOfAPaneCallClosesWithItsOrigins/a_persons_sign_in' ./internal/cipher/api 2>&1 | grep -vE 'go: |^\s+/work/(bootstrap|gopath)|net/http|chi|runtime' | cut -c1-260 | head -90
