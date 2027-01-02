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
candidate=sha256:$(printf 'c%.0s' {1..64})
driver_digest=sha256:$(printf 'd%.0s' {1..64})
bundle_digest=sha256:$(printf '2%.0s' {1..64})
index=sha256:$(printf 'e%.0s' {1..64})
platform=sha256:$(printf '1%.0s' {1..64})

bundle=$work/bundle
mkdir -p "$bundle/bin"
case_binary() {
  cat > "$bundle/bin/$1" << SH
#!/usr/bin/env bash
[[ -n \${DISPATCH_PREVIOUS_BUILD-} ]] || { echo "no DISPATCH_PREVIOUS_BUILD" >&2; exit 2; }
if [[ -e "$work/setting-$1" ]]; then
  echo "DISPATCH_TEST_DELIVERY_STANDBY_REPORTS is a setting of dispatchd-test, the build with -tags testhooks, and this build refuses it"
  exit 1
fi
[[ ! -e "$work/silent-$1" ]] || exec echo "--- PASS: $1 (0.00s)"
echo "    twobuild_harness_test.go:99: DISPATCH_PREVIOUS_BUILD holds the build of commit \$(cat "$work/loaded")"
echo "    contract.go:24: two-build transition case: $1"
echo "--- PASS: $1 (0.00s)"
[[ ! -e "$work/fail-$1" ]]
SH
  chmod +x "$bundle/bin/$1"
}
case_binary TestA
case_binary TestB
printf %s "$previous" > "$work/loaded"
bundle_manifest() {
  printf '%s\t%s\t%s\t%s\n' \
    transition TestA bundle bin/TestA \
    transition TestB bundle bin/TestB \
    transition TestC source-only "it starts the candidate with a test setting" \
    full TestA bundle bin/TestA |
    bash "$script_dir/release-pairs-bundle-manifest.sh" legion-envoy-v9.9.9 "$release" "$candidate" > "$bundle/manifest.json"
}
bundle_manifest

prepared=$work/prepared
mkdir -p "$prepared/build"
printf '%s\n' "$index" > "$prepared/INDEX_DIGEST"
printf '%s\n' "$platform" > "$prepared/MANIFEST_DIGEST"
printf '%s\n' "$previous" > "$prepared/COMMIT"

mkdir "$work/bin"
for tool in curl wget gh skopeo docker git; do
  printf '#!/usr/bin/env bash\necho "%s: this run has no network" >&2\nexit 9\n' "$tool" > "$work/bin/$tool"
  chmod +x "$work/bin/$tool"
done

record=$work/record.json
run() {
  rm -f "$record"
  RELEASE_PAIRS_BUNDLE_ROOT=$bundle RELEASE_PAIRS_DRIVER_DIGEST=$driver_digest RELEASE_PAIRS_BUNDLE_DIGEST=$bundle_digest \
    PATH="$work/bin:$PATH" bash "$driver" run "${1:-transition}" "$prepared" "$record" \
    > "$work/out" 2> "$work/err" || echo "exit $?"
}
result() { jq -c "$1" "$record"; }

echo "Case: the transition set of the bundle, beside a prepared image"
check "it passes" "$(is "$(run)" "")"
check "the record holds the set, both commits and the conclusion" \
  "$(is "$(result '[.set, .commit, .tested, .conclusion, .source]')" \
    "[\"transition\",\"$previous\",\"$release\",\"success\",\"bundle\"]")"
