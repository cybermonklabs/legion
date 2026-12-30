# join.sh COMMIT: keeps my part as topics2.patch on 68e798c9, moves my tree onto COMMIT and applies it there.
W=/legion/scratch/tmp/infra9024-r12.Vz7asB; O=/legion/scratch/tmp/core62/topics/r2; cd $W/topics || exit 1
[ "$(git rev-parse --short=8 HEAD)" = 68e798c9 ] || { echo "the tree is not on 68e798c9"; exit 1; }
git diff > $O/topics2.patch && [ -s $O/topics2.patch ] || exit 1
git diff --name-only | tar czf $O/topics2-files.tgz -T - || exit 1
git checkout -q -f --detach $1 && git apply --3way $O/topics2.patch; echo "apply exit $?"; git reset -q
git log -1 --format='on %h %s'; git status --short; grep -n '<<<<<<<\|>>>>>>>' packages/envoy/ARCHITECTURE.md packages/envoy/nativeclient/*.go
git diff > $O/topics2-on-$1.patch; wc -l < $O/topics2-on-$1.patch
