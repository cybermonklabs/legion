#!/bin/bash
# again.sh <name> <command…>: run the command, and run it again only where the manager refused the Job before it started
n=$1; shift
for k in 1 2 3; do
  "$@"
  grep -aq 'refused the Job: error: error validating' /legion/scratch/tmp/rq/$n.out || exit 0
  echo "submission $k was refused; again"
done
