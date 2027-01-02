#!/usr/bin/env bash
set -euo pipefail

root=${RELEASE_PAIRS_BUNDLE_ROOT:-/bundle}
manifest=$root/manifest.json
contract_prefix='two-build transition case: '
test_setting='is a setting of dispatchd-test, the build with -tags testhooks, and this build refuses it'
digest_pattern='^sha256:[0-9a-f]{64}$'
commit_pattern='^[0-9a-f]{40}$'
release_pattern='^legion-envoy-v[0-9]+\.[0-9]+\.[0-9]+$'
image_executable=usr/local/bin/envoy-dispatch
image_web=srv/dispatch-web
fixture_source=packages/envoy/internal/dispatch
fixture_parts=(pmdoc/testdata/corpus pmdoc/schema/blocks.json text/testdata)

usage() {
  cat >&2 << 'EOF'
usage: release-pairs-bundle.sh prepare <role> <image>@sha256:<digest> <os>/<arch> <directory>
       release-pairs-bundle.sh run <set> <direction> <candidate directory> <previous directory> <record file> <case>...
       release-pairs-bundle.sh fixtures <git directory> <directory> <commit>...
       release-pairs-bundle.sh driver-for <release> <drivers file>
       release-pairs-bundle.sh manifest [<set>]

The release pairs test bundle holds the compiled two-build tests of one release N. This driver is
an image of its own, versioned apart from the tests it runs. A run tests two published images: the
candidate (N) and the previous build (M), each by digest. A build from source never takes the
place of either.

prepare     copies the image of one role (candidate or previous) for one platform into <directory>
            and writes there ROLE, INDEX_DIGEST (the digest asked for), MANIFEST_DIGEST (the digest
            of the platform manifest it took), COMMIT (the org.opencontainers.image.revision label),
            RELEASE (the org.opencontainers.image.version label, or empty), PLATFORM and build/ (the
            files of the image). A published Envoy image holds the server at
            /usr/local/bin/envoy-dispatch and the web app at /srv/dispatch-web: prepare links them
            as envoy-dispatch and web, and writes EXECUTABLE_SHA256, the digest of the server file.
            It reads the registry, so it runs before the test run, outside the network-free
            container. It refuses a reference that is not <image>@sha256:<64 hex>, an image whose
            configuration gives another platform than the one asked for, and an image with no server
            or no web app.
run         runs the cases of <set> (full or transition) that the manifest marks `bundle` and lists for
            <direction>: forward (the previous build serves first and the candidate steps in) or
            rollback (the candidate serves first and the previous build serves after it). A case
            that the manifest lists for the other direction alone does not start. Each <case> names
            a case this run must start, from the caller's own list for <direction>, apart from the
            manifest.
            It makes no network call and reads no credential. It refuses:
            - a run with no <case>, whose result would be UNKNOWN, never a pass;
            - a <case> that the manifest does not list as a `bundle` case of <set> for <direction>;
            - a run that would start no case, since an empty run is a failure, not a pass;
            - a directory with no INDEX_DIGEST, which no prepare wrote, so a build from source;
            - a directory that prepare wrote for the other role;
            - an image of another platform than this run's (RELEASE_PAIRS_PLATFORM, else the host's);
            - a candidate that is not the build and the digest this bundle was built for;
            - a previous build of a release the manifest does not list as compatible;
            - a build whose commit has no fixtures in the bundle.
            Each case runs its binary with -test.run '^<case>$' and DISPATCH_CANDIDATE_BUILD,
            DISPATCH_PREVIOUS_BUILD (the two prepared directories) and DISPATCH_PAIR_FIXTURES. Each
            case writes its name (contract.Ran), and a case whose log holds no name fails the run,
            as does a case that skipped a part. A case that the published executable refuses a test
            setting for fails the run and is named for the manifest's `source-only` list. The log of
            each case goes to <record file without .json>.logs/<case>.log.
fixtures    writes, for each <commit>, the test fixtures of that commit's tree into
            <directory>/<commit>: pmdoc/testdata/corpus, pmdoc/schema/blocks.json and text/testdata
            of packages/envoy/internal/dispatch. A released image holds none, so the bundle carries
            them in fixtures/ for its own commit and each compatible release's.
