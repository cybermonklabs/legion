#!/usr/bin/env bash
# people-lossmode3.sh TOKENS FAULT: the mode loss as it is, and then against a broker with the fault in it.
here=$(cd "$(dirname "$0")" && pwd)
bash "$here/people-lossmode2.sh" "$1"; a=$?
bash "$here/people-lossmode2.sh" "$1" "$2"; b=$?
echo "as it is $a, under $2 $b"; [ $a = 0 ] && [ $b = 1 ]
