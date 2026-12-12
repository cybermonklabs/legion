#!/usr/bin/env bash
# packages/envoy/scripts/legacy-subjects-chain.test.sh
#
# The chain test for legacy-subjects-chain.sh. It runs the tool from a copy beside a fake
# legacy-subjects-gate.sh, with a fake dispatch and a fake date first on PATH, so it reads no
# cluster and writes to no Dispatch issue:
#   - the fake gate answers with the gate's own output, exit status and record, captured from
#     legacy-subjects-gate.test.sh's fake stack (testdata/legacy-subjects-chain/README.md), each
#     record's times those of the fake clock; it refuses a --since that is not the record it wrote
#     last, so a reading passes only when the tool hands it the chain's newest record read back;
#   - the fake dispatch keeps each issue's files in a directory and answers as the dispatch
#     command answered against Dispatch, which the first case holds it to;
#   - the fake date reads the fake clock, which each reading moves a minute and each case moves
#     between readings.
# Each row of the chain's state table is a case: a first reading, a clean pair, seven clean days,
# an UNKNOWN past the judge's bound and for another reason, an old-form name, a previous record
# missing, a middle reading removed, and a final release inside the interval; beside them a reading
# removed whole, a gate that refused its arguments, a usage error, an issue that cannot be read and
# a read the dispatch command cut. Each case reads what the issue holds after the run: the chain
# document's rows and lines, and each reading's files. The summary counts cases.
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
data="$here/testdata/legacy-subjects-chain"
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT

# fake <path>: writes a fake command whose body is stdin, run by this bash.
fake() {
  {
    printf '#!%s\n' "$BASH"
    cat
  } >"$1"
  chmod +x "$1"
}

mkdir -p "$root/chain/lib" "$root/bin"
cp "$here/legacy-subjects-chain.sh" "$root/chain/"
cp "$here"/lib/legacy-subjects-chain-*.* "$root/chain/lib/"
chain="$root/chain/legacy-subjects-chain.sh"

fake "$root/chain/legacy-subjects-gate.sh" <<'EOF'
# A fake legacy-subjects-gate.sh: it adds its arguments as a line to $FAKE/gate.args and answers
# with the captured answer $CHAIN_TESTDATA/gate/<name>.* that $FAKE/gate.next names, or open
# given --since and first-reading without; the record it writes takes the fake clock's time, and
# the reading moves the clock a minute.
set -u
printf '%s\n' "$*" >>"$FAKE/gate.args"
record=""
since=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    --record) record=$2; shift 2 ;;
    --since) since=$2; shift 2 ;;
    *) shift ;;
  esac
done
if [ -z "$record" ] || [ -e "$record" ]; then
  echo "fake gate: --record '$record' is not a new file" >&2
  exit 99
fi
if [ -n "$since" ] && ! cmp -s "$since" "$FAKE/gate.last-record"; then
  echo "fake gate: --since $since is not the record this gate wrote last" >&2
  exit 99
fi
if [ -f "$FAKE/gate.next" ]; then
  answer=$(<"$FAKE/gate.next")
  rm "$FAKE/gate.next"
elif [ -n "$since" ]; then
  answer=open
else
  answer=first-reading
fi
now=$(<"$FAKE/clock")
if [ -f "$CHAIN_TESTDATA/gate/$answer.json" ]; then
  earlier=null
  [ -z "$since" ] || earlier=$(jq -c .read_at "$since")
  jq --argjson now "$now" --argjson earlier "$earlier" \
    '.started_at = $now | .finished_at = $now + 60 | .read_at = ($now | todate) | .compared_with = $earlier' \
    "$CHAIN_TESTDATA/gate/$answer.json" >"$record"
  cp "$record" "$FAKE/gate.last-record"
fi
echo "$((now + 60))" >"$FAKE/clock"
cat "$CHAIN_TESTDATA/gate/$answer.out"
exit "$(<"$CHAIN_TESTDATA/gate/$answer.rc")"
EOF

real_date=$(command -v date)
fake "$root/bin/date" <<EOF
# A fake date whose now is the fake clock, \$FAKE/clock (seconds); a time it is given stays its own.
for arg in "\$@"; do
  case "\$arg" in -d | --date | --date=* | -r | --reference=*) exec $real_date "\$@" ;; esac
