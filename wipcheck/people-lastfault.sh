#!/usr/bin/env bash
# people-lastfault.sh NAME...: the named planted faults alone
set -uo pipefail; export GOMAXPROCS=12; bash "$(dirname "$0")/why.sh" "$@" 2>&1 | cut -c1-300 | tail -30; rc=${PIPESTATUS[0]}; echo "LASTFAULT_EXIT $rc"; exit $rc
