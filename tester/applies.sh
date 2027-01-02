#!/bin/bash
# applies.sh <commit>: does every patch of the groups d1 to d7 apply there?
cd $TMPDIR/t2; export GIT_INDEX_FILE=$PWD/up/idx-applies; git -C clone read-tree $1; n=0
for f in work/up24d?/patches/*.patch; do n=$((n+1)); git -C clone apply --cached --check $PWD/$f 2>/dev/null || echo "DOES NOT APPLY ${f#work/up24}"; done; echo "$n patches looked at"
