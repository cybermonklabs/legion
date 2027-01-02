# which removable comments stand in lines that talks adds
set -e
cd /legion/scratch/tmp/join; B=e17bcb10a88532d5c18b34716755733866d788c1; M=3ee11ef35cc7d4e45155c9a0627975f742a82163
W=$(mktemp -d -p /legion/scratch/tmp/talks); git diff --diff-filter=d --name-only $B $M -- '*.go' > $W.list
xargs -a $W.list git archive $M | tar -x -C $W
cd $W; git init -q .; git add -A >/dev/null; git -c user.name=x -c user.email=x@x commit -qm a
/legion/scratch/tmp/talks/uncomment $(cat $W.list) > /dev/null 2>&1 || true
for f in $(git diff --name-only); do
  git diff -U0 -- $f | grep '^-' | grep -v '^---' | sed 's/^-//' | sort -u > $W.gone
  git -C /legion/scratch/tmp/join diff -U0 $B $M -- $f | grep '^+' | grep -v '^+++' | sed 's/^+//' | sort -u > $W.added
  comm -12 $W.gone $W.added | grep -v '^\s*$' | sed "s|^|$(basename $f): |"
done
echo done
