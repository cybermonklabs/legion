set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
(cd packages/claude-envoy; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types claude-envoy exit $?"; grep 'error TS' /work/tmp/o | cut -c1-400 | head -6)
grep -E '\.ts$' changed.txt | xargs bunx biome check --diagnostic-level=warn --max-diagnostics=none > /work/tmp/o 2>&1; echo "CTL biome exit $?"
grep -E '\.ts$' changed.txt | xargs bunx biome check --write --diagnostic-level=warn --max-diagnostics=none > /work/tmp/o 2>&1; echo "CTL left exit $?"; grep -aE 'lint/|assist/' /work/tmp/o | cut -c1-200 | head; echo "LAY $(git diff -- packages | gzip -9 | base64 -w0)" | fold -w 180; echo
git checkout -q -- packages
cd packages/claude-envoy; for f in tests/claude-native-mail.test.ts tests/claude-native-moves.test.ts; do timeout -k 2 200 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline $f > /work/tmp/o 2>&1; echo "CTL head claude-envoy $f exit $? $(tail -1 /work/tmp/o)"; grep -aE '^\(pass\).*\[[0-9]{3,}\.[0-9]+ms\]$' /work/tmp/o | sed -E 's/^\(pass\) (.*) \[([0-9]+)\.[0-9]+ms\]$/ROW \2 \1/' | sort -k2 -n -r | head -60 | cut -c1-150; done
