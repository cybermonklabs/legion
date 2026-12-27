#!/usr/bin/env bash
N=$(cat /legion/scratch/tmp/infra9586-tester-current); exec 9>/legion/scratch/tmp/infra9586/go.lock; flock 9
COUNT=5 bash $N/repro/standby.sh head
