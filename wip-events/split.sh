#!/bin/bash
# split.sh <tree> <base>: <tree> as four commits on <base>, without a checkout; prints the head and writes WIP and MOUNT
cd /legion/scratch/tmp/i10462/clone1
T=$1; P=$(git rev-parse $2); B=$P
D=packages/envoy/internal/dispatch
X=/legion/scratch/tmp/i10462/f/events/split.index
export GIT_INDEX_FILE=$X
git read-tree $B
step() { # <message file> <path>...
  local m=$1; shift
  git diff --raw --no-abbrev --no-renames $P $T -- "$@" | awk -F'\t' '{split($1,a," "); print (a[5]=="D" ? "0 0000000000000000000000000000000000000000" : a[2]" "a[4])"\t"$2}' | git update-index --index-info
  P=$(git commit-tree $(git write-tree) -p $P -F ../f/events/$m)
}
step msg.stream $D/app/humaconfig $D/accesslog
step msg.registry $D/platform/routing/registry.go $D/platform/routing/registry_test.go
step msg.op . ':(exclude)scripts/e2e'
step msg.check scripts/e2e
[ "$(git rev-parse $P^{tree})" = "$(git rev-parse $T^{tree} 2>/dev/null || echo $T)" ] || { echo "the trees differ"; exit 1; }
echo $P > ../f/events/${H:-WIP}; [ -n "$H" ] || echo $B > ../f/events/MOUNT
git log -5 --shortstat --format='%h %s' $P | grep .; echo $P
