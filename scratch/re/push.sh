# push.sh <commit> <branch>: force-pushes a scratch commit, again until it is there
case "$2" in legion/*) echo "not a scratch branch"; exit 1;; esac
G="git --git-dir=/legion/repos/github.com/cybermonklabs/legion/.git -c core.deltaBaseCacheLimit=4m -c pack.threads=1 -c pack.window=0 -c pack.useSparse=true -c core.commitGraph=true"
for i in $(seq 1 60); do
  if $G push -q --force origin "$1:refs/heads/$2" > "$TMPDIR/re/push.$$.log" 2>&1; then echo "pushed $1 at try $i"; rm "$TMPDIR/re/push.$$.log"; exit 0; fi
  sleep 7
done
cat "$TMPDIR/re/push.$$.log"; exit 1
