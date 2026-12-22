#!/usr/bin/env bash
# Measure what consumer deletes cost the notification stream's publishers under interest retention
# and under limits retention, on a stream shaped like the hub's (loadtest/interestload says how): on
# a three-server cluster of the module's nats-server that the program runs itself, or, with
# -servers <client URLs> and -monitors <monitoring URLs>, on a running cluster of the server build
# under test. It first prints each server's version and git commit from its /varz, and refuses to
# measure on a server -monitors does not name; the git commit is what identifies the build, since a
# fork's release can keep upstream's version. Run it with agent-infra's legion-remote-test
# (legion/remote-test): --script packages/envoy/scripts/interest-load.sh, with --mem 14Gi and
# --work-disk 40Gi for the defaults. Arguments go to the program: -servers, -monitors, -retentions
# (interest,limits by default), -stored, -consumers, -active, -payload, -rates, -for, -delete-every
# (0 deletes nothing) and -seed.
set -euo pipefail
root=$(git rev-parse --show-toplevel)
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
(cd "$root/packages/envoy" && go build -o "$scratch/interestload" ./loadtest/interestload)
"$scratch/interestload" "$@"
