#!/usr/bin/env bash
# Tester's throwaway: run every shard label of the four targets holding named tests at the head, in Jobs.
set -u
H=0e1fb60178f3660672e754a1bd5eda8225705f41
D="$(dirname "$0")"
cd /legion/workspaces/cybermonklabs/legion/infra-9372
A=//packages/envoy/internal/dispatch/api:api_test
L=//packages/envoy/cmd/listener:listener_test
O=//packages/envoy/internal/dispatch/outbox:outbox_test
lab() { local base=$1; shift; for i in "$@"; do if [ "$i" = 1 ]; then echo "$base"; else echo "${base}_shard_$i"; fi; done; }
job() { local n=$1 mem=$2; shift 2; local args=(); for l in "$@"; do args+=(--bazel "$l"); done
  "$LEGION_REMOTE_TEST" --ref $H --owner engineering --project infra --title infra9372-h10-$n --deadline 10800 --mem $mem --out "$D/bz-$n.log" "${args[@]}" > "$D/bz-$n.runner.out" 2>&1
  echo "$n exit=$?" >> "$D/exits.txt"; }
job a01 32Gi $(lab $A 1 2 3 4 5) &
job a02 32Gi $(lab $A 6 7 8 9 10 11) &
job a03 32Gi $(lab $A 12) &
job a04 32Gi $(lab $A 13 14 15 17) &
job a05 32Gi $(lab $A 16) &
job a06 32Gi $(lab $A 18 19 20 21 22 23) &
job a07 32Gi $(lab $A 24 25 26 27 28 29) &
job a08 32Gi $(lab $A 30 31 32 33 34 35) &
job a09 32Gi $(lab $A 36 37 38 39 40 41) &
job a10 32Gi $(lab $A 42 43 44 45 46 47 48) &
job l01 16Gi $(lab $L $(seq 1 12)) &
job l02 16Gi $(lab $L $(seq 13 24)) &
job o01 12Gi $(lab $O 1 2) &
job r01 12Gi //packages/envoy/internal/dispatch/routes:routes_test &
wait
echo ALL_DONE >> "$D/exits.txt"
