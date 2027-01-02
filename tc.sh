#!/bin/bash
# tc.sh <package dir>... compile tests of the trial join with all errors, unused imports removed
cd $TMPDIR/join/legion/packages/envoy; export GOFLAGS=-p=3
for p in "$@"; do
  for n in 1 2; do
    out=$(flock $TMPDIR/rec/build.lock timeout 900 go test -tags testhooks -vet=off -gcflags=-e -c -o /dev/null $p 2>&1); rc=$?
    [ $rc = 0 ] && break
    fixed=$(python3 -I $TMPDIR/rec/fiximports.py . <<<"$out"); [ -z "$fixed" ] && break; echo "$fixed"
  done
  echo "== $p exit $rc"; echo "$out" | head -${MAX:-60}
done
gofmt -l internal/dispatch cmd/dispatch
