#!/bin/bash
# usage: tc.sh <clone> [file...]: type-checks the daemon package with its tests, and the bodies of the changed files alone
export CGO_ENABLED=0; c=$1; shift
cd $TMPDIR/impl-10403/$c/packages/daemon/internal/daemon || exit 1
f=("$@"); [ ${#f[@]} = 0 ] && f=($( (git diff --name-only $(git merge-base HEAD origin/main) -- . ; git ls-files -o --exclude-standard .) | xargs -n1 basename | grep '\.go$' | sort -u))
echo "bodies: ${f[*]}"
flock $TMPDIR/impl-10403/build.lock $TMPDIR/impl-10403/tcheck.bin "$PWD" daemon "" "${f[@]}"
