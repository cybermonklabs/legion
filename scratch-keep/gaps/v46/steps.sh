#!/bin/bash
# steps.sh ORDER : each step of one order with the places on both sides
cd /legion/scratch/tmp/infra9024-r12.Vz7asB/box/packages/envoy/nativeclient; ulimit -v 5000000
STEPS="$1" timeout 60 /legion/scratch/tmp/core62/gaps/v46/${BIN:-judge.test} -test.run '^TestZZSteps$' -test.v 2>&1 | grep zz_steps | sed 's/.*_test.go:[0-9]*: //; s/RequestID:[0-9a-f]*//; s/at:{wall[^}]*} //; s/lost:false after:<nil> reach:0 ofID: //; s/store:m.*known:}//' | cut -c1-330
