#!/bin/bash
here=$(dirname "$0")
image=$(python3 -c 'import sys; sys.path.insert(0, sys.argv[1]); from images import canonical; print(canonical(sys.argv[2]))' \
  "$here/../lib" "$1")
echo "$image"
