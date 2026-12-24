#!/bin/sh
set -eu

[ -n "${OWN_WORKTREE_WORKER:-}" ] || exec sleep infinity
name=$OWN_WORKTREE_WORKER
base=/legion/.own-worktree
mkdir -p "$base"
unset GIT_TRACE2_EVENT
snapshot() {
  head=$(/usr/bin/git rev-parse HEAD)
  branch=$(/usr/bin/git symbolic-ref -q HEAD) || branch=detached
  file=$(cat README.md)
  printf '%s\t%s\t%s\t%s\t%s\n' "$POD_UID" "$(pwd -P)" "$head" "$branch" "$file" >"$base/$name.part"
  mv "$base/$name.part" "$base/$name.snapshot"
}

if [ "$name" != writer ]; then
  snapshot
  n=0
  while :; do
    n=$((n + 1))
    printf '%d\n' "$n" >>"$base/$name.ticks"
    sleep 0.2
  done
fi

/usr/bin/git update-ref refs/heads/proof-writer HEAD
/usr/bin/git symbolic-ref HEAD refs/heads/proof-writer
printf '%s\n' 'unpublished fixture change' >README.md
snapshot
n=0
while [ ! -e "$base/stop-front" ] && [ ! -e "$base/start-background" ]; do
  n=$((n + 1))
  printf '%d\n' "$n" >>"$base/foreground.ticks"
  printf '%d\n' "$n" >>foreground-work.txt
  sleep 0.2
done
: >"$base/foreground.stopped"
while [ ! -e "$base/start-background" ]; do sleep 0.1; done
(
  n=0
  while [ ! -e "$base/stop-background" ]; do
    n=$((n + 1))
    printf '%d\n' "$n" >>"$base/background.ticks"
    printf '%d\n' "$n" >>background-work.txt
    sleep 0.2
  done
  : >"$base/background.stopped"
) &
wait "$!"
exec sleep infinity