done
exec $real_date -d "@\$(<"\$FAKE/clock")" "\$@"
EOF

fake "$root/bin/dispatch" <<'EOF'
# A fake dispatch command for the calls legacy-subjects-chain.sh makes, answering as the dispatch
# command answered against Dispatch ($CHAIN_TESTDATA/dispatch): each issue's files are kept under
# $FAKE/dispatch/<issue>/, each with its version, and listed in the order of their first upload
# (its order file); each call is added to $FAKE/dispatch.calls. With $FAKE/dispatch.fail every
# call fails, in this fake's own words, as a Dispatch that cannot be reached; with
# $FAKE/dispatch.host holding claude, an answer past 25,000 characters is cut as the dispatch
# command cuts one under Claude Code (fitOutput, packages/envoy-client/src/dispatch-cli.ts).
set -u
printf '%s\n' "$*" >>"$FAKE/dispatch.calls"
command=$1
shift
issue=""
artifact=""
name=""
file=""
force=0
precondition=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    --issue) issue=$2; shift 2 ;;
    --artifact) artifact=$2; shift 2 ;;
    --name) name=$2; shift 2 ;;
    --path | --content-file) file=$2; shift 2 ;;
    --force) force=1; shift ;;
    --precondition-json) precondition=$2; shift 2 ;;
    --events) shift 2 ;;
    *) echo "fake dispatch: no answer for: $command $1" >&2; exit 99 ;;
  esac
done
if [ -e "$FAKE/dispatch.fail" ]; then
  echo "dispatch: Dispatch could not be reached (this fake's words)"
  exit 1
fi
store="$FAKE/dispatch/$issue"
mkdir -p "$store"
touch "$store/order"

