#!/usr/bin/env bash
# par.sh SCRIPT OUT < lines "STANDIN RUN PLAN WANT"
script=$1 out=$2; : >"$out"
xargs -P 4 -L 1 bash -c 'STANDIN=$1 ./run.sh "$0" "$2" "$3" "$4" >>"'"$out"'" 2>&1' "$script"
