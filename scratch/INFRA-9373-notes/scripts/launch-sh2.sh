#!/usr/bin/env bash
# launch-sh.sh <ref> <out-dir> <name> <command> <file>... [-- runner options...]: stages each file
# under in/INFRA-9373/<name>-<time>/ and runs <command> (which reads them in $RT_INPUTS) on one
# build Job at <ref>, on the native class.
set -euo pipefail
ref=${1:?ref} out=${2:?out} name=${3:?name} command=${4:?command}
shift 4
files=()
while (($#)) && [[ $1 != -- ]]; do files+=("$1"); shift; done
[[ ${1:-} == -- ]] && shift
I=/legion/scratch/tmp/impl
mkdir -p "$out"
run=$name-$(date -u +%Y%m%dT%H%M%SZ)
inputs=()
for file in "${files[@]}"; do
  base=$(basename "$file")
  object=INFRA-9373/$run/$base
  uri=gs://<build-bucket>/in/$object
  gcloud storage cp --quiet --if-generation-match=0 "$file" "$uri" >/dev/null 2>&1
  generation=$(gcloud storage objects describe "$uri" --format='value(generation)')
  sha=$(sha256sum "$file")
  inputs+=(--input "$base=$object#$generation@${sha%% *}")
done
set +e
bash "$I/runner-303748f9/legion-remote-test.sh" --ref "$ref" --out "$out/$name.log" \
  --title "INFRA-9373 $name ${ref:0:8}" --class build-nosandbox-spot --artifacts /work/out \
  "$@" "${inputs[@]}" --sh "$command" >"$out/$name.runner" 2>&1
status=$?
set -e
echo "$name exit=$status" | tee -a "$out/summary.txt"
exit "$status"
