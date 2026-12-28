#!/usr/bin/env bash
set -euo pipefail
head=8071a010a0b97f35bca66cfebe4d59cdceb74c44
tree=fb4209440eeea4662e6a5adb3f097170ea787ba3
[[ $(git rev-parse HEAD) == 57b9e59688aeda5206f123bb222e81766b4794d9 ]]
[[ ${RT_SECOND_ROOT:?} == /work/second && ${RT_INPUTS:?} == /work/in ]]
cd "$RT_SECOND_ROOT"
[[ $(git rev-parse HEAD) == aa62557f101de9f42246b66d96923bda4d843016 ]]
git bundle verify "$RT_INPUTS/candidate.bundle"
git fetch "$RT_INPUTS/candidate.bundle" "refs/jj/keep/$head"
git checkout --detach FETCH_HEAD
[[ $(git rev-parse HEAD) == "$head" && $(git rev-parse HEAD^{tree}) == "$tree" ]]
printf 'SOURCE head=%s tree=%s\n' "$head" "$tree"
git diff --exit-code
/work/bin/rt-npm-cache bun install --frozen-lockfile
cd packages/dispatch
bun run build:contracts
out=/work/mute-keyboard
mkdir -p "$out"
file=web/src/features/inbox/Inbox.tsx
cp "$file" "$out/original.tsx"
restore() { cp "$out/original.tsx" "$file"; }
trap restore EXIT
python3 -c 'from pathlib import Path; import sys; p=Path(sys.argv[1]); text=p.read_text(); old="    \"aria-keyshortcuts\": phonePage || tightHead ? undefined : \"f\",\n"; assert text.count(old)==1; p.write_text(text.replace(old, old + "    hint: phonePage || tightHead ? undefined : \"f\",\n"))' "$file"
name="f focuses the head's search box without a permanent shortcut hint"
rc=0
bun run test:web web/src/features/inbox/Inbox.test.tsx --test-name-pattern "$name" 2>&1 | tee "$out/control.log" || rc=$?
restore
trap - EXIT
[[ $rc == 1 ]]
grep -Fq 'expect(wrapper.querySelector("kbd")).toBeNull();' "$out/control.log"
grep -Fq "$name" "$out/control.log"
grep -E -q '^ *1 fail' "$out/control.log"
git diff --exit-code
printf 'OVERLAY_CONTROL failed at the rendered shortcut assertion\n'
bun run test:web web/src/features/inbox/Inbox.test.tsx --test-name-pattern "$name" 2>&1 | tee "$out/clean.log"
grep -Fq "$name" "$out/clean.log"
grep -E -q '^ *1 pass' "$out/clean.log"
grep -E -q '^ *0 fail' "$out/clean.log"
printf 'KEYBOARD_RESULT case=1 status=0\n'
