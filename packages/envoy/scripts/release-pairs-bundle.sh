#!/usr/bin/env bash
set -euo pipefail

root=${RELEASE_PAIRS_BUNDLE_ROOT:-/bundle}
manifest=$root/manifest.json
contract_prefix='two-build transition case: '
test_setting='is a setting of dispatchd-test, the build with -tags testhooks, and this build refuses it'

usage() {
  cat >&2 << 'EOF'
usage: release-pairs-bundle.sh prepare <image>@sha256:<digest> <directory>
       release-pairs-bundle.sh run <set> <directory> <record file>
       release-pairs-bundle.sh manifest [<set>]

The release pairs test bundle holds the compiled two-build tests of one release N. This driver is
an image of its own, versioned apart from the tests it runs. It tests N beside an older build M,
which is a published image, never a build from source.

prepare  copies the image of M into <directory> and writes there INDEX_DIGEST (the digest asked
         for), MANIFEST_DIGEST (the digest of the platform manifest it took), COMMIT (the image's
         org.opencontainers.image.revision label) and build/ (the files of the build). It reads the
         registry, so it runs before the test run, outside the network-free container. It refuses a
         reference that is not <image>@sha256:<64 hex>.
run      runs the cases of <set> (full or transition) that the manifest marks `bundle`, beside the
         build in <directory>, and writes the record to <record file>. It makes no network call and
         reads no credential: the directory comes from prepare. It refuses a directory with no
         INDEX_DIGEST, so a build from source cannot take the place of a published image, and it
         fails when the commit the tests loaded is not the one the image's label gives. Each case
         writes its name (contract.Ran), and a case of the set whose name no log holds fails the
         run. A case that the published executable refuses a test setting for fails the run and is
         named for the manifest's `source-only` list; it is never skipped in silence.
manifest prints the bundle's manifest, or the cases of one set as <case> <kind> <reason>.

A container cannot read its own digest, so run takes the digests of the two images it runs from
the caller: RELEASE_PAIRS_DRIVER_DIGEST (the driver's image) and RELEASE_PAIRS_BUNDLE_DIGEST (the
bundle's image), each sha256:<64 hex>, and it refuses to run without them.

The record holds the same fields as a pair leg of .github/scripts/release-pairs.sh, and names as
well the case set it ran (`bundle` cases and the `source-only` cases it left to the Legion leg),
and each input with its role, media type, index digest and platform manifest digest: the
candidate (N's published image, from the manifest), the driver, the bundle and the build of M.
EOF
  exit 2
}

fail() {
  echo "release-pairs-bundle: $*" >&2
  exit 1
}

read_manifest() {
  [[ -f $manifest ]] || fail "this bundle holds no $manifest"
  jq -e '(.commit | test("^[0-9a-f]{40}$")) and (.sets | type == "object") and
    (.inputs | type == "array" and length > 0) and
    all(.inputs[]; (.role | type == "string") and (.media_type | type == "string") and
      (.index_digest | test("^sha256:[0-9a-f]{64}$")))' "$manifest" > /dev/null 2>&1 ||
    fail "$manifest gives no release commit, sets and inputs with a role, a media type and a digest"
  jq -e '[.inputs[] | select(.role == "candidate")] | length == 1' "$manifest" > /dev/null 2>&1 ||
    fail "$manifest names no candidate input, so a record of it would not say which build of N it ran"
}

set_cases() {
  jq -e --arg set "$1" '.sets[$set] // empty |
    if (type == "array" and length > 0 and all(.[]; .kind == "bundle" or .kind == "source-only"))
    then . else error("no case") end' "$manifest" > /dev/null 2>&1 ||
    fail "$manifest holds no case of the $1 set with a kind of bundle or source-only"
  jq -r --arg set "$1" '.sets[$set][] | [.case, .kind, (.binary // ""), (.reason // "")] | join("\u001f")' "$manifest"
}

digest_of() {
  printf 'sha256:%s\n' "$(sha256sum "$1" | cut -d' ' -f1)"
}

prepare() {
  local reference=$1 directory=$2 index label layer
  [[ $reference =~ ^([^@]+)@(sha256:[0-9a-f]{64})$ ]] ||
    fail "give the build as <image>@sha256:<64 hex>, a published image by digest, not '$reference'"
  index=${BASH_REMATCH[2]}
  mkdir -p "$directory"
  skopeo copy --override-os linux "docker://$reference" "dir:$directory/image" ||
    fail "skopeo could not copy $reference"
  label=$(skopeo inspect "dir:$directory/image" | jq -r '.Labels["org.opencontainers.image.revision"] // ""') ||
    fail "skopeo could not read the labels of $reference"
  [[ $label =~ ^[0-9a-f]{40}$ ]] ||
    fail "$reference gives no org.opencontainers.image.revision of a commit, so its build is unknown"
  mkdir -p "$directory/build"
  while read -r layer; do
    tar -C "$directory/build" -xf "$directory/image/${layer#sha256:}" ||
      fail "the layer $layer of $reference did not unpack into $directory/build"
  done < <(jq -r '.layers[].digest' "$directory/image/manifest.json")
  printf '%s\n' "$index" > "$directory/INDEX_DIGEST"
  digest_of "$directory/image/manifest.json" > "$directory/MANIFEST_DIGEST"
  printf '%s\n' "$label" > "$directory/COMMIT"
  echo "release-pairs-bundle: $reference is the build of commit $label"
}

read_build() {
  local directory=$1
  [[ -s $directory/INDEX_DIGEST ]] ||
    fail "$directory holds no INDEX_DIGEST, so it is no published image that prepare wrote, and this run would test a build from source"
  [[ -s $directory/MANIFEST_DIGEST ]] || fail "$directory holds no MANIFEST_DIGEST"
  [[ -s $directory/COMMIT ]] || fail "$directory holds no COMMIT, so the build it holds is unknown"
  [[ -d $directory/build ]] || fail "$directory holds no build directory"
  index=$(< "$directory/INDEX_DIGEST") platform=$(< "$directory/MANIFEST_DIGEST") commit=$(< "$directory/COMMIT")
  [[ $index =~ ^sha256:[0-9a-f]{64}$ ]] || fail "$directory/INDEX_DIGEST is no digest: $index"
  [[ $platform =~ ^sha256:[0-9a-f]{64}$ ]] || fail "$directory/MANIFEST_DIGEST is no digest: $platform"
  [[ $commit =~ ^[0-9a-f]{40}$ ]] || fail "$directory/COMMIT is no commit: $commit"
}

loaded_of() {
  sed -n 's/.* \(DISPATCH_[A-Z_]*_BUILD\) holds the build of commit \([0-9a-f]\{40\}\)$/\1 \2/p' "$1" |
    sort -u | jq -Rn '[inputs | split(" ") | {key: .[0], value: .[1]}] | group_by(.key) |
      map({key: .[0].key, value: map(.value)}) | from_entries'
}

run_set() {
  local set=$1 directory=$2 record=$3 index platform commit case kind binary reason log status work
  local -a failed=()
  read_manifest
  [[ $set == full || $set == transition ]] || usage
  local role_digest
  for role_digest in RELEASE_PAIRS_DRIVER_DIGEST RELEASE_PAIRS_BUNDLE_DIGEST; do
    [[ ${!role_digest-} =~ ^sha256:[0-9a-f]{64}$ ]] ||
      fail "$role_digest gives no digest of the image this run comes from, so its record could not name it"
  done
  read_build "$directory"
  work=$(mktemp -d)
  trap 'rm -rf -- "$work"' RETURN
  : > "$work/cases"
  : > "$work/source-only"
  set_cases "$set" > "$work/set"
  while IFS=$'\037' read -r case kind binary reason; do
    [[ -n $case ]] || continue
    if [[ $kind == source-only ]]; then
      jq -cn --arg case "$case" --arg reason "$reason" '{case: $case, reason: $reason}' >> "$work/source-only"
      continue
    fi
    log=$work/$case.log
    if [[ -z $binary || ! -x $root/$binary ]]; then
      failed+=("$case (the bundle holds no runnable ${binary:-binary})")
      jq -cn --arg case "$case" '{case: $case, status: "absent", loaded: {}}' >> "$work/cases"
      continue
    fi
    status=passed
    DISPATCH_PREVIOUS_BUILD=$directory/build "$root/$binary" -test.v > "$log" 2>&1 || status=failed
    if grep -qF -- "$test_setting" "$log"; then
      failed+=("$case needs a test setting that the published executable refuses, so the manifest lists it source-only, not bundle")
      status=refused
    elif ! grep -qF -- "$contract_prefix$case" "$log"; then
      failed+=("$case (its log holds no case line, so the case did not run)")
      status=absent
    elif [[ $status == failed ]]; then
      failed+=("$case (the test failed)")
    fi
    jq -cn --arg case "$case" --arg status "$status" --argjson loaded "$(loaded_of "$log")" \
      '{case: $case, status: $status, loaded: $loaded}' >> "$work/cases"
  done < "$work/set"
  local loaded
  while read -r loaded; do
    [[ -z $loaded || $loaded == "$commit" ]] ||
      fail "a test loaded the build of commit $loaded, and $index is the build of commit $commit"
  done < <(jq -r '.loaded.DISPATCH_PREVIOUS_BUILD // [] | .[]' "$work/cases" | sort -u)
  jq -cs --arg set "$set" --arg commit "$commit" --arg index "$index" --arg platform "$platform" \
    --arg conclusion "$([[ ${#failed[@]} -eq 0 ]] && echo success || echo failure)" \
    --arg driver "$RELEASE_PAIRS_DRIVER_DIGEST" --arg bundle "$RELEASE_PAIRS_BUNDLE_DIGEST" \
    --slurpfile manifest "$manifest" --slurpfile only "$work/source-only" \
    '{set: $set, commit: $commit, tested: $manifest[0].commit, conclusion: $conclusion, source: "bundle",
      case_set: {bundle: [.[].case], source_only: $only},
      inputs: ($manifest[0].inputs + [{role: "driver", media_type: "image", index_digest: $driver},
        {role: "bundle", media_type: "image", index_digest: $bundle},
        {role: "previous", media_type: "image", index_digest: $index, manifest_digest: $platform, commit: $commit}]),
      loaded: {DISPATCH_PREVIOUS_BUILD: ([.[].loaded.DISPATCH_PREVIOUS_BUILD // [] | .[]] | unique)},
      cases: ., failures: $ARGS.positional}' \
    --args ${failed[@]+"${failed[@]}"} < "$work/cases" > "$record"
  ((${#failed[@]} == 0)) || fail "the $set set failed beside $commit ($index): $(printf '%s; ' "${failed[@]}")"
  echo "release-pairs-bundle: the $set set passed beside $commit ($index)"
}

case ${1-} in
  prepare) (($# == 3)) || usage; prepare "$2" "$3" ;;
  run) (($# == 4)) || usage; run_set "$2" "$3" "$4" ;;
  manifest)
    read_manifest
    case $# in
      1) jq . "$manifest" ;;
      2) set_cases "$2" | awk -F '\037' '{ print $1, $2, $4 }' ;;
      *) usage ;;
    esac
    ;;
  *) usage ;;
esac
