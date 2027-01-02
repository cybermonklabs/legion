# mydiff.sh <paths…>: my change of those files against the base merge
G="git --git-dir=/legion/repos/github.com/cybermonklabs/legion/.git"; M=$(cat $TMPDIR/re/m/m3)
for f in "$@"; do echo "=== $f"; $G show $M:$f 2>/dev/null | diff -U2 - $TMPDIR/re/w/$f | sed 1,2d; done
