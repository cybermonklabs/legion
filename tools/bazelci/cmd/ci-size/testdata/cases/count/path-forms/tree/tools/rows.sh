#!/bin/bash
for name in a b c; do
  source "$(dirname "$0")/rows-$name.sh"
done