check "it names each case it ran, with the build the case loaded" \
  "$(is "$(result '[.cases[] | [.case, .status, .loaded.DISPATCH_PREVIOUS_BUILD[0]]]')" \
    "[[\"TestA\",\"passed\",\"$previous\"],[\"TestB\",\"passed\",\"$previous\"]]")"
check "the loaded build is the one the image's label gives" \
  "$(is "$(result '.loaded.DISPATCH_PREVIOUS_BUILD')" "[\"$previous\"]")"
check "the full set runs its own cases" "$(is "$(run full)" "")"
check "and records them" "$(is "$(result '[.set, (.cases | map(.case))]')" '["full",["TestA"]]')"

echo "Case: the case set of a run"
run > /dev/null
check "the record names the bundle cases it ran" "$(is "$(result '.case_set.bundle')" '["TestA","TestB"]')"
check "and each source-only case, with its reason, which it did not run" \
  "$(is "$(result '.case_set.source_only')" '[{"case":"TestC","reason":"it starts the candidate with a test setting"}]')"
check "the manifest command lists the kind and reason of each case" \
  "$(is "$(RELEASE_PAIRS_BUNDLE_ROOT=$bundle bash "$driver" manifest transition | tr '\n' '|')" \
    "TestA bundle |TestB bundle |TestC source-only it starts the candidate with a test setting|")"

echo "Case: each input of the run"
check "the record names the candidate, the driver, the bundle and the build it ran beside" \
  "$(is "$(result '[.inputs[] | [.role, .media_type, .index_digest, .manifest_digest]]')" \
    "[[\"candidate\",\"image\",\"$candidate\",null],[\"driver\",\"image\",\"$driver_digest\",null],[\"bundle\",\"image\",\"$bundle_digest\",null],[\"previous\",\"image\",\"$index\",\"$platform\"]]")"
check "a run with no driver digest is refused" \
  "$(is "$(RELEASE_PAIRS_BUNDLE_ROOT=$bundle RELEASE_PAIRS_BUNDLE_DIGEST=$bundle_digest bash "$driver" run transition "$prepared" "$record" 2> "$work/err" || echo "exit $?")" "exit 1")"
check "it names the setting" "$(contains "$(< "$work/err")" "RELEASE_PAIRS_DRIVER_DIGEST gives no digest of the image this run comes from")"
check "a run with a bundle digest by tag is refused" \
  "$(is "$(RELEASE_PAIRS_BUNDLE_ROOT=$bundle RELEASE_PAIRS_DRIVER_DIGEST=$driver_digest RELEASE_PAIRS_BUNDLE_DIGEST=latest bash "$driver" run transition "$prepared" "$record" 2> "$work/err" || echo "exit $?")" "exit 1")"
check "it names the setting" "$(contains "$(< "$work/err")" "RELEASE_PAIRS_BUNDLE_DIGEST gives no digest of the image this run comes from")"
check "a manifest with no candidate input is refused" \
  "$(is "$(jq '.inputs[0].role = "daemon"' "$bundle/manifest.json" > "$work/held.json" && cp "$work/held.json" "$bundle/manifest.json" && run)" "exit 1")"
check "it says so" "$(contains "$(< "$work/err")" "names no candidate input")"
bundle_manifest

echo "Case: a run makes no network call"
check "the tools of this run answer no network" "$(is "$("$work/bin/curl" https://example.test 2>&1)" "curl: this run has no network")"
check "prepare under the same tools fails, so the control can fail" \
  "$(is "$(PATH="$work/bin:$PATH" bash "$driver" prepare "ghcr.io/x/y@$index" "$work/pulled" 2> "$work/err" || echo "exit $?")" "exit 1")"
check "it names the copy it could not make" "$(contains "$(< "$work/err")" "skopeo could not copy")"
check "the run passes with those same tools on PATH" "$(is "$(run)" "")"

echo "Case: a build that is not a published image"
mv "$prepared/INDEX_DIGEST" "$work/held"
check "a directory with no INDEX_DIGEST is refused" "$(is "$(run)" "exit 1")"
check "it says a source build cannot take its place" \
  "$(contains "$(< "$work/err")" "this run would test a build from source")"
mv "$work/held" "$prepared/INDEX_DIGEST"
printf %s "$(printf 'f%.0s' {1..40})" > "$work/loaded"
check "a test that loaded another build fails the run" "$(is "$(run)" "exit 1")"
check "it names both commits" "$(contains "$(< "$work/err")" "a test loaded the build of commit ")"
printf %s "$previous" > "$work/loaded"

echo "Case: a bundle case that the published executable refuses a test setting for"
touch "$work/setting-TestB"
check "it fails the run" "$(is "$(run)" "exit 1")"
check "it names the case and says the manifest lists it source-only" \
  "$(contains "$(< "$work/err")" "TestB needs a test setting that the published executable refuses, so the manifest lists it source-only, not bundle")"
check "the record holds the case as refused, never as a pass" \
  "$(is "$(result '[.conclusion, (.cases[] | select(.case == "TestB") | .status)]')" '["failure","refused"]')"
rm "$work/setting-TestB"

echo "Case: a case that did not run"
touch "$work/silent-TestB"
check "a case whose log holds no case line fails the run" "$(is "$(run)" "exit 1")"
check "it names the case" "$(contains "$(< "$work/err")" "TestB (its log holds no case line, so the case did not run)")"
check "the record says the case is absent" \
  "$(is "$(result '[.conclusion, (.cases[] | select(.case == "TestB") | .status)]')" '["failure","absent"]')"
rm "$work/silent-TestB"
touch "$work/fail-TestB"
check "a failed case fails the run" "$(is "$(run)" "exit 1")"
check "it names the case" "$(contains "$(< "$work/err")" "TestB (the test failed)")"
rm "$work/fail-TestB"
mv "$bundle/bin/TestB" "$work/held"
check "a case with no binary in the bundle fails the run" "$(is "$(run)" "exit 1")"
check "it names the binary" "$(contains "$(< "$work/err")" "the bundle holds no runnable bin/TestB")"
mv "$work/held" "$bundle/bin/TestB"

echo "Case: what prepare takes"
prepare() { PATH="$work/bin:$PATH" bash "$driver" prepare "$1" "$work/pulled" 2> "$work/err" || echo "exit $?"; }
check "a reference by tag is refused" "$(is "$(prepare ghcr.io/x/y:latest)" "exit 1")"
check "it says a published image by digest" "$(contains "$(< "$work/err")" "a published image by digest")"
check "a bare digest is refused" "$(is "$(prepare "$index")" "exit 1")"

echo "Case: a bundle with no manifest"
check "it fails" "$(is "$(RELEASE_PAIRS_BUNDLE_ROOT=$work/none bash "$driver" run transition "$prepared" "$record" 2> "$work/err" || echo "exit $?")" "exit 1")"
check "it names the manifest" "$(contains "$(< "$work/err")" "holds no $work/none/manifest.json")"
check "a case with no kind is refused" \
  "$(is "$(jq '.sets.transition[0] |= del(.kind)' "$bundle/manifest.json" > "$work/held.json" && cp "$work/held.json" "$bundle/manifest.json" && run)" "exit 1")"
check "it says what a kind is" "$(contains "$(< "$work/err")" "with a kind of bundle or source-only")"

summary "release-pairs-bundle.sh"
