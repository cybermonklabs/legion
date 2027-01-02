set -euo pipefail; cd /legion/scratch/tmp/impl; G="git -C w-lossj"; c=$TMPDIR/o6.$$; mkdir $c
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
f=packages/envoy/cmd/cipherd/BUILD.bazel
b=$($G hash-object -w --no-filters $PWD/alone/p13/p6new/$f)
export GIT_INDEX_FILE=$c/ix; $G read-tree ad34777073d9b955cbf5b44545e55d83de096f14; printf '100644 %s\t%s\n' $b $f | $G update-index --index-info; t=$($G write-tree --missing-ok); unset GIT_INDEX_FILE
C=$($G show -s --format=%B 0e2206562f7e | $G commit-tree $t -p refs/keep/alone2-p6new); $G update-ref refs/keep/alone2-p13n $C; echo $C; $G diff --stat refs/keep/alone2-p6new $C; rm -rf $c
