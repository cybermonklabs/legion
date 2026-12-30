#!/usr/bin/env bash
# people-answer-late.sh PACKAGE...: the packages' tests with each write of an answer that was handed out first held back for 700 ms, which shows a test that reads the store too early
cd packages/envoy || exit 1
python3 -I - <<'X'
p='internal/cipher/projectaccess/kept.go'
s=open(p).read()
a='''		defer c.kept.unstored.Release(1)
'''
assert s.count(a)==1
s=s.replace(a,a+'''		time.Sleep(700 * time.Millisecond)
''')
open(p,'w').write(s)
X
go test -tags testhooks -count=1 -timeout 15m "$@"
echo "ANSWER_LATE_EXIT $?"
