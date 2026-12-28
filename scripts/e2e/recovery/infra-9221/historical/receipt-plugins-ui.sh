set -euo pipefail
report=/work/receipt-evidence
mkdir -p "$report"
test "$(git rev-parse HEAD)" = d2a6a7151b2c583c934db90e5a3d865af07c2990
printf 'Receipt base %s / patch %s
' "$(git rev-parse HEAD)" "$(sha256sum /work/in/send.patch)"
test -n "${DISPATCH_TEST_DATABASE_URL:?}"
test -n "${LEGION_TEST_PG_DSN:?}"
git apply --include='*test.*' /work/in/send.patch
/work/bin/rt-npm-cache bun install --frozen-lockfile
(cd packages/contracts && bun run gen:api && bun run build)
(cd packages/dispatch && bun run build:contracts)
status=0
check() {
  local dir=$1 name=$2 expected=$3 code=0; shift 3
  (cd "$dir" && env GOMAXPROCS=3 GOMEMLIMIT=3900MiB "$@") >"$report/$name.log" 2>&1 || code=$?
  printf '%s %d\n' "$name" "$code"
  if [[ $expected = pass ]]; then
    if ((code!=0)) || ! grep -Eq '[1-9][0-9]* pass' "$report/$name.log"; then status=1; fi
  elif ((code==0)) || ! grep -Fq '(fail)' "$report/$name.log" || ! grep -Fq "$expected" "$report/$name.log"; then
    echo "UNKNOWN: did not observe control: $name"; status=1
  fi
  cat "$report/$name.log"
}
for phase in before after; do
  if [[ $phase = after ]]; then git apply --exclude='*test.*' /work/in/send.patch; fi
  expected=pass
  if [[ $phase = before ]]; then expected='positive server receipt'; fi
  check packages/pi-shared "$phase-shared" "$expected" bun test --timeout 40000 -t 'positive server receipt|before handoff prevents' ./src/accept-user-turn.test.ts ./src/handoff-records.test.ts
  if [[ $phase = before ]]; then expected='a turn ending during the first insert'; fi
  check packages/claude-envoy "$phase-codex" "$expected" bun test --timeout 40000 ./tests/codex-delivery.test.ts ./tests/codex-handoff-record.test.ts
  if [[ $phase = before ]]; then expected='a Stop withdraws a restored shell'; fi
  check packages/pi-envoy "$phase-pi" "$expected" bun test --timeout 60000 -t 'shell Send that waits|shell while its handoff waits|shell Send whose accept|shell commands and cards use no withdrawal|shell-looking .* whose stored body' ./extensions/envoy.test.ts
  if [[ $phase = before ]]; then expected='losing the owner'; fi
  check packages/dispatch "$phase-ui" "$expected" bun run test:web --test-name-pattern 'losing the owner|gone session|cannot-tell reply|the live row drawn from the turn of a Send|output hold|late-resume|native unconfirmed|Dispatch.s expiry|positive native receipt' web/src/features/conversation/{TargetedMessageCard.reply-first.test.tsx,TargetedMessageCard.test.tsx,delivery.reply-first.test.ts} web/src/features/agent-view/AgentConversationPage{,.reply-first}.test.tsx web/src/features/inbox/ThreadBody.test.tsx
done
exit "$status"
