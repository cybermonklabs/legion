#!/bin/bash
# mainsince.sh <main commit last merged>: does the newest main conflict with the head, and does it touch what this change touches
G=/legion/repos/github.com/cybermonklabs/legion; H=$(cat /legion/scratch/tmp/rq/head); O=$1
git -C $G fetch -q origin main; N=$(git -C $G rev-parse origin/main); echo "main $N, $(git -C $G rev-list --count $O..$N) new commits"
if R=$(git -C $G merge-tree --write-tree --name-only $N $H); then echo "merges clean"; else echo "$R" | grep -a CONFLICT; fi
echo "== old names added"; git -C $G diff $O $N -- packages scripts tools docs bazel | grep -E '^\+' | grep -nE 'refs_(grammar|one_source|result_forms|store_forms|decisions_forms|one_source_seed|decisions_forms_seed)_owed|block_grammar_owed|refs_forms_owed' | cut -c1-200; echo "(end)"
echo "== my files that main changed"; comm -12 <(git -C $G diff --name-only $O $N | sort) <(git -C $G diff --name-only $O $H | sort)
