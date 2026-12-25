#!/usr/bin/env bash
# Scratch only (refs/heads/scratch/INFRA-9512-vrecord): marks-v-record's controls on the remote route. Each control is
# applied to this commit's tree, its lowest scan test and its case's record run are run, and it is reversed.
cd "$(dirname "${BASH_SOURCE[0]}")" || exit 1
controls=packages/envoy/internal/fanout/controls
scan() {
  (cd packages/envoy && go test -tags natslive -p 1 -parallel 1 -count=1 -v -timeout 25m -run "$1" ./internal/fanout/scan/)
}
case_run() {
  packages/envoy/internal/fanout/markcheck/remote-case.sh "$1"
}
control() {
  local name=$1
  shift
  if ! git apply --check "$controls/$name.patch"; then
    echo "=== control $name: git apply --check FAILED"
    return
  fi
  echo "=== control $name: git apply $controls/$name.patch"
  git apply "$controls/$name.patch"
  git diff --stat
  while (($# > 0)); do
    echo "=== control $name: $1 $2"
    "$1" "$2"
    echo "=== control $name: $1 $2 exited $?"
    shift 2
  done
  echo "=== control $name: git apply -R $controls/$name.patch"
  git apply -R "$controls/$name.patch"
  git diff --stat
}
owner='^TestTheOwnerCheckReadsEachContextsAuthority'
control mm-vrecord-clock scan '^TestMarkedAtIsTheSourceTimestamp$' case_run Record1
control mm-vrecord-rewrite scan '^TestMarkedAtIsTheSourceTimestamp$' case_run Record1
control mm-vrecord-union case_run Record2
control mm-vrecord-first-64 case_run Record2
control mm-vrecord-empty-unknown case_run Record2
control mm-vrecord-decode-by-revision scan "$owner" case_run Record2
control mm-vrecord-apply-without-decode scan "$owner" case_run Record2Unanswered
control mm-vrecord-answers-unanswered scan "$owner" case_run Record2Unanswered
control mm-vrecord-end-waits-decode scan "$owner" case_run Record2Unanswered
control mm-vrecord-void-not-refused scan "$owner" case_run Record2Undecodable case_run Record2FencedAbsent
control mm-vrecord-raise-not-unknown scan "$owner" case_run Record2Undecodable
control mm-vrecord-dropped-replay-retires case_run Record4Core
control mm-vrecord-drop-early case_run Record4Core
control mm-vrecord-mark-waits case_run Record4Core
control mm-vrecord-release-dropped-binding case_run Record4Core
control mm-vrecord-older-binding-takes case_run Record4Core
control mm-apply-releases-without-end scan '^TestAnAbsenceCheckReadsTheAuthorityBeforeReleasingAMarkedContext$'
control mm-vrecord-release-gone-entry scan '^TestAnAbsenceCheckReadsTheAuthorityBeforeReleasingAMarkedContextWithItsEndKeyGone$' case_run Record4
control mm-vrecord-beside-take-answers-while-held case_run Record2UnansweredFifthAndSixth
git status --short
