#!/bin/bash
# digest.sh <run>: the lines of a Job run that decide
cd /legion/scratch/tmp/t3/batch; WIDTH=420 put/lines.sh $1 > runs/$1.lines; f=runs/$1.lines
echo "== $1"; grep -nE -A1 "RESULT (the Job|the same Job again): [0-9]+ sessions" $f | sed 's/.*RESULT //' 
grep -E "RESULT the Job: (at most|on average|processor)" $f | sed 's/.*RESULT //'
grep -E "messages belong|first message that waits|listener refused|all agents sign in" $f | sed 's/.*RESULT //'
echo "-- others"; grep -E "(agents that do not move: .*|another session.*|request to the sign-in service) \| (0 nothing|the Job|the same|the new)" $f | sed 's/^ *//'
echo "-- database"; grep -E "the Job: .*(in a transaction|open): [0-9]+$" $f | sed 's/^ *//'
echo "-- answers"; sed -n "/the sign-in service.s answers/,/the most database/p" $f | grep -E "^ +" | grep -v RESULT | sed 's/^ *//'
echo "-- faults"; sed -n "/RESULT faults of the probe/,/_test.go/p" $f | tail -n +2 | grep -v "_test.go" | sed 's/^ *//'
echo "-- end"; grep -nE "^--- |cluster.go:[0-9]+|zz_[a-z_]*.go:[0-9]+: (ses|the move|the second|the new side of|the wrong)|panic|cap 60" $f | cut -c1-260
