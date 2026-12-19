#!/usr/bin/env bash
while read -r name; do
  [ -n "$name" ]
done < "$(dirname "$0")/names.txt"
