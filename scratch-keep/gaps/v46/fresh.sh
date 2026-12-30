#!/bin/bash
# fresh.sh SECONDS : waits until the running play has its cases, and shows them
cd /legion/scratch/tmp/core62/gaps/v46; k=0
until [ search.txt -nt one/o.json ] && [ -n "$(sed -n 3p search.txt)" ] || [ $((k=k+1)) -ge $1 ]; do sleep 1; done; sleep 2
[ search.txt -nt one/o.json ] && sed -n '3,/^\[/p' search.txt | cut -c1-330 | head -60
