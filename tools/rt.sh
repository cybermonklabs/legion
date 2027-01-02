#!/bin/bash
ref=$1 log=$2; shift 2
args=(); for l in "$@"; do case $l in //*) args+=(--bazel "$l");; *) args+=(--bazel "//packages/envoy/$l");; esac; done
"$LEGION_REMOTE_TEST" --ref "$ref" --cpus 16 --cpu-request 8 --mem 48Gi --work-disk 96Gi --out "$log" "${args[@]}" 2>&1 | grep -E "exit [0-9]+:|full log|rror|refus|unknown" | cut -c1-400
LC_ALL=C grep -aE "^//.*(PASSED|FAILED|TIMEOUT|NO STATUS)|ERROR" "$log" | cut -c1-160 | sort | uniq | head -600
