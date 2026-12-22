#!/usr/bin/env bash
# Runs the whole-text browser rows at the commit production reports, without addressing production.
# Needs a full commit SHA, an absolute writable TMPDIR, DISPATCH_E2E_PG_BIN naming a local
# Postgres installation with pgvector, and bash, git, bun, bunx, node, go, psql, python3,
# openssl, flock and standard coreutils. Run as a non-root user with Chromium's system libraries.
# The pinned Playwright Chromium must already be downloaded (bun run e2e:install).
# Fetches one commit from the public repository and installs its frozen Bun dependencies.
# Playwright's existing globalSetup starts the real Go Dispatch and a Postgres of the run's own.
# Keeps reports and saved-Markdown attachments under TMPDIR, and removes only its own checkout.
#
#   DISPATCH_E2E_PG_BIN=<absolute Postgres bin directory> TMPDIR=<absolute scratch directory> \
#     bash scripts/e2e/whole-text-input-production.sh <full commit SHA>
set -euo pipefail

refuse() {
  printf 'whole text input production: %s\n' "$*" >&2
  exit 2
}

[ "$#" -eq 1 ] || refuse "usage: bash scripts/e2e/whole-text-input-production.sh <full commit SHA>"
[[ "$1" =~ ^[0-9a-fA-F]{40}$ ]] || refuse "the commit must be a full 40-character hexadecimal SHA"
commit=${1,,}
[[ "${TMPDIR:-}" = /* ]] && [ -d "$TMPDIR" ] && [ -w "$TMPDIR" ] ||
  refuse "TMPDIR must name an existing absolute writable directory"
[[ "${DISPATCH_E2E_PG_BIN:-}" = /* ]] ||
  refuse "DISPATCH_E2E_PG_BIN must name an absolute Postgres bin directory with pgvector installed"
pg_bin=$DISPATCH_E2E_PG_BIN
for program in git bun bunx node go psql python3 openssl flock cmp tee mktemp mkdir rm; do
  command -v "$program" >/dev/null || refuse "missing prerequisite: $program is not on PATH"
done
for program in initdb pg_ctl postgres; do
  [ -x "$pg_bin/$program" ] || refuse "missing prerequisite: $pg_bin/$program is not executable"
done
[ "$EUID" -ne 0 ] || refuse "Postgres initdb requires a non-root user"
browsers_path=${PLAYWRIGHT_BROWSERS_PATH:-}
if [ -n "$browsers_path" ] && [[ "$browsers_path" != /* ]]; then
  refuse "PLAYWRIGHT_BROWSERS_PATH must be absolute when set"
fi
self="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/$(basename "${BASH_SOURCE[0]}")"
driver=scripts/e2e/whole-text-input-production.sh
work=''
evidence=''
stage=setup
cleanup() {
  local status=$?
  trap - EXIT
  [ -z "$work" ] || rm -rf -- "$work"
  if [ -n "$evidence" ]; then
    printf 'Evidence kept: %s\nReport, with the saved-Markdown attachments: %s/report.json\nPlaywright files: %s/test-results\n' \
      "$evidence" "$evidence" "$evidence"
  fi
  if [ "$status" -ne 0 ]; then
    printf 'whole text input production: failed at %s (exit %s)\n' "$stage" "$status" >&2
  fi
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP
umask 077
work=$(mktemp -d "$TMPDIR/whole-text-input-work.XXXXXX")
evidence=$(mktemp -d "$TMPDIR/whole-text-input-evidence.XXXXXX")
tree=$work/repo

stage=fetch
repository=https://github.com/cybermonklabs/legion.git
# `git -C` does not override these: an inherited one would point the commands below at the
# caller's repository, index or object store instead of the fresh checkout.
unset GIT_DIR GIT_WORK_TREE GIT_COMMON_DIR GIT_INDEX_FILE GIT_OBJECT_DIRECTORY \
  GIT_ALTERNATE_OBJECT_DIRECTORIES
git init --quiet "$tree"
GIT_TERMINAL_PROMPT=0 git -C "$tree" -c credential.helper= -c protocol.version=2 \
  -c gc.auto=0 -c maintenance.auto=false fetch --depth=1 --no-tags "$repository" "$commit"
git -C "$tree" -c advice.detachedHead=false checkout --quiet --detach FETCH_HEAD
actual=$(git -C "$tree" rev-parse HEAD)
[ "$actual" = "$commit" ] || refuse "fetched $actual instead of $commit"
printf 'Commit: %s\nDriver: %s at %s\nLocal checkout: %s\nEvidence: %s\n' \
  "$actual" "$driver" "$actual" "$tree" "$evidence"
printf 'commit=%s\ndriver=%s\ncheckout=%s\n' "$actual" "$driver" "$tree" > "$evidence/commit.txt"
[ -f "$tree/$driver" ] || refuse "$commit does not hold $driver"
cmp -s "$self" "$tree/$driver" || refuse "run the copy of $driver from $commit, not a different revision"

# A shell's database, deployed server, prebuilt server or stack manifest must not redirect this run.
# Keep only the explicitly supplied Postgres installation and browser cache from those namespaces.
mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in
    DISPATCH_* | ENVOY_* | NATS_* | FAKE_* | PLAYWRIGHT_* | DATABASE_URL | PG* | PLAIN_HTTP_PORT | REAL_BROKER_PORT | DEV_OIDC_ISSUER_PORT | E2E_MEASURE_FILE)
      unset "$name"
      ;;
  esac
done
export DISPATCH_E2E_PG_BIN="$pg_bin"
[ -z "$browsers_path" ] || export PLAYWRIGHT_BROWSERS_PATH="$browsers_path"

stage=install
cd "$tree"
required_bun=$(< .bun-version)
[ "$(bun --version)" = "$required_bun" ] || refuse "missing prerequisite: Bun $required_bun (see .bun-version at $commit)"
bun install --frozen-lockfile --ignore-scripts
cd packages/dispatch

# These rows seed nine inserted-text shapes and seven single-line compositions in the outer item.
# Escape literal titles before joining them, rather than maintaining a regex beside the titles.
titles=(
  'words put in as one inserted text in the outer item of - - Bravo keep every character @firefox @webkit'
  'words with no line break an input method composes in the outer item of - - Bravo keep every character'
)
printf '%s\n' "${titles[@]}" > "$evidence/titles.txt"
# shellcheck disable=SC2016 # The JavaScript regex includes a literal $, not a shell expansion.
pattern=$(node -e '
  const escape = (text) => text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  console.log("/(?:^| )(?:" + process.argv.slice(1).map(escape).join("|") + ")$/");
' "${titles[@]}")
export PLAYWRIGHT_JSON_OUTPUT_FILE="$evidence/report.json"
stage=browser-rows
status=0
# The spec file goes first: Playwright's --project takes a list, and reads a file written after it
# without `=` as one more project name.
# Under pipefail a failed build, Playwright or tee leads to the `||`: keep the command's status
# where it failed, else tee's, so a log tee could not write fails the run too.
{
  bun run build:contracts &&
    bun --bun run build:web &&
    bunx playwright test --config e2e/playwright.config.ts 'e2e/whole-text-input\.e2e\.ts$' --project=chromium --workers=1 --retries=0 \
      -g "$pattern" \
      --reporter=list,json,./e2e/failure-reporter.ts --output="$evidence/test-results"
} 2>&1 | tee "$evidence/playwright.log" ||
  status=$((PIPESTATUS[0] ? PIPESTATUS[0] : PIPESTATUS[1]))

# Playwright fails an empty selection itself. Also read the report, so skipped rows, a changed
# title or a successful exit without any executed row cannot be recorded as a successful check.
stage=report
report_status=0
node - "$evidence/report.json" "${titles[@]}" <<'JS' || report_status=$?
const fs = require("node:fs");
const [reportPath, ...titles] = process.argv.slice(2);
if (!fs.existsSync(reportPath)) {
  console.error(`No Playwright report was written: ${reportPath}`);
  process.exit(1);
}
const report = JSON.parse(fs.readFileSync(reportPath, "utf8"));
const rows = [];
function collect(suites) {
  for (const suite of suites ?? []) {
    for (const spec of suite.specs ?? []) {
      for (const test of spec.tests ?? []) rows.push({ title: spec.title, ...test });
    }
    collect(suite.suites);
  }
}
collect(report.suites);
for (const row of rows) {
  console.log(`${row.projectName}: ${row.title}: ${row.status}`);
  for (const result of row.results ?? []) {
    for (const attachment of result.attachments ?? []) {
      if (!attachment.name.startsWith("markdown ")) continue;
      console.log(`Saved Markdown attachment: ${attachment.path ?? attachment.name}`);
      if (attachment.body) console.log(Buffer.from(attachment.body, "base64").toString("utf8"));
    }
  }
}
const complete = rows.length === titles.length && titles.every((title) => {
  const matching = rows.filter((row) => row.title === title && row.projectName === "chromium");
  return matching.length === 1 && matching[0].status === "expected" &&
    matching[0].expectedStatus === "passed" && matching[0].results?.length === 1 &&
    matching[0].results[0].status === "passed";
});
if (!complete || report.errors?.length || report.stats?.expected !== titles.length) {
  console.error(`Expected ${titles.length} passed Chromium rows with the exact titles, with no skipped rows or retries.`);
  process.exit(1);
}
console.log(`${rows.length} exact Chromium rows passed. Copy each row's saved-Markdown JSON from its report attachment.`);
JS
[ "$status" -eq 0 ] || exit "$status"
[ "$report_status" -eq 0 ] || exit "$report_status"
printf 'whole text input production: completed at %s\n' "$actual"
