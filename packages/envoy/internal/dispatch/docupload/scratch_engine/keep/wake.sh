#!/bin/bash
# wake.sh <log> <commit prefix> <section regex>; ends when the section of that commit begins, or the run ends
until awk -v c="==== start $2" -v s="^== $3" '$0 ~ "^"c{f=1} f && $0 ~ s{x=1; exit} f && /^==== end/{x=1; exit} END{exit !x}' "$1" || ! pgrep -f 'fd/11 --ref' >/dev/null; do sleep 15; done
grep -a '^== \|^==== ' "$1" | tail -3
