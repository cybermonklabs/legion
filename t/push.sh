#!/usr/bin/env bash
# usage: push.sh <base> <suffix> [no-propagate]   pushes a scratch commit, again after a kill, into w/<suffix>
D=/legion/scratch/tmp/fd-tester7; G=/legion/repos/github.com/cybermonklabs/legion/.git
for try in 1 2 3 4 5; do
  c=$(cat $D/w/$2 2>/dev/null)
  if [ ${#c} = 40 ] && [ "$(git -C $G rev-parse "$c^")" = "$1" ] && [ "$(git -C $G ls-remote origin refs/heads/scratch/infra-10507-floor-drops-tester-$2 | cut -f1)" = "$c" ]; then echo "$2 $c"; exit 0; fi
  bash $D/t/scratch.sh "$@" > $D/w/$2 2> $D/w/$2.err; sleep 5
done
echo "$2 was not pushed"; tail -3 $D/w/$2.err; exit 1
