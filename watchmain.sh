# watchmain.sh <pushed head>: ends when the head conflicts with main or main holds it; builds each newer clean join to keep the cache warm
set -u
H=$1; R=$TMPDIR/rec; G=$(git -C "$LEGION_WORKSPACE" rev-parse --path-format=absolute --git-common-dir)
last=""; warm=""; pid=""
trap '[ -n "$pid" ] && pkill -P $pid 2>/dev/null; [ -n "$pid" ] && kill $pid 2>/dev/null' EXIT
while :; do
  M=$(timeout 40 git --git-dir=$G ls-remote origin refs/heads/main 2>/dev/null | cut -f1)
  if [ -n "$M" ] && [ "$M" != "$last" ]; then
    git --git-dir=$G cat-file -e $M 2>/dev/null || timeout 110 git --git-dir=$G fetch -q --no-tags origin main 2>/dev/null
    if git --git-dir=$G cat-file -e $M 2>/dev/null; then
      last=$M
      if git --git-dir=$G merge-tree --write-tree --name-only $H $M > $R/wm.txt; then :; else
        echo "CONFLICT $(date -u +%T) head $H main $M"; sed -n '2,/^$/p' $R/wm.txt; exit 0; fi
    fi
  fi
  if [ -n "$last" ] && [ "$last" != "$warm" ] && { [ -z "$pid" ] || ! kill -0 $pid 2>/dev/null; }; then
    warm=$last; T=$(git --git-dir=$G merge-tree --write-tree $H $warm | head -1)
    C=$(git --git-dir=$G -c user.name=x -c user.email=x@x commit-tree $T -p $H -p $warm -m "warm the build cache")
    bash $R/fastbuild.sh $C > $R/warm.txt 2>&1 & pid=$!
    echo "$(date -u +%T) warm $warm"
  fi
  sleep 45
done
