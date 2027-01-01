#!/usr/bin/env bash
# people-final813n-bazel.sh BASE: after the join with main at 39323f8d: Gazelle, the guides, the changelog and every Bazel part of the packages that the join reaches, the migrations against BASE, and the time of each part of the broker
set -uo pipefail; bad=0; E=//packages/envoy; c=$E/internal/cipher
. .github/scripts/ci-tools.sh; tools=$(mktemp -d); ci_tools_fetch bazel "$tools/bazel" || exit 4; chmod +x "$tools/bazel"; export PATH="$tools:$PATH"
JOBS=2 bash wipcheck/people-inboxes-bazel.sh --gazelle //:gazelle_test //:changelog_fragments_test //scripts:bun_test_semantic_line_breaks_guides //docs/site:all $E/scripts:all $E/internal/login/... $c/{api,closer,config,dispatchread,ends,enroll,hold,logindb,natscallout,oauth,oauthstore,oauthwire,policy,projectaccess,projectrepos,requests,sessionlist,sessionpath,store,wake}:all $E/internal/cipherclient:all $E/internal/ciphertoken:all $E/internal/measurebounds/... $E/cipherclient:all $E/cmd/cipher-refgen/... $E/infra/{core,gcp}:all $E/cmd/cipherd:all; rc=$?; echo "N_BAZEL_EXIT $rc"; [ $rc = 0 ] || bad=1
for f in $(find -L bazel-testlogs/packages/envoy/cmd/cipherd -name test.xml); do echo "PART_TIME $(basename "$(dirname "$f")") $(grep -oE '<testsuites? [^>]*time="[0-9.]+"' "$f" | grep -oE '[0-9.]+"$' | tr -d '"' | sort -rn | head -1)"; done | sort -k3 -rn | head -24
bash wipcheck/people-migrations.sh "$1"; rc=$?; echo "N_MIGRATIONS_EXIT $rc"; [ $rc = 0 ] || bad=1
echo "N_BAZEL_ALL_EXIT $bad"; exit $bad
