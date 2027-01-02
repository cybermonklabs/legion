#!/usr/bin/env bash
# usage: finish.sh <message file> <parent pair head file> <new pair head file> : tests, checks, commit, pair with #22411, push
set -eu
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE; T=$(cat /legion/scratch/tmp/T9104); K=$T/twokit
cd $T/redtest/packages/envoy; export GOWORK=off GOFLAGS=-p=2
test -z "$(gofmt -l cmd/envoy-follow nativeclient)"; go vet -tags natslive ./cmd/envoy-follow/... ./nativeclient; echo vet ok
go test -count=5 ./cmd/envoy-follow/... 2>&1 | cut -c1-500 | tail -20; test "${PIPESTATUS[0]}" = 0
cd $T/redtest; F=$(git diff --name-only); echo "$F"
$T/newerkit/uncomment -check $(echo "$F" | grep '\.go$'); git diff --check; bun scripts/semantic-line-breaks.ts packages/envoy/ARCHITECTURE.md; echo checks ok
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
git commit -q --no-verify -F $K/$1 $F; H=$(git rev-parse HEAD); echo $H > $T/gap-last-head; git log -1 --stat --format='%H %P' | cat
A=f5b42845872a44526ec449c3ea7459174dd090ed; tree=$(git merge-tree --write-tree $A $H | head -1)
M=$(git commit-tree $tree -p $(cat $K/$2) -p $H -p $A -m "merge: envoy-follow's gap with the sign-in of programs, for INFRA-9590's loss cases" -m "Legion-Role: implementer
Omp-Session: 01a2afd6-344d-70c1-98d7-9dd0e9d7af92"); echo $M > $K/$3
git push origin $H:refs/heads/feat/infra-9590-follow-gap $M:refs/heads/scratch/infra-9590-gap-cases 2>&1 | tail -4
git ls-remote origin refs/heads/feat/infra-9590-follow-gap refs/heads/scratch/infra-9590-gap-cases; git status --short | head -5
