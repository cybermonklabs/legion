set -euo pipefail
o=/work/out/rewrite-d57-public-receipts
mkdir -p "$o"
test -n "${DISPATCH_TEST_DATABASE_URL:-}" && test -z "${DISPATCH_REWRITE_DEFINE_MODEL_KIND:-}${DISPATCH_E2E_MODELS:-}${PLAYWRIGHT_BASE_URL:-}" || { echo 'UNKNOWN: no isolated fixture'; exit 3; }
test "$(git rev-parse HEAD)" = 9cfd531a9788ef5fe31202c9890291a51169d6d4
git update-index --refresh && git diff --exit-code HEAD
test "$(git write-tree)" = fcf71f64c9d1dc07695d0a750bfbcf015be05f46
printf 'base tree '; git write-tree
git apply --index "$RT_INPUTS/rewrite-d57-public-receipts.patch"
printf 'candidate tree '; git write-tree
test "$(git write-tree)" = 94b7c6029695975ee6f7c7aea35afbf4adec1950
git diff --exit-code
verdict=0
(cd packages/envoy && go test -tags testhooks -json -parallel 4 -count=1 -timeout=6m -run '^Test(RewriteOfAnIdenticalDecisionKeepsTheDocumentHead|RewriteAtAPendingBrowserEdit|ARewriteOfADecisionBlockWritesANewVersionOfItsDocument|ARefineOfADecisionBlockWritesANewVersionOfItsDocument|ARewriteOfADecisionBlockKeepsItsOptionLines|ARewriteOfADecisionBlockKeepsItsPicture|ADefineOfADecisionBlockTakesTheBlocksOwnWordsAlone)$' ./internal/dispatch/api) > "$o/go.json" 2> "$o/go.stderr" || verdict=1
cat "$o/go.stderr"
jq -r 'select(.Action=="output" and .Test)|.Output' "$o/go.json" > "$o/cases.txt"
jq -r 'select(.Action=="fail" or .Action=="pass" or .Action=="skip" or .Action=="build-output")|[.Test,.Action,.Output]|@tsv' "$o/go.json"
jq -es '([.[] | select(.Test and .Action=="pass" and (.Test|contains("/")|not))] | length)==7 and (any(.Action=="fail" or .Action=="skip")|not)' "$o/go.json" || verdict=1
git diff --cached --name-only -z -- '*.go' | xargs -0 gofmt -w
git diff --full-index --binary > "$o/goformat.patch"
wc -c "$o/goformat.patch"
test ! -s "$o/goformat.patch" || verdict=1
(cd packages/envoy && go test -tags testhooks -count=1 -v -run '^Test(SetAskBlockTextWritesAMarkdownQuestionWithItsPicture|AskBlockQuestionMarkdownLeavesOutTheReadingsABlockClosesWith|SetAskBlockTextWritesAPlainQuestionAsText)$' ./internal/dispatch/docs) > "$o/docs.txt" 2>&1 || verdict=1
cat "$o/docs.txt"
test "$(grep -c '^--- PASS: Test' "$o/docs.txt")" = 3 || verdict=1
gofmt -l packages/envoy/internal/dispatch/api/rewrite_define_test.go packages/envoy/internal/dispatch/docs/ask_block_text.go > "$o/goformat.txt" || verdict=1
test ! -s "$o/goformat.txt" || verdict=1
printf 'verdict before gazelle %s\n' "$verdict"
bash -euo pipefail -c '  setup=$(mktemp -d)
  export BAZELISK_HOME="$setup/cache"
  export PATH="$setup:$PATH"
  export BAZELISK_VERIFY_SHA256=bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa
  pin=37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1
  version=$(cat .bazelversion)
  test "$version" = 8.9.0
  grep -F -- "digest: $pin" .github/ci-tools.yaml
  grep -F -- "digest: $BAZELISK_VERIFY_SHA256" .github/ci-tools.yaml
  curl -fsSL --max-time 100 https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64 -o "$setup/bazel"
  printf '"'"'%s  %s\n'"'"' "$pin" "$setup/bazel" | sha256sum -c -
  chmod +x "$setup/bazel"
  bin="$BAZELISK_HOME/downloads/sha256/$BAZELISK_VERIFY_SHA256/bin"
  mkdir -p "$bin" "$BAZELISK_HOME/downloads/metadata/bazelbuild"
  curl -fsSL --max-time 150 "https://releases.bazel.build/$version/release/bazel-$version-linux-x86_64" -o "$bin/bazel" || curl -fsSL --max-time 150 "https://github.com/bazelbuild/bazel/releases/download/$version/bazel-$version-linux-x86_64" -o "$bin/bazel"
  printf '"'"'%s  %s\n'"'"' "$BAZELISK_VERIFY_SHA256" "$bin/bazel" | sha256sum -c -
  chmod +x "$bin/bazel"
  printf '"'"'%s'"'"' "$BAZELISK_VERIFY_SHA256" > "$BAZELISK_HOME/downloads/metadata/bazelbuild/bazel-$version-linux-x86_64"
  bazel run //:gazelle --jobs=5 --local_resources=memory=11000' > "$o/gazelle.txt" 2>&1 || verdict=1
cat "$o/gazelle.txt"
git ls-files --others --exclude-standard -- '*BUILD.bazel' > "$o/gazelle-new.txt"
test ! -s "$o/gazelle-new.txt" || verdict=1
git diff --full-index --binary -- '*BUILD.bazel' > "$o/gazelle.patch"
wc -c "$o/gazelle.patch"
test ! -s "$o/gazelle.patch" || verdict=1
exit "$verdict"
