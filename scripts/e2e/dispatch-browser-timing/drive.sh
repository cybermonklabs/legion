#!/usr/bin/env bash
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=/dev/null # gcs.sh beside this file, the one bucket client
. "$here/gcs.sh"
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
for tool in git jq kubectl curl tar sha256sum node python3; do
  command -v "$tool" > /dev/null || refuse "$tool is not on PATH"
done
[ -n "${KUBECONFIG:-}" ] || refuse "KUBECONFIG must name the kubeconfig of the cluster the Jobs run in"
[ -f "$site" ] || refuse "no site file $site"
jq -e '
  (.namespace | type == "string" and length > 0) and
  (.bucket | type == "string" and length > 0) and
  (.input_prefix | type == "string" and test("^[A-Za-z0-9._/-]+/$")) and
  (.output_prefix | type == "string" and test("^[A-Za-z0-9._/-]+/$")) and
  (.name_prefix | type == "string" and test("^[a-z0-9]([a-z0-9-]*-)?$")) and
  ((.build_job // {}) | type == "object") and ((.browser_job // {}) | type == "object")
' "$site" > /dev/null ||
  refuse "$site needs namespace, bucket, input_prefix and output_prefix of letters, digits, '.', '_', '-' and '/' ending in /, name_prefix, and objects build_job and browser_job if given (scripts/e2e/docs/dispatch-browser-timing.md)"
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
image=$(PYTHONDONTWRITEBYTECODE=1 python3 -c 'import sys; sys.path.insert(0, sys.argv[1]); from ci_images import canonical_reference; print(canonical_reference(sys.argv[2]))' \
  "$here/../../../.github/scripts" "$image")
[[ "$image" =~ ^ghcr\.io/cybermonklabs/legion/ci@sha256:[0-9a-f]{64}$ ]] ||
  refuse "$specs's dispatch-browser.yaml names no image for its alone job"
declare -A commits=([fixed]="$fixed" [base]="$base")
[ "$specs" = "$fixed" ] || [ "$specs" = "$base" ] || commits[specs]=$specs
bins_from=specs
for name in fixed base; do [ "${commits[$name]}" = "$specs" ] && bins_from=$name && break; done

manifest() {
  local template=$1 key=$2 name=$3 tools=$4 prefix=$5
  shift 5
  jq --slurpfile site "$site" --arg key "$key" --arg ns "$namespace" --arg name "$name" \
    --arg image "$image" --arg script "$(cat "$here/gcs.sh" "$here/common.sh" "$@")" \
    --arg bucket "$BUCKET" --arg tools "$tools" --arg out "$prefix" '
    . * ($site[0][$key] // {})
    | .metadata.namespace = $ns | .metadata.generateName = $name
    | .spec.template.spec.containers[0].image = $image
    | .spec.template.spec.containers[0].args = [$script]
    | .spec.template.spec.containers[0].env += [
      {name: "BUCKET", value: $bucket}, {name: "TOOLS", value: $tools},
      {name: "OUTPUT_PREFIX", value: $out}
    ]
  ' "$here/$template"
}
build_manifest() {
  manifest job-build.json build_job "${name_prefix}build-" "$1" "$3" "$here/job-build.sh" |
    jq --arg sources "$2" --arg bins "$bins_from" '
      .spec.template.spec.containers[0].env += [
        {name: "SOURCES", value: $sources}, {name: "BINS_FROM", value: $bins}
      ]'
}
browser_manifest() {
  manifest job-browser.json browser_job "${name_prefix}browser-" "$1" "$4" "$here/job-browser.sh" |
    jq --arg specs "$2" --arg builds "$3" '
      .spec.template.spec.containers[0].env += [
        {name: "SPECS", value: $specs}, {name: "BUILDS", value: $builds}
      ]'
}
placeholder=dry-run:0:dry-run
if ! answer=$(build_manifest "$placeholder" "" dry-run/ |
  kubectl -n "$namespace" create --dry-run=server -o name -f - 2>&1); then
  refuse "the cluster refuses the build Job: $answer"
fi
if ! answer=$(browser_manifest "$placeholder" "$placeholder" "" dry-run/ |
  kubectl -n "$namespace" create --dry-run=server -o name -f - 2>&1); then
  refuse "the cluster refuses the browser Job: $answer"
fi

set -E
trap 'exit 1' ERR
mkdir -p "$out/stage" "$out/cases"
out=$(cd "$out" && pwd)
run=$(date -u +%Y%m%dT%H%M%SZ)
in_prefix="$(jq -r .input_prefix "$site")$run/"
out_prefix="$(jq -r .output_prefix "$site")$run/"
stage() {
  local generation
  generation=$(gcs_put "$1" "$2" | awk '{print $2}')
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
sources=${sources# }
git -C "$repo" archive --format=tar.gz -o "$out/stage/tools.tar.gz" "$driver:scripts/e2e/dispatch-browser-timing"
tools_entry=$(stage "$out/stage/tools.tar.gz" "${in_prefix}tools.tar.gz")

create() {
  kubectl -n "$namespace" create -o name -f "$1" | sed 's,^job.batch/,,'
}
wait_job() {
  local deadline=$(($(date +%s) + $2)) types
  while :; do
    types=$(kubectl -n "$namespace" get "job/$1" -o jsonpath='{.status.conditions[?(@.status=="True")].type}' 2> /dev/null || true)
    case " $types " in
      *" Complete "*) return 0 ;;
      *" Failed "*) return 1 ;;
    esac
    if [ "$(date +%s)" -ge "$deadline" ]; then
      log "Job $1 did not finish within $2 s; deleting it"
      kubectl -n "$namespace" delete "job/$1" --wait=false > /dev/null || log "the cluster did not delete Job $1"
      return 1
    fi
    sleep 30
  done
}
pod_of() {
  local object generation
  pod="" passed=no
  while read -r object generation _; do
    gcs_get "$object" "$out/result.txt" "$generation"
    pod=$(dirname "$object")
    if [ "$(cut -d' ' -f1 < "$out/result.txt")" = exit=0 ]; then passed=yes && break; fi
  done < <(awk '$1 ~ /\/result\.txt$/' "$1" | sort)
}
generation_of() { awk -v o="$2" '$1 == o {print $2}' "$1"; }

log "build Job in $image: sources $sources, server binaries from $bins_from"
build_manifest "$tools_entry" "$sources" "${out_prefix}build/" > "$out/job-build.json"
build_job=$(create "$out/job-build.json")
[ -n "$build_job" ] || fail "the cluster created no build Job"
log "build Job $build_job created"
wait_job "$build_job" 7200 || log "build Job $build_job did not complete"
gcs_list "${out_prefix}build/" > "$out/build-objects.txt"
pod_of "$out/build-objects.txt"
build_pod=$pod build_passed=$passed
[ "$build_passed" = yes ] || fail "build Job $build_job wrote no passing result under ${out_prefix}build/ (last pod: ${build_pod:-none})"
builds=""
for name in dist-fixed dist-fixed-timed dist-base dist-base-timed sources-fixed dispatch-bins; do
  generation=$(generation_of "$out/build-objects.txt" "$build_pod/$name.tar.gz")
  [ -n "$generation" ] || fail "the build Job wrote no $name.tar.gz"
  sha_generation=$(generation_of "$out/build-objects.txt" "$build_pod/$name.tar.gz.sha256")
  [ -n "$sha_generation" ] || fail "the build Job wrote no $name.tar.gz.sha256"
  gcs_get "$build_pod/$name.tar.gz.sha256" "$out/stage/$name.sha256" "$sha_generation"
  builds="$builds $name:$build_pod/$name.tar.gz:$generation:$(awk '{print $1}' "$out/stage/$name.sha256")"
done
builds=${builds# }

log "browser Job in $image"
browser_manifest "$tools_entry" "$specs_entry" "$builds" "${out_prefix}browser/" > "$out/job-browser.json"
browser_job=$(create "$out/job-browser.json")
[ -n "$browser_job" ] || fail "the cluster created no browser Job"
log "browser Job $browser_job created"
wait_job "$browser_job" 14400 || log "browser Job $browser_job did not complete"
gcs_list "${out_prefix}browser/" > "$out/browser-objects.txt"
pod_of "$out/browser-objects.txt"
browser_pod=$pod browser_passed=$passed
[ -n "$browser_pod" ] || fail "browser Job $browser_job wrote no result under ${out_prefix}browser/"
generation=$(generation_of "$out/browser-objects.txt" "$browser_pod/cases-final.tar.gz")
[ -n "$generation" ] || fail "browser Job $browser_job wrote no cases-final.tar.gz"
gcs_get "$browser_pod/cases-final.tar.gz" "$out/cases-final.tar.gz" "$generation"
tar -C "$out/cases" -xzf "$out/cases-final.tar.gz"
jq -n --arg driver "$driver" --arg fixed "$fixed" --arg base "$base" --arg specs "$specs" \
  --arg image "$image" --arg run "$run" --arg build_job "$build_job" --arg build_pod "$build_pod" \
  --arg browser_job "$browser_job" --arg browser_pod "$browser_pod" --arg builds "$builds" \
  --arg sources "$sources" --arg tools "$tools_entry" \
  '{driver: $driver, fixed: $fixed, base: $base, specs: $specs, image: $image, run: $run,
    build_job: $build_job, build_pod: $build_pod, browser_job: $browser_job,
    browser_pod: $browser_pod, sources: $sources, builds: $builds, tools: $tools}' > "$out/run.json"
[ "$browser_passed" = yes ] || fail "browser Job $browser_job failed; its cases are in $out/cases"
rc=0
node "$here/analyze.mjs" "$out/cases" | tee "$out/summary.txt" || rc=${PIPESTATUS[0]}
exit "$rc"