# An issue's spec.md is its primary document, slug spec; any other name's slug is its name,
# lowercased, with each other character a -.
slug() {
  local lower=${1,,}
  if [ "$1" = spec.md ]; then echo spec; else echo "${lower//[^a-z0-9]/-}"; fi
}
kind() { case "$1" in *.md) echo doc ;; *) echo file ;; esac; }
commas() {
  local n=$1 out=""
  while [ "${#n}" -gt 3 ]; do out=",${n: -3}$out"; n=${n:0:${#n}-3}; done
  printf '%s%s' "$n" "$out"
}
# A file's token is its bytes' sha256, as Dispatch's is; a document's names its version.
token() {
  local sum
  if [ "$(kind "$1")" = doc ]; then
    sum=$(cat "$store/$1.version" "$store/$1" | sha256sum)
  else
    sum=$(sha256sum <"$store/$1")
  fi
  printf 'sha256:%s' "${sum%% *}"
}
# answer prints its stdin as the dispatch command prints a result: ending in a line feed, and cut
# past 25,000 characters on a Claude Code host, the whole of it named by a file.
answer() {
  local text="" marker
  IFS= read -r -d '' text || true
  text=${text%$'\n'}
  if [ -f "$FAKE/dispatch.host" ] && [ "$(<"$FAKE/dispatch.host")" = claude ] && [ "${#text}" -gt 25000 ]; then
    marker="(the full result, ${#text} characters: $FAKE/dispatch-out.md)"
    text="${text:0:$((25000 - ${#marker} - 1))}"$'\n'"$marker"
  fi
  printf '%s\n' "$text"
}

case "$command" in
  read)
    {
      awk -v key="$issue" '{gsub(/INFRA-8590/, key); print} $0 == "Documents:" {exit}' "$CHAIN_TESTDATA/dispatch/read.out"
      while IFS= read -r f; do printf -- '- %s (%s, %s)\n' "$(slug "$f")" "$f" "$(kind "$f")"; done <"$store/order"
      awk -v key="$issue" '$0 == "Open asks:" {on = 1} on {gsub(/INFRA-8590/, key); print}' "$CHAIN_TESTDATA/dispatch/read.out"
    } | answer
    ;;
  doc-read)
    if [ ! -f "$store/$artifact" ]; then
      listed=""
      while IFS= read -r f; do listed+="${listed:+, }$(slug "$f") ($f)"; done <"$store/order"
      printf 'document "%s" not found by slug; this issue'\''s documents: %s\n' "$artifact" "$listed" | answer
      exit 1
    fi
    if [ "$(kind "$artifact")" = doc ]; then
      { cat "$store/$artifact"; printf '\n\nDocument token: %s' "$(token "$artifact")"; } | answer
    else
      case "$artifact" in
        *.json) mime="application/json;charset=utf-8" ;;
        *.txt) mime="text/plain;charset=utf-8" ;;
        *) mime="application/octet-stream" ;;
      esac
      {
        printf 'File %s: %s, version %s, %s bytes.\nDocument token: %s\n\n' "$artifact" "$mime" \
          "$(<"$store/$artifact.version")" "$(commas "$(wc -c <"$store/$artifact")")" "$(token "$artifact")"
        cat "$store/$artifact"
      } | answer
    fi
    ;;
  artifact)
    if [ -f "$store/$name" ]; then
      if [ "$force" = 0 ]; then
        printf '%s\n' "dispatch artifact was not called: 1 problem" \
          "- issue $issue already holds $name (slug $(slug "$name"), kind $(kind "$name")) at version $(<"$store/$name.version"), which session fake-session wrote." | answer
        exit 2
      fi
      if [ -n "$precondition" ] && [ "$(jq -r .document <<<"$precondition")" != "$(token "$name")" ]; then
        printf '%s\n' 'PRECONDITION_FAILED: document edit precondition failed: document changed; read the document with `dispatch doc-read`, which prints `Document token: sha256:…`, and upload again naming that token as the upload'\''s precondition, `{"document":"sha256:…"}`' | answer
        exit 1
      fi
      version=$(($(<"$store/$name.version") + 1))
    else
      version=1
      echo "$name" >>"$store/order"
    fi
    cp "$file" "$store/$name"
    echo "$version" >"$store/$name.version"
    if [ "$(kind "$name")" = doc ]; then what=document; else what=file; fi
    printf 'Uploaded %s as version %s, a %s (kind %s; artifact slug %s; dispatch://%s/artifact/%s) (not subscribed to %s; envoy_subscribe notifications.dispatch.issue.%s.%s.> for every event on it)\n' \
      "$name" "$version" "$what" "$(kind "$name")" "$(slug "$name")" "$issue" "$(slug "$name")" "$issue" "${issue%%-*}" "$issue" | answer
    ;;
  *) echo "fake dispatch: no answer for: $command" >&2; exit 99 ;;
esac
EOF

passed=0
failed=0
issue=ACME-12
store_of() { echo "$FAKE/dispatch/$1"; }

fail() {
  echo "FAIL: $case_name: $*" >&2
  case_failed=1
}

# new_case NAME starts a case: its own fake directory, an issue that holds a spec, the clock an
# hour after the final release, 2026-12-01T00:00:00Z.
new_case() {
  case_name=$1
  case_failed=0
  FAKE="$root/case-$((passed + failed))"
  export FAKE
  export CHAIN_TESTDATA="$data"
  mkdir -p "$FAKE"
  release=2026-12-01T00:00:00Z
  at 2026-12-01T01:00:00Z
  "$root/bin/dispatch" artifact --issue "$issue" --name spec.md --content-file "$data/dispatch/chain-capture-test.md" >/dev/null
  : >"$FAKE/dispatch.calls"
}

done_case() {
  if [ "$case_failed" = 0 ]; then
    passed=$((passed + 1))
    echo "ok: $case_name"
  else
    failed=$((failed + 1))
    echo "not ok: $case_name"
  fi
}

# at TIME sets the fake clock; later HOURS moves it.
at() { jq -n --arg t "$1" '$t | fromdateiso8601' >"$FAKE/clock"; }
later() { echo "$(($(<"$FAKE/clock") + $1 * 3600))" >"$FAKE/clock"; }

# reading [ANSWER] runs the tool once, the fake gate answering ANSWER (a gate/ fixture's name),
# keeping its output in $output and its exit status in $status.
reading() {
  [ -z "${1:-}" ] || echo "$1" >"$FAKE/gate.next"
  run_chain --issue "$issue" --final-release "$release" -- --context example-cluster --listener envoy-hub=https://envoy-hub.example-tailnet.ts.net:9020
}

