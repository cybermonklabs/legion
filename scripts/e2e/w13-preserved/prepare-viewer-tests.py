from hashlib import sha256
from pathlib import Path
import re
import sys

folder = Path(__file__).resolve().parent
source = (folder / 'stop-compact-browser-54.sh').read_bytes()
assert sha256(source).hexdigest() == '70efd6d6278f13e3c45c679db6759388b59b476d9f4069f213ab3fcd5cfecbd7'
base = 'test "$(git write-tree)" = c372e41ac1c92d02556585c88f990a0d94bfb68b\n'
bootstrap, after = source.decode().split(base, 1)
assert after.startswith('native_ask_pg=')
script = bootstrap + base + r'''
printf '%s  %s\n' e9cd68c1f0733c5889db1e8f267cfd3069a7501d78f00af301d62d7054181426 /work/in/viewer.patch | sha256sum --check
git apply --index /work/in/viewer.patch
git write-tree | tee "$report/viewer-final.tree"
test "$(cat "$report/viewer-final.tree")" = e6eeaae6cb9c443ab892f624262319ad2b0eba8b
/work/bin/rt-npm-cache bun install --frozen-lockfile
(cd packages/contracts && bun run gen:api && bun run build)

row=packages/dispatch/web/src/features/agent-view/parts/event-rows.tsx
cp "$row" "$report/event-rows-original.tsx"
python3 - "$row" <<'W13_HIDE_VIEWER'
from pathlib import Path
import sys
path = Path(sys.argv[1])
source = path.read_text()
branch = '      if (data.backgroundJobs !== undefined) {\n        return (\n          <BackgroundResult'
assert source.count(branch) == 1
path.write_text(source.replace(branch, branch.replace('data.backgroundJobs !== undefined', 'false')))
W13_HIDE_VIEWER
control=0
(cd packages/dispatch && bun run test:web web/src/features/agent-view/AgentConversationPage.test.tsx -t 'Oh My Pi background results remain compact') >"$report/compact-disabled.log" 2>&1 || control=$?
cp "$report/event-rows-original.tsx" "$row"
git diff --exit-code -- "$row"
printf 'compact-disabled\t%s\n' "$control" > "$report/viewer-verdicts.tsv"
cat "$report/compact-disabled.log"
test "$control" = 1
python3 - "$report/compact-disabled.log" <<'W13_RED'
from pathlib import Path
import re, sys
log = Path(sys.argv[1]).read_text()
assert re.search(r'^\(fail\).*Oh My Pi background results remain compact', log, flags=re.M), log
W13_RED

result=0
run_case() {
  local name=$1 code=0
  shift
  "$@" >"$report/$name.log" 2>&1 || code=$?
  printf '%s\t%s\n' "$name" "$code" >> "$report/viewer-verdicts.tsv"
  cat "$report/$name.log"
  if [[ "$code" != 0 ]]; then result=1; fi
}
run_case dispatch bash -c 'cd packages/dispatch && bun run test:web web/src/features/agent-view/AgentConversationPage.test.tsx web/src/features/agent-view/AgentThread.boundary.test.tsx web/src/features/agent-view/conversation.test.ts web/src/features/agent-view/agent-history.test.ts'
run_case pi-envoy bash -c 'cd packages/pi-envoy && bun run test:main extensions/envoy.test.ts src/transcript-messages.test.ts'
run_case pi-shared bash -c 'cd packages/pi-shared && bun run test:main src/agent-stream-history.test.ts src/agent-stream.test.ts'
run_case contracts bash -c 'cd packages/contracts && bun run test src/agent-stream.test.ts'
run_case pi-envoy-types bash -c 'cd packages/pi-envoy && bun run typecheck'
run_case pi-shared-types bash -c 'cd packages/pi-shared && bun run typecheck'
exit "$result"
'''
if len(sys.argv) == 4:
    tree, patch_sha, name = sys.argv[1:]
    assert re.fullmatch('[0-9a-f]{40}', tree)
    assert re.fullmatch('[0-9a-f]{64}', patch_sha)
    assert name == 'viewer-fixed-d57.sh'
    script = script.replace('e6eeaae6cb9c443ab892f624262319ad2b0eba8b', tree)
    script = script.replace('e9cd68c1f0733c5889db1e8f267cfd3069a7501d78f00af301d62d7054181426', patch_sha)
else:
    assert len(sys.argv) == 1
    name = 'viewer-tests-d57.sh'
payload = folder / name
with payload.open('x') as output:
    output.write(script)
print(payload, sha256(payload.read_bytes()).hexdigest(), len(payload.read_bytes()))
