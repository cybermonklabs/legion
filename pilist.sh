#!/usr/bin/env bash
# pilist.sh <head of part C's pull request> <base>: Oh My Pi's closed list and v33's new runs on that head, on GitHub's machines
# the schedules that hold a step run on a build with the control patch, all others on the plugin as it ships
set -euo pipefail
T=/legion/scratch/tmp/tester; W=/legion/workspaces/cybermonklabs/legion/infra-8612; R=/legion/scratch/tmp/infra8612.qSP3vY/review17/controls
H=$(git -C $W rev-parse "$1^{commit}"); B=$(git -C $W rev-parse "$2^{commit}"); s=${H:0:8}; E=HOST_RECORDS_PI_UNCONFIRMED=1; cd $T
export GIT_INDEX_FILE=$T/pilist.index; rm -f $GIT_INDEX_FILE; git -C $W read-tree $H; (cd $W && git apply --cached $R/pi-host-records-proof.patch)
PATCHED=$(git -C $W commit-tree "$(git -C $W write-tree)" -p $H -m "scratch: Oh My Pi's proof steps on $s (INFRA-8612 tester)"$'\n\nLegion-Role: tester\nOmp-Session: 01a2bbc0-4be7-7b53-8a6f-e776d3cfb65d')
unset GIT_INDEX_FILE; rm -f $T/pilist.index; echo "plain $H patched $PATCHED"
cat > later/pilist-plain.txt <<EOF
kills|pi|||$E|handled/kill-at-the-row handled/after-answer handled/retry-in-the-other-mode handled/burst-admission handled/two-routes handled/source-collisions
store|pi|||$E|outage/database-answers-again handled/nats-restore handled/later-attempts handled/over-20000-records
follows|pi|||$E|follows/restart-backlog follows/new-session follows/session-switch follows/role-kept follows/role-message origin/session-dispatch-collision
answers|pi|||$E|handled/answer-waits handled/answer-behind-a-proxy
upgrade|pi|$B||$E|upgrade/legacy-takeover upgrade/cut-command
v33-upgrade|pi|$B||$E|upgrade/other-mode-after-the-upgrade upgrade/killed-at-the-take
v33-words|pi|||$E|handled/corrected-words handled/retry-with-its-own-key handled/side-question-while-away
v33-late|pi|||$E|handled/late-while-dispatch-is-away
EOF
cat > later/pilist-patched.txt <<EOF
kinds|pi|||$E|handled/message-kinds handled/shell-command handled/side-question
stop|pi|||$E|stop/stop-not-known-retry handled/answer-not-taken
outage|pi|||$E|outage/line-stops-nothing outage/records-silent
EOF
bash later/driver.sh $H later/pilist-plain.txt later/pilist-plain.commit; bash later/driver.sh $PATCHED later/pilist-patched.txt later/pilist-patched.commit
[ "${3:-}" = dry ] && exit 0
bash sched.sh list-pi-$s $H "$(cat later/pilist-plain.commit)" later/pilist-plain.txt; bash sched.sh list-pi-steps-$s $PATCHED "$(cat later/pilist-patched.commit)" later/pilist-patched.txt
