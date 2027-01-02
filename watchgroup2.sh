# watchgroup2.sh <main's commit at the start>: ends when main holds the migration of #17696
set -u
last=$1; G=$(git -C "$LEGION_WORKSPACE" rev-parse --path-format=absolute --git-common-dir)
F=packages/envoy/internal/dispatch/store/migrations/20261229080704_pull_request_item_claims.up.sql
while :; do
  M=$(timeout 40 git --git-dir=$G ls-remote origin refs/heads/main 2>/dev/null | cut -f1)
  if [ -n "$M" ] && [ "$M" != "$last" ]; then
    git --git-dir=$G cat-file -e $M 2>/dev/null || timeout 110 git --git-dir=$G fetch -q --no-tags origin main 2>/dev/null
    if git --git-dir=$G cat-file -e $M 2>/dev/null; then
      git --git-dir=$G cat-file -e $M:$F 2>/dev/null && { echo "GROUP $(date -u +%T) main $M holds #17696"; exit 0; }
      echo "$(date -u +%T) main $M: the group is not in"; last=$M
    fi
  fi
  sleep 45
done
