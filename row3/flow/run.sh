#!/usr/bin/env bash
# run.sh SCRIPT RUN PLAN WANT
set -u
root=$(mktemp -d); mkdir -p "$root/scripts/e2e/lib"; cp "$(dirname "$1")"/lib/agent-restart-*.sh "$root/scripts/e2e/lib/" 2>/dev/null; cp "$1" "$root/scripts/e2e/agent-restart.sh"; cp -r "$(dirname "$1")/agent-restart-texts" "$root/scripts/e2e/"
cat > "$root/scripts/e2e/staging-run.ts" <<'T'
import { appendFileSync, mkdirSync, writeFileSync } from "node:fs";
const a = process.argv; const dir = a[a.indexOf("--run-dir") + 1];
appendFileSync(`${process.env.FLOW}/calls`, `runner ${a[2]} ${dir.split("/").at(-1)}\n`);
if (a[2] === "create") { mkdirSync(dir); writeFileSync(`${dir}/manifest.json`, JSON.stringify({ issue: a.includes("--parent") || dir.endsWith("/second") ? "X-2" : "X-1" })); }
T
export FLOW=$root PLAN=$3 AGENT_STAGING=$PWD/${STANDIN:-standin.ts} BASE=1000000
printf %s "$BASE" >"$root/clock"; printf %s "$2" >"$root/run"
sleep() { local n=${1%.*}; SECONDS=$((SECONDS + n)); printf %s $((BASE + SECONDS)) >"$FLOW/clock"; }
date() { if [ "$*" = +%s ]; then printf '%s\n' $((BASE + SECONDS)); else command date "$@"; fi; }
export -f sleep date
"$root/scripts/e2e/agent-restart.sh" --program "${PROGRAM:-claude-code}" --case "${CASE:-frozen-pod}" --run "$2" --run-dir "$root/dir" >"$root/out" 2>&1; code=$?
[ "$code" = "$4" ] && v=as-wanted || v=WRONG
printf '%s | %s %s: exit %s, want %s | %s\n' "$v" "$2" "${3:-good}" "$code" "$4" "$(grep -vE '^\{' "$root/out" | tail -n 2 | tr '\n' ' ' | cut -c1-210)"
[ "$v" = as-wanted ] || { tail -n 12 "$root/out"; tail -n 5 "$root/calls"; }
[ -n "${KEEP:-}" ] && cp "$root/calls" "$KEEP"; rm -rf "$root"
