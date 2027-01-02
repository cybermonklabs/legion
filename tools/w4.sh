#!/usr/bin/env bash
# w4.sh <folder> <repository> <new head>: put the deletion a349032b onto the new head of #20257, or onto its merge with main.
set -euo pipefail
d=$1 r=$2 c=$3
was=a349032bf22aab6af7a5e8f38d3082d3cdb03cfd old=ed48b3d291cd446442bca16518c937e836cdbf44
s=packages/envoy/internal/dispatch
cd "$r"
git merge-tree --write-tree --merge-base=$old "$c" $was > "$d/w4.merge" || true
t=$(head -1 "$d/w4.merge")
rm -rf "$d/w4"; mkdir "$d/w4"
git diff --name-only "$c" "$t" | while read -r f; do mkdir -p "$d/w4/$(dirname "$f")"; git show "$t:$f" > "$d/w4/$f"; done
for f in families.go statements.go rows.go order.go keys_test.go; do git show "$c:$s/store/advisorystore/$f" > "$d/w4/$s/store/advisorystore/$f"; done
git show "$c:$s/store/testdata/lock_form_migrations.txt" > "$d/w4/$s/store/testdata/lock_form_migrations.txt"
python3 -I "$d/tools/resolve3.py" "$d/w4" > /dev/null
python3 -I - "$d/w4/$s/store/testdata/lock_form_migrations.txt" <<'PY'
import sys
p = sys.argv[1]
l = open(p).read().splitlines()
h = [x for x in l if x.startswith("#") or not x.strip()]
open(p, "w").write("\n".join(h + sorted(x for x in l if x not in h)) + "\n")
PY
find "$d/w4/packages" -name '*.go' -exec gofmt -w {} +
python3 -I "$d/tools/commit.py" "$r" "$d/w4" "$c" "$d/w2.message" "$d/w4.commit" | tail -1
w=$(cat "$d/w4.commit")
echo "deletion $w"
