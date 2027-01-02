# rebuilds the asks commit on implementer-14's tip $1
set -euo pipefail
G=$(git -C $LEGION_WORKSPACE rev-parse --path-format=absolute --git-common-dir)
N=$1; O=bee4fea652df5f1ee61c5d8f2346785b025d1c2e; A=84d519ed9988a0df0c60b80ddf4ef5709bd51f7f; P=packages/envoy/internal/dispatch
T=$(git --git-dir=$G merge-tree --write-tree --merge-base=$O $N $A | head -1 || true)
S=$(mktemp -d $TMPDIR/rw/asks3.XXXX); mkdir -p $S
F="$P/api/apitest/testserver/release_one_statements.go $P/api/graph/graphkit/definitions.go $P/reviewer/record.go $P/api/apitest/testserver/BUILD.bazel"
for f in $F; do mkdir -p $S/$(dirname $f); git --git-dir=$G show $T:$f > $S/$f; done
perl -0pi -e 's/<<<<<<< [^\n]*\n(.*?)=======\n.*?>>>>>>> [^\n]*\n/$1/sg; s/\t"github.com\/sjawhar\/envoy\/internal\/dispatch\/doctext"\n//' $S/$P/api/apitest/testserver/release_one_statements.go
perl -0pi -e 's/<<<<<<< [^\n]*\n(.*?)=======\n.*?>>>>>>> [^\n]*\n/$1/sg; s/docs\.AskBlockWording\(stored\.Text/docs.AskBlockWording(ctx, s.Deps.Text, stored.Text/' $S/$P/api/graph/graphkit/definitions.go
perl -0pi -e 's/<<<<<<< [^\n]*\n.*?=======\n(.*?)>>>>>>> [^\n]*\n/$1/sg; s/\|\| document\.admit\(\) != nil/|| document.refused != nil/' $S/$P/reviewer/record.go
git --git-dir=$G show $N:$P/api/apitest/testserver/BUILD.bazel > $S/$P/api/apitest/testserver/BUILD.bazel
gofmt -l $S
export GIT_INDEX_FILE=$(mktemp -u $TMPDIR/idx.XXXXXX); trap 'rm -f "$GIT_INDEX_FILE"' EXIT
git --git-dir=$G read-tree $T
for f in $F; do b=$(git --git-dir=$G hash-object -w --no-filters $S/$f); git --git-dir=$G update-index --cacheinfo 100644,$b,$f; done
t=$(git --git-dir=$G write-tree)
export GIT_AUTHOR_NAME="legion-implementer[bot]" GIT_AUTHOR_EMAIL="343353655+legion-implementer[bot]@users.noreply.github.com" GIT_COMMITTER_NAME="legion-implementer[bot]" GIT_COMMITTER_EMAIL="343353655+legion-implementer[bot]@users.noreply.github.com"
git --git-dir=$G log -1 --format=%B $A > $S/msg
c=$(git --git-dir=$G commit-tree $t -p $N -F $S/msg)
echo $c > $TMPDIR/rw/asks3.sha; echo asks $c
# quotes: its delta without the six files that were only old
Q=ade8b12da7f93b811de73a302382ad6f4564d843
export GIT_INDEX_FILE=$(mktemp -u $TMPDIR/idx.XXXXXX)
git --git-dir=$G read-tree $Q
for f in BUILD.bazel doctext.go gocopy_test.go other_writer.go same_document.go; do b=$(git --git-dir=$G rev-parse $A:$P/doctext/$f); git --git-dir=$G update-index --add --cacheinfo 100644,$b,$P/doctext/$f; done
b=$(git --git-dir=$G rev-parse $A:$P/pmdoc/pieces.go); git --git-dir=$G update-index --cacheinfo 100644,$b,$P/pmdoc/pieces.go
t=$(git --git-dir=$G write-tree); rm -f $GIT_INDEX_FILE
q=$(git --git-dir=$G commit-tree $t -p $A -m clean)
echo "quotes without the old files:"; git --git-dir=$G diff --stat $A $q | tail -20
git --git-dir=$G merge-tree --write-tree --merge-base=$A $c $q > $S/q.out || { cat $S/q.out; exit 1; }
git --git-dir=$G log -1 --format=%B $Q > $S/msgq
c2=$(git --git-dir=$G commit-tree $(head -1 $S/q.out) -p $c -F $S/msgq)
echo $c2 > $TMPDIR/rw/quotes3.sha; echo quotes $c2
