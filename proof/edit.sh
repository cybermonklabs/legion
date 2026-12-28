#!/usr/bin/env bash
# One changed text: in Dispatch's command, or in a package that nearly all of Dispatch imports.
set -euo pipefail
case $1 in
command) file=packages/envoy/cmd/dispatch/migrate.go ;;
store) file=packages/envoy/internal/dispatch/store/store.go ;;
esac
python3 - "$file" <<'PY'
import re, sys
text = open(sys.argv[1]).read()
new, n = re.subn(r'(fmt\.Errorf\("[^"%]*?)([a-z]) ', r'\1\2, edited, ', text, count=1)
assert n == 1, sys.argv[1]
open(sys.argv[1], "w").write(new)
PY
git diff -U0 | tail -3
