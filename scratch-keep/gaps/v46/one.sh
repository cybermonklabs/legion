#!/bin/bash
# one.sh ORDER [ID] : replays one order of events step by step
cd /legion/scratch/tmp/infra9024-r12.Vz7asB/box/packages/envoy/nativeclient; ulimit -v 5000000
ONE="$1" NATIVECLIENT_BROKEN="$2" timeout 60 /legion/scratch/tmp/core62/gaps/v46/part.test -test.run '^TestProbeLongMail$' -test.v 2>&1 | grep zz_long | sed 's/.*zz_longmail_test.go:[0-9]*: //' | cut -c1-420
