#!/usr/bin/env bash
set -euo pipefail

input=${1:?}
out=/work/w18-quote-final
work=$(mktemp -d "$TMPDIR/w18-quote-final.XXXXXXXX")
mkdir -p "$out" "$work/bin"
sha256sum "$input"/* | tee "$out/input.sha256"
base=$(cat "$input/base.txt")
expected=$(cat "$input/tree.txt")
[[ $(git rev-parse HEAD) == "$base" ]]
git diff --exit-code HEAD
git apply --index --check "$input/source.patch"
git apply --index "$input/source.patch"
source_tree=$(git write-tree)
[[ $source_tree == "$expected" ]]
printf 'base=%s source_tree=%s\n' "$base" "$source_tree" | tee "$out/source.txt"

status=0
check() {
  local name=$1 result=0
  shift
  "$@" > "$out/$name.log" 2>&1 || result=$?
  printf '%s_exit=%d\n' "$name" "$result" | tee -a "$out/status.txt"
  if ((result != 0)); then status=1; fi
}
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
git diff --name-only --diff-filter=ACMR -z "$base" "$source_tree" -- '*.ts' '*.tsx' > "$work/ts-paths"
check biome_format xargs -0 -r node_modules/.bin/biome format --write < "$work/ts-paths"

git diff --name-only --diff-filter=ACMR -z "$base" "$source_tree" -- '*.go' > "$work/go-paths"
xargs -0 -r gofmt -w < "$work/go-paths"
check openapi go -C packages/envoy run ./cmd/dispatch openapi
check openapi_check go -C packages/envoy run ./cmd/dispatch openapi --check
IFS=$'\t' read -r bazel_url bazel_sha < "$input/bazel-pin.tsv"
[[ $bazel_url =~ ^https://[A-Za-z0-9./_-]+$ && $bazel_sha =~ ^[0-9a-f]{64}$ ]]
if curl --fail --location --silent --show-error "$bazel_url" --output "$work/bin/bazel" &&
  printf '%s  %s\n' "$bazel_sha" "$work/bin/bazel" | sha256sum -c && chmod +x "$work/bin/bazel"; then
  check gazelle "$work/bin/bazel" --batch --output_user_root="$work/bazel-root" --host_jvm_args=-Xmx2400m run //:gazelle
else
  printf 'gazelle_exit=127\n' | tee -a "$out/status.txt"
  status=1
fi
python3 - "$base" "$source_tree" "$out/generated.paths" <<'PY'
from pathlib import Path, PurePosixPath
import subprocess
import sys

base, source, output = sys.argv[1:]

def paths(*command):
    return set(subprocess.check_output(command).split(b'\0')) - {b''}

source_go = paths('git', 'diff', '--name-only', '-z', base, source, '--', '*.go')
source_typescript = paths('git', 'diff', '--name-only', '-z', base, source, '--', '*.ts', '*.tsx')
changes = paths('git', 'diff', '--name-only', '-z') | paths('git', 'ls-files', '-z', '--others', '--exclude-standard')
for path in changes:
    known = path in source_go or path in source_typescript or path.startswith((b'packages/contracts/schemas/dispatch-openapi/', b'packages/contracts/schemas/dispatch-openapi-v2/'))
    if not known and PurePosixPath(path.decode()).name == 'BUILD.bazel':
        known = any(PurePosixPath(path.decode()).parent == PurePosixPath(go.decode()).parent for go in source_go)
    assert known, f'generator changed an unrelated path: {path!r}'
Path(output).write_bytes(b''.join(path + b'\0' for path in sorted(changes)))
PY
if [[ -s $out/generated.paths ]]; then
  git add -A --pathspec-from-file="$out/generated.paths" --pathspec-file-nul
fi
git diff --cached --binary --full-index "$source_tree" > "$out/generated.patch"
tested_tree=$(git write-tree)
printf 'tested_tree=%s\n' "$tested_tree" | tee -a "$out/source.txt"
git diff --cached --check "$base"
sha256sum "$out/generated.patch" | tee -a "$out/source.txt"

(cd packages/dispatch && bun ../contracts/scripts/gen-api.ts && bun run build:contracts)
python3 - "$PWD" "$input" "$work/recipient-control.json" <<'PY'
import json
from pathlib import Path
import sys

root, staged, output = map(Path, sys.argv[1:])
file = root / "packages/envoy/internal/dispatch/pmdoc/display_places.go"
legacy = staged / "legacy-display-places.go"
Path(output).write_text(json.dumps({"Replace": {str(file): str(legacy)}}))
PY
legacy_parser=0
go -C packages/envoy test -overlay "$work/recipient-control.json" -tags testhooks -count=1 -v \
  -run '^TestReadBodyPartyReferencesPastDocumentWeightLimit$' ./internal/dispatch/pmdoc > "$out/legacy-recipient-control.log" 2>&1 || legacy_parser=$?
printf 'legacy_recipient_control_exit=%d\n' "$legacy_parser" | tee -a "$out/status.txt"
[[ $legacy_parser == 1 ]] || status=1
check pmdoc go -C packages/envoy test -tags testhooks -count=1 -v ./internal/dispatch/pmdoc
check api_quote go -C packages/envoy test -tags testhooks -count=1 -v -run 'Test.*(Quote|SourceRange|BlockRangeAnchorChecksTheIntendedBlockAndOffsets|BodyParties|BodyPartyRanges|OverBudgetBodyCannotInferRecipients|SavedBlock|SavedVersion(Block|Address)|SavedSource|AVersionsDisplayTreeIsStoredOnItsFirstRead)' ./internal/dispatch/api
check docs_quote go -C packages/envoy test -tags testhooks -count=1 -v -run 'Test.*(Quote|SourceRange|SavedVersionBlock)' ./internal/dispatch/docs
check proof_types bash -c 'cd packages/proof-editor && env NODE_OPTIONS=--max-old-space-size=6144 bun run typecheck'
check proof_range bash -c 'cd packages/proof-editor && bun test --preload @legion/test-fixtures/row-deadline tests/quote-source-range.test.ts'
check types bash -c 'cd packages/dispatch && env NODE_OPTIONS=--max-old-space-size=6144 bun run typecheck'
check fields bash -c 'cd packages/pi-legion && bun test --timeout=60000 scripts/skill-scenarios/controller-p0-api-fields.test.ts'
check routes bash -c 'cd packages/dispatch && env DISPATCH_BUILD=bazel bun --bun run build:web -- --manifest --outDir "$1/budget-web" && env TEST_SRCDIR="$1" BUN_RUNNER_RUNFILE_ONLY_WEB_DIST=budget-web bun web/scripts/check-route-chunks.ts' _ "$work"
check identity bash -c "cd packages/dispatch && bun run test:web --timeout 410000 web/src/app-sign-out.test.tsx -t 'a waiting quote cannot reach'"
check storage bash -c 'cd packages/dispatch && bun run test:web web/src/features/conversation/held-sends.test.ts'
check document_runtime bash -c 'cd packages/dispatch && bun run test:web web/src/features/doc/document-quote.test.ts web/src/features/doc/ProofDocument.admission.test.tsx web/src/features/doc/VersionView.test.tsx web/src/features/threads/selection-markdown.test.ts'
check browser_build bash -c 'cd packages/dispatch && bun run build:web:test --outDir "$1/web"' _ "$work"
for target in cmd/dispatch:dispatch cmd/cipherd:broker cmd/dev-oidc-issuer:dev-oidc-issuer internal/cipher/ciphertest/requestseed:requestseed internal/testnats/cmd/natsd:natsd; do
  go -C packages/envoy build -tags testhooks -o "$work/bin/${target#*:}" "./${target%%:*}"
done
sha256sum "$work/bin/dispatch" "$work/web/index.html" | tee "$out/fixture.sha256"
cp "$input/witness.e2e.ts" packages/dispatch/e2e/quote-composition-witness.e2e.ts
git apply --check "$input/QuoteAcceptance-witness.patch"
git apply "$input/QuoteAcceptance-witness.patch"
python3 "$input/phone-scope.py" witness packages/dispatch/e2e/ask-card-quote.e2e.ts packages/dispatch/e2e/quote-composition-witness.e2e.ts
cp "$input/quote-bar-chrome-follow-up.e2e.ts" "$input/quote-source-shapes.e2e.ts" "$input/quote-saved-source-witness.e2e.ts" "$input/quote-table-selection.e2e.ts" packages/dispatch/e2e/
if [[ -f $input/supplemental-fixtures.patch ]]; then
  git apply --check "$input/supplemental-fixtures.patch"
  git apply "$input/supplemental-fixtures.patch"
fi

run_browser() {
  local name=$1
  shift
  (
    cd packages/dispatch
    env -u DATABASE_URL -u DISPATCH_TEST_DATABASE_URL -u PLAYWRIGHT_BASE_URL -u DISPATCH_E2E_REUSE_SERVERS \
      DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin DISPATCH_E2E_SERVER_BIN="$work/bin/dispatch" \
      DISPATCH_E2E_ISSUER_BIN="$work/bin/dev-oidc-issuer" DISPATCH_E2E_BROKER_BIN_DIR="$work/bin" \
      DISPATCH_E2E_WEB_DIST="$work/web" TEST_UNDECLARED_OUTPUTS_DIR="$out" DISPATCH_E2E_PROCESSES=1 \
      PLAYWRIGHT_JUNIT_OUTPUT_FILE="$out/$name.xml" PLAYWRIGHT_JUNIT_INCLUDE_PROJECT_IN_TEST_NAME=1 \
      node node_modules/@playwright/test/cli.js test --config=e2e/playwright.config.ts --workers=1 --retries=0 --trace=retain-on-failure --reporter=line,junit --output="$out/$name-traces" "$@"
  )
}

for browser in chromium iphone; do
  pattern=$(python3 - "$input/manifest.json" "$browser" <<'PY'
import json
import re
import sys
from pathlib import Path

manifest, browser = sys.argv[1:]
names = {name.partition('] ')[2] for name in json.loads(Path(manifest).read_text())['cases'] if name.startswith('[' + browser + '] ')}
assert len(names) == {'chromium': 40, 'iphone': 19}[browser]
names.add('document Quote reply opens the composer from Spec @phone')
if browser == 'chromium':
    names.update({"a comment drawn under its block in a document quotes into its thread's reply box", "the shortcut help lists q on the ask card and on the page"})
print('|'.join(['W18 acceptance:'] + [re.escape(name) + '$' for name in sorted(names)]))
PY
  )
  check "$browser" run_browser "$browser" --project="$browser" --grep "$pattern" e2e/quote-composition-witness.e2e.ts
done
check stock run_browser stock --project=chromium --project=iphone --grep 'a live project quote keeps selected words across paragraphs and links to the first block @phone$' e2e/ask-card-quote.e2e.ts
W18_VERIFY_TYPED_SOURCE=1 check review run_browser review --project=chromium --project=iphone e2e/quote-bar-chrome-follow-up.e2e.ts e2e/quote-source-shapes.e2e.ts e2e/quote-saved-source-witness.e2e.ts e2e/quote-table-selection.e2e.ts
check browser_audit python3 "$input/audit-final-xml.py" --manifest "$input/manifest.json" \
  --extra-case review chromium quote-table-selection.e2e.ts 'W18 table selection: Quote reply preserves all four selected cells and leaves out the third column @phone' \
  --extra-case review iphone quote-table-selection.e2e.ts 'W18 table selection: Quote reply preserves all four selected cells and leaves out the third column @phone' \
  "$out"

python3 - "$out" <<'PY'
from pathlib import Path
import sys

out = Path(sys.argv[1])
assert sum(line.startswith('route=') for line in (out / 'routes.log').read_text().splitlines()) == 23
assert sum(line.startswith('(pass) controller-p0 T40:') for line in (out / 'fields.log').read_text().splitlines()) == 2
assert sum(line.startswith('(pass)') for line in (out / 'identity.log').read_text().splitlines()) == 2
for log, required in {
    'pmdoc': (
        'TestBlockQuoteRangeUsesTheBlockAndUTF16Offsets',
        'TestBlockQuoteRangeKeepsInlineObjectsAndSpaces',
        'TestVerifyQuoteSourceRangeChecksTheSelectedTree',
        'TestVerifyQuoteSourceRangeReadsOnlyTheSelectedTableCells',
        'TestReadBodyPartyReferencesPastDocumentWeightLimit',
        'TestReadBodyPartyReferencesDiscardsIncompleteParse',
        'TestSavedBlockAddressesFollowTheVersionTree',
    ),
    'api_quote': (
        'TestQuotedBodyPartiesRemainCitations',
        'TestBodyPartyRangesKeepAuthoredTableAndListRecipients',
        'TestBodyPartyRangesExcludeFootnoteDefinitions',
        'TestOverBudgetBodyCannotInferRecipients',
        'TestSavedVersionAddressTreeNegotiation',
        'TestSavedVersionBlockChecksVisibility',
        'TestSavedBlockReferenceReadsTheRequestedVersion',
        'TestProjectQuoteSourceRangeAcrossAPIVersions',
        'TestBlockRangeAnchorChecksTheIntendedBlockAndOffsets',
        'TestQuoteSourceRangeIsDocumentedInBothAPIVersions',
        'TestAVersionsDisplayTreeIsStoredOnItsFirstRead',
    ),
    'docs_quote': ('TestLegacyQuoteSnapshotRequiresTheOriginalWholeDocument',),
}.items():
    lines = (out / f'{log}.log').read_text().splitlines()
    for name in required:
        assert any(line.startswith(f'--- PASS: {name} (') for line in lines), (log, name)
assert sum(line.startswith('(pass)') for line in (out / 'document_runtime.log').read_text().splitlines()) > 0
legacy = (out / 'legacy-recipient-control.log').read_text()
assert 'body recipients = [], want [role:reviewer]' in legacy
assert '--- PASS: TestReadBodyPartyReferencesPastDocumentWeightLimit/quoted_code_and_footnote_citations_alone ' in legacy
PY
exit "$status"
