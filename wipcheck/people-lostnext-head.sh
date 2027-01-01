#!/usr/bin/env bash
# people-lostnext-head.sh: the follow-up on a new head: vets, own tests, faults, plan and routes, then the stream's row against a slow broker
bad=0; bash wipcheck/people-lostnext-go.sh || bad=1; bash wipcheck/people-lostnext-slow.sh || bad=1; echo "NEXT_HEAD_EXIT $bad"; exit $bad
