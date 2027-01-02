cd $TMPDIR/gocopy
for k in "$@"; do echo "== $k"; case $k in t-*) python3 tools/judge_trees.py head/$k.jsonl base/$k.jsonl 400 > j-$k.txt; grep "^[0-9]" j-$k.txt;; *) python3 tools/judge.py head/$k.jsonl base/$k.jsonl > j-$k.txt; grep -v "^changed\|^stored at\|^shown other" j-$k.txt;; esac; done
