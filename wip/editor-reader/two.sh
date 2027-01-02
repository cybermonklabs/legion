#!/usr/bin/env bash
# two.sh <checkout> <in.jsonl> <out.jsonl>: the document that the editor reads and the one that Go stores, and nothing else
set -euo pipefail
here=$TMPDIR/er/work; c=$(realpath "$1"); t=$(mktemp); trap 'rm -f -- "$t"' EXIT
bun $here/x/write.ts "$c" headless "$2" "$t"
(cd "$c/packages/envoy/internal/dispatch/pmdoc" && ZZ_IN=$t ZZ_OUT=$(realpath -m "$OLDPWD/$3") $here/pmdoc.test -test.run '^TestZZProbe$' -test.timeout=0 > $here/two.log 2>&1) || { tail -5 $here/two.log; exit 1; }