run_chain() {
  set +e
  output=$(PATH="$root/bin:$PATH" bash "$chain" "$@" 2>&1)
  status=$?
  set -e
}

# readings COUNT [HOURS] takes COUNT readings HOURS (12) apart, each as the fake gate answers by
# default, failing the case at the first that does not exit 0 or 4.
readings() {
  local i
  for ((i = 1; i <= $1; i++)); do
    [ "$i" = 1 ] || later "${2:-12}"
    reading
    [ "$status" = 0 ] || [ "$status" = 4 ] || { fail "a reading exited $status; output:"$'\n'"$output"; return; }
  done
}

# remove NAME... takes the issue's files NAME... off it, as a person who removes them does.
remove() {
  local store name
  store=$(store_of "$issue")
  for name in "$@"; do
    rm "$store/$name" "$store/$name.version"
    grep -vxF -- "$name" "$store/order" >"$store/order.new" || true
    mv "$store/order.new" "$store/order"
  done
}

expect_status() {
  [ "$status" = "$1" ] || fail "exit status $status, want $1; output:"$'\n'"$output"
}

expect_last() {
  [ "$(tail -n 1 <<<"$output")" = "$1" ] || fail "the last line is '$(tail -n 1 <<<"$output")', want '$1'"
}

expect_output() {
  grep -qF -- "$1" <<<"$output" || fail "no line of the output holds '$1'; output:"$'\n'"$output"
}

document() { cat "$(store_of "$issue")/legacy-subjects-chain.md" 2>/dev/null; }

# expect_document LINE: the chain document holds LINE as one of its lines.
expect_document() {
  document | grep -qxF -- "$1" || fail "the chain document holds no line '$1'; it reads:"$'\n'"$(document)"
}

# expect_row N GATE PAIR INTERVAL: reading N's row of the chain document says so.
expect_row() {
  local got
  got=$(document | awk -F ' [|] ' -v n="| $1" '$1 == n {print $5 " / " $6 " / " $7}')
  [ "$got" = "$2 / $3 / $4" ] || fail "reading $1's row reads '$got', want '$2 / $3 / $4'; the document:"$'\n'"$(document)"
}

# expect_gate_call N SINCE: the gate's Nth run was given --since SINCE (a reading's record name),
# or no --since for none.
expect_gate_call() {
  local call
  call=$(sed -n "${1}p" "$FAKE/gate.args")
  if [ "$2" = none ]; then
    [[ $call != *--since* ]] || fail "the gate's run $1 was given a --since: $call"
  else
    [[ $call == *"--since "*"/$2 "* ]] || fail "the gate's run $1 was not given --since $2: $call"
  fi
}

# expect_reading N ANSWER SINCE, right after reading N: the issue holds it as the gate answered
# ANSWER: its record the one the gate wrote, when ANSWER writes one, and its output file the
# times, the exit status, the --since record, the record and the arguments it ran with, then the
# gate's whole output.
expect_reading() {
  local store txt header recorded=none
  store=$(store_of "$issue")
  txt="$store/legacy-subjects-reading-$1.txt"
  [ -f "$txt" ] || { fail "the issue holds no legacy-subjects-reading-$1.txt"; return; }
  if [ -f "$data/gate/$2.json" ]; then
    recorded=legacy-subjects-reading-$1.json
    cmp -s "$store/$recorded" "$FAKE/gate.last-record" || fail "the issue holds no $recorded, or another than the gate wrote"
  else
    [ ! -e "$store/legacy-subjects-reading-$1.json" ] || fail "the issue holds a record of reading $1, which wrote none"
  fi
  header=$(head -n 8 "$txt")
  [[ $header =~ ^"legacy-subjects-chain reading $1 of $issue"$'\n'"started: "[0-9T:-]+Z$'\n'"ended: "[0-9T:-]+Z$'\n'"exit: $(<"$data/gate/$2.rc")"$'\n'"since: $3"$'\n'"record: $recorded"$'\n'"arguments: --context example-cluster --listener envoy-hub=https://envoy-hub.example-tailnet.ts.net:9020"$ ]] ||
    fail "legacy-subjects-reading-$1.txt's header reads:"$'\n'"$header"
  tail -n +9 "$txt" | cmp -s - "$data/gate/$2.out" || fail "legacy-subjects-reading-$1.txt does not hold the gate's whole output after its header"
}

