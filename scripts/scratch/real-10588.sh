set -eu
unset DATABASE_URL
out=/work/out/rec; mkdir -p "$out"
/work/bin/rt-npm-cache bun install --frozen-lockfile >"$out/install.log" 2>&1
cd packages/dispatch
bad=0
say() { name=$1; shift; if "$@" >"$out/$name.log" 2>&1; then echo "== $name: passes"; else echo "== $name: FAILS"; bad=1; tail -25 "$out/$name.log"; fi; grep -E "^\(fail\)|^ *[0-9]+ (pass|fail|skip)$" "$out/$name.log" | sort -u | head -20 || true; }
say types bun run typecheck
say lint bun run lint:gate
say modules bun run check:modules
say stub bun test e2e/stub e2e/preview/preview-copy.test.ts
say web bun run test:web web/src/api web/src/lib web/src/__tests__ web/src/features/project web/src/features/priorities web/src/features/agents web/src/features/refs web/src/components
exit $bad
