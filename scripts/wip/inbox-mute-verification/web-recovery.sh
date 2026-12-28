#!/usr/bin/env bash
set -euo pipefail
head=44ea7cb001b3b049ccb75626481ae47afd528025
tree=dc8c1da457a15a83a31907565038056ee45e4683
prior=8071a010a0b97f35bca66cfebe4d59cdceb74c44
[[ $(git rev-parse HEAD) == 57b9e59688aeda5206f123bb222e81766b4794d9 ]]
[[ ${RT_SECOND_ROOT:?} == /work/second && ${RT_INPUTS:?} == /work/in ]]
cd "$RT_SECOND_ROOT"
[[ $(git rev-parse HEAD) == aa62557f101de9f42246b66d96923bda4d843016 ]]
git bundle verify "$RT_INPUTS/candidate.bundle"
git fetch "$RT_INPUTS/candidate.bundle" "refs/jj/keep/$head" "refs/jj/keep/$prior"
git checkout --detach "$head"
[[ $(git rev-parse HEAD) == "$head" && $(git rev-parse HEAD^{tree}) == "$tree" ]]
printf 'SOURCE head=%s tree=%s\n' "$head" "$tree"
file=packages/dispatch/web/src/features/inbox/dismiss.test.tsx
[[ $(git diff --name-only "$prior" "$head") == "$file" ]]
git diff --check "$prior" "$head"
git diff --exit-code
/work/bin/rt-npm-cache bun install --frozen-lockfile
cd packages/dispatch
bun run build:contracts
out=/work/mute-web-recovery
mkdir -p "$out"
dismiss=web/src/features/inbox/dismiss.test.tsx
cp "$dismiss" "$out/candidate.tsx"
restore() { cp "$out/candidate.tsx" "$dismiss"; }
trap restore EXIT
git show "$prior:$file" > "$dismiss"
rc=0
bun run test:web "$dismiss" --test-name-pattern 'keeps an unconfirmed Mute' 2>&1 | tee "$out/control.log" || rc=$?
restore
trap - EXIT
[[ $rc == 1 ]]
[[ $(grep -Fc 'Unable to find an accessible element with the role "button" and name "Done"' "$out/control.log") == 2 ]]
grep -Eq '^ *2 fail' "$out/control.log"
git diff --exit-code
printf 'DONE_NAVIGATION_CONTROL cases=2\n'
bun run test:web "$dismiss" web/src/features/inbox/Inbox.done.test.tsx web/src/features/writes/keyed-write.test.ts web/src/features/credentials/RevocableList.test.tsx 2>&1 | tee "$out/clean.log"
grep -Fq '(pass) keeps an unconfirmed Mute (replayed)' "$out/clean.log"
grep -Fq '(pass) keeps an unconfirmed Mute (expired)' "$out/clean.log"
grep -Eq '^ *167 pass' "$out/clean.log"
grep -Eq '^ *0 fail' "$out/clean.log"
printf 'WEB_RECOVERY head=%s cases=167 status=0\n' "$head"
bun run test:web web/src/features/inbox/Inbox.test.tsx 2>&1 | tee "$out/inbox.log"
grep -Fq "(pass) f focuses the head's search box without a permanent shortcut hint" "$out/inbox.log"
grep -Eq '^ *322 pass' "$out/inbox.log"
grep -Eq '^ *0 fail' "$out/inbox.log"
printf 'INBOX_SUITE head=%s cases=322 status=0\n' "$head"
