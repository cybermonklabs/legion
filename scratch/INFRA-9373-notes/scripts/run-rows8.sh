#!/usr/bin/env bash
# run-rows8.sh <name> <labels-file> [guard]: a 4-CPU Job at the pushed integration head H with the
# whole working copy's diff from H as rows.patch (every worker's files, so TextsLease's docs and
# CopyPassTests' store copy build together), one test at a time. CONTROL, when set, names a patch
# staged as zz-control.rows.patch, which rows-job.sh applies after rows.patch. EXCLUDE, when set, is
# a path left out of rows.patch (a control then carries that path's whole diff from H).
set -euo pipefail
name=${1:?name} labels=${2:?labels file} mode=${3:-}
M=/legion/scratch/tmp/impl/merge2
W=/legion/workspaces/cybermonklabs/legion/infra-9373
H=a775b26efe6408c692c39a4ba15bcb95ba894541
O=$M/jobs-rows
mkdir -p "$O"
patch=$O/$name.rows.patch
if [[ -n ${EXCLUDE:-} ]]; then
  /legion/scratch/tmp/impl/jjl -R "$W" diff --git --from "$H" --to @ "~$EXCLUDE" >"$patch"
else
  /legion/scratch/tmp/impl/jjl -R "$W" diff --git --from "$H" --to @ >"$patch"
fi
cp "$labels" "$O/$name.txt"
staged=$(mktemp -d)
printf '%s\n' ${BAZEL_ARGS:-} >"$staged/bazel-args.txt"
control=()
if [[ -n ${CONTROL:-} ]]; then cp "$CONTROL" "$staged/zz-control.rows.patch"; control=("$staged/zz-control.rows.patch"); fi
bash "$M/launch-sh2.sh" "$H" "$O" "$name" "bash \"\$RT_INPUTS/rows-job.sh\" $name.txt $mode" \
  "$M/rows-job.sh" "$O/$name.txt" "$patch" "${control[@]}" "$M/guardpin.patch" "$M/bazel-shell-setup.sh" "$staged/bazel-args.txt" \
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
echo "$name exit" >>"$O/summary.txt"
