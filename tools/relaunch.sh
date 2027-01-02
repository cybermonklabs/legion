#!/usr/bin/env bash
# relaunch.sh <log name> <launch script> <arrival number>: launches, and again after a submission that the manager refused in transit.
cd /legion/scratch/tmp/edit-size.EMSQLO || exit 1
for try in $(seq 1 12); do
	[ -e "$1.log" ] && { echo "STOP: $1.log exists"; exit 1; }
	RT_TURN_ARRIVED_NS=$3 setsid -w nohup bash "$2" >"$1.launcher" 2>&1 </dev/null
	grep -qaE 'refused the Job.*(TLS handshake|i/o timeout|connection re|EOF)' "$1.launcher" || exit 0
	mv "$1.log" "$1.refused-$(date +%s)"; echo "refused in transit, try $try" >>relaunch.log
	sleep 20
done
