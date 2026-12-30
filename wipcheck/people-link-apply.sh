#!/usr/bin/env bash
# people-link-apply.sh TREE: which stored faults of TREE do not apply to its files as they stand
cd "$1" || exit 1; bad=0; n=0
while IFS= read -r f; do n=$((n+1)); git apply --check -p1 "$f" 2>/tmp/link-apply.$$ || { bad=$((bad+1)); echo "NO: $f"; head -2 /tmp/link-apply.$$; }; done < <(find packages -path '*/testdata/mutants/*.patch' | sort)
rm -f /tmp/link-apply.$$; echo "checked $n, not applying $bad"
