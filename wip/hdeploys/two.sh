#!/bin/bash
H=/legion/scratch/tmp/i10462/f/hdeploys; cd /legion/scratch/tmp/i10462/clone1 || exit 1
export GIT_INDEX_FILE=/tmp/hdeploys-two.$$
git read-tree cff1e3b25010e7cccba92b4249969df8e6243d67 && git apply --cached --recount $H/lock.patch || exit 1
A=$(git commit-tree $(git write-tree) -p b1c73734380d19af4e11559ac0f5c4aa9afdf7e2 -F $H/m-shared2.txt) || exit 1
git -C ../hk diff --binary --no-renames --full-index d69d2ef HEAD > /tmp/hdeploys-two.patch; git apply --cached /tmp/hdeploys-two.patch || exit 1
B=$(git commit-tree $(git write-tree) -p $A -F $H/m-policy.txt) || exit 1
echo $A > $H/shared.head; echo $B > $H/deploys.head; echo "A $A B $B"; rm -f /tmp/hdeploys-two.*
git push -q -f https://github.com/cybermonklabs/legion $B:refs/heads/INFRA-10462/deploys-on-huma; echo "push $?"
