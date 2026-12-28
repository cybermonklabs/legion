set -euo pipefail
apply_candidate
record_input | tee "$out/tested-files.sha256"
/work/bin/rt-npm-cache bun install --frozen-lockfile
bun packages/contracts/scripts/gen-api.ts
pushd packages/dispatch
bun run build:contracts
tests=(web/src/features/margin/DecisionCard.test.tsx web/src/features/margin/Margin.arriving.test.tsx web/src/features/margin/Margin.test.tsx)
printf '%q ' bun run test:web "${tests[@]}" > "$out/units.command.txt"
printf '\n' >> "$out/units.command.txt"
status=0
bun run test:web "${tests[@]}" 2>&1 | tee "$out/additional-margin-unit.log" || status=$?
printf 'Additional margin unit tests exit=%s\n' "$status" | tee "$out/status.txt"
exit "$status"
