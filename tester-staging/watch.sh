#!/usr/bin/env bash
# Tester throwaway: watch.sh FILTER: returns when every Job in jobs.txt matching FILTER is Complete or Failed.
set -uo pipefail
T=$(cat "$TMPDIR/.tester7548-dir"); export KUBECONFIG=$TMPDIR/multikueue-kubeconfig
mapfile -t left < <(grep -E "$1" "$T/jobs.txt" | awk '{print $1" "$2}' | sort -u)
while ((${#left[@]})); do
  next=()
  for e in "${left[@]}"; do
    j=${e%% *}; r=${e#* }
    s=$(kubectl -n builds get "$j" -o jsonpath='{range .status.conditions[?(@.status=="True")]}{.type} {end}' 2>&1)
    case " $s " in
      *" Complete "*|*" Failed "*|*NotFound*) echo "$(date -u +%FT%TZ) $r $j: $s" ;;
      *) next+=("$e") ;;
    esac
  done
  left=("${next[@]}")
  ((${#left[@]})) && sleep 60
done
