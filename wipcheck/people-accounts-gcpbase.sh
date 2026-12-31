#!/usr/bin/env bash
# people-accounts-gcpbase.sh: four tests of infra/gcp on the untouched base and on this tree.
base=7b56febb10806a49ed44937a469cf0a76b3ac8a3
run='^(TestConstructTakesAnUnknownAuthKeyAndNetworkUnderPreview|TestConstructTakesTheAuthKeyAndNetworkFromAnotherResource|TestCloudConfigRendersTheListenersBrokerCheck|TestCloudConfigParsesBackIntoTheSameDocument)$'
here=$PWD
git cat-file -e "$base^{commit}" 2>/dev/null || git fetch --depth 1 origin "$base" || exit 1
tree=$(mktemp -d)/base
git worktree add --detach "$tree" "$base" > /tmp/worktree.log 2>&1 || { cat /tmp/worktree.log; exit 1; }
for side in base here; do
  dir=$tree; [ "$side" = here ] && dir=$here
  (cd "$dir/packages/envoy/infra" && git rev-parse HEAD && go test -tags testhooks -count=1 -timeout 20m -run "$run" -v ./gcp) > "/tmp/gcp-$side.log" 2>&1
  echo "== $side: exit $?"
  grep -E '^(--- |ok|FAIL|panic)' "/tmp/gcp-$side.log" | cut -c1-200
  echo "GCP-$side-BEGIN"; gzip -9c "/tmp/gcp-$side.log" | base64 -w 180; echo "GCP-$side-END"
done
