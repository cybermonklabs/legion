#!/usr/bin/env bash
set -euo pipefail
loops=${ALONE_LOOPS:?}
wait_=${ALONE_WAIT:?}
end=${ALONE_END:?}
echo "BUSY began $(date -u +%s.%N)"
pids=()
sleep "$wait_"
for ((i = 0; i < loops; i++)); do
	(while :; do :; done) &
	pids+=("$!")
done
echo "BUSY loops=$loops from $(date -u +%s.%N)"
sleep "$((end - wait_))"
((${#pids[@]} == 0)) || kill "${pids[@]}"
echo "BUSY ended $(date -u +%s.%N)"
