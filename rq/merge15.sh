set -e
G=/legion/repos/github.com/cybermonklabs/legion; cd /legion/scratch/tmp/rq
M=$(git -C $G rev-parse refs/rq/main); H=$(cat fixhead); T=$(head -1 mt.txt)
F=packages/envoy/internal/dispatch/api/tests/search/expert_press_trace_test.go
git -C $G show $T:$F > m15.go
python3 -I - <<'P'
import re
p='/legion/scratch/tmp/rq/m15.go'; t=open(p).read()
m=re.search(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',t,re.S); main=m[2]
for a,b in (('36 + 4*','35 + 4*'),('35 + 3*','34 + 3*'),('48 + 6*','47 + 6*'),('54 + 6*','53 + 6*'),('37 + 3*','36 + 3*')):
    assert main.count(a)==1,a; main=main.replace(a,b)
t=t[:m.start()]+main+t[m.end():]; assert '<<<<' not in t and '>>>>' not in t; open(p,'w').write(t)
P
test -z "$(gofmt -l m15.go)"
B=$(git -C $G hash-object -w --path $F /legion/scratch/tmp/rq/m15.go)
export GIT_INDEX_FILE=/legion/scratch/tmp/rq/m15.index; rm -f $GIT_INDEX_FILE
git -C $G read-tree $T; git -C $G update-index --cacheinfo 100644,$B,$F; N=$(git -C $G write-tree); unset GIT_INDEX_FILE
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
C=$(printf '%s\n\n%s\n\n%s\n%s\n' "Merge main into legion/INFRA-10507.ref-queues" "main counts one statement more in five writes, and this branch one less in the same five: expert_press_trace_test.go keeps both." "Omp-Session: 01a2cf7c-c33b-792d-b320-854ad2b3611b" "Legion-Role: implementer" | git -C $G commit-tree $N -p $H -p $M)
echo $C > mergehead; echo merge $C
git -C $G show --remerge-diff --stat $C | tail -4
git -C $G diff $M $C --stat | tail -1
git -C $G diff --name-only $M $C | wc -l
