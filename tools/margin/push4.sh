#!/usr/bin/env bash
# push.sh: pushes the head in two-tabs/discard.sha to #17019 when main does not conflict, sets the label and the description.
set -uo pipefail
cd /legion/scratch/tmp/edit-size.EMSQLO; unset GIT_INDEX_FILE GIT_NO_LAZY_FETCH; c=$(cat two-tabs/discard.sha); b=legion/INFRA-7364.edit-size; R=cybermonklabs/legion
git -C push-clone.git -c gc.auto=0 fetch --no-tags origin +refs/heads/main:refs/scratch/main 2>&1 | tail -1
m=$(git -C push-clone.git rev-parse refs/scratch/main); echo "main $m"
git -C push-clone.git merge-tree --write-tree --name-only "$c" "$m" || { echo CONFLICT; exit 1; }
git -C push-clone.git ls-remote origin "refs/heads/$b"
[[ $(git -C push-clone.git ls-remote origin "refs/heads/$b" | cut -f1) == 3049876b1407152ecc0d1182d88b7487453bee12 ]] || { echo 'the branch moved'; exit 1; }
git -C push-clone.git merge-base --is-ancestor 3049876b1407152ecc0d1182d88b7487453bee12 "$c" || exit 1
git -C push-clone.git -c pack.threads=1 -c pack.window=0 -c push.negotiate=true push origin "$c:refs/heads/$b" 2>&1 | tail -2
git -C push-clone.git ls-remote origin "refs/heads/$b"; date -u +%H:%M:%SZ
gh pr edit 17019 -R $R --body-file margin/body-discard.md
gh pr edit 17019 -R $R --remove-label full-ci; gh pr edit 17019 -R $R --add-label full-ci
gh pr view 17019 -R $R --json headRefOid,isDraft,mergeable,labels -q '[.headRefOid,.isDraft,.mergeable,([.labels[].name]|join(","))]|@tsv'; date -u +%H:%M:%SZ
