#!/usr/bin/env bash
# Runs the selection-cost and block-place timings of two Dispatch builds in Kubernetes Jobs and
# prints their medians and verdicts. README.md in this directory says what it measures, what it
# needs and how to read its answer.
#
#   drive.sh --site <site.json> --out <directory> --fixed <commit> --base <commit> [--specs <commit>]
#
# --fixed and --base name the two builds compared; --specs names the commit whose browser rows,
# harness and server binaries run the cases (default: --fixed). Each must be a full commit id that
# this checkout holds or can fetch from origin. KUBECONFIG must reach the cluster the site file's
# namespace is in, where each Job is created.
#
# Exit 0 when every verdict passes, 3 when a verdict that has its readings fails, 1 when none fails
# but a Job failed or a reading is missing, and 2 for a refused argument, site file, checkout or
# manifest.
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
refuse() {
  echo "drive.sh: $*" >&2
  exit 2
}
fail() {
  echo "drive.sh: $*" >&2
  exit 1
}
log() { printf '%s %s\n' "$(date -u +%FT%TZ)" "$*" >&2; }

site="" out="" fixed="" base="" specs=""
while [ $# -gt 0 ]; do
  case "$1" in
    --site | --out | --fixed | --base | --specs)
      [ $# -ge 2 ] || refuse "$1 needs a value"
      declare "${1#--}=$2"
      shift 2
      ;;
    *) refuse "unknown argument $1 (see the header of $0)" ;;
  esac
done
if [ -z "$site" ] || [ -z "$out" ] || [ -z "$fixed" ] || [ -z "$base" ]; then
  refuse "--site, --out, --fixed and --base are required"
fi
specs=${specs:-$fixed}
for tool in git jq kubectl curl tar sha256sum node; do
  command -v "$tool" > /dev/null || refuse "$tool is not on PATH"
