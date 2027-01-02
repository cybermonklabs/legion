#!/usr/bin/env bash
# usage: after.sh <log name>...   returns once each named run is on the cluster or ended, or after 40 minutes
D=/legion/scratch/tmp/fd-tester7
for i in $(seq 1 240); do left=0; for n in "$@"; do grep -qaE 'placed the Job|exit [0-9]+$' $D/$n.out 2>/dev/null || left=1; done; [ $left = 0 ] && exit 0; sleep 10; done
