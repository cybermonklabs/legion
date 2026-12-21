#!/usr/bin/env bash
set -euo pipefail
tag=$1
dir=$2
names=$(grep -l "^//go:build $tag\$" "$dir"/*_test.go | xargs grep -h -o '^func Test[A-Za-z0-9_]*' | sed 's/^func //' | paste -sd '|')
printf '^(%s)$\n' "$names"
