#!/bin/bash
# push_scratch.sh: the scratch files that part 2 needs, as one commit on a branch of their own
set -euo pipefail
cd "$LEGION_WORKSPACE"
export GIT_INDEX_FILE=$(mktemp -u "$TMPDIR/idx.XXXX")
add() { git update-index --add --cacheinfo "100644,$(git hash-object -w "$1"),$2"; }
for f in "$TMPDIR"/new/p2/*; do add "$f" "scratch/p2/$(basename "$f")"; done
for f in red-main-5fbfd6df.txt show.sh trylock.py push_scratch.sh commit_push.sh neg_apply.py pg17.py pg17_out.txt runs.sh neg_runs.sh neg_commits.txt neg_main.txt pr.md pr_tail.md msg_round2.txt sum.sh pr_head.md pr_mid.md pr_verif.md neg_main_run.sh run_ids.txt round3_commit.txt neg_rows2.txt again.sh again_targets.txt again_two.txt notes.md cpu.py cmp.py boots.py wider.md pr_final.md why3.py rec_run.txt rec_obs.txt rec_neg.txt check_block.txt; do add "$TMPDIR/new/$f" "scratch/$f"; done
tree=$(git write-tree); rm -f "$GIT_INDEX_FILE"; unset GIT_INDEX_FILE
commit=$(git commit-tree "$tree" -m "scratch: the files of INFRA-10576's second part, not to merge")
git push --force origin "$commit:refs/heads/legion/INFRA-10576-scratch" 2>&1 | tail -2
echo "$commit"
