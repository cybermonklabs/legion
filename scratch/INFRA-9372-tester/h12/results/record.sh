#!/usr/bin/env bash
# Tester's throwaway: record the five head-check results at the handoff head. DRY=1 adds --dry-run.
set -u
cd "$(dirname "$0")"
H=c6fbda69d2d1b9c48e77da0e13e2e27306f037cf
rec() { # check-id run-file observed-file neg-file
  dispatch result --issue INFRA-9372 --check "dispatch://INFRA-9372/artifact/verification-md#b-$1" --verdict pass --commit "$H" \
    --surface api --run-file "$2" --observed-file "$3" --negative-control-file "$4" ${DRY:+--dry-run} 2>&1 | grep -E 'Result line|^- Check|Recorded|error|refused|CHECK_|problem' | cut -c1-260
}
rec c-guard run-guard.txt obs-guard.txt neg-guard.txt
rec c-senders-skip run-senders.txt obs-senders.txt neg-senders.txt
rec c-message-replay run-replay.txt obs-replay.txt neg-replay.txt
rec c-no-route-closes run-noroute.txt obs-noroute.txt neg-noroute.txt
rec c-edge-frames run-edge.txt obs-edge.txt neg-edge.txt