driver-for  prints the one driver of <drivers file> (one JSON object a line, {driver, releases})
            that names <release>. A release that no driver names has no compatible driver, and a
            build of its source does not stand in for it.
manifest    prints the bundle's manifest, or the cases of one set as <case> <kind> <directions> <reason>.

A container cannot read its own digest, so run takes the digests of the two images it runs from
the caller: RELEASE_PAIRS_DRIVER_DIGEST (the driver's image) and RELEASE_PAIRS_BUNDLE_DIGEST (the
bundle's image), each sha256:<64 hex>, and it refuses to run without them.

The record holds the same fields as a pair leg of .github/scripts/release-pairs.sh, and names as
well the direction, the platform, the cases the caller expected, the case set it ran (the `bundle`
cases of its direction and the `source-only` cases of its direction that it left to ordinary
source CI, which are no released-build coverage), and each input with its role, media type, index
digest and platform manifest digest.
EOF
  exit 2
}

fail() {
  echo "release-pairs-bundle: $*" >&2
  exit 1
}

read_manifest() {
  [[ -f $manifest ]] || fail "this bundle holds no $manifest"
  jq -e --arg d "$digest_pattern" --arg c "$commit_pattern" '(.commit | test($c)) and (.sets | type == "object") and
    (.inputs | type == "array" and length > 0) and
    all(.inputs[]; (.role | type == "string") and (.media_type | type == "string") and (.index_digest | test($d)))' \
    "$manifest" > /dev/null 2>&1 ||
    fail "$manifest gives no release commit, sets and inputs with a role, a media type and a digest"
  jq -e '[.inputs[] | select(.role == "candidate")] | length == 1' "$manifest" > /dev/null 2>&1 ||
    fail "$manifest names no candidate input, so a record of it would not say which build of N it ran"
  jq -e --arg c "$commit_pattern" --arg r "$release_pattern" '.compatible | type == "array" and length > 0 and
    all(.[]; (.release | test($r)) and (.commit | test($c)))' "$manifest" > /dev/null 2>&1 ||
    fail "$manifest names no older release this driver is compatible with, so it could test no older build"
}

set_cases() {
  jq -e --arg set "$1" '.sets[$set] // empty |
    if (type == "array" and length > 0 and all(.[]; (.kind == "bundle" or .kind == "source-only") and
      (.directions | type == "array" and length > 0 and all(.[]; . == "forward" or . == "rollback"))))
    then . else error("no case") end' "$manifest" > /dev/null 2>&1 ||
    fail "$manifest holds no case of the $1 set with a kind of bundle or source-only and a direction of forward or rollback"
  jq -r --arg set "$1" '.sets[$set][] |
    [.case, .kind, (.directions | join(",")), (.binary // ""), (.reason // "")] | join("\u001f")' "$manifest"
}

not_started() {
  local set=$1 direction=$2
  shift 2
  jq -r --arg set "$set" --arg direction "$direction" '.sets[$set] as $cases | $ARGS.positional[] as $want |
    ([$cases[] | select(.case == $want)] | first) as $row |
    if $row == null then "\($want) (the manifest lists no such case in the \($set) set)"
    elif all($row.directions[]; . != $direction) then "\($want) (the manifest lists it for \($row.directions | join(",")) alone)"
    elif $row.kind != "bundle" then "\($want) (the manifest lists it source-only)"
    else empty end' --args "$@" < "$manifest"
}

digest_of() {
  printf 'sha256:%s\n' "$(sha256sum "$1" | cut -d' ' -f1)"
}

host_platform() {
  local arch
  case $(uname -m) in
    x86_64 | amd64) arch=amd64 ;;
    aarch64 | arm64) arch=arm64 ;;
    *) arch=$(uname -m) ;;
  esac
  printf 'linux/%s\n' "$arch"
}

