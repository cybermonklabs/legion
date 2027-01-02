#!/bin/bash
# usage: lint.sh file... (paths relative to the repository root)
D=/legion/workspaces/cybermonklabs/legion/infra-8402.reading-editor
W=$TMPDIR/re/w; L=$TMPDIR/re/lintw; rm -rf "$L"; mkdir -p "$L"; cd "$D" || exit 1
cp biome.json "$L/"; [ -f biome.design.jsonc ] && cp biome.design.jsonc "$L/"; cp -r lint "$L/" 2>/dev/null
for f in "$@"; do mkdir -p "$L/$(dirname "$f")"; cp "$W/$f" "$L/$f"; done
cd "$L" && git init -q . 2>/dev/null
"$D"/node_modules/.bun/@biomejs+cli-linux-x64@2.5.15/node_modules/@biomejs/cli-linux-x64/biome check --write --diagnostic-level=warn --max-diagnostics=none "$@"; rc=$?
for f in "$@"; do cmp -s "$L/$f" "$W/$f" || { cp "$L/$f" "$W/$f"; echo "formatted $f"; }; done
exit $rc
