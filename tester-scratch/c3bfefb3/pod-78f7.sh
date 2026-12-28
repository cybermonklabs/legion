#!/usr/bin/env bash
# pod-78f7.sh: my two whole-Dispatch cases, then the three drives of the real programs, at the clone's head.
N=$(cat /legion/scratch/tmp/infra9586-tester-current); echo "##### whole-Dispatch cases"; bash $N/repro/withdrawn-head.sh; echo "##### drives"; bash $N/pod-drives.sh; echo POD DONE
