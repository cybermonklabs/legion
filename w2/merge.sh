set -e
G=/legion/repos/github.com/cybermonklabs/legion; D=/legion/scratch/tmp/w2; C=$(cat /legion/scratch/tmp/rq/mergehead); W2=$(cat $D/head); T=$(head -1 $D/mt.txt)
F=packages/envoy/internal/dispatch/store/sqlfunctions_generated.go
git -C $G show $C:$F > $D/gen.go
python3 -I - <<'P'
import re
p='/legion/scratch/tmp/w2/gen.go'; t=open(p).read()
t=t.replace('map[string]struct{}{\n','[]string{\n'); t=re.sub(r'^(\t"[^"]+"):\s+\{\},$',r'\1,',t,flags=re.M)
a='\t"refs_decisions_forms_owe_inserted_comment_block_refs",\n'; assert t.count(a)==1; t=t.replace(a,'')
for n in ('writingSQLFunctions','lockingSQLFunctions'):
    l=re.findall(r'"([^"]+)"',t.split('var '+n)[1].split('\n}\n')[0]); assert l==sorted(l); print(n,len(l))
assert '{}' not in t; open(p,'w').write(t)
P
test -z "$(gofmt -l $D/gen.go)"
B=$(git -C $G hash-object -w --path $F $D/gen.go); export GIT_INDEX_FILE=$D/m.index; rm -f $GIT_INDEX_FILE
git -C $G read-tree $T; git -C $G update-index --cacheinfo 100644,$B,$F; N=$(git -C $G write-tree); unset GIT_INDEX_FILE
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
M=$(printf '%s\n\n%s\n%s\n' "Merge legion/INFRA-10507.ref-queues into scratch/INFRA-10507-w2-refs" "Omp-Session: 01a2cf7c-c33b-792d-b320-854ad2b3611b" "Legion-Role: implementer" | git -C $G commit-tree $N -p $W2 -p $C)
echo $M > $D/merged; echo merged $M; git -C $G diff --shortstat $C $M
git -C $G grep -n 'writingSQLFunctions\|lockingSQLFunctions\|withRuleColumn' $M -- packages/envoy | sed 's/^[^:]*://' | grep -v '_generated' | cut -c1-140
git -C $G show $M:packages/envoy/internal/dispatch/store/row_security_classes.go | grep -c 'refs_forms_owed'
git -C $G diff --name-only $C $M -- packages/envoy/internal/dispatch/store/migrations | wc -l
