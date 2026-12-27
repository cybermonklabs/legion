#!/usr/bin/env bash
N=$(cat /legion/scratch/tmp/infra9586-tester-current); flock /legion/scratch/tmp/infra9586/go.lock bash $N/repro/standby.sh
