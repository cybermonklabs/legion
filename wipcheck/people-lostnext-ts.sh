#!/usr/bin/env bash
# people-lostnext-ts.sh: types, lint, generated Go and tests of the contracts and the Dispatch client
bad=0; unset AGENT CLAUDECODE; step() { n=$1; shift; "$@" >/tmp/$n.log 2>&1; rc=$?; echo "TS_${n}_EXIT $rc"; grep -aE '^\(fail|^ *[0-9]+ (pass|fail)' /tmp/$n.log | sort | uniq -c | cut -c1-260 | tail -30; [ $rc = 0 ] || { bad=1; tail -25 /tmp/$n.log | cut -c1-300; }; }
step install bun install --frozen-lockfile
for p in contracts envoy-client; do step types_$p bash -c "cd packages/$p && bun run typecheck"; step lint_$p bash -c "cd packages/$p && bun run lint"; done
step generated_go bash -c 'cd packages/contracts && bun run check:go'
step tests_contracts bash -c 'cd packages/contracts && bun run test'
step tests_client bash -c 'cd packages/envoy-client && bun run test'
echo "NEXT_TS_EXIT $bad"; exit $bad
