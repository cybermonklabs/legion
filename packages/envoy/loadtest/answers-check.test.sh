#!/usr/bin/env bash
# answers-check.test.sh: proves answers-check.sh's behaviour without Dispatch. A fake `dispatch` on
# PATH answers every handoff-read, doc-read and read call from fixture files this test writes, so no
# call reaches a server; the keys and ids are made up (ACME-1). It covers one case each: a passing
# table; a missing id; a doubled id; a row with no evidence; a row naming an absent spec block
# (#b-r-nonesuch); a rejected row with no rejected_by; the default read of the table from the
# implement handoff; a failed read (which exits 2); and a row with no entry (reported by its index).
# Each case asserts the exit status and the line that names the fault.
#
# Run it with `bash loadtest/answers-check.test.sh` from packages/envoy.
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
# The fake dispatch: answers each read from a file under $FIX, named for the call. It never
# reaches a server and holds no credential.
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
: "$issue" "$version" "$phase"
case $sub in
  handoff-read)
    [ "$FAKE_FAIL" != handoff ] || { echo "fake dispatch: handoff-read forced failure" >&2; exit 1; }
    cat "$FIX/handoff.txt" ;;
  read)
    [ "$artifact" = spec ] || { echo "fake dispatch: no read for artifact $artifact" >&2; exit 2; }
    [ "$FAKE_FAIL" != spec-read ] || { echo "fake dispatch: spec read forced failure" >&2; exit 1; }
    cat "$FIX/spec-read.txt" ;;
  doc-read)
    case $artifact in
      findings-md)
        [ "$FAKE_FAIL" != findings ] || { echo "fake dispatch: findings read forced failure" >&2; exit 1; }
        cat "$FIX/findings.txt" ;;
      proposals-md) cat "$FIX/proposals.txt" ;;
      spec)
        [ "$FAKE_FAIL" != spec-doc ] || { echo "fake dispatch: spec doc read forced failure" >&2; exit 1; }
        cat "$FIX/spec.txt" ;;
      *) echo "fake dispatch: no doc for artifact $artifact" >&2; exit 2 ;;
    esac ;;
  *) echo "fake dispatch: no subcommand $sub" >&2; exit 2 ;;
esac
EOF
chmod +x "$bin/dispatch"
export PATH="$bin:$PATH"

# ---- the fixtures (made-up keys and ids) ----------------------------------------------------

cat >"$fix/findings.txt" <<'EOF'
# Findings routed to this issue

### F-acme-01: the first finding

- **What is wrong:** something.

### F-acme-02: the second finding

- **What is wrong:** something else.

Document token: sha256:deadbeef
EOF

cat >"$fix/proposals.txt" <<'EOF'
# Proposals of this issue

### P-acme-01: the first proposal

- **Change:** do the thing.

Document token: sha256:feedface
EOF

cat >"$fix/spec-read.txt" <<'EOF'
Issue ACME-1: a made-up issue

Artifacts:
- spec (document)
Approval: approved v3 by nobody@example.com, content sha256:0000
EOF

cat >"$fix/spec.txt" <<'EOF'
# Spec

::::requirement{#r-good}
The spec holds this block.
::::

Document token: sha256:0ddba11
Approval: approved v3 by nobody@example.com
EOF

# The passing rows: one per id, each with an answer, evidence, and (for F-acme-01) a holder the
# fixtures hold. The handoff's body is `{"answers": <these rows>}`.
pass_rows='[
  {"entry":"F-acme-01","parent_answer":"fix","answer":"fix","evidence":"TestOne","holders":["dispatch://ACME-1/spec#b-r-good"],"rejected_by":null},
  {"entry":"F-acme-02","parent_answer":"fix","answer":"fix","evidence":"TestTwo","holders":[],"rejected_by":null},
  {"entry":"P-acme-01","parent_answer":"adopt","answer":"adopt","evidence":"c-series","holders":[],"rejected_by":null}
]'

printf '%s\n' "$pass_rows" >"$fix/pass.json"

{
  printf 'ACME-1 implement handoff, version 1 (id 11111111), written by nobody at 2026-01-01T00:00:00Z\n'
  jq -c "{answers: $pass_rows}" <<<'{}'
} >"$fix/handoff.txt"

# A table missing the P-acme-01 row.
jq -c '[.[] | select(.entry != "P-acme-01")]' <<<"$pass_rows" >"$fix/missing.json"

# A table with F-acme-01 twice.
jq -c '. + [.[0]]' <<<"$pass_rows" >"$fix/doubled.json"

# A table whose F-acme-02 row has empty evidence.
jq -c '[.[] | if .entry == "F-acme-02" then .evidence = "" else . end]' <<<"$pass_rows" >"$fix/noevidence.json"

# A table whose F-acme-01 row names a spec block the spec does not hold.
jq -c '[.[] | if .entry == "F-acme-01" then .holders = ["dispatch://ACME-1/spec#b-r-nonesuch"] else . end]' <<<"$pass_rows" >"$fix/badholder.json"

# A table whose P-acme-01 row is rejected but carries no rejected_by.
jq -c '[.[] | if .entry == "P-acme-01" then (.answer = "rejected" | .parent_answer = "reject" | .rejected_by = null) else . end]' <<<"$pass_rows" >"$fix/rejected.json"

# A table with a fourth row that has no entry (entry null).
jq -c '. + [{entry: null, parent_answer: "x", answer: "x", evidence: "x", holders: [], rejected_by: null}]' <<<"$pass_rows" >"$fix/noentry.json"

export FIX=$fix

# ---- the cases ------------------------------------------------------------------------------

# assert NAME WANT_EXIT WANT_LINE -- <answers-check.sh args>
assert() {
  local name=$1 want_exit=$2 want_line=$3; shift 4
  local out rc
  out=$(bash "$script" "$@" 2>&1); rc=$?
  if [ "$rc" -ne "$want_exit" ]; then
    fail '%s: exit %s, want %s\n%s' "$name" "$rc" "$want_exit" "$out"
    return
  fi
  if [ -n "$want_line" ] && ! grep -qF -- "$want_line" <<<"$out"; then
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
assert "the default table is read from the implement handoff" 0 "answers-check: 3 ids, 0 wrong" \
  -- --issue ACME-1

# A failed read exits 2 (the header's promise), not a quiet "0 ids, 0 wrong" nor a wrong row.
export FAKE_FAIL=findings
assert "a failed findings read exits 2, not a clean 0 ids" 2 "dispatch doc-read --issue ACME-1 --artifact findings-md --version 2 failed" \
  -- --issue ACME-1 --table "$fix/pass.json"
export FAKE_FAIL=spec-read
assert "a failed spec read in a holder check exits 2, not a wrong row" 2 "dispatch read --issue ACME-1 --artifact spec failed" \
  -- --issue ACME-1 --table "$fix/pass.json"
unset FAKE_FAIL
# A row with no entry is reported by its index, not silently dropped.
assert "a row with no entry is reported by its index" 1 "row 3: has no entry" \
  -- --issue ACME-1 --table "$fix/noentry.json"

if [ "$fails" -ne 0 ]; then
  printf '%s: %d case(s) failed\n' "answers-check.test" "$fails" >&2
  exit 1
fi
printf '%s: all cases passed\n' "answers-check.test"
