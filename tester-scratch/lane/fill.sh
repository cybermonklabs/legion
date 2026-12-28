#!/usr/bin/env bash
# fill.sh <8 digits of the new run>: gives the new run the places that a504ad61's parts and the race runs leave, 15 in all, until both have ended.
W=$(cat /legion/scratch/tmp/infra9586-tester-current); L=$W/lane
while :; do n=0; for f in $L/a504ad61/logs/*.launch $L/race/*.launch; do [ -e "$f" ] && ! tail -1 "$f" | grep -q '^exit ' && n=$((n+1)); done; echo $((15-n)) > $L/$1/slots; [ $n = 0 ] && exit 0; sleep 8; done
