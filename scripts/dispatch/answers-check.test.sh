#!/usr/bin/env bash
# answers-check.test.sh: proves answers-check.sh's behaviour without Dispatch. A fake `dispatch` on
# PATH answers every handoff-read, doc-read and read call from fixture files this test writes, so no
# call reaches a server; the keys and ids are made up (ACME-1, ACME-2, ACME-3). It answers a
# handoff-read by issue (ACME-1 alone has a handoff) and a doc-read by issue, artifact and version,
# and fails (exit 1) for an issue or a version it has no fixture for. ACME-1's findings document
# is answered only at version 3 and its proposals document only at version 2 (the
# --findings-version 2 case alone adds a findings fixture at version 2), so the passing case proves
# the script reads those versions. ACME-3, an issue folded into ACME-1, has a findings document
# at version 1 and no proposals document; ACME-1's handoff holds its rows as `docs_answers`. Each
# case but the one outside a git repository runs in cmd/ of a fixture git repository whose tests
# are TestOne and TestTwo, in pkg/one_test.go (the names the passing rows' evidence holds),
# TestAfterRaw, in pkg/raw_test.go, and TestNewline, in a file whose name holds a newline; cmd/
# holds no test, so the passing case proves the script reads the whole repository. The tracked
# testdata/root_test.go and pkg/testdata/deep/deep_test.go declare TestRootData and TestDeepData,
# and pkg/loose_test.go, which git does not track, declares TestLoose.
#
# It covers one case each: a passing table; a missing id; a doubled id; a row with no evidence; a
# row naming an absent spec block (#b-r-nonesuch@v3); a rejected row with no rejected_by; a
# rejected row whose rejected_by (dispatch://ACME-1/comment/a) holds no uuid; a rejected row whose
# rejected_by names a project, not an issue (dispatch://ACME/comment/<uuid>); the
# default read of the table from the implement handoff; a failed findings read (which exits 2 and
# names --version 3); a failed spec read (which exits 2); a row with no entry (reported by its
# index); a holder with no version; a spec holder at a version that exists but does not hold the
# block (v2; the block is in v3); a spec holder at a version newer than the approved one (v4, the
# approved is v3); an artifact holder (ACME-2's findings-md at v2) that passes inside a passing
# table; the same entry at a version that does not hold it (v1); an artifact holder naming
# F-other-0. at v1, which holds only F-other-02 (a pattern match would pass it); an artifact holder
# naming F-other-02: at v2, which holds F-other-02 (the fragment carries the heading's delimiter);
# holders that are the passing row's link as a string, not an array; holders that hold a null
# beside that link; a holder that is an empty string; a holder string that is the passing row's
# link twice, joined by a newline (one holder, not two); a row with no holders field;
# a row whose evidence names TestOne/case and TestGone, which only pkg/gone.go, not a test file,
# declares (the line names TestGone alone); a row whose evidence names TestAfterRaw, TestRaw and
# TestInComment, where pkg/raw_test.go has a `func TestRaw(` line only inside a raw string and a
# `func TestInComment(` line only inside a block comment, after a string, a rune and a line
# comment that each hold a backtick (the line names TestRaw and TestInComment alone); a row whose
# evidence names TestNewline, which passes; a row whose evidence names TestRootData and
# TestDeepData (the line names both); a row whose evidence names TestLoose; a row whose evidence
# holds PENDING (the line names the first 80 characters of the evidence) and a row whose answer is
# PENDING; a row naming a test, run outside any git repository (exit 2);
# --findings-version 2, which reads version 2's different ids; --findings-version x, a usage
# error (exit 2); the docs_answers form, ACME-1's handoff's `docs_answers` table against ACME-3,
# which passes; a docs_answers table missing an id of ACME-3; a docs_answers table whose rows carry
# no holders field, which passes; a docs_answers row whose holders are a string; and --table with
# --table-key, and --no-proposals with --proposals-version, each a usage error (exit 2) in a call
# that passes without the other flag. Each case asserts the exit status and the line that names
# the fault.
#
# Run it with `bash scripts/dispatch/answers-check.test.sh` from the repository root.
set -uo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
script=$here/answers-check.sh