# --- the fake dispatch, held to the captured answers ----------------------------------------------
new_case "the fake dispatch answers as the dispatch command answered against Dispatch"
d="$data/dispatch"
# compare WANT [LAST]: the fake's answer, $got, is WANT's bytes, or WANT's last line with LAST.
compare() {
  if [ "${2:-}" = last ]; then
    [ "$got" = "$(tail -n 1 "$1")" ] || fail "the fake answered '$got', not $(basename "$1")'s last line '$(tail -n 1 "$1")'"
  else
    cmp -s <(printf '%s\n' "$got") "$1" || fail "the fake's answer differs from $(basename "$1"):"$'\n'"$(diff <(printf '%s\n' "$got") "$1" | head -n 20)"
  fi
}
ask() { set +e; got=$("$root/bin/dispatch" "$@"); rc=$?; set -e; }
mask() { sed 's/^Document token: sha256:[0-9a-f]*$/Document token: sha256:<token>/'; }
rm -rf "$FAKE/dispatch"
for doc in spec.md verification.md plan.md; do ask artifact --issue INFRA-8590 --name "$doc" --content-file "$d/chain-capture-test.md"; done
cp "$data/gate/open.json" "$FAKE/chain-capture-test.json"
ask artifact --issue INFRA-8590 --name chain-capture-test.json --path "$FAKE/chain-capture-test.json"
compare "$d/artifact-json.out"
ask artifact --issue INFRA-8590 --name chain-capture-test.txt --path "$d/chain-capture-test.txt"
compare "$d/artifact-txt.out"
ask doc-read --issue INFRA-8590 --artifact chain-capture-test.json
compare "$d/doc-read-json.out"
ask doc-read --issue INFRA-8590 --artifact chain-capture-test.txt
compare "$d/doc-read-txt.out"
ask doc-read --issue INFRA-8590 --artifact chain-capture-missing.json
[ "$rc" = 1 ] || fail "the read of a file the issue does not hold exited $rc, not 1"
compare "$d/doc-read-missing.out"
ask read --issue INFRA-8590 --events 1
compare "$d/read.out"
ask artifact --issue INFRA-8590 --name chain-capture-test.md --content-file "$d/chain-capture-test.md"
compare "$d/artifact-md.out" last
ask doc-read --issue INFRA-8590 --artifact chain-capture-test.md
first_token=$(awk '/^Document token: / {print $3}' <<<"$got")
got=$(mask <<<"$got")
cmp -s <(printf '%s\n' "$got") <(mask <"$d/doc-read-md.out") || fail "the fake's read of a document differs from doc-read-md.out's but for its token"
ask artifact --issue INFRA-8590 --name chain-capture-test.md --content-file "$d/chain-capture-test-v2.md"
[ "$rc" = 2 ] || fail "an upload under a held name with no --force exited $rc, not 2"
[ "$(sed -n 1p <<<"$got")" = "$(sed -n 2p "$d/artifact-md-held.out")" ] || fail "the fake refused a held name as '$(sed -n 1p <<<"$got")'"
ask artifact --issue INFRA-8590 --name chain-capture-test.md --content-file "$d/chain-capture-test-v2.md" --force --precondition-json "{\"document\":\"$first_token\"}"
compare "$d/artifact-md-force.out" last
ask artifact --issue INFRA-8590 --name chain-capture-test.md --content-file "$d/chain-capture-test-v2.md" --force --precondition-json "{\"document\":\"$first_token\"}"
[ "$rc" = 1 ] || fail "an upload naming a token behind the live version exited $rc, not 1"
compare "$d/artifact-md-stale.out" last
ask doc-read --issue INFRA-8590 --artifact chain-capture-test.md
got=$(mask <<<"$got")
cmp -s <(printf '%s\n' "$got") <(mask <"$d/doc-read-md-v2.out") || fail "the fake's read of a document's second version differs from doc-read-md-v2.out's but for its token"
done_case

