#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
driver=$script_dir/release-pairs-bundle.sh
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../../bazel/sh/test-lib.sh"

release=$(printf 'a%.0s' {1..40})
previous=$(printf 'b%.0s' {1..40})
planted=$(printf '3%.0s' {1..40})
unknown=$(printf '4%.0s' {1..40})
driver_digest=sha256:$(printf 'd%.0s' {1..64})
bundle_digest=sha256:$(printf '2%.0s' {1..64})
setting='is a setting of dispatchd-test, the build with -tags testhooks, and this build refuses it'

mkdir -p "$work/registry" "$work/recorded" "$work/registry-bin" "$work/content"
cat > "$work/registry-bin/skopeo" << 'SH'
#!/usr/bin/env bash
set -euo pipefail
case $1 in
  copy)
    shift
    os= arch=
    while [[ $1 == --* ]]; do
      case $1 in
        --override-os) os=$2 ;;
        --override-arch) arch=$2 ;;
        *) exit 64 ;;
      esac
      shift 2
    done
    store=$REGISTRY/${1##*@}
    [[ -d $store ]] || { echo "manifest unknown: $1" >&2; exit 1; }
    if [[ -e $store/$os-$arch ]]; then store=$store/$os-$arch; elif [[ -e $store/only ]]; then store=$store/only; else
      echo "no image for $os/$arch in $1" >&2
      exit 1
    fi
    cp -rL "$store/image" "${2#dir:}"
    cp -L "$store/inspect.json" "${2#dir:}/.inspect.json"
    ;;
  inspect) jq . "${2#dir:}/.inspect.json" ;;
  *) exit 64 ;;
esac
SH
chmod +x "$work/registry-bin/skopeo"

make_image() {
  local name=$1 commit=$2 version=$3 platform=$4 layout=$5 content=$6 image hex index key
  image=$work/images/$name
  mkdir -p "$image/image"
  tar -C "$content" -cf "$image/layer.tar" .
  hex=$(sha256sum "$image/layer.tar" | cut -d' ' -f1)
  mv "$image/layer.tar" "$image/image/$hex"
  jq -n --arg hex "$hex" '{schemaVersion: 2, layers: [{digest: ("sha256:" + $hex)}]}' > "$image/image/manifest.json"
  jq -n --arg os "${platform%/*}" --arg arch "${platform#*/}" --arg commit "$commit" --arg version "$version" \
    '{Os: $os, Architecture: $arch, Labels: ({"org.opencontainers.image.revision": $commit} +
      (if $version == "" then {} else {"org.opencontainers.image.version": $version} end))}' > "$image/inspect.json"
  printf 'sha256:%s\n' "$(sha256sum "$image/image/manifest.json" | cut -d' ' -f1)" > "$work/recorded/$name.manifest"
  jq -n --arg manifest "$(< "$work/recorded/$name.manifest")" --arg platform "$platform" --arg name "$name" \
    '{name: $name, manifests: [{digest: $manifest, platform: $platform}]}' > "$image/index.json"
  printf 'sha256:%s\n' "$(sha256sum "$image/index.json" | cut -d' ' -f1)" > "$work/recorded/$name.index"
  index=$(< "$work/recorded/$name.index")
  key=only
  [[ $layout == only ]] || key=${platform/\//-}
  mkdir -p "$work/registry/$index"
  ln -s "$image" "$work/registry/$index/$key"
}
reference() { printf 'ghcr.io/cybermonklabs/legion/fixture@%s\n' "$(< "$work/recorded/$1.index")"; }

server=usr/local/bin/envoy-dispatch
for name in previous candidate planted conflict noserver noweb; do
  mkdir -p "$work/content/$name/usr/local/bin" "$work/content/$name/srv/dispatch-web"
  printf '<!doctype html><title>%s</title>\n' "$name" > "$work/content/$name/srv/dispatch-web/index.html"
done
cat > "$work/content/previous/$server" << 'SH'
#!/usr/bin/env bash
[[ $1 == serve ]] || exit 64
if grep -q planted "$2"; then
  echo "previous build: cannot read the column body_v2 that the candidate's migration renamed" >&2
  exit 1