prepare() {
  local role=$1 reference=$2 platform=$3 directory=$4 index label release found layer
  [[ $role == candidate || $role == previous ]] || fail "give the role candidate or previous, not '$role'"
  [[ $reference =~ ^([^@]+)@(sha256:[0-9a-f]{64})$ ]] ||
    fail "give the $role as <image>@sha256:<64 hex>, a published image by digest, not '$reference'"
  index=${BASH_REMATCH[2]}
  [[ $platform =~ ^([a-z0-9]+)/([a-z0-9]+)$ ]] ||
    fail "give the platform as <os>/<arch>, such as linux/amd64, not '$platform'"
  mkdir -p "$directory"
  skopeo copy --override-os "${BASH_REMATCH[1]}" --override-arch "${BASH_REMATCH[2]}" \
    "docker://$reference" "dir:$directory/image" ||
    fail "skopeo could not copy $reference"
  skopeo inspect "dir:$directory/image" > "$directory/inspect.json" ||
    fail "skopeo could not read the configuration of $reference"
  found=$(jq -r '"\(.Os)/\(.Architecture)"' "$directory/inspect.json")
  [[ $found == "$platform" ]] ||
    fail "$reference gave the $found build, and this run asked for $platform, so it would not test the executable published for $platform"
  label=$(jq -r '.Labels["org.opencontainers.image.revision"] // ""' "$directory/inspect.json")
  [[ $label =~ $commit_pattern ]] ||
    fail "$reference gives no org.opencontainers.image.revision of a commit, so its build is unknown"
  release=$(jq -r '.Labels["org.opencontainers.image.version"] // ""' "$directory/inspect.json")
  mkdir -p "$directory/build"
  while read -r layer; do
    tar -C "$directory/build" -xf "$directory/image/${layer#sha256:}" ||
      fail "the layer $layer of $reference did not unpack into $directory/build"
  done < <(jq -r '.layers[].digest' "$directory/image/manifest.json")
  [[ -f $directory/build/$image_executable && -x $directory/build/$image_executable ]] ||
    fail "$reference holds no executable /$image_executable, so it is no Dispatch image"
  [[ -f $directory/build/$image_web/index.html ]] ||
    fail "$reference holds no /$image_web/index.html, so it is no Dispatch image"
  ln -sfn "build/$image_executable" "$directory/envoy-dispatch"
  ln -sfn "build/$image_web" "$directory/web"
  printf '%s\n' "$role" > "$directory/ROLE"
  printf '%s\n' "$index" > "$directory/INDEX_DIGEST"
  digest_of "$directory/image/manifest.json" > "$directory/MANIFEST_DIGEST"
  sha256sum "$directory/build/$image_executable" | cut -d' ' -f1 > "$directory/EXECUTABLE_SHA256"
  printf '%s\n' "$label" > "$directory/COMMIT"
  if [[ -e $directory/build/COMMIT ]]; then
    [[ $(tr -d '[:space:]' < "$directory/build/COMMIT") == "$label" ]] ||
      fail "$reference holds a COMMIT file of another commit than its revision label $label"
  else
    printf '%s\n' "$label" > "$directory/build/COMMIT"
  fi
  printf '%s\n' "$release" > "$directory/RELEASE"
  printf '%s\n' "$platform" > "$directory/PLATFORM"
  echo "release-pairs-bundle: the $role $reference is the $platform build of commit $label"
}

read_role() {
  local directory=$1 role=$2 name
  [[ -s $directory/INDEX_DIGEST ]] ||
    fail "$directory holds no INDEX_DIGEST, so it is no published image that prepare wrote, and this run would test a build from source as the $role"
  for name in ROLE MANIFEST_DIGEST COMMIT PLATFORM RELEASE; do
    [[ -f $directory/$name ]] || fail "$directory holds no $name, so prepare did not write it"
  done
  [[ -d $directory/build ]] || fail "$directory holds no build directory"
  [[ $(< "$directory/ROLE") == "$role" ]] ||
    fail "$directory holds the $(< "$directory/ROLE") image, and this run takes it as the $role"
  jq -cn --arg role "$role" --arg index "$(< "$directory/INDEX_DIGEST")" \
    --arg platform_digest "$(< "$directory/MANIFEST_DIGEST")" --arg commit "$(< "$directory/COMMIT")" \
    --arg platform "$(< "$directory/PLATFORM")" --arg release "$(< "$directory/RELEASE")" \
    --arg d "$digest_pattern" --arg c "$commit_pattern" '
    if ($index | test($d)) and ($platform_digest | test($d)) and ($commit | test($c)) then
      {role: $role, media_type: "image", index_digest: $index, manifest_digest: $platform_digest,
        commit: $commit, platform: $platform} + (if $release == "" then {} else {release: $release} end)
    else error("wrong form") end' 2> /dev/null ||
    fail "$directory holds a digest or a commit of the wrong form"
}

