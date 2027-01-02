# save.sh : pushes my scripts, tests and drafts to my scratch branch
set -e; H=$TMPDIR/tester10598; R=$H/head; export GIT_INDEX_FILE=$(mktemp -u)
cd $H; for f in job/* *.sh group.up zz_*_test.go findings.md notes-round2.md names.patch labels2.* labels3.* carry/list.md words.md wayback/test.go wayback/run.sh rec/*.txt; do [ -f "$f" ] || continue; n=$f; case $f in *_test.go|wayback/test.go) n=$f.txt;; esac
git -C $R update-index --add --cacheinfo 100644,$(git -C $R hash-object -w $H/$f),tester-10598/$n; done
t=$(git -C $R write-tree); rm -f $GIT_INDEX_FILE; unset GIT_INDEX_FILE
p=$(git -C $R ls-remote https://github.com/cybermonklabs/legion refs/heads/scratch-infra-10598-tester | cut -f1); git -C $R fetch -q https://github.com/cybermonklabs/legion $p
c=$(git -C $R commit-tree $t -p $p -m "INFRA-10598: the tester's job scripts and test sets"); git -C $R push -q https://github.com/cybermonklabs/legion $c:refs/heads/scratch-infra-10598-tester 2>&1 | grep -v '^remote' || true; echo saved $c
