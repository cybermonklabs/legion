#!/usr/bin/env bash
# Each script runs the parts that it knows.
here=$(cd "$(dirname "$0")" && pwd)
"$here/server.sh" "$@"
"$here/followers.sh" "$@"