tmp=$(mktemp -d "${TMPDIR:-/tmp}/answers-check-test.XXXXXX")
cleanup() { rm -rf -- "$tmp"; }
trap cleanup EXIT

fix=$tmp/fix
bin=$tmp/bin
mkdir -p "$fix" "$bin"

fails=0
# shellcheck disable=SC2059 # $1 is the caller's printf format string, filled by the rest of $@
fail() { printf 'FAIL: '; printf "$@"; printf '\n'; fails=$(( fails + 1 )); }
pass() { printf 'PASS: %s\n' "$1"; }

# ---- the fake dispatch ----------------------------------------------------------------------

printf '#!%s\n' "$BASH" >"$bin/dispatch"
cat >>"$bin/dispatch" <<'EOF'
# The fake dispatch: answers each read from a file under $FIX, named for the call. A handoff-read
# is answered from $FIX/<issue>.handoff.txt and a doc-read from
# $FIX/<issue>.<artifact>.v<version>.txt; each fails (exit 1, naming what it lacks) when there is
# no such file. It never reaches a server and holds no credential.
set -u
sub=${1-}; shift || true
issue= artifact= version= phase=
while [ $# -gt 0 ]; do
  case $1 in
    --issue) issue=$2; shift 2 ;;
    --artifact) artifact=$2; shift 2 ;;
    --version) version=$2; shift 2 ;;
    --phase) phase=$2; shift 2 ;;
    *) shift ;;
  esac
done
FAKE_FAIL=${FAKE_FAIL-}
: "$phase"
case $sub in
  handoff-read)
    [ "$FAKE_FAIL" != handoff ] || { echo "fake dispatch: handoff-read forced failure" >&2; exit 1; }
    handoff=$FIX/$issue.handoff.txt
    [ -f "$handoff" ] || { echo "fake dispatch: no implement handoff of $issue" >&2; exit 1; }
    cat "$handoff" ;;
  read)
    [ "$artifact" = spec ] || { echo "fake dispatch: no read for artifact $artifact" >&2; exit 2; }
    [ "$FAKE_FAIL" != spec-read ] || { echo "fake dispatch: spec read forced failure" >&2; exit 1; }
    cat "$FIX/spec-read.txt" ;;
  doc-read)
    [ "$FAKE_FAIL" != "$artifact" ] || { echo "fake dispatch: $artifact read forced failure" >&2; exit 1; }
    doc=$FIX/$issue.$artifact.v$version.txt
    if [ -z "$version" ] || [ ! -f "$doc" ]; then
      echo "fake dispatch: no $artifact of $issue at version ${version:-(none)}" >&2
      exit 1
    fi
    cat "$doc" ;;
  *) echo "fake dispatch: no subcommand $sub" >&2; exit 2 ;;
esac
EOF
chmod +x "$bin/dispatch"
export PATH="$bin:$PATH"

# ---- the fixtures (made-up keys and ids) ----------------------------------------------------

# ACME-1's findings at version 3 only; the --findings-version 2 case adds version 2 for its run.
cat >"$fix/ACME-1.findings-md.v3.txt" <<'EOF'
# Findings routed to this issue

### F-acme-01: the first finding

- **What is wrong:** something.

### F-acme-02: the second finding

- **What is wrong:** something else.

Document token: sha256:deadbeef
EOF

# ACME-1's proposals at version 2 only.
cat >"$fix/ACME-1.proposals-md.v2.txt" <<'EOF'
# Proposals of this issue

### P-acme-01: the first proposal

- **Change:** do the thing.

Document token: sha256:feedface
EOF

# ACME-1's spec: approved at v3; v2 does not yet hold r-good; v4 holds it but nobody approved v4.
cat >"$fix/spec-read.txt" <<'EOF'
Issue ACME-1: a made-up issue

Artifacts:
- spec (document)
Approval: approved v3 by nobody@example.com, content sha256:0000
EOF

cat >"$fix/ACME-1.spec.v2.txt" <<'EOF'
# Spec

