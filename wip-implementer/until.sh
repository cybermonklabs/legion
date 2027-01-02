#!/bin/bash
# usage: until.sh <HH:MM> <name...>: returns once each named run is in one.sum, or at the time
cd "$(dirname "$0")"; e=$1; shift
while [ "$(date -u +%H:%M)" \< "$e" ]; do m=; for n in "$@"; do grep -qE "^\S+ $n exit (0|3|78)" one.sum || m="$m $n"; done; [ -z "$m" ] && break; sleep 10; done
echo "open:$m"; cat one.sum; date -u +%T
