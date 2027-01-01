#!/usr/bin/env bash
# peoplename-faults.sh PART: the names of the faults that the moment and the name wrote or brought up to date, half of them for part 1 and 2
cd /legion/scratch/tmp/impl/w-accounts && git status --short -- 'packages/envoy/**/mutants/*.patch' | awk '{print $2}' | sed 's,.*/,,; s,\.patch$,,' | sort | awk -v p="$1" 'NR % 2 == p % 2' | tr '\n' ' '