# --- the chain's state table --------------------------------------------------------------------
new_case "an empty chain's first reading is recorded as a first reading, and the interval has not started"
reading
expect_status 4
expect_last "NOT YET: no clean interval at or after the final release 2026-12-01T00:00:00Z; it starts at the next clean pair"
expect_gate_call 1 none
expect_reading 1 first-reading none
expect_row 1 "FIRST READING (exit 4)" "first reading" "not started"
expect_document "- Clean interval: none"
expect_document "- Verdict: not yet seven clean days"
expect_document "- Readings: 1, the newest started 2026-12-01T01:00:00Z"
document | grep -qF '| 1 | 2026-12-01T01:00:00Z | 2026-12-01T01:01:00Z | none | FIRST READING (exit 4) | first reading | not started | [record](dispatch://ACME-12/artifact/legacy-subjects-reading-1-json), [output](dispatch://ACME-12/artifact/legacy-subjects-reading-1-txt) |' ||
  fail "reading 1's row does not name its times and link its files: $(document | grep '^| 1 ')"
! grep -q '^artifact .*--name legacy-subjects-chain.md .*--force' "$FAKE/dispatch.calls" || fail "the first chain document was written with --force"
done_case

new_case "a clean reading after a first reading at or after the final release is a clean pair, and the interval starts at the first reading"
reading
later 12
reading
expect_status 4
expect_gate_call 2 legacy-subjects-reading-1.json
expect_reading 2 open legacy-subjects-reading-1.json
expect_row 1 "FIRST READING (exit 4)" "first reading" "starts here"
expect_row 2 "GATE OPEN (exit 0)" "clean" "clean"
document | grep -qF '| 2 | 2026-12-01T13:01:00Z | 2026-12-01T13:02:00Z | reading 1 |' || fail "reading 2's row does not name reading 1 as the one it was compared with"
expect_document "- Clean interval: from reading 1, started 2026-12-01T01:00:00Z, to reading 2, started 2026-12-01T13:01:00Z: 0 days 12 h clean"
expect_last "NOT YET: clean from reading 1 (started 2026-12-01T01:00:00Z) to reading 2 (started 2026-12-01T13:01:00Z), 0 days 12 h of seven days"
grep -q '^artifact --issue ACME-12 --name legacy-subjects-chain.md .* --force --precondition-json {"document":"sha256:[0-9a-f]*"}$' "$FAKE/dispatch.calls" ||
  fail "the second chain document did not name the version it replaces: $(grep legacy-subjects-chain.md "$FAKE/dispatch.calls")"
[ "$(cat "$(store_of "$issue")/legacy-subjects-chain.md.version")" = 2 ] || fail "the chain document is not at its second version"
done_case

new_case "clean pairs spanning seven days after the final release make seven clean days"
readings 7 24
expect_status 4
expect_last "NOT YET: clean from reading 1 (started 2026-12-01T01:00:00Z) to reading 7 (started 2026-12-07T01:06:00Z), 6 days 0 h of seven days"
later 24
reading
expect_status 0
expect_last "SEVEN CLEAN DAYS: readings 1 to 8, 7 days 0 h clean from 2026-12-01T01:00:00Z, at or after the final release 2026-12-01T00:00:00Z"
expect_document "- Verdict: seven clean days"
expect_document "- Clean interval: from reading 1, started 2026-12-01T01:00:00Z, to reading 8, started 2026-12-08T01:07:00Z: 7 days 0 h clean"
expect_row 8 "GATE OPEN (exit 0)" "clean" "clean"
done_case

