#!/usr/bin/env bash
# launch-final.sh <part>: waits for the restaged inputs of aced53b6, then runs that Job.
N=$(cat /legion/scratch/tmp/infra9586-tester-current); H=aced53b6c783dffd516572d49191c9d500d350f6 B=8c236b76ea2301473459f69be6507a125644bbea
until [ -f $N/jobs/aced53b6/READY ]; do sleep 2; done
case $1 in labels) exec bash $N/jobs/launch-labels-b.sh $H $B;; twobuild) exec bash $N/jobs/run-twobuild.sh $H $B;; *) exec bash $N/jobs/run-order.sh $H $1;; esac
