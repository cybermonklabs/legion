#!/usr/bin/env bash
N=$(cat /legion/scratch/tmp/infra9586-tester-current); bash $N/repro/c08.sh; bash $N/repro/c11.sh
