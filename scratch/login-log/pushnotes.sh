#!/usr/bin/env bash
# pushnotes.sh: the notes, scripts and generators of login-log as one commit on branch legion/INFRA-9351.wip-log-notes
cd /legion/scratch/tmp/impl || exit 2
rm -rf login-log/keep && mkdir -p login-log/keep/scratch/login-log && cp login-log/NOTES.md login-log/*.sh login-log/*.py login-log/*.txt login-log/hubend-stub.go login-log/arch.joined login-log/keep/scratch/login-log/ &&
bash commit1.sh login-log-notes refs/keep/login-log-13 login-log/keep $PWD/login-log/msg-wip.txt $(cd login-log/keep && find scratch -type f | sort) >login-log/scratch-notes.out 2>&1 &&
timeout 900 git -C w-lossj -c pack.threads=1 push -qf origin refs/keep/login-log-notes:refs/heads/legion/INFRA-9351.wip-log-notes >>login-log/scratch-notes.out 2>&1 && echo "notes pushed $(git -C w-lossj rev-parse refs/keep/login-log-notes)" || tail -3 login-log/scratch-notes.out
