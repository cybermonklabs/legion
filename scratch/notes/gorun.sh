#!/usr/bin/env bash
# gorun.sh <sha> <name> '<commands run in packages/envoy>'
exec /opt/legion-remote-test/legion-remote-test.sh --ref "$1" --owner engineering --project infra --class build-nosandbox-spot --cpus 16 --mem 32Gi --work-disk 40Gi --deadline 3600 --out "/legion/scratch/tmp/arch-7430/places.4Apd/$2.log" --title "INFRA-7430 places $2" --sh 'set -uo pipefail
export GOGC=50
cd packages/envoy
env | grep -oE "^[A-Z_]*(DATABASE|NATS|POSTGRES)[A-Z_]*="
go version
'"$3"