done
[ -n "${KUBECONFIG:-}" ] || refuse "KUBECONFIG must name the kubeconfig of the cluster the Jobs run in"
[ -f "$site" ] || refuse "no site file $site"
jq -e '
  (.namespace | type == "string" and length > 0) and
  (.bucket | type == "string" and length > 0) and
  (.input_prefix | type == "string" and endswith("/")) and
  (.output_prefix | type == "string" and endswith("/")) and
  (.name_prefix | type == "string" and test("^[a-z0-9]([a-z0-9-]*-)?$")) and
  ((.build_job // {}) | type == "object") and ((.browser_job // {}) | type == "object")
' "$site" > /dev/null || refuse "$site needs namespace, bucket, input_prefix and output_prefix ending in /, name_prefix, and objects build_job and browser_job if given (README.md)"
if [ -e "$out" ] && [ -n "$(ls -A "$out")" ]; then refuse "$out is not empty"; fi
namespace=$(jq -r .namespace "$site")
name_prefix=$(jq -r .name_prefix "$site")
BUCKET=$(jq -r .bucket "$site")
export BUCKET

repo=$(git -C "$here" rev-parse --show-toplevel)
[ -z "$(git -C "$repo" status --porcelain -- "$here")" ] ||
  refuse "$here holds uncommitted changes: run the driver as a commit holds it"
driver=$(git -C "$repo" rev-parse HEAD)
resolve() {
  [[ "$1" =~ ^[0-9a-f]{40}$ ]] || refuse "$1 is not a full commit id"
  git -C "$repo" cat-file -e "$1^{commit}" 2> /dev/null ||
    git -C "$repo" fetch --quiet --no-tags origin "$1" ||
    refuse "neither this checkout nor origin holds $1"
  git -C "$repo" cat-file -e "$1^{commit}" 2> /dev/null || refuse "origin answered without $1"
}
for commit in "$fixed" "$base" "$specs"; do resolve "$commit"; done
for path in packages/dispatch/e2e/selection-in-view-cost.e2e.ts packages/dispatch/e2e/block-places.e2e.ts \
  packages/dispatch/e2e/big-document.ts .github/workflows/dispatch-browser.yaml; do
  git -C "$repo" cat-file -e "$specs:$path" 2> /dev/null || refuse "$specs holds no $path"
done
image=$(git -C "$repo" show "$specs:.github/workflows/dispatch-browser.yaml" |
  awk '/^  alone:$/ {on = 1; next} on && /^  [a-z][a-z0-9-]*:$/ {exit} on && $1 == "image:" {print $2; exit}')
[[ "$image" =~ ^ghcr\.io/cybermonklabs/legion/ci@sha256:[0-9a-f]{64}$ ]] ||
  refuse "$specs's dispatch-browser.yaml names no image for its alone job"
declare -A commits=([fixed]="$fixed" [base]="$base")
[ "$specs" = "$fixed" ] || [ "$specs" = "$base" ] || commits[specs]=$specs
bins_from=specs
for name in fixed base; do [ "${commits[$name]}" = "$specs" ] && bins_from=$name && break; done

# manifest <template> <site key> <generateName> <script...>: the template, merged with the site
# file's object for that Job, with the namespace, the name, the script, the bucket and the tools
# archive set.
manifest() {
  local template=$1 key=$2 name=$3
  shift 3
  jq --slurpfile site "$site" --arg key "$key" --arg ns "$namespace" --arg name "$name" \
    --arg bucket "$BUCKET" --arg script "$(cat "$@")" \
    --arg to "$tools_object" --arg tg "$tools_generation" --arg ts "$tools_sha" '
    . * ($site[0][$key] // {})
    | .metadata.namespace = $ns | .metadata.generateName = $name
    | .spec.template.spec.containers[0].args = [$script]
    | .spec.template.spec.containers[0].env += [
      {name: "BUCKET", value: $bucket}, {name: "TOOLS_OBJECT", value: $to},
      {name: "TOOLS_GENERATION", value: $tg}, {name: "TOOLS_SHA256", value: $ts}
    ]
  ' "$here/$template"
}
build_manifest() {
  manifest job-build.json build_job "${name_prefix}build-" "$here/common.sh" "$here/job-build.sh" |
    jq --arg image "$image" --arg sources "${sources# }" --arg bins "$bins_from" \
      --arg out "${out_prefix}build/" '
      .spec.template.spec.containers[0].image = $image
      | .spec.template.spec.containers[0].env += [
        {name: "OUTPUT_PREFIX", value: $out}, {name: "SOURCES", value: $sources},
        {name: "BINS_FROM", value: $bins}
      ]'
}
browser_manifest() {
  manifest job-browser.json browser_job "${name_prefix}browser-" "$here/common.sh" "$here/job-browser.sh" |
    jq --arg image "$image" --arg builds "${builds# }" --arg out "${out_prefix}browser/" \
      --arg so "$specs_object" --arg sg "$specs_generation" --arg ss "$specs_sha" '
      .spec.template.spec.containers[0].image = $image
      | .spec.template.spec.containers[0].env += [
        {name: "OUTPUT_PREFIX", value: $out}, {name: "BUILDS", value: $builds},
        {name: "SPECS_OBJECT", value: $so}, {name: "SPECS_GENERATION", value: $sg},
        {name: "SPECS_SHA256", value: $ss}
      ]'
}
# The server's dry run of both Jobs, with placeholder inputs, so that a manifest the cluster
# refuses stops the run before it stages or creates anything.
tools_object=dry-run tools_generation=0 tools_sha=dry-run sources="" builds="" out_prefix=dry-run/
specs_object=dry-run specs_generation=0 specs_sha=dry-run
for kind in build browser; do
  if ! answer=$("${kind}_manifest" | kubectl -n "$namespace" create --dry-run=server -o name -f - 2>&1); then
    refuse "the cluster refuses the $kind Job: $answer"
  fi
done

mkdir -p "$out/stage" "$out/cases"
out=$(cd "$out" && pwd)
run=$(date -u +%Y%m%dT%H%M%SZ)
in_prefix="$(jq -r .input_prefix "$site")$run/"
out_prefix="$(jq -r .output_prefix "$site")$run/"
# stage <file> <object>: puts the file and answers "<object>:<generation>:<sha256>".
stage() {
  local generation
  generation=$("$here/gcs.sh" put "$1" "$2" | awk '{print $2}')
  [ -n "$generation" ] || fail "the bucket answered no generation for $2"
  printf '%s:%s:%s' "$2" "$generation" "$(sha256sum "$1" | awk '{print $1}')"
}
sources=""
specs_entry=""
for name in "${!commits[@]}"; do
  log "staging $name ${commits[$name]}"
  git -C "$repo" archive --format=tar.gz -o "$out/stage/$name.tar.gz" "${commits[$name]}"
  entry=$(stage "$out/stage/$name.tar.gz" "$in_prefix$name-src.tar.gz")
  sources="$sources $name:$entry:${commits[$name]}"
  [ "${commits[$name]}" = "$specs" ] && specs_entry=$entry
done
tar -C "$here" -czf "$out/stage/tools.tar.gz" .
tools_entry=$(stage "$out/stage/tools.tar.gz" "${in_prefix}tools.tar.gz")
IFS=: read -r tools_object tools_generation tools_sha <<< "$tools_entry"
IFS=: read -r specs_object specs_generation specs_sha <<< "$specs_entry"

# create <manifest file>: creates the Job and answers its name.
create() {
  kubectl -n "$namespace" create -o name -f "$1" | sed 's,^job.batch/,,'
}
# wait_job <job> <seconds>: answers 0 once the Job is Complete, 1 once it Failed or the time ran out.
wait_job() {
  local deadline=$(($(date +%s) + $2)) types
  while :; do
    types=$(kubectl -n "$namespace" get "job/$1" -o jsonpath='{.status.conditions[?(@.status=="True")].type}' 2> /dev/null || true)
    case " $types " in
      *" Complete "*) return 0 ;;
      *" Failed "*) return 1 ;;
    esac
    [ "$(date +%s)" -lt "$deadline" ] || return 1
    sleep 30
  done
}
# pod_of <prefix>: the pod directory under the prefix whose result.txt starts with exit=0, else the
# last pod directory that wrote one; answers it and whether it passed.
pod_of() {
  local pod chosen="" passed=no
  for pod in $("$here/gcs.sh" list "$1" | awk '$1 ~ /\/result\.txt$/ {print $1}' | sort); do
    "$here/gcs.sh" get "$pod" "$out/result.txt"
    chosen=$(dirname "$pod")
    if [ "$(cut -d' ' -f1 < "$out/result.txt")" = exit=0 ]; then passed=yes && break; fi
  done
  printf '%s %s' "$chosen" "$passed"
}

log "build Job in $image: sources$sources, server binaries from $bins_from"
build_manifest > "$out/job-build.json"
build_job=$(create "$out/job-build.json")
[ -n "$build_job" ] || fail "the cluster created no build Job"
log "build Job $build_job created"
wait_job "$build_job" 7200 || log "build Job $build_job did not complete"
read -r build_pod build_passed <<< "$(pod_of "${out_prefix}build/")"
[ "$build_passed" = yes ] || fail "build Job $build_job wrote no passing result under ${out_prefix}build/ (last pod: ${build_pod:-none})"
"$here/gcs.sh" list "$build_pod/" > "$out/build-objects.txt"
builds=""
for name in dist-fixed dist-fixed-timed dist-base dist-base-timed sources-fixed dispatch-bins; do
  generation=$(awk -v o="$build_pod/$name.tar.gz" '$1 == o {print $2}' "$out/build-objects.txt")
  [ -n "$generation" ] || fail "the build Job wrote no $name.tar.gz"
  "$here/gcs.sh" get "$build_pod/$name.tar.gz.sha256" "$out/stage/$name.sha256"
  builds="$builds $name:$build_pod/$name.tar.gz:$generation:$(awk '{print $1}' "$out/stage/$name.sha256")"
done

log "browser Job in $image"
browser_manifest > "$out/job-browser.json"
browser_job=$(create "$out/job-browser.json")
[ -n "$browser_job" ] || fail "the cluster created no browser Job"
log "browser Job $browser_job created"
wait_job "$browser_job" 14400 || log "browser Job $browser_job did not complete"
read -r browser_pod browser_passed <<< "$(pod_of "${out_prefix}browser/")"
[ -n "$browser_pod" ] || fail "browser Job $browser_job wrote no result under ${out_prefix}browser/"
"$here/gcs.sh" get "$browser_pod/cases-final.tar.gz" "$out/cases-final.tar.gz"
tar -C "$out/cases" -xzf "$out/cases-final.tar.gz"
jq -n --arg driver "$driver" --arg fixed "$fixed" --arg base "$base" --arg specs "$specs" \
  --arg image "$image" --arg run "$run" --arg build_job "$build_job" --arg build_pod "$build_pod" \
  --arg browser_job "$browser_job" --arg browser_pod "$browser_pod" --arg builds "${builds# }" \
  --arg sources "${sources# }" --arg tools "$tools_entry" \
  '{driver: $driver, fixed: $fixed, base: $base, specs: $specs, image: $image, run: $run,
    build_job: $build_job, build_pod: $build_pod, browser_job: $browser_job,
    browser_pod: $browser_pod, sources: $sources, builds: $builds, tools: $tools}' > "$out/run.json"
[ "$browser_passed" = yes ] || fail "browser Job $browser_job failed; its cases are in $out/cases"
rc=0
node "$here/analyze.mjs" "$out/cases" | tee "$out/summary.txt" || rc=${PIPESTATUS[0]}
exit "$rc"
