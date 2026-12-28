#!/usr/bin/env bash
# launch-head.sh <full head sha> <part>: waits for that head's staged inputs, then runs that Job.
N=$(cat /legion/scratch/tmp/infra9586-tester-current); H=$1 B=${BASE_SHA:-8c236b76ea2301473459f69be6507a125644bbea}; S=${H:0:8}
for _ in $(seq 1 200); do [ -f $N/jobs/$S/READY ] && break; sleep 2; done; [ -f $N/jobs/$S/READY ] || { echo "never staged"; exit 1; }
case $2 in labels) exec bash $N/jobs/launch-labels-d.sh $H $B;; twobuild) exec bash $N/jobs/run-twobuild.sh $H $B;; *) exec bash $N/jobs/run-order45.sh $H $2;; esac
