cd "$LEGION_WORKSPACE"; D=$TMPDIR/impl10507; H=$(cat $D/c5); C=$(cat $D/c8); M=$(cat $D/main8); O=$(cat $D/main4)
git log -1 --format='%H%n%P%n%an%n%B' $C
git diff --name-only $M $C | sort > $D/f.ours; git diff --name-only $O $M | sort > $D/f.main; comm -12 $D/f.ours $D/f.main > $D/f.both; echo "both sides: $(wc -l < $D/f.both)"; cat $D/f.both
git diff --name-only $H $C | sort > $D/f.moved; echo "our files that moved without a change of main: $(comm -23 <(comm -12 $D/f.ours $D/f.moved) $D/f.main | wc -l)"
git diff --name-only $O $H | sort > $D/f.old; echo "files of our change, old and new:"; diff $D/f.old $D/f.ours
for f in $(cat $D/f.both); do a=$(git diff $O $H -- $f | grep '^[-+]' | grep -v '^+++\|^---' | md5sum); b=$(git diff $M $C -- $f | grep '^[-+]' | grep -v '^+++\|^---' | md5sum); [ "$a" = "$b" ] && echo "same: $f" || echo "DIFFERS: $f"; done
