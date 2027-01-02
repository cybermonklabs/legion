#!/usr/bin/env bash
# seq20.sh: commit 18 pushed for sure, the red commit 20 and the full commit 21 of part 8 step 3 on the join 19, and the notes
cd /legion/scratch/tmp/impl || exit 2
git -C w-lossj -c pack.threads=1 push -q origin refs/keep/login-log-18:refs/heads/legion/INFRA-9351.wip-log-18 2>&1 | tail -2; echo "18: ${PIPESTATUS[0]}"
j=$(git -C w-lossj rev-parse refs/keep/login-log-19)
bash login-log/go8.sh 20 $j p8cred msg-wip.txt files-p8s3-red.txt
bash login-log/go8.sh 21 $j p8c msg-p8s3.txt files-p8s3.txt
bash login-log/pushnotes.sh
