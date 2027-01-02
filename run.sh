#!/bin/bash
# usage: run.sh <old main> <new main> <head>
d=$(dirname "$0")
echo "== lines of main that still hold four words in a row which this change took out"; python3 -I $d/stale.py "$1" "$2" "$3"
echo "== new lines of main with one word of the table"; python3 -I $d/oneword.py "$1" "$2"