new_case "a reading further apart than the judge's inactive_threshold, which the gate answers UNKNOWN, is an UNKNOWN pair, and the interval restarts"
readings 2
later 170
reading unknown-apart
expect_status 4
expect_gate_call 3 legacy-subjects-reading-2.json
expect_reading 3 unknown-apart legacy-subjects-reading-2.json
expect_row 3 "UNKNOWN (exit 3)" "UNKNOWN" "restarts"
expect_document "- Clean interval: none"
expect_last "NOT YET: no clean interval at or after the final release 2026-12-01T00:00:00Z; reading 3 restarted it (UNKNOWN); it starts at the next clean pair"
# The UNKNOWN reading is no first reading: the next is taken as one, and the interval starts there.
later 12
reading
expect_gate_call 4 none
expect_row 4 "FIRST READING (exit 4)" "first reading" "not started"
later 12
reading
expect_gate_call 5 legacy-subjects-reading-4.json
expect_row 4 "FIRST READING (exit 4)" "first reading" "starts here"
expect_row 5 "GATE OPEN (exit 0)" "clean" "clean"
expect_document "- Clean interval: from reading 4, started 2026-12-09T03:03:00Z, to reading 5, started 2026-12-09T15:04:00Z: 0 days 12 h clean"
done_case

new_case "a gate UNKNOWN for another reason is an UNKNOWN pair, and the interval restarts"
readings 2
later 12
reading unknown-stream
expect_status 4
expect_reading 3 unknown-stream legacy-subjects-reading-2.json
expect_row 3 "UNKNOWN (exit 3)" "UNKNOWN" "restarts"
expect_document "- Clean interval: none"
later 12
reading
expect_gate_call 4 none
done_case

new_case "a GATE SHUT is an old-form pair, and the interval restarts"
readings 2
later 12
reading shut
expect_status 4
expect_reading 3 shut legacy-subjects-reading-2.json
expect_row 3 "GATE SHUT (exit 1)" "old form" "restarts"
expect_document "- Clean interval: none"
expect_last "NOT YET: no clean interval at or after the final release 2026-12-01T00:00:00Z; reading 3 restarted it (old form); it starts at the next clean pair"
later 12
reading
expect_gate_call 4 none
done_case

new_case "a previous record missing from the issue counts that reading missing, and the interval restarts"
readings 2
remove legacy-subjects-reading-2.json
later 12
reading
expect_status 4
expect_gate_call 3 none
expect_row 2 "GATE OPEN (exit 0)" "missing: its record is not on the issue" "restarts"
expect_row 3 "FIRST READING (exit 4)" "first reading" "not started"
document | grep -q '^| 2 | .* | \[output\](dispatch://ACME-12/artifact/legacy-subjects-reading-2-txt) |$' || fail "reading 2's row links other than its output alone: $(document | grep '^| 2 ')"
expect_document "- Clean interval: none"
expect_last "NOT YET: no clean interval at or after the final release 2026-12-01T00:00:00Z; reading 2 restarted it (missing: its record is not on the issue); it starts at the next clean pair"
done_case

new_case "a newest reading removed whole is still counted, missing, by the chain document's table"
readings 2
remove legacy-subjects-reading-2.json legacy-subjects-reading-2.txt
later 12
reading
expect_status 4
expect_gate_call 3 none
expect_reading 3 first-reading none
expect_row 2 "unread" "missing: not on the issue" "restarts"
expect_row 3 "FIRST READING (exit 4)" "first reading" "not started"
done_case

new_case "a middle reading removed from the issue is a gap in the chain read back, and the interval restarts at it"
readings 5
remove legacy-subjects-reading-3.json legacy-subjects-reading-3.txt
later 12
reading
expect_status 4
expect_gate_call 6 legacy-subjects-reading-5.json
expect_row 2 "GATE OPEN (exit 0)" "clean" "clean"
expect_row 3 "unread" "missing: not on the issue" "restarts"
expect_row 4 "GATE OPEN (exit 0)" "gap: reading 3 is missing" "starts here"
expect_row 6 "GATE OPEN (exit 0)" "clean" "clean"
expect_document "- Clean interval: from reading 4, started 2026-12-02T13:03:00Z, to reading 6, started 2026-12-03T13:05:00Z: 1 days 0 h clean"
done_case

new_case "a final producer release inside the claimed interval starts the interval at the first reading at or after it"
at 2026-11-30T00:00:00Z
release=2026-12-01T00:02:00Z
readings 5
expect_status 4
expect_row 1 "FIRST READING (exit 4)" "first reading" "before the final release"
expect_row 2 "GATE OPEN (exit 0)" "clean" "before the final release"
expect_row 3 "GATE OPEN (exit 0)" "clean" "starts here"
expect_row 5 "GATE OPEN (exit 0)" "clean" "clean"
expect_document "- Clean interval: from reading 3, started 2026-12-01T00:02:00Z, to reading 5, started 2026-12-02T00:04:00Z: 1 days 0 h clean"
expect_document "- Final producer release: 2026-12-01T00:02:00Z"
done_case

