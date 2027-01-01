/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
bunx biome check --diagnostic-level=warn --max-diagnostics=none --no-errors-on-unmatched $(cat changed.txt) > /work/tmp/o 2>&1; echo "CTL biome exit $?"
grep -E '^(packages|scripts)/[^ ]+ (lint|format|assist)' /work/tmp/o | sed 's/^/CTL at /' | cut -c1-200; tail -150 /work/tmp/o | cut -c1-200
