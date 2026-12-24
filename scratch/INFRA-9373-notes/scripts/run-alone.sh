#!/usr/bin/env bash
# run-alone.sh <ref> <name> <labels-file> [control-patch|-] [guard]: runs the labels at the pushed
# commit <ref> on one 4-CPU build Job, one test at a time after building them all, with the
# control patch applied when one is named (so the run shows the row red for its own reason), and
# with the base pinned at the guard's head with "guard". FILTER, when set, is the --test_filter
# regular expression of the tests to run; BAZEL_ARGS, when set, adds bazel test flags (split on
# spaces). Blocks until the Job ends; prints each label's status and
# attempt time, and where the full log is.
set -euo pipefail
ref=${1:?ref} name=${2:?name} labels=${3:?labels file} control=${4:--} mode=${5:-}
M=/legion/scratch/tmp/impl/merge2
O=$M/jobs-alone
mkdir -p "$O"
patch=$O/$name.rows.patch
if [[ $control == - ]]; then : >"$patch"; else cp "$control" "$patch"; fi
printf '%s' "${FILTER:-}" >"$O/$name.filter.txt"
cp "$labels" "$O/$name.txt"
staged=$(mktemp -d)
cp "$O/$name.filter.txt" "$staged/filter.txt"
printf '%s\n' ${BAZEL_ARGS:-} >"$staged/bazel-args.txt"
bash "$M/launch-sh2.sh" "$ref" "$O" "$name" "bash \"\$RT_INPUTS/rows-job.sh\" $name.txt $mode" \
  "$M/rows-job.sh" "$O/$name.txt" "$patch" "$M/guardpin.patch" "$M/bazel-shell-setup.sh" "$staged/filter.txt" "$staged/bazel-args.txt" \
  -- --cpus 4 --request-limits --mem 16Gi --work-disk 64Gi || true
rm -rf "$staged"
tail -3 "$O/$name.runner"
uri=$(grep -o 'gs://<build-bucket>/out/legion/[^ ]*/pod.log' "$O/$name.runner" | head -1 | sed 's|/pod.log$|/artifacts.tar.gz|')
mkdir -p "$O/$name.art"
if [[ -n $uri ]] && gcloud storage cp --quiet "$uri" "$O/$name.art/a.tgz" >/dev/null 2>&1; then
  tar -xzf "$O/$name.art/a.tgz" -C "$O/$name.art"
  echo "run: ${uri%/artifacts.tar.gz}"
  cat "$O/$name.art/out/labels/build-status.txt" "$O/$name.art/out/labels/attempts.tsv" 2>/dev/null
  echo "full log: $O/$name.art/out/labels/bazel.log"
else
  echo "no artifacts at '$uri'; runner log: $O/$name.runner"
fi
