#!/usr/bin/env bash
# usage: of.sh <name> <commit>   says whether the run record of <name> is of <commit>
D=/legion/scratch/tmp/fd-tester7
if grep -qa "$2" "$D/$1.out" && grep -qa 'run-record' "$D/$1.out"; then echo "$1 is a run of ${2:0:10}"; else echo "$1 is NOT shown to be a run of ${2:0:10}"; exit 1; fi
