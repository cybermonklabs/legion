#!/usr/bin/env bash
# Scratch runner: typecheck only. Never merged.
set -uo pipefail
work=$(mktemp -d "${RUNNER_TEMP:-/tmp}/quint.XXXXXX")
get() { curl -fsSL --retry 3 --max-time 180 -o "$2" "$1" && echo "$3  $2" | sha256sum -c - || exit 70; }
get https://github.com/quint-co/quint/releases/download/v0.35.0/quint-linux-amd64 "$work/quint" 97168714b661bda7383383f1104e1482d2fc5bda245ac8f49d292c17464c0b39
chmod +x "$work/quint"
export QUINT_HOME="$work/home" DENO_V8_FLAGS=--max-old-space-size=20000
m=${1:-tests/models/way-a/way_a_loss_near.qnt}; sha256sum tests/models/way-a/way_a.qnt "$m"
t=$SECONDS; timeout -k 10 1500 "$work/quint" typecheck "$m" > "$work/types.log" 2>&1; e=$?
echo "=== types exit=$e seconds=$((SECONDS-t)) lines=$(wc -l < "$work/types.log")"; cut -c1-500 "$work/types.log" | head -500; exit $e