fi
echo "previous build: serves over $(< "$2")"
SH
cat > "$work/content/candidate/$server" << 'SH'
#!/usr/bin/env bash
[[ $1 == migrate ]] || exit 64
echo "add column notes" > "$2"
SH
cat > "$work/content/planted/$server" << 'SH'
#!/usr/bin/env bash
[[ $1 == migrate ]] || exit 64
echo "planted: rename column body to body_v2" > "$2"
SH
cp "$work/content/previous/$server" "$work/content/conflict/$server"
cp "$work/content/previous/$server" "$work/content/noweb/$server"
rm -r "$work/content/noweb/srv"
printf '%s\n' "$unknown" > "$work/content/conflict/COMMIT"
chmod +x "$work/content"/*/"$server"
make_image previous "$previous" legion-envoy-v9.9.8 linux/amd64 index "$work/content/previous"
make_image candidate "$release" legion-envoy-v9.9.9 linux/amd64 index "$work/content/candidate"
make_image planted "$planted" "" linux/amd64 index "$work/content/planted"
make_image arm "$previous" legion-envoy-v9.9.8 linux/arm64 only "$work/content/previous"
make_image unknown "$unknown" legion-envoy-v9.9.7 linux/amd64 index "$work/content/previous"
make_image relabeled "$previous" legion-envoy-v9.9.7 linux/amd64 index "$work/content/previous"
make_image conflict "$previous" legion-envoy-v9.9.8 linux/amd64 index "$work/content/conflict"
make_image noserver "$previous" legion-envoy-v9.9.8 linux/amd64 index "$work/content/noserver"
make_image noweb "$previous" legion-envoy-v9.9.8 linux/amd64 index "$work/content/noweb"

bundle=$work/bundle
mkdir -p "$bundle/bin"
cat > "$bundle/bin/TestMigrationOverlap" << 'SH'
#!/usr/bin/env bash
echo "    twobuild_harness_test.go:99: DISPATCH_PREVIOUS_BUILD holds the build of commit $(< "$DISPATCH_PREVIOUS_BUILD/COMMIT")"
echo "    twobuild_harness_test.go:99: DISPATCH_CANDIDATE_BUILD holds the build of commit $(< "$DISPATCH_CANDIDATE_BUILD/COMMIT")"
echo "    contract.go:24: two-build transition case: TestMigrationOverlap"
database=$(mktemp)
"$DISPATCH_CANDIDATE_BUILD/envoy-dispatch" migrate "$database"
if "$DISPATCH_PREVIOUS_BUILD/envoy-dispatch" serve "$database"; then
  echo "--- PASS: TestMigrationOverlap (0.00s)"
else
  echo "--- FAIL: TestMigrationOverlap (0.00s)"
  exit 1
fi
SH
cat > "$bundle/bin/TestB" << SH
#!/usr/bin/env bash
if [[ -e "$work/setting" ]]; then
  echo "DISPATCH_TEST_HOOKS $setting"
  exit 1
fi
[[ ! -e "$work/silent" ]] || exec echo "--- PASS: TestB (0.00s)"
previous=\$(< "\$DISPATCH_PREVIOUS_BUILD/COMMIT")
[[ ! -e "$work/loaded" ]] || previous=\$(< "$work/loaded")
echo "    x_test.go:1: DISPATCH_PREVIOUS_BUILD holds the build of commit \$previous"
echo "    x_test.go:1: DISPATCH_CANDIDATE_BUILD holds the build of commit \$(< "\$DISPATCH_CANDIDATE_BUILD/COMMIT")"
echo "    x_test.go:1: arguments \$*"
echo "    x_test.go:1: candidate \$DISPATCH_CANDIDATE_BUILD previous \$DISPATCH_PREVIOUS_BUILD fixtures \$DISPATCH_PAIR_FIXTURES"
echo "    x_test.go:1: direction setting \${DISPATCH_PAIR_DIRECTION-none}"
echo "    contract.go:24: two-build transition case: TestB"
[[ ! -e "$work/skip" ]] || echo "    --- SKIP: TestB/published-previous (0.00s)"
echo "--- PASS: TestB (0.00s)"
[[ ! -e "$work/fail" ]]
SH
cat > "$bundle/bin/TestRestart" << 'SH'
#!/usr/bin/env bash
echo "    twobuild_step_test.go:109: DISPATCH_PREVIOUS_BUILD holds the build of commit $(< "$DISPATCH_PREVIOUS_BUILD/COMMIT")"
echo "    twobuild_step_test.go:109: DISPATCH_CANDIDATE_BUILD holds the build of commit $(< "$DISPATCH_CANDIDATE_BUILD/COMMIT")"
echo "    contract.go:24: two-build transition case: TestRestart"
database=$(mktemp)
"$DISPATCH_CANDIDATE_BUILD/envoy-dispatch" migrate "$database"
if "$DISPATCH_PREVIOUS_BUILD/envoy-dispatch" serve "$database"; then
  echo "--- PASS: TestRestart (0.00s)"
else
  echo "--- FAIL: TestRestart (0.00s)"
  exit 1
fi
SH
chmod +x "$bundle/bin"/*

bundle_manifest() {
  printf '%s\t%s\t%s\t%s\t%s\n' \
    compatible legion-envoy-v9.9.8 "$previous" "" "" \
    transition TestMigrationOverlap bundle forward bin/TestMigrationOverlap \
    transition TestB bundle forward,rollback bin/TestB \
    transition TestRestart bundle rollback bin/TestRestart \
    transition TestC source-only forward "it starts the candidate with a test setting" \
    transition TestD source-only rollback "it builds the release after from source" \
    full TestB bundle forward,rollback bin/TestB |
    sed 's/\t*$//' |
    bash "$script_dir/release-pairs-bundle-manifest.sh" legion-envoy-v9.9.9 "${2:-$release}" \
      "$(< "$work/recorded/${1:-candidate}.index")" > "$bundle/manifest.json"
}
bundle_manifest
for commit in "$release" "$previous" "$planted"; do
  mkdir -p "$bundle/fixtures/$commit/pmdoc/testdata/corpus" "$bundle/fixtures/$commit/pmdoc/schema" "$bundle/fixtures/$commit/text/testdata"
  printf 'corpus of %s\n' "$commit" > "$bundle/fixtures/$commit/pmdoc/testdata/corpus/one.md"
  printf '{}\n' > "$bundle/fixtures/$commit/pmdoc/schema/blocks.json"
done

prepare() {
  PATH="$work/registry-bin:$PATH" REGISTRY=$work/registry bash "$driver" prepare "$1" "$2" "${4:-linux/amd64}" "$3" \
    > "$work/out" 2> "$work/err" || echo "exit $?"
}

mkdir "$work/bin"
for tool in curl wget gh skopeo docker git; do
  printf '#!/usr/bin/env bash\necho "%s: this run has no network" >&2\nexit 9\n' "$tool" > "$work/bin/$tool"
  chmod +x "$work/bin/$tool"
done

record=$work/record.json
run_platform=linux/amd64
forward_expected=(TestMigrationOverlap)
rollback_expected=(TestRestart)
full_expected=(TestB)
run() {
  local set=${1:-transition} direction=${2:-forward}
  local -a cases
  if [[ -n ${expect+set} ]]; then
    read -ra cases <<< "$expect"
  elif [[ $set == full ]]; then
    cases=("${full_expected[@]}")
  elif [[ $direction == rollback ]]; then
    cases=("${rollback_expected[@]}")
  else
    cases=("${forward_expected[@]}")
  fi
  rm -f "$record"
  RELEASE_PAIRS_BUNDLE_ROOT=$bundle RELEASE_PAIRS_DRIVER_DIGEST=$driver_digest RELEASE_PAIRS_BUNDLE_DIGEST=$bundle_digest \
    RELEASE_PAIRS_PLATFORM=$run_platform PATH="$work/bin:$PATH" \
    bash "$driver" run "$set" "$direction" "${3:-$work/candidate}" "${4:-$work/previous}" "$record" ${cases[@]+"${cases[@]}"} \
    > "$work/out" 2> "$work/err" || echo "exit $?"
}
result() { jq -c "$1" "$record"; }

echo "Case: prepare takes each role by digest"
check "the candidate is prepared" "$(is "$(prepare candidate "$(reference candidate)" "$work/candidate")" "")"
check "it writes the role, both digests, the commit, the release and the platform" \
  "$(is "$(cd "$work/candidate" && printf '%s|' "$(< ROLE)" "$(< INDEX_DIGEST)" "$(< MANIFEST_DIGEST)" "$(< COMMIT)" "$(< RELEASE)" "$(< PLATFORM)")" \
    "candidate|$(< "$work/recorded/candidate.index")|$(< "$work/recorded/candidate.manifest")|$release|legion-envoy-v9.9.9|linux/amd64|")"
check "it unpacks the build and writes the build's COMMIT from the revision label" \
  "$(is "$([[ -x $work/candidate/build/$server ]] && cat "$work/candidate/build/COMMIT")" "$release")"
check "it links the server and the web app of the published layout" \
  "$(is "$(readlink "$work/candidate/envoy-dispatch")|$(readlink "$work/candidate/web")|$(cat "$work/candidate/web/index.html")" \
    "build/$server|build/srv/dispatch-web|<!doctype html><title>candidate</title>")"
check "it writes the digest of the server it read from the image" \
  "$(is "$(< "$work/candidate/EXECUTABLE_SHA256")" "$(sha256sum "$work/content/candidate/$server" | cut -d' ' -f1)")"
check "the previous build is prepared" "$(is "$(prepare previous "$(reference previous)" "$work/previous")" "")"
check "as the previous role, with its own digests" \
  "$(is "$(cd "$work/previous" && printf '%s|' "$(< ROLE)" "$(< INDEX_DIGEST)" "$(< MANIFEST_DIGEST)" "$(< COMMIT)")" \
    "previous|$(< "$work/recorded/previous.index")|$(< "$work/recorded/previous.manifest")|$previous|")"
check "a role other than candidate or previous is refused" "$(is "$(prepare newer "$(reference candidate)" "$work/x")" "exit 1")"
check "a reference by tag is refused" "$(is "$(prepare previous ghcr.io/x/y:latest "$work/x")" "exit 1")"
check "it says a published image by digest" "$(contains "$(< "$work/err")" "a published image by digest")"
check "a bare digest is refused" "$(is "$(prepare previous "$(< "$work/recorded/previous.index")" "$work/x")" "exit 1")"
check "a digest the registry does not hold is refused" \
  "$(is "$(prepare previous "ghcr.io/x/y@sha256:$(printf '9%.0s' {1..64})" "$work/x")" "exit 1")"
check "it names the copy it could not make" "$(contains "$(< "$work/err")" "skopeo could not copy")"
check "an image whose COMMIT file is not its revision label is refused" \
  "$(is "$(prepare previous "$(reference conflict)" "$work/conflict")" "exit 1")"
check "it names the label" "$(contains "$(< "$work/err")" "holds a COMMIT file of another commit than its revision label $previous")"
check "an image with no server is refused" "$(is "$(prepare previous "$(reference noserver)" "$work/noserver")" "exit 1")"
check "it names the server's path" "$(contains "$(< "$work/err")" "holds no executable /$server, so it is no Dispatch image")"
check "an image with no web app is refused" "$(is "$(prepare previous "$(reference noweb)" "$work/noweb")" "exit 1")"
check "it names the web app's path" "$(contains "$(< "$work/err")" "holds no /srv/dispatch-web/index.html, so it is no Dispatch image")"

echo "Case: the platform of each role"
check "an image of another platform than the one asked for is refused by prepare" \
  "$(is "$(prepare previous "$(reference arm)" "$work/arm")" "exit 1")"
check "it names both platforms" "$(contains "$(< "$work/err")" "gave the linux/arm64 build, and this run asked for linux/amd64")"
check "a run on another platform than the prepared candidate is refused" "$(is "$(run_platform=linux/arm64 run)" "exit 1")"
check "it names the candidate" \
  "$(contains "$(< "$work/err")" "the candidate image $(< "$work/recorded/candidate.index") is the linux/amd64 build, and this run is linux/arm64")"
cp -r "$work/previous" "$work/previous-arm"
printf 'linux/arm64\n' > "$work/previous-arm/PLATFORM"
check "a previous build of another platform than the run is refused" \
  "$(is "$(run transition forward "$work/candidate" "$work/previous-arm")" "exit 1")"
check "it names the previous build" "$(contains "$(< "$work/err")" "the previous image $(< "$work/recorded/previous.index") is the linux/arm64 build, and this run is linux/amd64")"

echo "Case: each direction of a run"
check "a forward run passes" "$(is "$(run)" "")"
check "the record holds the set, the direction, the platform, both commits and the conclusion" \
  "$(is "$(result '[.set, .direction, .platform, .commit, .tested, .conclusion, .source]')" \
    "[\"transition\",\"forward\",\"linux/amd64\",\"$previous\",\"$release\",\"success\",\"bundle\"]")"
check "it names each case with the builds it loaded" \
  "$(is "$(result '[.cases[] | [.case, .status, .loaded.DISPATCH_PREVIOUS_BUILD[0], .loaded.DISPATCH_CANDIDATE_BUILD[0]]]')" \
    "[[\"TestMigrationOverlap\",\"passed\",\"$previous\",\"$release\"],[\"TestB\",\"passed\",\"$previous\",\"$release\"]]")"
check "a rollback run passes" "$(is "$(run transition rollback)" "")"
check "and says so in its record" "$(is "$(result .direction)" '"rollback"')"
check "no case gets a direction setting, since no case reads one" \
  "$(contains "$(< "$work/record.logs/TestB.log")" "direction setting none")"
check "a direction other than forward or rollback is refused" "$(is "$(run transition sideways)" "exit 1")"
check "the full set runs its own cases" "$(is "$(run full)" "")"
check "and records them" "$(is "$(result '[.set, (.cases | map(.case))]')" '["full",["TestB"]]')"
check "each case runs its binary with its own name" \
  "$(is "$(sed -n 's/^ *x_test.go:1: arguments //p' "$work/record.logs/TestB.log")" '-test.v -test.run ^TestB$')"
check "and gets the two prepared directories and the bundle's fixtures" \
  "$(is "$(sed -n 's/^ *x_test.go:1: candidate //p' "$work/record.logs/TestB.log")" \
    "$(cd "$work/candidate" && pwd -P) previous $(cd "$work/previous" && pwd -P) fixtures $(cd "$bundle" && pwd -P)/fixtures")"

echo "Case: the direction of each case, and the caller's own list for each direction"
check "a forward run passes" "$(is "$(run)" "")"
check "it starts the bundle cases listed for forward" \
  "$(is "$(result '[.cases[] | [.case, .status]]')" '[["TestMigrationOverlap","passed"],["TestB","passed"]]')"
check "a case listed for rollback alone does not start in a forward run" \
  "$(is "$([[ -e $work/record.logs/TestRestart.log ]] && echo started)" "")"
check "the record names the cases the caller expected" "$(is "$(result .expected)" '["TestMigrationOverlap"]')"
check "a rollback run passes" "$(is "$(run transition rollback)" "")"
check "it starts the bundle cases listed for rollback" \
  "$(is "$(result '[.cases[] | [.case, .status]]')" '[["TestB","passed"],["TestRestart","passed"]]')"
check "a case listed for forward alone does not start in a rollback run" \
  "$(is "$([[ -e $work/record.logs/TestMigrationOverlap.log ]] && echo started)$(result '[.cases[].case | select(. == "TestMigrationOverlap")]')" "[]")"
check "the rollback case ran beside both builds" \
  "$(is "$(result '[.cases[] | select(.case == "TestRestart") | .loaded.DISPATCH_PREVIOUS_BUILD[0], .loaded.DISPATCH_CANDIDATE_BUILD[0]]')" \
    "[\"$previous\",\"$release\"]")"
check "the record lists the source-only cases of rollback alone" \
  "$(is "$(result '.case_set.source_only | map(.case)')" '["TestD"]')"
check "and the cases the caller expected of rollback" "$(is "$(result .expected)" '["TestRestart"]')"
check "a run with no expected case is refused" "$(is "$(expect='' run transition rollback)" "exit 1")"
check "it says its result would be UNKNOWN, never a pass" \
  "$(contains "$(< "$work/err")" "the caller names no case this rollback run must start, so its result would be UNKNOWN, never a pass")"
check "and writes no record" "$(is "$([[ -e $record ]] && echo written)" "")"
check "an expected case that is no Go test is refused" "$(is "$(expect='TestRestart rollback-floor' run transition rollback)" "exit 1")"
check "it names it" "$(contains "$(< "$work/err")" "the expected case 'rollback-floor' is no Go test")"
check "an expected case that the manifest lists source-only is refused" \
  "$(is "$(expect='TestRestart TestD' run transition rollback)" "exit 1")"
check "it names the case" "$(contains "$(< "$work/err")" "would not start each case the caller expects of it: TestD (the manifest lists it source-only)")"
check "an expected case of the other direction is refused" "$(is "$(expect='TestMigrationOverlap' run transition rollback)" "exit 1")"
check "it names the case and its direction" \
  "$(contains "$(< "$work/err")" "TestMigrationOverlap (the manifest lists it for forward alone)")"
jq '.sets.transition |= map(select(.case != "TestRestart"))' "$bundle/manifest.json" > "$work/held.json"
cp "$work/held.json" "$bundle/manifest.json"
check "control: with the rollback case deleted, the rollback run fails" "$(is "$(run transition rollback)" "exit 1")"
check "it names the rollback case" \
  "$(contains "$(< "$work/err")" "this rollback run would not start each case the caller expects of it: TestRestart (the manifest lists no such case in the transition set)")"
check "and writes no record" "$(is "$([[ -e $record ]] && echo written)" "")"
check "the forward run still passes, so the control fails only rollback" "$(is "$(run)" "")"
bundle_manifest
jq '(.sets.transition[] | select(.case == "TestRestart") | .directions) = ["forward"]' "$bundle/manifest.json" > "$work/held.json"
cp "$work/held.json" "$bundle/manifest.json"
check "control: with the rollback case labeled forward alone, the rollback run fails" "$(is "$(run transition rollback)" "exit 1")"
check "it names the rollback case and the direction it is labeled" \
  "$(contains "$(< "$work/err")" "this rollback run would not start each case the caller expects of it: TestRestart (the manifest lists it for forward alone)")"
jq '(.sets.transition[] | select(.case == "TestB") | .directions) = ["forward"]' "$bundle/manifest.json" > "$work/held.json"
cp "$work/held.json" "$bundle/manifest.json"
check "a rollback run that would start no case fails" "$(is "$(run transition rollback)" "exit 1")"
check "it says an empty run is a failure, and names the case it would not start" \
  "$(contains "$(< "$work/err")" "lists no bundle case of the transition set for rollback, so this run would start no case, and an empty run is a failure, not a pass. It would not start: TestRestart (the manifest lists it for forward alone)")"
check "and writes no record" "$(is "$([[ -e $record ]] && echo written)" "")"
bundle_manifest
check "a manifest case with no direction is refused" \
  "$(is "$(jq '.sets.transition[0] |= del(.directions)' "$bundle/manifest.json" > "$work/held.json" && cp "$work/held.json" "$bundle/manifest.json" && run)" "exit 1")"
check "it says what a direction is" "$(contains "$(< "$work/err")" "and a direction of forward or rollback")"
bundle_manifest

echo "Case: the case set and the inputs of a run"
run > /dev/null
check "the record names the bundle cases it ran" "$(is "$(result '.case_set.bundle')" '["TestMigrationOverlap","TestB"]')"
check "and each source-only case of its direction, with its reason, which it did not run" \
  "$(is "$(result '.case_set.source_only')" '[{"case":"TestC","reason":"it starts the candidate with a test setting"}]')"
check "the manifest command lists the kind, directions and reason of each case" \
  "$(is "$(RELEASE_PAIRS_BUNDLE_ROOT=$bundle bash "$driver" manifest transition | tr '\n' '|')" \
    "TestMigrationOverlap bundle forward |TestB bundle forward,rollback |TestRestart bundle rollback |TestC source-only forward it starts the candidate with a test setting|TestD source-only rollback it builds the release after from source|")"
check "the record names each input with its role, digests, commit and platform" \
  "$(is "$(result '[.inputs[] | [.role, .media_type, .index_digest, .manifest_digest, .commit, .platform, .release]]')" \
    "[[\"candidate\",\"image\",\"$(< "$work/recorded/candidate.index")\",\"$(< "$work/recorded/candidate.manifest")\",\"$release\",\"linux/amd64\",\"legion-envoy-v9.9.9\"],[\"previous\",\"image\",\"$(< "$work/recorded/previous.index")\",\"$(< "$work/recorded/previous.manifest")\",\"$previous\",\"linux/amd64\",\"legion-envoy-v9.9.8\"],[\"driver\",\"image\",\"$driver_digest\",null,null,null,null],[\"bundle\",\"image\",\"$bundle_digest\",null,null,null,null]]")"
check "a run with no driver digest is refused" \
  "$(is "$(RELEASE_PAIRS_BUNDLE_ROOT=$bundle RELEASE_PAIRS_BUNDLE_DIGEST=$bundle_digest bash "$driver" run transition forward "$work/candidate" "$work/previous" "$record" TestMigrationOverlap 2> "$work/err" || echo "exit $?")" "exit 1")"
check "it names the setting" "$(contains "$(< "$work/err")" "RELEASE_PAIRS_DRIVER_DIGEST gives no digest of the image this run comes from")"
check "the candidate and the previous build given in each other's place are refused" \
  "$(is "$(run transition forward "$work/previous" "$work/candidate")" "exit 1")"
check "it names the role prepare wrote" "$(contains "$(< "$work/err")" "holds the previous image, and this run takes it as the candidate")"
check "a manifest with no candidate input is refused" \
  "$(is "$(jq '.inputs[0].role = "daemon"' "$bundle/manifest.json" > "$work/held.json" && cp "$work/held.json" "$bundle/manifest.json" && run)" "exit 1")"
check "it says so" "$(contains "$(< "$work/err")" "names no candidate input")"
bundle_manifest

echo "Case: a run makes no network call"
check "the tools of this run answer no network" "$(is "$("$work/bin/curl" https://example.test 2>&1)" "curl: this run has no network")"
check "prepare under the same tools fails, so the control can fail" \
  "$(is "$(PATH="$work/bin:$PATH" bash "$driver" prepare previous "$(reference previous)" linux/amd64 "$work/pulled" 2> "$work/err" || echo "exit $?")" "exit 1")"
check "the run passes with those same tools on PATH" "$(is "$(run)" "")"

echo "Case: the previous build needs a compatible driver, and no build from source stands in"
check "a previous build of a release the manifest does not list is refused" \
  "$(is "$(prepare previous "$(reference unknown)" "$work/unknown")$(run transition forward "$work/candidate" "$work/unknown")" "exit 1")"
check "it says to choose the driver of that release" \
  "$(contains "$(< "$work/err")" "compatible with no release of commit $unknown, so it cannot test that previous build. Choose the driver of its release with driver-for. A build of its source does not stand in")"
check "a previous image whose release label is not the release the driver knows for its commit is refused" \
  "$(is "$(prepare previous "$(reference relabeled)" "$work/relabeled")$(run transition forward "$work/candidate" "$work/relabeled")" "exit 1")"
check "it names both releases" "$(contains "$(< "$work/err")" "says it is legion-envoy-v9.9.7, and this driver knows commit $previous as legion-envoy-v9.9.8")"
cp -r "$work/previous" "$work/source-build"
rm "$work/source-build/INDEX_DIGEST"
check "a directory that no prepare wrote, a build from source, is refused as the previous build" \
  "$(is "$(run transition forward "$work/candidate" "$work/source-build")" "exit 1")"
check "it says a source build cannot take its place" "$(contains "$(< "$work/err")" "this run would test a build from source as the previous")"
check "and as the candidate" "$(is "$(run transition forward "$work/source-build" "$work/previous")" "exit 1")"
check "it says so for the candidate" "$(contains "$(< "$work/err")" "this run would test a build from source as the candidate")"
printf '{"driver":"ghcr.io/c/driver@sha256:%s","releases":["legion-envoy-v9.9.8"]}\n{"driver":"ghcr.io/c/driver@sha256:%s","releases":["legion-envoy-v9.9.7","legion-envoy-v9.9.6"]}\n' \
  "$(printf '5%.0s' {1..64})" "$(printf '6%.0s' {1..64})" > "$work/drivers.jsonl"
driver_for() { bash "$driver" driver-for "$1" "${2:-$work/drivers.jsonl}" 2> "$work/err" || echo "exit $?"; }
check "driver-for picks the driver that names the release" \
  "$(is "$(driver_for legion-envoy-v9.9.7)" "ghcr.io/c/driver@sha256:$(printf '6%.0s' {1..64})")"
check "a release that no driver names has none" "$(is "$(driver_for legion-envoy-v9.9.5)" "exit 1")"
check "it says a build of its source does not stand in" "$(contains "$(< "$work/err")" "have no compatible driver. A build of its source does not stand in")"
sed 's/9.9.6/9.9.8/' "$work/drivers.jsonl" > "$work/twice.jsonl"
check "a release that two drivers name is refused" "$(is "$(driver_for legion-envoy-v9.9.8 "$work/twice.jsonl")" "exit 1")"
printf '{"driver":"ghcr.io/c/driver:latest","releases":["legion-envoy-v9.9.8"]}\n' > "$work/tagged.jsonl"
check "a driver by tag is refused" "$(is "$(driver_for legion-envoy-v9.9.8 "$work/tagged.jsonl")" "exit 1")"

echo "Case: two isolated fixture images, and the bad one reaches the previous build's failing read"
check "the two candidate images have their own recorded digests" \
  "$(is "$([[ $(< "$work/recorded/candidate.index") != "$(< "$work/recorded/planted.index")" && $(< "$work/recorded/candidate.manifest") != "$(< "$work/recorded/planted.manifest")" ]] && echo apart)" "apart")"
check "the bad image is prepared from its own digest" "$(is "$(prepare candidate "$(reference planted)" "$work/planted")" "")"
check "prepare wrote the digests recorded when the image was made" \
  "$(is "$(printf '%s|' "$(< "$work/planted/INDEX_DIGEST")" "$(< "$work/planted/MANIFEST_DIGEST")")" \
    "$(< "$work/recorded/planted.index")|$(< "$work/recorded/planted.manifest")|")"
check "the bad image against the good image's bundle is refused" "$(is "$(run transition forward "$work/planted")" "exit 1")"
check "it names both commits" "$(contains "$(< "$work/err")" "the candidate image is the build of commit $planted, and this bundle holds the tests of commit $release")"
bundle_manifest planted "$planted"
check "the bad image's own bundle fails the run" "$(is "$(run transition forward "$work/planted")" "exit 1")"
check "the migration overlap case failed beside the bad image" \
  "$(is "$(result '[.conclusion, (.cases[] | select(.case == "TestMigrationOverlap") | .status), (.inputs[0].index_digest)]')" \
    "[\"failure\",\"failed\",\"$(< "$work/recorded/planted.index")\"]")"
check "its log holds the previous build's failing read" \
  "$(contains "$(< "$work/record.logs/TestMigrationOverlap.log")" "previous build: cannot read the column body_v2 that the candidate's migration renamed")"
bundle_manifest
check "the good image passes the same case" "$(is "$(run)" "")"
check "its log holds the previous build serving over the good migration" \
  "$(contains "$(< "$work/record.logs/TestMigrationOverlap.log")" "previous build: serves over add column notes")"

echo "Case: a case that the published executable refuses a test setting for"
touch "$work/setting"
check "it fails the run" "$(is "$(run)" "exit 1")"
check "it names the case and says the manifest lists it source-only" \
  "$(contains "$(< "$work/err")" "TestB needs a test setting that the published executable refuses, so the manifest lists it source-only, not bundle")"
check "the record holds the case as refused, never as a pass" \
  "$(is "$(result '[.conclusion, (.cases[] | select(.case == "TestB") | .status)]')" '["failure","refused"]')"
rm "$work/setting"

echo "Case: a case that did not run, failed or loaded another build"
touch "$work/silent"
check "a case whose log holds no case line fails the run" "$(is "$(run)" "exit 1")"
check "it names the case" "$(contains "$(< "$work/err")" "TestB (its log holds no case line, so the case did not run)")"
rm "$work/silent"
touch "$work/fail"
check "a failed case fails the run" "$(is "$(run)" "exit 1")"
check "it names the case" "$(contains "$(< "$work/err")" "TestB (the test failed)")"
rm "$work/fail"
printf %s "$unknown" > "$work/loaded"
check "a test that loaded another previous build fails the run" "$(is "$(run)" "exit 1")"
check "it names both commits" "$(contains "$(< "$work/err")" "a test loaded the build of commit $unknown as DISPATCH_PREVIOUS_BUILD, and that image is the build of commit $previous")"
rm "$work/loaded"
mv "$bundle/bin/TestB" "$work/held"
check "a case with no binary in the bundle fails the run" "$(is "$(run)" "exit 1")"
check "it names the binary" "$(contains "$(< "$work/err")" "the bundle holds no runnable bin/TestB")"
mv "$work/held" "$bundle/bin/TestB"
touch "$work/skip"
check "a case that skipped a part fails the run" "$(is "$(run)" "exit 1")"
check "it names the case and the part it skipped" \
  "$(contains "$(< "$work/err")" "TestB (it skipped a part, so it is no pass: --- SKIP: TestB/published-previous")"
check "the record holds the case as skipped, never as a pass" \
  "$(is "$(result '[.conclusion, (.cases[] | select(.case == "TestB") | .status)]')" '["failure","skipped"]')"
rm "$work/skip"

echo "Case: the fixtures of each build come from the bundle"
mv "$bundle/fixtures/$previous" "$work/held-fixtures"
check "a previous build whose commit has no fixtures in the bundle is refused" "$(is "$(run)" "exit 1")"
check "it names the part, the commit and the role" \
  "$(contains "$(< "$work/err")" "this bundle holds no pmdoc/testdata/corpus of commit $previous, the previous build's")"
check "and writes no record" "$(is "$([[ -e $record ]] && echo written)" "")"
mv "$work/held-fixtures" "$bundle/fixtures/$previous"
rm -r "$bundle/fixtures/$release/text"
check "a candidate whose commit lacks one part is refused" "$(is "$(run)" "exit 1")"
check "it names that part" "$(contains "$(< "$work/err")" "holds no text/testdata of commit $release, the candidate build's")"
mkdir -p "$bundle/fixtures/$release/text/testdata"
check "the run passes with both builds' fixtures" "$(is "$(run)" "")"
repository=$work/repository
git init -q "$repository"
fixture_dir=$repository/packages/envoy/internal/dispatch
mkdir -p "$fixture_dir/pmdoc/testdata/corpus" "$fixture_dir/pmdoc/schema" "$fixture_dir/text/testdata" "$fixture_dir/store"
printf 'old corpus\n' > "$fixture_dir/pmdoc/testdata/corpus/one.md"
printf '{"version":1}\n' > "$fixture_dir/pmdoc/schema/blocks.json"
printf 'unrelated\n' > "$fixture_dir/store/other.sql"
git -C "$repository" add -A
git -C "$repository" -c user.name=t -c user.email=t@example.test commit -qm without-text
without_text=$(git -C "$repository" rev-parse HEAD)
printf '[]\n' > "$fixture_dir/text/testdata/dispatch-text-references.json"
printf 'new corpus\n' > "$fixture_dir/pmdoc/testdata/corpus/one.md"
git -C "$repository" add -A
git -C "$repository" -c user.name=t -c user.email=t@example.test commit -qm with-text
with_text=$(git -C "$repository" rev-parse HEAD)
fixtures() { bash "$driver" fixtures "$repository" "$work/written" "$@" > "$work/out" 2> "$work/err" || echo "exit $?"; }
check "fixtures writes the parts of a commit under its name" "$(is "$(fixtures "$with_text")" "")"
check "from that commit's tree, and nothing else of it" \
  "$(is "$(cd "$work/written/$with_text" && find . -type f | sort | tr '\n' ' ')" \
    "./pmdoc/schema/blocks.json ./pmdoc/testdata/corpus/one.md ./text/testdata/dispatch-text-references.json ")"
check "each commit gets its own tree" \
  "$(is "$(fixtures "$with_text" "$without_text")$(< "$work/written/$with_text/pmdoc/testdata/corpus/one.md")" "exit 1new corpus")"
check "a commit that lacks a part is refused, and the part is named" \
  "$(contains "$(< "$work/err")" "commit $without_text holds no packages/envoy/internal/dispatch/text/testdata")"
check "a commit of the wrong form is refused" "$(is "$(fixtures HEAD)" "exit 1")"
check "it says so" "$(contains "$(< "$work/err")" "give each commit as 40 lower-case hex characters, not 'HEAD'")"

echo "Case: a bundle with no manifest, or a case with no kind"
check "no manifest fails" \
  "$(is "$(RELEASE_PAIRS_BUNDLE_ROOT=$work/none bash "$driver" run transition forward "$work/candidate" "$work/previous" "$record" TestMigrationOverlap 2> "$work/err" || echo "exit $?")" "exit 1")"
check "it names the manifest" "$(contains "$(< "$work/err")" "holds no $work/none/manifest.json")"
check "a manifest with no compatible release is refused" \
  "$(is "$(jq 'del(.compatible)' "$bundle/manifest.json" > "$work/held.json" && cp "$work/held.json" "$bundle/manifest.json" && run)" "exit 1")"
check "it says so" "$(contains "$(< "$work/err")" "names no older release this driver is compatible with")"
bundle_manifest
check "a case with no kind is refused" \
  "$(is "$(jq '.sets.transition[0] |= del(.kind)' "$bundle/manifest.json" > "$work/held.json" && cp "$work/held.json" "$bundle/manifest.json" && run)" "exit 1")"
check "it says what a kind is" "$(contains "$(< "$work/err")" "with a kind of bundle or source-only")"

summary "release-pairs-bundle.sh"
