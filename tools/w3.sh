#!/usr/bin/env bash
# w3.sh <folder> <repository> <new head>: put the deletion a349032b and its trial 17add193 onto the new head of #20257.
set -euo pipefail
d=$1 r=$2 c=$3
was=a349032bf22aab6af7a5e8f38d3082d3cdb03cfd old=ed48b3d291cd446442bca16518c937e836cdbf44 trial=17add193f1647ca5e5e285e8cac7ff9538d9c4c5
s=packages/envoy/internal/dispatch
cd "$r"
git merge-tree --write-tree --merge-base=$old "$c" $was > "$d/w3.merge" || true
t=$(head -1 "$d/w3.merge")
rm -rf "$d/w3"; mkdir "$d/w3"
git diff --name-only "$c" "$t" | while read -r f; do mkdir -p "$d/w3/$(dirname "$f")"; git show "$t:$f" > "$d/w3/$f"; done
for f in families.go statements.go rows.go order.go keys_test.go; do git show "$c:$s/store/advisorystore/$f" > "$d/w3/$s/store/advisorystore/$f"; done
git show "$c:$s/store/testdata/lock_form_migrations.txt" > "$d/w3/$s/store/testdata/lock_form_migrations.txt"
python3 -I "$d/tools/resolve3.py" "$d/w3" > /dev/null
python3 -I - "$d/w3/$s/store/testdata/lock_form_migrations.txt" <<'PY'
import sys
p = sys.argv[1]
l = open(p).read().splitlines()
h = [x for x in l if x.startswith("#") or not x.strip()]
open(p, "w").write("\n".join(h + sorted(x for x in l if x not in h)) + "\n")
PY
find "$d/w3/packages" -name '*.go' -exec gofmt -w {} +
python3 -I "$d/tools/commit.py" "$r" "$d/w3" "$c" "$d/w2.message" "$d/w3.commit" | tail -1
w=$(cat "$d/w3.commit")
t=$(git merge-tree --write-tree --merge-base=$was "$w" $trial)
git log -1 --format=%B $trial | git commit-tree "$t" -p "$w" > "$d/t3.commit"
echo "deletion $w"; echo "trial $(cat "$d/t3.commit")"
git diff --stat "$w" "$(cat "$d/t3.commit")"
