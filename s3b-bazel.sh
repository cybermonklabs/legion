#!/usr/bin/env bash
# s3b-bazel.sh <commit on origin> <label file> <name>: one Bazel run on the build service; log remote-<name>.log
export LEGION_REMOTE_TEST_OWN_ACCOUNT=1; cd /legion/scratch/tmp; A=(); while read -r l; do A+=(--bazel "$l"); done < "$2"
"$LEGION_REMOTE_TEST" --sandbox-mem 16Gi --ref "$1" "${A[@]}" --out "remote-$3.full" > "remote-$3.log" 2>&1; echo "exit $?"
