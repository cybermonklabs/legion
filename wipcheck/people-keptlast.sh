#!/usr/bin/env bash
# people-keptlast.sh: the three log lines of a failed read, each without its numbers, the packages that the last state changes, and the faults that it renews
set -uo pipefail; ALL=0; P=packages/envoy; S=$P/internal/cipher/oauth/session_path.go; T=TestTheLineOfEachFailedReadHasItsNumbers
t() { (cd $P && go test -tags testhooks -count="$1" -run "^$T\$" ./internal/cipher/oauth) >/tmp/kept.log 2>&1; }
shown() { grep -aE '^(ok|FAIL|panic)|^ *--- FAIL|_test\.go:[0-9]+:|\.go:[0-9]+:[0-9]+:' /tmp/kept.log | cut -c1-330 | head -"$1"; }
if t 20; then echo "KEPTLAST_GREEN 20 times: $T"; else ALL=1; echo KEPTLAST_NOT_GREEN; shown 12; fi
cp $S /tmp/kept.orig
for line in "a token request could not be told" "an introspection could not read its session" "an introspection could not read the list"; do
  sed -i "/$line/s/unreadFields(ctx, err)/unreadFields(ctx, nil)/" $S; echo "KEPTLAST_WITHOUT the numbers of: $line"
  if cmp -s $S /tmp/kept.orig; then ALL=1; echo KEPTLAST_UNCHANGED
  elif t 1; then ALL=1; echo KEPTLAST_STILL_GREEN
  elif grep -aF "the line's used_ms is <nil>" /tmp/kept.log | grep -qF "$line"; then echo "KEPTLAST_RED as expected"; shown 3
  else ALL=1; echo "KEPTLAST_RED for another reason"; shown 12; fi
  cp /tmp/kept.orig $S
done
part() { n=$1; shift; echo "KEPTLAST_$n"; bash wipcheck/people-gotest.sh -count=1 -timeout 40m "$@"; r=$?; echo "KEPTLAST_${n}_EXIT $r"; [ $r = 0 ] || ALL=1; }
part oauth ./internal/cipher/oauth ./internal/cipher/sessionlist ./internal/cipher/sessionpath ./internal/cipher/podperson ./internal/cipher/answer ./internal/cipher/natscallout ./scripts/testdata/revocation-probe
[ -n "${CIPHERD:-}" ] && part cipherd ./cmd/cipherd
if [ -n "${USERS:-}" ]; then
  part paths ./internal/cipher/logindb ./internal/ciphertoken/...
  part users ./internal/cipher/api ./internal/cipher/proxy ./internal/cipher/dispatchread ./internal/dispatch/api/core ./internal/dispatch/routes ./internal/dispatch/store/dpopreplay ./internal/dispatch/upkeep
  part listener ./cmd/listener
  part dispatch ./cmd/dispatch
fi
bash wipcheck/why.sh nats-session-list-answered-as-the-token-was-told nats-session-list-unread-list-tells-no-path nats-session-list-refuses-the-token-request nats-session-path-token-of-an-unread-path-as-legacy ${FAULTS:-} 2>&1 | tail -30 | cut -c1-600; f=${PIPESTATUS[0]}; echo "KEPTLAST_FAULTS_EXIT $f"; [ "$f" = 0 ] || ALL=1
echo "KEPTLAST_EXIT $ALL"; exit $ALL
