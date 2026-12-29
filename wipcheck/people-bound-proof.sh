#!/usr/bin/env bash
set -uo pipefail
work=$(mktemp -d)
export GOMAXPROCS=8
bad=0
printf 'BOUND_PROOF_HEAD %s\n' $(git rev-parse HEAD)
if git fetch -q --tags origin && git fetch -q origin main:refs/remotes/origin/main; then
  release=${1:-}
  if [ -z "$release" ]; then
    base=$(git merge-base HEAD origin/main) || exit 1
    while read -r tag; do
      code=$(curl -sS -o "$work/release.json" -w '%{http_code}' "https://api.github.com/repos/cybermonklabs/legion/releases/tags/$tag") || exit 1
      [ "$code" != 404 ] || continue
      [ "$code" = 200 ] || { printf 'RELEASE_LOOKUP_HTTP %s %s\n' "$code" "$tag"; exit 1; }
      if jq -e '.draft == false and .prerelease == false' "$work/release.json" >/dev/null; then
        release=$tag
        break
      fi
    done < <(git tag --list 'legion-envoy-v*' --sort=-v:refname --merged "$base")
    [ -n "$release" ] || { printf 'NO_PUBLIC_RELEASE_BEFORE %s\n' "$base"; exit 1; }
    printf 'PREVIOUS_PUBLIC_RELEASE %s BASE %s\n' "$release" "$base"
  fi
  if bash packages/envoy/scripts/build-released-scalar-client.sh --commit "$release" --out $work/released; then
    BROKER_TEST_RELEASED_CLIENT=$work/released go -C packages/envoy test -tags testhooks -count=1 -v -timeout 10m -run '^(TestThePreviousReleasedVerifierReadsTheExpandedScalarAnswer|TestTheBinaryBoundsScalarValidity|TestTheBinarySeparatesIntrospectionFromApprovalTraffic)$' ./cmd/cipherd
    rc=$?
    printf 'RELEASED_AND_BINARY_EXIT %d\n' $rc
    [ $rc = 0 ] || bad=1
  else
    printf 'RELEASED_SETUP_FAILED\n'
    bad=1
  fi
else
  printf 'RELEASED_FETCH_FAILED\n'
  bad=1
fi
go -C packages/envoy vet -tags testhooks ./scripts/testdata/revocation-probe
rc=$?
printf 'PROBE_VET_EXIT %d\n' $rc
[ $rc = 0 ] || bad=1
if go -C packages/envoy build -tags testhooks -buildvcs=true -o $work/cipherd ./cmd/cipherd; then
  CIPHER_BINARY=$work/cipherd CIPHER_COMMIT=$(git rev-parse HEAD) REVOCATION_CHECK_SUMMARY=$work/tenfold.jsonl bash packages/envoy/scripts/revocation-check.sh tenfold
  rc=$?
  printf 'SIX_SECOND_LOAD_EXIT %d\n' $rc
  [ $rc = 0 ] || bad=1
  if [ -f $work/tenfold.jsonl ]; then
    printf 'SIX_SECOND_LOAD_SUMMARY_BEGIN\n'
    cat $work/tenfold.jsonl
    printf 'SIX_SECOND_LOAD_SUMMARY_END\n'
  fi
else
  printf 'SIX_SECOND_LOAD_BUILD_FAILED\n'
  bad=1
fi
bash wipcheck/why.sh nats-introspection-emits-eight nats-introspection-accepts-only-six nats-introspection-reuses-eight nats-introspection-refresh-keeps-old-rate
rc=$?
printf 'BOUND_CONTROLS_EXIT %d\n' $rc
[ $rc = 0 ] || bad=1
printf 'BOUND_PROOF_EXIT %d\n' $bad
exit $bad
