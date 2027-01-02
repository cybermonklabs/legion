#!/bin/bash
# after.sh <earlier name> <command…>: run the command once the earlier run has staged its bundle or ended
n=$1; shift; for k in $(seq 720); do grep -aqE 'source bundle: staged|fetches its source itself|attempt 1: pod|exit [0-9]+' /legion/scratch/tmp/rq/$n.out 2>/dev/null && break; sleep 10; done; exec "$@"
