#!/usr/bin/env bash
# usage: ended.sh <log name>   waits until the launcher of a run ends, then reads the run
cd /legion/scratch/tmp/fd-tester7; while ! grep -qaE "^$1 exit " $1.out; do sleep 5; done; grep -aE "^$1 exit " $1.out; bash t/read.sh $1
