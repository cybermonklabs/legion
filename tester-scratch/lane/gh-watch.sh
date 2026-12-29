#!/usr/bin/env bash
# gh-watch.sh <8 digits>: ends when one of the head's runs on GitHub (gh.runs) has ended and was not told yet (gh.seen); looks every 90 s.
W=$(cat /legion/scratch/tmp/infra9586-tester-current); E=$W/lane/$1; touch $E/gh.seen; cd "$LEGION_WORKSPACE"
for _ in $(seq 1 60); do n=; open=0; while read -r l; do i=$(grep -oE '[0-9]{9,}' <<< "$l"); grep -q "^$i" $E/gh.seen && continue; s=$(timeout 10 legion gh api repos/cybermonklabs/legion/actions/runs/$i --jq '"\(.status) \(.conclusion)"' 2>/dev/null); case "$s" in completed*) echo "$i $s" >> $E/gh.seen; n="$n$l: $s; ";; *) open=$((open+1));; esac; done < $E/gh.runs; [ -n "$n" ] && { date -u +%T; echo "$n"; echo "open $open"; exit; }; [ $open = 0 ] && exit; sleep 90; done