::::requirement{#r-early}
An earlier block; the good block comes in version 3.
::::

Document token: sha256:0ddba11
EOF

cat >"$fix/ACME-1.spec.v3.txt" <<'EOF'
# Spec

::::requirement{#r-good}
The spec holds this block.
::::

Document token: sha256:0ddba12
Approval: approved v3 by nobody@example.com
EOF

cat >"$fix/ACME-1.spec.v4.txt" <<'EOF'
# Spec

::::requirement{#r-good}
The spec holds this block.
::::

::::requirement{#r-later}
A block added after the approval.
::::

Document token: sha256:0ddba13
EOF

# ACME-2, an issue outside the tree: its findings hold F-other-01 at v2, not at v1.
cat >"$fix/ACME-2.findings-md.v1.txt" <<'EOF'
# Findings of the other issue

### F-other-02: a finding the other issue had first

- **What is wrong:** something.

Document token: sha256:cafef00d
EOF

cat >"$fix/ACME-2.findings-md.v2.txt" <<'EOF'
# Findings of the other issue

### F-other-01: the finding a row names

- **What is wrong:** something.

### F-other-02: a finding the other issue had first

- **What is wrong:** something.

Document token: sha256:cafef00e
EOF

# ACME-3, an issue folded into ACME-1: findings at version 1 only, and no proposals document.
cat >"$fix/ACME-3.findings-md.v1.txt" <<'EOF'
# Findings of the folded issue

### F-third-01: the folded issue's first finding

- **What is wrong:** something.

### F-third-02: the folded issue's second finding

- **What is wrong:** something else.

Document token: sha256:0f01d3d1
EOF

# The repository each case runs in: its tests are TestOne, TestTwo and TestAfterRaw; pkg/gone.go
# declares TestGone, but it is not a test file. The tracked test files under testdata directories
# and the untracked pkg/loose_test.go declare tests that do not count. cmd/ holds no test.
tree=$tmp/tree
mkdir -p "$tree/pkg/testdata/deep" "$tree/testdata" "$tree/cmd"
cat >"$tree/pkg/one_test.go" <<'EOF'
package pkg

import "testing"

func TestOne(t *testing.T) {}

func TestTwo(t *testing.T) {}
EOF
cat >"$tree/pkg/gone.go" <<'EOF'
package pkg

import "testing"

func TestGone(t *testing.T) {}
EOF
cat >"$tree/pkg/raw_test.go" <<'EOF'
package pkg

import "testing"

var tick = "`" + string('`') // a ` here

/* a ` here, and
func TestInComment(t *testing.T) {}
*/

const fixture = `
func TestRaw(t *testing.T) {}
`

func TestAfterRaw(t *testing.T) {}
EOF
printf 'package pkg\n\nimport "testing"\n\nfunc TestNewline(t *testing.T) {}\n' >"$tree/pkg/new"$'\n'"line_test.go"
printf 'package testdata\n\nimport "testing"\n\nfunc TestRootData(t *testing.T) {}\n' >"$tree/testdata/root_test.go"
printf 'package deep\n\nimport "testing"\n\nfunc TestDeepData(t *testing.T) {}\n' >"$tree/pkg/testdata/deep/deep_test.go"
git -C "$tree" init -q
git -C "$tree" add pkg testdata
printf 'package pkg\n\nimport "testing"\n\nfunc TestLoose(t *testing.T) {}\n' >"$tree/pkg/loose_test.go"
run_dir=$tree/cmd

# The passing rows: one per id, each with an answer, evidence, and (for F-acme-01) a holder the
# fixtures hold at the version it names.
pass_rows='[
  {"entry":"F-acme-01","parent_answer":"fix","answer":"fix","evidence":"TestOne","holders":["dispatch://ACME-1/spec#b-r-good@v3"],"rejected_by":null},
  {"entry":"F-acme-02","parent_answer":"fix","answer":"fix","evidence":"TestTwo","holders":[],"rejected_by":null},
  {"entry":"P-acme-01","parent_answer":"adopt","answer":"adopt","evidence":"c-series","holders":[],"rejected_by":null}
]'

printf '%s\n' "$pass_rows" >"$fix/pass.json"

# The passing docs_answers rows of ACME-3, one per id of its findings: one names a holder in
# ACME-3's findings at version 1, and one is rejected.
docs_rows='[
  {"entry":"F-third-01","parent_answer":"fix","answer":"fix","evidence":"TestOne","holders":["dispatch://ACME-3/artifact/findings-md#F-third-01@v1"],"rejected_by":null},
  {"entry":"F-third-02","parent_answer":"reject","answer":"rejected","evidence":"out of scope","holders":[],"rejected_by":"dispatch://ACME-1/comment/0b0b0b0b-0000-4000-8000-000000000001"}
]'

printf '%s\n' "$docs_rows" >"$fix/docs.json"

# ACME-1's handoff body is `{"answers": <the passing rows>, "docs_answers": <ACME-3's rows>}`.
{
  printf 'ACME-1 implement handoff, version 1 (id 11111111), written by nobody at 2026-01-01T00:00:00Z\n'
  jq -c "{answers: $pass_rows, docs_answers: $docs_rows}" <<<'{}'
} >"$fix/ACME-1.handoff.txt"

# A docs_answers table missing the F-third-02 row.
jq -c '[.[] | select(.entry != "F-third-02")]' <<<"$docs_rows" >"$fix/docs-missing.json"

# A docs_answers table whose rows carry no holders field.
jq -c '[.[] | del(.holders)]' <<<"$docs_rows" >"$fix/docs-noholders.json"

# A docs_answers table whose F-third-01 holders are its link as a string, not an array.
jq -c '[.[] | if .entry == "F-third-01" then .holders = "dispatch://ACME-3/artifact/findings-md#F-third-01@v1" else . end]' <<<"$docs_rows" >"$fix/docs-holders-string.json"

# A table missing the P-acme-01 row.
jq -c '[.[] | select(.entry != "P-acme-01")]' <<<"$pass_rows" >"$fix/missing.json"

# A table with F-acme-01 twice.
jq -c '. + [.[0]]' <<<"$pass_rows" >"$fix/doubled.json"

# A table whose F-acme-02 row has empty evidence.
jq -c '[.[] | if .entry == "F-acme-02" then .evidence = "" else . end]' <<<"$pass_rows" >"$fix/noevidence.json"

# A table whose F-acme-01 row names a spec block the spec does not hold.
jq -c '[.[] | if .entry == "F-acme-01" then .holders = ["dispatch://ACME-1/spec#b-r-nonesuch@v3"] else . end]' <<<"$pass_rows" >"$fix/badholder.json"

# A table whose F-acme-01 holders are the passing row's link as a string, not an array.
jq -c '[.[] | if .entry == "F-acme-01" then .holders = "dispatch://ACME-1/spec#b-r-good@v3" else . end]' <<<"$pass_rows" >"$fix/holders-string.json"

# A table whose F-acme-01 holders hold a null beside the passing row's link.
jq -c '[.[] | if .entry == "F-acme-01" then .holders += [null] else . end]' <<<"$pass_rows" >"$fix/holders-null.json"

# A table whose F-acme-02 holders hold an empty string.
jq -c '[.[] | if .entry == "F-acme-02" then .holders = [""] else . end]' <<<"$pass_rows" >"$fix/holders-empty.json"

# A table whose F-acme-01 holder is the passing row's link twice in one string, joined by a newline.
jq -c '[.[] | if .entry == "F-acme-01" then .holders = ["dispatch://ACME-1/spec#b-r-good@v3\ndispatch://ACME-1/spec#b-r-good@v3"] else . end]' <<<"$pass_rows" >"$fix/holders-newline.json"

# A table whose F-acme-02 row carries no holders field.
jq -c '[.[] | if .entry == "F-acme-02" then del(.holders) else . end]' <<<"$pass_rows" >"$fix/holders-absent.json"

# A table whose P-acme-01 row is rejected but carries no rejected_by.
jq -c '[.[] | if .entry == "P-acme-01" then (.answer = "rejected" | .parent_answer = "reject" | .rejected_by = null) else . end]' <<<"$pass_rows" >"$fix/rejected.json"

# A table whose P-acme-01 row is rejected by a comment link whose id is no uuid.
jq -c '[.[] | if .entry == "P-acme-01" then (.answer = "rejected" | .parent_answer = "reject" | .rejected_by = "dispatch://ACME-1/comment/a") else . end]' <<<"$pass_rows" >"$fix/rejected-nouuid.json"

# A table whose P-acme-01 row is rejected by a comment link that names the project ACME, no issue.
jq -c '[.[] | if .entry == "P-acme-01" then (.answer = "rejected" | .parent_answer = "reject" | .rejected_by = "dispatch://ACME/comment/0b0b0b0b-0000-4000-8000-000000000001") else . end]' <<<"$pass_rows" >"$fix/rejected-project.json"

# A table with a fourth row that has no entry (entry null).
jq -c '. + [{entry: null, parent_answer: "x", answer: "x", evidence: "x", holders: [], rejected_by: null}]' <<<"$pass_rows" >"$fix/noentry.json"

# A table whose F-acme-01 holder names no version.
jq -c '[.[] | if .entry == "F-acme-01" then .holders = ["dispatch://ACME-1/spec#b-r-good"] else . end]' <<<"$pass_rows" >"$fix/noversion.json"

# A table whose F-acme-01 holder names spec v2, which exists but does not hold r-good.
jq -c '[.[] | if .entry == "F-acme-01" then .holders = ["dispatch://ACME-1/spec#b-r-good@v2"] else . end]' <<<"$pass_rows" >"$fix/oldspec.json"

# A table whose F-acme-01 holder names spec v4, which holds r-good but is newer than the approved v3.
jq -c '[.[] | if .entry == "F-acme-01" then .holders = ["dispatch://ACME-1/spec#b-r-good@v4"] else . end]' <<<"$pass_rows" >"$fix/newspec.json"

# A table whose F-acme-02 row names ACME-2's entry F-other-01 at v2, which holds it.
jq -c '[.[] | if .entry == "F-acme-02" then .holders = ["dispatch://ACME-2/artifact/findings-md#F-other-01@v2"] else . end]' <<<"$pass_rows" >"$fix/artifact.json"

# The same entry at v1, which does not hold it.
jq -c '[.[] | if .entry == "F-acme-02" then .holders = ["dispatch://ACME-2/artifact/findings-md#F-other-01@v1"] else . end]' <<<"$pass_rows" >"$fix/oldartifact.json"

# A table whose F-acme-02 holder names F-other-0. at v1, which holds only F-other-02.
jq -c '[.[] | if .entry == "F-acme-02" then .holders = ["dispatch://ACME-2/artifact/findings-md#F-other-0.@v1"] else . end]' <<<"$pass_rows" >"$fix/patternentry.json"

# A table whose F-acme-02 holder names F-other-02: at v2, which holds F-other-02.
jq -c '[.[] | if .entry == "F-acme-02" then .holders = ["dispatch://ACME-2/artifact/findings-md#F-other-02:@v2"] else . end]' <<<"$pass_rows" >"$fix/delimiterentry.json"

# A table that matches ACME-1's findings at version 2 (F-acme-01, F-acme-03) and proposals at v2.
jq -c '[.[] | if .entry == "F-acme-02" then .entry = "F-acme-03" else . end]' <<<"$pass_rows" >"$fix/findings-v2.json"

# A table whose F-acme-02 evidence names TestOne (with a subtest) and TestGone, which no test declares.
jq -c --arg ev "go test -run 'TestOne/case|TestGone' ./pkg" \
  '[.[] | if .entry == "F-acme-02" then .evidence = $ev else . end]' <<<"$pass_rows" >"$fix/gonetest.json"

# A table whose F-acme-02 evidence names TestAfterRaw and the two names pkg/raw_test.go declares
# only inside a raw string and a comment.
jq -c --arg ev "go test -run 'TestAfterRaw|TestRaw|TestInComment' ./pkg" \
  '[.[] | if .entry == "F-acme-02" then .evidence = $ev else . end]' <<<"$pass_rows" >"$fix/rawtest.json"

# A table whose F-acme-02 evidence names TestNewline, which a file whose name holds a newline declares.
jq -c --arg ev "go test -run 'TestNewline' ./pkg" \
  '[.[] | if .entry == "F-acme-02" then .evidence = $ev else . end]' <<<"$pass_rows" >"$fix/newlinetest.json"

# A table whose F-acme-02 evidence names TestRootData and TestDeepData, which only test files under
# a testdata directory declare.
jq -c --arg ev "go test -run 'TestRootData|TestDeepData' ./..." \
  '[.[] | if .entry == "F-acme-02" then .evidence = $ev else . end]' <<<"$pass_rows" >"$fix/testdatatest.json"

# A table whose F-acme-02 evidence names TestLoose, which only an untracked test file declares.
jq -c --arg ev "go test -run 'TestLoose' ./pkg" \
  '[.[] | if .entry == "F-acme-02" then .evidence = $ev else . end]' <<<"$pass_rows" >"$fix/untrackedtest.json"

# A table whose P-acme-01 evidence waits for a run, in 100 characters.
jq -c --arg ev 'PENDING: the c-series run at the head; this row takes its result when the run ends, which it has not' \
  '[.[] | if .entry == "P-acme-01" then .evidence = $ev else . end]' <<<"$pass_rows" >"$fix/pending-evidence.json"

# A table whose F-acme-02 answer waits for a run.
jq -c '[.[] | if .entry == "F-acme-02" then .answer = "PENDING" else . end]' <<<"$pass_rows" >"$fix/pending-answer.json"

export FIX=$fix

# ---- the cases ------------------------------------------------------------------------------

# assert NAME WANT_EXIT WANT_LINE -- <answers-check.sh args>: run the script in $run_dir; it must
# exit WANT_EXIT and a line of its output must hold WANT_LINE.
assert() { check_run -qF "$@"; }

# assert_line NAME WANT_EXIT WANT_LINE -- <answers-check.sh args>: as assert, but WANT_LINE must be
# a whole line of the output.
assert_line() { check_run -qxF "$@"; }

check_run() {
  local how=$1 name=$2 want_exit=$3 want_line=$4; shift 5
  local out rc
  out=$(cd -- "$run_dir" && bash "$script" "$@" 2>&1); rc=$?
  if [ "$rc" -ne "$want_exit" ]; then
    fail '%s: exit %s, want %s\n%s' "$name" "$rc" "$want_exit" "$out"
    return
  fi
  if [ -n "$want_line" ] && ! grep "$how" -- "$want_line" <<<"$out"; then
    fail '%s: output names no "%s"\n%s' "$name" "$want_line" "$out"
    return
  fi
  pass "$name"
}

assert "a passing table exits 0, every id ok" 0 "answers-check: 3 ids, 0 wrong" \
  -- --issue ACME-1 --table "$fix/pass.json"
assert "a missing id is refused" 1 "P-acme-01: no row in the table" \
  -- --issue ACME-1 --table "$fix/missing.json"
assert "a doubled id is refused" 1 "F-acme-01: 2 rows in the table" \
  -- --issue ACME-1 --table "$fix/doubled.json"
assert "a row with no evidence is refused" 1 "evidence is empty" \
  -- --issue ACME-1 --table "$fix/noevidence.json"
assert "a row naming an absent spec block is refused" 1 "b-r-nonesuch" \
  -- --issue ACME-1 --table "$fix/badholder.json"
assert "a rejected row with no rejected_by is refused" 1 "rejected answer has no rejected_by" \
  -- --issue ACME-1 --table "$fix/rejected.json"
assert_line "a rejected_by whose comment id is no uuid is refused" 1 \
  "P-acme-01: rejected_by is not a dispatch://<KEY>/comment/<uuid> link: dispatch://ACME-1/comment/a" \
  -- --issue ACME-1 --table "$fix/rejected-nouuid.json"
assert_line "a rejected_by whose link names a project, not an issue, is refused" 1 \
  "P-acme-01: rejected_by is not a dispatch://<KEY>/comment/<uuid> link: dispatch://ACME/comment/0b0b0b0b-0000-4000-8000-000000000001" \
  -- --issue ACME-1 --table "$fix/rejected-project.json"
assert "the default table is read from the implement handoff" 0 "answers-check: 3 ids, 0 wrong" \
  -- --issue ACME-1

# A failed read exits 2 (the header's promise), not a quiet "0 ids, 0 wrong" nor a wrong row.
export FAKE_FAIL=findings-md
assert "a failed findings read exits 2, not a clean 0 ids" 2 "dispatch doc-read --issue ACME-1 --artifact findings-md --version 3 failed" \
  -- --issue ACME-1 --table "$fix/pass.json"
export FAKE_FAIL=spec-read
assert "a failed spec read in a holder check exits 2, not a wrong row" 2 "dispatch read --issue ACME-1 --artifact spec failed" \
  -- --issue ACME-1 --table "$fix/pass.json"
unset FAKE_FAIL
# A row with no entry is reported by its index, not silently dropped.
assert "a row with no entry is reported by its index" 1 "row 3: has no entry" \
  -- --issue ACME-1 --table "$fix/noentry.json"

# Each holder names the version the row read, and that version must hold what it names.
assert "a holder with no version is refused" 1 "holder dispatch://ACME-1/spec#b-r-good names no version" \
  -- --issue ACME-1 --table "$fix/noversion.json"
assert "a spec holder at a version without the block is refused" 1 "holder dispatch://ACME-1/spec#b-r-good@v2 names no block" \
  -- --issue ACME-1 --table "$fix/oldspec.json"
assert "a spec holder newer than the approved version is refused" 1 "names v4, newer than the approved v3" \
  -- --issue ACME-1 --table "$fix/newspec.json"
assert "an artifact holder at a version that holds the entry passes" 0 "answers-check: 3 ids, 0 wrong" \
  -- --issue ACME-1 --table "$fix/artifact.json"
assert "an artifact holder at a version without the entry is refused" 1 "holder dispatch://ACME-2/artifact/findings-md#F-other-01@v1 names no entry" \
  -- --issue ACME-1 --table "$fix/oldartifact.json"
assert "an artifact holder's entry is matched as written, not as a pattern" 1 "holder dispatch://ACME-2/artifact/findings-md#F-other-0.@v1 names no entry" \
  -- --issue ACME-1 --table "$fix/patternentry.json"
assert "an artifact holder's fragment that carries the heading's delimiter is refused" 1 "holder dispatch://ACME-2/artifact/findings-md#F-other-02:@v2 names no entry" \
  -- --issue ACME-1 --table "$fix/delimiterentry.json"
assert_line "holders that are a string, not an array, are refused" 1 \
  'F-acme-01: holders is not an array of strings: "dispatch://ACME-1/spec#b-r-good@v3"' \
  -- --issue ACME-1 --table "$fix/holders-string.json"
assert_line "holders that hold a null beside a good link are refused" 1 \
  'F-acme-01: holders is not an array of strings: ["dispatch://ACME-1/spec#b-r-good@v3",null]' \
  -- --issue ACME-1 --table "$fix/holders-null.json"
assert_line "an empty holder is refused" 1 "F-acme-02: holder  is of no known form" \
  -- --issue ACME-1 --table "$fix/holders-empty.json"
assert_line "a holder string holding a newline is one holder, refused" 1 \
  'F-acme-01: holder "dispatch://ACME-1/spec#b-r-good@v3\ndispatch://ACME-1/spec#b-r-good@v3" is of no known form' \
  -- --issue ACME-1 --table "$fix/holders-newline.json"
assert_line "a row with no holders field is refused" 1 "F-acme-02: holders is not an array of strings: null" \
  -- --issue ACME-1 --table "$fix/holders-absent.json"

# Each Go test the evidence names must be declared by a tracked test file, outside any testdata
# directory, of the repository the script runs in.
assert_line "a row naming a test no test file declares is refused" 1 "F-acme-02: evidence names TestGone, which no test of the tree declares" \
  -- --issue ACME-1 --table "$fix/gonetest.json"
assert_line "a test named on a func line only inside a raw string or a comment is refused" 1 \
  "F-acme-02: evidence names TestRaw, which no test of the tree declares; evidence names TestInComment, which no test of the tree declares" \
  -- --issue ACME-1 --table "$fix/rawtest.json"
assert "a test declared in a file whose name holds a newline is found" 0 "answers-check: 3 ids, 0 wrong" \
  -- --issue ACME-1 --table "$fix/newlinetest.json"
assert_line "a test declared only under a testdata directory is refused" 1 \
  "F-acme-02: evidence names TestRootData, which no test of the tree declares; evidence names TestDeepData, which no test of the tree declares" \
  -- --issue ACME-1 --table "$fix/testdatatest.json"
assert_line "a test declared only in an untracked test file is refused" 1 \
  "F-acme-02: evidence names TestLoose, which no test of the tree declares" \
  -- --issue ACME-1 --table "$fix/untrackedtest.json"
export GIT_CEILING_DIRECTORIES=$tmp
mkdir -p "$tmp/plain"
run_dir=$tmp/plain
assert "a row naming a test outside a git repository exits 2, naming the read" 2 "git grep for the Go tests of the repository at $tmp/plain failed" \
  -- --issue ACME-1 --table "$fix/pass.json"
run_dir=$tree/cmd
unset GIT_CEILING_DIRECTORIES

# A row that waits for a run is not answered.
assert_line "a row whose evidence is PENDING is refused, naming 80 characters of it" 1 \
  "P-acme-01: pending: PENDING: the c-series run at the head; this row takes its result when the run en" \
  -- --issue ACME-1 --table "$fix/pending-evidence.json"
assert_line "a row whose answer is PENDING is refused" 1 "F-acme-02: pending: TestTwo" \
  -- --issue ACME-1 --table "$fix/pending-answer.json"

# --findings-version reads that version: only version 2 holds F-acme-03. The fixture exists for
# this case alone, so every other case proves the default read is version 3.
cat >"$fix/ACME-1.findings-md.v2.txt" <<'EOF'
# Findings routed to this issue

### F-acme-01: the first finding

- **What is wrong:** something.

### F-acme-03: a finding version 3 dropped

- **What is wrong:** something old.

Document token: sha256:deadbeee
EOF
assert "--findings-version 2 reads version 2's ids" 0 "F-acme-03: ok" \
  -- --issue ACME-1 --table "$fix/findings-v2.json" --findings-version 2
rm -f -- "$fix/ACME-1.findings-md.v2.txt"
assert "--findings-version x is a usage error" 2 "--findings-version must be a positive whole number" \
  -- --issue ACME-1 --table "$fix/pass.json" --findings-version x

# The docs_answers form: ACME-1's handoff's docs_answers table against ACME-3's findings alone (a
# read of ACME-3's proposals or handoff fails).
assert "a docs_answers table checked against a findings-only issue passes" 0 "answers-check: 2 ids, 0 wrong" \
  -- --issue ACME-3 --handoff-issue ACME-1 --table-key docs_answers --findings-version 1 --no-proposals
assert_line "a docs_answers table missing an id of a findings-only issue is refused" 1 "F-third-02: no row in the table" \
  -- --issue ACME-3 --table "$fix/docs-missing.json" --findings-version 1 --no-proposals
assert "a docs_answers table whose rows carry no holders field passes" 0 "answers-check: 2 ids, 0 wrong" \
  -- --issue ACME-3 --table "$fix/docs-noholders.json" --findings-version 1 --no-proposals
assert_line "a docs_answers row whose holders are a string is refused" 1 \
  'F-third-01: holders is not an array of strings: "dispatch://ACME-3/artifact/findings-md#F-third-01@v1"' \
  -- --issue ACME-3 --table "$fix/docs-holders-string.json" --findings-version 1 --no-proposals
assert "--table with --table-key is a usage error" 2 "--table reads the table from a file, so it takes neither --handoff-issue nor --table-key" \
  -- --issue ACME-3 --table "$fix/docs.json" --findings-version 1 --no-proposals --table-key docs_answers
assert "--no-proposals with --proposals-version is a usage error" 2 "--no-proposals reads no proposals document, so it takes no --proposals-version" \
  -- --issue ACME-3 --table "$fix/docs.json" --findings-version 1 --no-proposals --proposals-version 2

if [ "$fails" -ne 0 ]; then
  printf '%s: %d case(s) failed\n' "answers-check.test" "$fails" >&2
  exit 1
fi
printf '%s: all cases passed\n' "answers-check.test"
