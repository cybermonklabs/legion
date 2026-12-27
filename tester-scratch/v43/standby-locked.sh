#!/usr/bin/env bash
N=$(cat /legion/scratch/tmp/infra9586-tester-current); exec 9>/legion/scratch/tmp/infra9586/go.lock; flock 9
echo "== as pushed"; COUNT=2 bash $N/repro/standby.sh head; echo "== with the fix as described"; COUNT=3 bash $N/repro/standby.sh fixed
