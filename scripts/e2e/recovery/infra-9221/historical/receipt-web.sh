set -euo pipefail
report=/work/receipt-evidence
mkdir -p "$report"
test "$(git rev-parse HEAD)" = d2a6a7151b2c583c934db90e5a3d865af07c2990
printf 'Receipt base %s / patch %s
' "$(git rev-parse HEAD)" "$(sha256sum /work/in/receipt.patch)"
test -n "${DISPATCH_TEST_DATABASE_URL:?}"
test -n "${LEGION_TEST_PG_DSN:?}"
git apply --include='*test.*' --include='*DeliveryStatus.tsx' /work/in/receipt.patch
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
check packages/dispatch baseline-ui 'losing the owner' bun run test:web --test-name-pattern 'losing the owner' web/src/features/conversation/TargetedMessageCard.reply-first.test.tsx
git apply --exclude='*test.*' --exclude='*DeliveryStatus.tsx' /work/in/receipt.patch
  check packages/dispatch final-ui pass bun run test:web --test-name-pattern 'losing the owner|gone session|cannot-tell reply|the live row drawn from the turn of a Send|output hold|late-resume|native unconfirmed|Dispatch.s expiry|positive native receipt' web/src/features/conversation/{TargetedMessageCard.reply-first.test.tsx,TargetedMessageCard.test.tsx,delivery.reply-first.test.ts} web/src/features/agent-view/AgentConversationPage{,.reply-first}.test.tsx web/src/features/inbox/ThreadBody.test.tsx
exit "$status"
