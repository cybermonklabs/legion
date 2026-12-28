#!/usr/bin/env bash
set -euo pipefail
umask 077

base=fa855bddcfaa3d2868b0f6045f0bfb3006a4cb44
tree=ec52b5119afb97c0fc838abd4425b720709a5c06
report=/work/send-served-checks
mkdir -p "$report"
[[ $(git rev-parse --verify 'HEAD^{commit}') == "$base" ]]
git diff --exit-code HEAD
git apply --index --binary --whitespace=nowarn "$RT_INPUTS/send-candidate.patch"
[[ $(git write-tree) == "$tree" ]]
printf 'base=%s tree=%s\n' "$base" "$tree" | tee "$report/source.txt"
sha256sum "$RT_INPUTS/send-candidate.patch" | tee -a "$report/source.txt"

python3 - <<'PY'
import os
from urllib.parse import urlsplit

url = urlsplit(os.environ['LEGION_TEST_PG_DSN'])
if url.scheme not in ('postgres', 'postgresql') or url.hostname not in ('localhost', '127.0.0.1', '::1'):
    raise SystemExit('expected only the loopback PostgreSQL sidecar')
PY
/work/bin/rt-npm-cache bun install --frozen-lockfile
omp=${LEGION_TEST_OMP:?the Build Service must install the pinned Oh My Pi}
[[ $omp == /* && -x $omp ]]
chromium=$(cd packages/dispatch && bun -e 'import { chromium } from "@playwright/test"; console.log(chromium.executablePath())')
if [[ $chromium != /* || ! -x $chromium ]]; then
  printf 'the browser image does not have the pinned Chromium at %s\n' "$chromium" >&2
  exit 1
fi
printf 'Oh My Pi: %s\n' "$("$omp" --version)"
printf 'Chromium: %s\n' "$("$chromium" --version)"
socat_help=$(socat -h 2>&1 || true)
if [[ $socat_help != *"ACCEPT-FD:"* ]]; then
  printf '%s\n' 'the image needs socat with ACCEPT-FD for the served proxy' >&2
  exit 1
fi
scratch=$(mktemp -d /work/sr.XXXXXX)
shopt -s nullglob
status=0
for selection in receipt-never codex-recovery stop-open-accept; do
  case_tmp="$scratch/$selection"
  case_out="$report/$selection"
  mkdir -p "$case_tmp" "$case_out"
  code=0
  env -u ANTHROPIC_API_KEY -u ANTHROPIC_AUTH_TOKEN -u OPENAI_API_KEY -u OPENROUTER_API_KEY \
    TMPDIR="$case_tmp" GOMAXPROCS=2 SESSION_DELIVERY_OMP="$omp" SESSION_RECOVERY_CHROMIUM="$chromium" \
    bun scripts/e2e/envoy-session-recovery.ts "$selection" \
    2>&1 | tee "$case_out/driver.log" || code=$?
  printf '%s\n' "$code" > "$case_out/exit.txt"
  evidence=("$case_tmp"/sr-*)
  if ((${#evidence[@]} != 1)); then
    printf '%s: expected one fixture evidence directory, found %d\n' "$selection" "${#evidence[@]}"
    status=1
    continue
  fi
  for name in proof.jsonl http.json stack.log stack-stderr.log; do
    if [[ -f ${evidence[0]}/$name ]]; then cp "${evidence[0]}/$name" "$case_out/$name"; fi
  done
  if ((code != 0)) || ! grep -Fq '"kind":"selected-scenario-passed"' "$case_out/proof.jsonl"; then
    status=1
  fi
done
printf '%s\n' "$status" > "$report/command-exit.txt"
exit "$status"
