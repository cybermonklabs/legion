#!/bin/bash
# run.sh BINARY PATTERN [ID] : one run under the memory and time limits
cd /legion/scratch/tmp/infra9024-r12.Vz7asB/box/packages/envoy/nativeclient; ulimit -v 5000000
NATIVECLIENT_BROKEN="$3" timeout 60 "$1" -test.run "$2" -test.v -test.timeout 55s
