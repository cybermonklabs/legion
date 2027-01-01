#!/usr/bin/env bash
# people-f2-faults.sh: vet, the changed packages, and every planted fault that F2 added or refitted, on one tree
set -uo pipefail
export GOMAXPROCS=8
printf 'F2_FAULTS_HEAD %s\n' "$(git rev-parse HEAD)"
packages=(./internal/login/people ./internal/login/people/rights ./internal/cipher/sessionpath ./internal/cipher/sessionlist ./internal/cipher/logindb ./internal/cipher/ends)
bad=0
for tag in none testhooks; do
  if [ "$tag" = none ]; then go -C packages/envoy vet "${packages[@]}" ./cmd/cipherd; else go -C packages/envoy vet -tags "$tag" "${packages[@]}" ./cmd/cipherd; fi
  rc=$?
  printf 'F2_FAULTS_VET_%s_EXIT %d\n' "$tag" "$rc"
  [ "$rc" = 0 ] || exit "$rc"
done
go -C packages/envoy test -tags testhooks -count=1 "${packages[@]}"
rc=$?
printf 'F2_FAULTS_TEST_EXIT %d\n' "$rc"
[ "$rc" = 0 ] || bad=1
faults=$(ls packages/envoy/internal/login/people/testdata/mutants packages/envoy/internal/login/people/rights/testdata/mutants packages/envoy/internal/cipher/sessionlist/testdata/mutants | sed -n 's/\.patch$//p')
faults="$faults nats-session-path-holder-by-its-capitals nats-session-path-login-during-a-restore nats-session-path-login-reads-without-the-lock
  nats-session-path-number-changes-counted nats-session-path-old-program-gets-everything nats-session-path-successor-by-the-names-holder
  nats-session-path-successor-of-a-person-alone nats-session-path-successor-of-anybody nats-session-path-successor-passes-over-an-unknown-word
  nats-session-path-unreadable-admitted-as-legacy nats-session-path-actor-unsaid nats-session-path-successor-away-from-the-hub-on-native
  nats-cut-sign-in-waits-for-the-row"
bash wipcheck/why.sh $faults
rc=$?
printf 'F2_FAULTS_CONTROLS_EXIT %d\n' "$rc"
[ "$rc" = 0 ] || bad=1
exit "$bad"