loaded_of() {
  sed -n 's/.* \(DISPATCH_[A-Z_]*_BUILD\) holds the build of commit \([0-9a-f]\{40\}\)$/\1 \2/p' "$1" |
    sort -u | jq -Rn '[inputs | split(" ") | {key: .[0], value: .[1]}] | group_by(.key) |
      map({key: .[0].key, value: map(.value)}) | from_entries'
}

field() {
  jq -r "$1" <<< "$2"
}

run_set() {
  local set=$1 direction=$2 candidate_dir=$3 previous_dir=$4 record=$5
  shift 5
  local -a expected=("$@") missing=()
  local candidate previous platform role role_digest listed unstarted work logs case kind directions binary reason log status fixtures part
  local -a failed=()
  read_manifest
  [[ $set == full || $set == transition ]] || usage
  [[ $direction == forward || $direction == rollback ]] ||
    fail "give the direction forward (the previous build serves first) or rollback (the candidate serves first), not '$direction'"
  ((${#expected[@]} > 0)) ||
    fail "the caller names no case this $direction run must start, so its result would be UNKNOWN, never a pass. Give the cases of the caller's own list for $direction after the record file"
  for case in "${expected[@]}"; do
    [[ $case =~ ^Test[A-Za-z0-9_]+$ ]] || fail "the expected case '$case' is no Go test"
  done
  set_cases "$set" > /dev/null
  unstarted=$(not_started "$set" "$direction" "${expected[@]}") || fail "could not read the cases of $manifest"
  [[ -z $unstarted ]] || mapfile -t missing <<< "$unstarted"
  jq -e --arg set "$set" --arg direction "$direction" \
    'any(.sets[$set][]; .kind == "bundle" and any(.directions[]; . == $direction))' "$manifest" > /dev/null ||
    fail "the manifest lists no bundle case of the $set set for $direction, so this run would start no case, and an empty run is a failure, not a pass. It would not start: $(printf '%s; ' "${missing[@]}")"
  ((${#missing[@]} == 0)) ||
    fail "this $direction run would not start each case the caller expects of it: $(printf '%s; ' "${missing[@]}")"
  for role_digest in RELEASE_PAIRS_DRIVER_DIGEST RELEASE_PAIRS_BUNDLE_DIGEST; do
    [[ ${!role_digest-} =~ $digest_pattern ]] ||
      fail "$role_digest gives no digest of the image this run comes from, so its record could not name it"
  done
  platform=${RELEASE_PAIRS_PLATFORM:-$(host_platform)}
  candidate=$(read_role "$candidate_dir" candidate)
  previous=$(read_role "$previous_dir" previous)
  for role in "$candidate" "$previous"; do
    [[ $(field .platform "$role") == "$platform" ]] ||
      fail "the $(field .role "$role") image $(field .index_digest "$role") is the $(field .platform "$role") build, and this run is $platform, so it would not test the executable published for this platform"
  done
  [[ $(field .commit "$candidate") == "$(jq -r .commit "$manifest")" ]] ||
    fail "the candidate image is the build of commit $(field .commit "$candidate"), and this bundle holds the tests of commit $(jq -r .commit "$manifest")"
  [[ $(field .index_digest "$candidate") == "$(jq -r '.inputs[] | select(.role == "candidate") | .index_digest' "$manifest")" ]] ||
    fail "the candidate image is $(field .index_digest "$candidate"), and this bundle was built for the candidate $(jq -r '.inputs[] | select(.role == "candidate") | .index_digest' "$manifest")"
  listed=$(jq -r --arg commit "$(field .commit "$previous")" \
    '[.compatible[] | select(.commit == $commit) | .release] | first // ""' "$manifest")
  [[ -n $listed ]] ||
    fail "this driver is compatible with no release of commit $(field .commit "$previous"), so it cannot test that previous build. Choose the driver of its release with driver-for. A build of its source does not stand in"
  [[ $(field '.release // ""' "$previous") == "" || $(field .release "$previous") == "$listed" ]] ||
    fail "the previous image says it is $(field .release "$previous"), and this driver knows commit $(field .commit "$previous") as $listed"
  previous=$(jq -c --arg release "$listed" '.release = $release' <<< "$previous")
  fixtures=$(cd -- "$root" && pwd -P)/fixtures
  for role in "$candidate" "$previous"; do
    for part in "${fixture_parts[@]}"; do
      [[ -e $fixtures/$(field .commit "$role")/$part ]] ||
        fail "this bundle holds no $part of commit $(field .commit "$role"), the $(field .role "$role") build's. A released image holds no test fixtures, so the bundle carries those of each commit it can run (release-pairs-bundle.sh fixtures)"
    done
  done
  candidate_dir=$(cd -- "$candidate_dir" && pwd -P)
  previous_dir=$(cd -- "$previous_dir" && pwd -P)
  work=$(mktemp -d)
  trap 'rm -rf -- "$work"' RETURN
  logs=${record%.json}.logs
  rm -rf -- "$logs"
  mkdir -p "$logs"
  : > "$work/cases"
  : > "$work/source-only"
  set_cases "$set" > "$work/set"
  while IFS=$'\037' read -r case kind directions binary reason; do
    [[ -n $case && ,$directions, == *,$direction,* ]] || continue
    if [[ $kind == source-only ]]; then
      jq -cn --arg case "$case" --arg reason "$reason" '{case: $case, reason: $reason}' >> "$work/source-only"
      continue
    fi
    log=$logs/$case.log
    if [[ -z $binary || ! -x $root/$binary ]]; then
      failed+=("$case (the bundle holds no runnable ${binary:-binary})")
      jq -cn --arg case "$case" '{case: $case, status: "absent", loaded: {}}' >> "$work/cases"
      continue
    fi
    status=passed
    DISPATCH_PREVIOUS_BUILD=$previous_dir DISPATCH_CANDIDATE_BUILD=$candidate_dir DISPATCH_PAIR_FIXTURES=$fixtures \
      "$root/$binary" -test.v -test.run "^$case\$" > "$log" 2>&1 || status=failed
    if grep -qF -- "$test_setting" "$log"; then
      failed+=("$case needs a test setting that the published executable refuses, so the manifest lists it source-only, not bundle")
      status=refused
    elif ! grep -qF -- "$contract_prefix$case" "$log"; then
      failed+=("$case (its log holds no case line, so the case did not run)")
      status=absent
    elif grep -qE -- "--- SKIP: $case( |/)" "$log"; then
      failed+=("$case (it skipped a part, so it is no pass: $(grep -m1 -E -- "--- SKIP: $case( |/)" "$log" | sed 's/^ *//'))")
      status=skipped
    elif [[ $status == failed ]]; then
      failed+=("$case (the test failed)")
    fi
    jq -cn --arg case "$case" --arg status "$status" --arg log "${log##*/}" --argjson loaded "$(loaded_of "$log")" \
      '{case: $case, status: $status, log: $log, loaded: $loaded}' >> "$work/cases"
  done < "$work/set"
  local variable want loaded
  for variable in DISPATCH_PREVIOUS_BUILD DISPATCH_CANDIDATE_BUILD; do
    [[ $variable == DISPATCH_PREVIOUS_BUILD ]] && want=$(field .commit "$previous") || want=$(field .commit "$candidate")
    while read -r loaded; do
      [[ -z $loaded || $loaded == "$want" ]] ||
        fail "a test loaded the build of commit $loaded as $variable, and that image is the build of commit $want"
    done < <(jq -r --arg v "$variable" '.loaded[$v] // [] | .[]' "$work/cases" | sort -u)
  done
  jq -cs --arg set "$set" --arg direction "$direction" --arg platform "$platform" \
    --arg conclusion "$([[ ${#failed[@]} -eq 0 ]] && echo success || echo failure)" \
    --arg driver "$RELEASE_PAIRS_DRIVER_DIGEST" --arg bundle "$RELEASE_PAIRS_BUNDLE_DIGEST" \
    --argjson candidate "$candidate" --argjson previous "$previous" \
    --slurpfile manifest "$manifest" --slurpfile only "$work/source-only" \
    --argjson expected "$(jq -cn '$ARGS.positional' --args "${expected[@]}")" \
    '{set: $set, direction: $direction, platform: $platform, commit: $previous.commit, tested: $manifest[0].commit,
      conclusion: $conclusion, source: "bundle", expected: $expected,
      case_set: {bundle: [.[].case], source_only: $only},
      inputs: [$candidate, $previous, {role: "driver", media_type: "image", index_digest: $driver},
        {role: "bundle", media_type: "image", index_digest: $bundle}],
      loaded: {DISPATCH_PREVIOUS_BUILD: ([.[].loaded.DISPATCH_PREVIOUS_BUILD // [] | .[]] | unique),
        DISPATCH_CANDIDATE_BUILD: ([.[].loaded.DISPATCH_CANDIDATE_BUILD // [] | .[]] | unique)},
      cases: ., failures: $ARGS.positional}' \
    --args ${failed[@]+"${failed[@]}"} < "$work/cases" > "$record"
  ((${#failed[@]} == 0)) ||
    fail "the $set set failed $direction beside $(field .commit "$previous") ($(field .index_digest "$previous")): $(printf '%s; ' "${failed[@]}")"
  echo "release-pairs-bundle: the $set set passed $direction beside $(field .commit "$previous") ($(field .index_digest "$previous"))"
}

write_fixtures() {
  local repository=$1 directory=$2 commit part depth
  shift 2
  IFS=/ read -ra depth <<< "$fixture_source"
  for commit in "$@"; do
    [[ $commit =~ $commit_pattern ]] || fail "give each commit as 40 lower-case hex characters, not '$commit'"
    for part in "${fixture_parts[@]}"; do
      git -C "$repository" cat-file -e "$commit:$fixture_source/$part" 2> /dev/null ||
        fail "commit $commit holds no $fixture_source/$part"
    done
    rm -rf -- "${directory:?}/$commit"
    mkdir -p "$directory/$commit"
    git -C "$repository" archive "$commit" "${fixture_parts[@]/#/$fixture_source/}" |
      tar -x -C "$directory/$commit" --strip-components="${#depth[@]}" ||
      fail "git could not write the fixtures of commit $commit from $repository"
    for part in "${fixture_parts[@]}"; do
      [[ -e $directory/$commit/$part ]] || fail "the fixtures of commit $commit hold no $part after git wrote them"
    done
    echo "release-pairs-bundle: the fixtures of commit $commit are in $directory/$commit"
  done
}

driver_for() {
  local release=$1 drivers=$2 found
  [[ $release =~ $release_pattern ]] || fail "give a release tag, legion-envoy-v<major>.<minor>.<patch>, not '$release'"
  [[ -f $drivers ]] || fail "there is no drivers file $drivers"
  found=$(jq -rs --arg release "$release" --arg d "@sha256:[0-9a-f]{64}$" '
    if all(.[]; (.driver | type == "string" and test($d)) and (.releases | type == "array"))
    then [.[] | select(.releases | index($release)) | .driver] | unique | .[]
    else error("wrong form") end' "$drivers" 2> /dev/null) ||
    fail "$drivers is no list of drivers, one {driver: <image>@sha256:<64 hex>, releases: [...]} a line"
  [[ -n $found ]] ||
    fail "no driver of $drivers names $release, so its binaries have no compatible driver. A build of its source does not stand in for them"
  (($(wc -l <<< "$found") == 1)) || fail "more than one driver of $drivers names $release: $(tr '\n' ' ' <<< "$found")"
  printf '%s\n' "$found"
}

case ${1-} in
  prepare) (($# == 5)) || usage; prepare "$2" "$3" "$4" "$5" ;;
  run) (($# >= 6)) || usage; run_set "$2" "$3" "$4" "$5" "$6" "${@:7}" ;;
  fixtures) (($# >= 4)) || usage; write_fixtures "$2" "$3" "${@:4}" ;;
  driver-for) (($# == 3)) || usage; driver_for "$2" "$3" ;;
  manifest)
    read_manifest
    case $# in
      1) jq . "$manifest" ;;
      2) set_cases "$2" | awk -F '\037' '{ print $1, $2, $3, $5 }' ;;
      *) usage ;;
    esac
    ;;
  *) usage ;;
esac
