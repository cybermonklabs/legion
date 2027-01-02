# watchland.sh <pushed head> <main's commit at the start>: ends at a conflict with main, or when main holds our change
set -u
H=$1; last=$2; R=$TMPDIR/rec; G=$(git -C "$LEGION_WORKSPACE" rev-parse --path-format=absolute --git-common-dir)
while :; do
  M=$(timeout 40 git --git-dir=$G ls-remote origin refs/heads/main 2>/dev/null | cut -f1)
  if [ -n "$M" ] && [ "$M" != "$last" ]; then
    git --git-dir=$G cat-file -e $M 2>/dev/null || timeout 110 git --git-dir=$G fetch -q --no-tags origin main 2>/dev/null
    if git --git-dir=$G cat-file -e $M 2>/dev/null; then
      L=$(git --git-dir=$G log --format='%H %cI %s' $last..$M | grep -F '(#21562)')
      [ -n "$L" ] && { echo "LANDED $(date -u +%T) main $M: $L"; exit 0; }
      git --git-dir=$G merge-tree --write-tree --name-only $H $M > $R/wm.txt || { echo "CONFLICT $(date -u +%T) head $H main $M"; sed -n '2,/^$/p' $R/wm.txt; exit 0; }
      echo "$(date -u +%T) clean against $M"; last=$M
    fi
  fi
  sleep 45
done
