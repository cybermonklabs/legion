#!/usr/bin/env bash
# w5.sh <folder> <repository> <new head>: put the deletion a349032b onto the new head of #20257, or onto its merge with main.
set -euo pipefail
d=$1 r=$2 c=$3
was=a349032bf22aab6af7a5e8f38d3082d3cdb03cfd old=ed48b3d291cd446442bca16518c937e836cdbf44
s=packages/envoy/internal/dispatch
cd "$r"
git merge-tree --write-tree --merge-base=$old "$c" $was > "$d/w5.merge" || true
t=$(head -1 "$d/w5.merge")
rm -rf "$d/w5"; mkdir "$d/w5"
git diff --name-only "$c" "$t" | while read -r f; do mkdir -p "$d/w5/$(dirname "$f")"; git show "$t:$f" > "$d/w5/$f"; done
for f in families.go statements.go rows.go order.go keys_test.go; do git show "$c:$s/store/advisorystore/$f" > "$d/w5/$s/store/advisorystore/$f"; done
git show "$c:packages/dispatch/e2e/reset.ts" | grep -v -E '^  "merge_window_(verdicts|post_attempts)",$' > "$d/w5/packages/dispatch/e2e/reset.ts"
git show "$c:$s/store/testdata/lock_form_migrations.txt" > "$d/w5/$s/store/testdata/lock_form_migrations.txt"
python3 -I "$d/tools/resolve5.py" "$d/w5" > /dev/null
python3 -I - "$d/w5/$s/store/testdata/lock_form_migrations.txt" <<'PY'
import sys
p = sys.argv[1]
l = open(p).read().splitlines()
h = [x for x in l if x.startswith("#") or not x.strip()]
open(p, "w").write("\n".join(h + sorted(x for x in l if x not in h)) + "\n")
PY
find "$d/w5/packages" -name '*.go' -exec gofmt -w {} +
! grep -rn -E "^(<<<<<<<|>>>>>>>) " "$d/w5" || { echo "a conflict is left"; exit 1; }
python3 -I "$d/tools/commit.py" "$r" "$d/w5" "$c" "$d/w2.message" "$d/w5.commit" | tail -1
w=$(cat "$d/w5.commit")
echo "deletion $w"
