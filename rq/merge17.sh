set -e
G=/legion/repos/github.com/cybermonklabs/legion; R=/legion/scratch/tmp/rq; cd $R
H=$(cat head); N=$(git -C $G rev-parse refs/rq/main2); F=packages/envoy/cmd/dispatch/twobuild_agreements_test.go
git -C $G merge-tree --write-tree --name-only $H $N > mt3.txt; T=$(head -1 mt3.txt)
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
TR='Omp-Session: 01a2cf7c-c33b-792d-b320-854ad2b3611b
Legion-Role: implementer'
M=$(printf '%s\n\n%s\n' "Merge main into legion/INFRA-10507.ref-queues" "$TR" | git -C $G commit-tree $T -p $H -p $N)
export GIT_INDEX_FILE=$R/m17.index; rm -f $GIT_INDEX_FILE; git -C $G read-tree $M
B=$(git -C $G rev-parse 12fb7096cc0d7fddad7c600c485eb18637c12f98:$F); git -C $G update-index --cacheinfo 100644,$B,$F; T2=$(git -C $G write-tree); unset GIT_INDEX_FILE
C=$(printf '%s\n\n%s\n\n%s\n' "test(dispatch): the two tests of agreements carry the names of the repair on main" "#22406 divides the same test in the same way. With its file byte for byte, the two changes land in either order." "$TR" | git -C $G commit-tree $T2 -p $M)
echo $M > mergehead16; echo $C > mergehead; echo "merge $M, head $C"
git -C $G show --stat --format=%s $C | cat; git -C $G diff --shortstat $N $C
git -C $G diff $(cat main) $N -- packages scripts docs ':!*.json' | grep -E '^\+' | grep -E 'refs_(grammar|one_source|store_forms|result_forms|decisions_forms|forms_owe)|block_grammar_ow|RefsForms|refs-forms' | cut -c1-200 | head
git -C $G log --format='%h %cI %s' $(cat main)..$N -- packages/envoy/internal/dispatch/refs packages/envoy/internal/dispatch/docs packages/envoy/internal/dispatch/store/migrations | cut -c1-140