# --- beside the table -----------------------------------------------------------------------------
new_case "a gate that refuses its arguments is a reading with no verdict and no record, and the interval restarts"
readings 2
later 12
reading refused
expect_status 4
expect_reading 3 refused legacy-subjects-reading-2.json
grep -qx 'record: none' "$(store_of "$issue")/legacy-subjects-reading-3.txt" || fail "reading 3's output file names a record"
expect_row 3 "no verdict (exit 2)" "UNKNOWN" "restarts"
expect_output "CHAIN: reading 3 is on ACME-12: legacy-subjects-reading-3.txt"
later 12
reading
expect_gate_call 4 none
done_case

new_case "a usage error reads nothing and runs no gate"
for args in "--final-release 2026-12-01T00:00:00Z -- --context example-cluster" \
  "--issue acme-12 --final-release 2026-12-01T00:00:00Z -- --context example-cluster" \
  "--issue ACME-12 -- --context example-cluster" \
  "--issue ACME-12 --final-release 2026-12-01T00:00:00+00:00 -- --context example-cluster" \
  "--issue ACME-12 --final-release 2026-02-30T00:00:00Z -- --context example-cluster" \
  "--issue ACME-12 --final-release 2026-12-01T00:00:00Z" \
  "--issue ACME-12 --final-release 2026-12-01T00:00:00Z --" \
  "--issue ACME-12 --final-release 2026-12-01T00:00:00Z -- --context example-cluster --since earlier.json" \
  "--issue ACME-12 --final-release 2026-12-01T00:00:00Z -- --context example-cluster --record new.json"; do
  read -ra words <<<"$args"
  run_chain "${words[@]}"
  [ "$status" = 2 ] || fail "$args: exit status $status, want 2; output:"$'\n'"$output"
done
[ ! -s "$FAKE/dispatch.calls" ] || fail "a usage error called dispatch: $(head -n 1 "$FAKE/dispatch.calls")"
[ ! -e "$FAKE/gate.args" ] || fail "a usage error ran the gate"
done_case

new_case "an issue that cannot be read takes no reading"
touch "$FAKE/dispatch.fail"
reading
expect_status 3
expect_last "NOT RECORDED: dispatch read on ACME-12 failed: dispatch: Dispatch could not be reached (this fake's words)"
[ ! -e "$FAKE/gate.args" ] || fail "the gate ran on a chain that could not be read"
done_case

new_case "a record the dispatch command cut on its way back is no record, and the gate does not run on it"
reading
# A first reading whose record is over 25,000 characters, as a stream holding many old-form
# subjects makes it.
store=$(store_of "$issue")
jq '.subjects_old += [range(1; 1001) | "notifications.dispatch.issue.ACME-\(.).updated"]' "$store/legacy-subjects-reading-1.json" >"$FAKE/big.json"
mv "$FAKE/big.json" "$store/legacy-subjects-reading-1.json"
cp "$store/legacy-subjects-reading-1.json" "$FAKE/gate.last-record"
echo claude >"$FAKE/dispatch.host"
later 12
reading
expect_status 3
expect_output "NOT RECORDED: the read of legacy-subjects-reading-1.json on ACME-12 holds "
expect_output "the dispatch command cut it (under Claude Code or Codex it cuts an output past 25,000 characters); run this from a plain shell"
[ "$(wc -l <"$FAKE/gate.args")" = 1 ] || fail "the gate ran on a cut record"
[ ! -e "$store/legacy-subjects-reading-2.txt" ] || fail "a reading was taken on a cut record"
rm "$FAKE/dispatch.host"
reading
expect_status 4
expect_gate_call 2 legacy-subjects-reading-1.json
expect_row 2 "GATE OPEN (exit 0)" "clean" "clean"
done_case

echo "legacy-subjects-chain.test.sh: $passed cases passed, $failed failed"
[ "$failed" = 0 ]
