#!/usr/bin/env bash
# tests/cpage-share-test.sh [tools dir]: c-page's request gate over an act's Jobs, the trace Jobs
# (JUDGES=requests) among them, in <tools dir> (default: this script's parent), on files alone.
# analyze_v29.py over written logs of today's comment edit, each label 100 head runs and 140 of main:
#   cluster      one label's head sends the extra read in 3 of its 100 runs, which is over main's share
#                plus 2 points, and the act's pooled share is not: every label passes;
#   printed      that label's own share stands beside the pooled one;
#   spread       over 400 runs of the act, the pooled share is over main's plus 2 points and one label's
#                own is not: every label fails, that one too;
#   control      a control's label is judged on its own runs, whatever their number, and the act's share
#                leaves them out;
#   joins        a head run that sends the extra read needs the larger sample alone, and passes beside a
#                trace log whose main sent it;
#   chain        a head run whose extra read a warm-up run of main in its own Job sent too is excused, in
#                an act's label and in a control's; one that only another Job's warm-up run sent is not;
#   dropped      a read that main sends in every run fails the act where no Job's head sends it, and not
#                where one Job's does; a control's label answers for its own runs;
#   alone        a trace log's only verdicts are its requests and its Playwright ends, whatever its
#                times are;
#   set-asides   a trace log is no third noisy Job of an act: two others and it pool nothing.
# The larger sample, for a read that at most one in ten head runs send more than main's usual count:
#   share        over 400 runs of each server, the head's 5% against main's 0% fails, and 1% against 1%
#                passes;
#   forced       one head run of 400 above every run of main is named with its log and its requests up to
#                that read, and the verdict waits for forced runs;
#   short        399 runs of either server need the larger sample;
#   one-in-ten   10 head runs of 100 need the larger sample, and 11 fail by the clauses;
#   every-job    the act's own runs and a trace log's make the sample together, and every label of the act
#                has its verdict; a first-save log's do not;
#   notice       a read of the issue that a count notice allows is no run above main's.
# render/cpage.sh and make-manifest.sh, each trace part by the manifest's own render line:
#   rendered     each carries JUDGES=requests and CPAGE_POOL_IDLE; trc1, trc2, tri1 and tri2 give each
#                width six labels of their own, 100 paired turns each, of the comment edit, and each Job of
#                the larger sample gives Reject one at 1440 px and Request changes one at 390 px;
#   pooled       a head run of either act's own pair that sends the extra read passes beside each of the
#                sample's pairs of the act whose main sent it, the head's runs of both counted;
#   requests-alone  each of those pairs is judged for its requests and its Playwright ends only;
#   manifest     the four trace lines and the sample's Jobs are parts, marked timed for their placement,
#                and the smoke takes none;
#   size         with the manifest's number of sample Jobs, and with another in that one line, the parts
#                give each of the two acts at least 400 timed runs of the head and of main at its width,
#                controls aside.
# cpagefz.sh's pair():
#   window       the request window, 2,500 ms, is in the Job's log and in the Playwright run of both sides.
# Prints PASS or each FAIL; exits non-zero on any.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tools=$(cd "${1:-$(dirname "$here")}" && pwd)
pages=$tools/inputs/step2-m9/page
A=$pages/analyze_v29.py
T=$(mktemp -d)
fails=()
f() { fails+=("$*"); }

# log <file> <label> <judges> <head's runs that send the extra read> <main's> [head click ms] [spread-2 click ms]
#     ACT names another act than the comment edit, EXTRA another read; HEAD_RUNS and MAIN_RUNS count the
#     paired runs (100), SPREAD each set of main against main (20), NOTICES the notices of such a head run,
#     WARM the warm-up runs of main, which all send the extra read (0); EVERY names the sides whose every
#     run sends one read more
log() {
  python3 - "$@" > "$T/$1" << 'PY'
import json, os, sys
_, label, judges, head_extra, main_extra, *rest = sys.argv[1:]
head_click, spread2 = rest + ["50", "50"][len(rest):]
extra = {"head": {int(x) for x in head_extra.split(",") if x}, "main": {int(x) for x in main_extra.split(",") if x}}
act = os.environ.get("ACT", "Edit a comment that adds or removes a citation")
read = os.environ.get("EXTRA", "GET /api/v2/comments/0b7c2d1e-0000-4000-8000-000000000001/body")
head_runs, main_runs, spread, notices, warm = (int(os.environ.get(k, v)) for k, v in (("HEAD_RUNS", 100), ("MAIN_RUNS", 100), ("SPREAD", 20), ("NOTICES", 0), ("WARM", 0)))
every = os.environ.get("EVERY", "").split()
print("CPF-POOL-IDLE production")
print("CPF-JUDGES " + judges)
for side, name, turns, ms in (("main", "warm", warm, 50), ("main", "spread-1", spread, 50), ("main", "spread-2", spread, spread2), ("head", "paired", head_runs, head_click), ("main", "paired", main_runs, 50)):
    for n in range(1, turns + 1):
        reqs = ["PATCH /api/v2/comments/0b7c2d1e-0000-4000-8000-000000000001"] + ["GET /api/v1/priorities"] * (side in every)
        sends = name == "warm" or name == "paired" and n in extra[side]
        if sends:
            reqs.append(read)
        r = {"check": "c-page:awaited-save", "server": side, "page": "today", "width": "iphone" if label.startswith("i_") else "chromium",
             "set": name, "run": n, "turn": 2 * n + (side == "main"), "act": act, "save_ms": 30, "elapsed_ms": float(ms), "notices": notices if sends and side == "head" else 0,
             "requests": reqs, "page_issue": "SHAPEA-1", "request_window": {"found": True, "late_requests": []}}
        print(f"CPF-PAIRJSON {label} | {side} | {json.dumps(r)}")
for side in ("head", "main"):
    print(f"CPF-PAIR {side}:{label} status=0 seconds=1 [1 passed]")
PY
}
verdicts() { python3 -B "$A" "${@/#/$T/}" 2>&1 > "$T/out" | jq -c . 2> /dev/null; }
requests() { # requests <row> <verdicts> <label> <want>
  local got
  got=$(jq -r --arg k "$3|requests" '.[$k] // "none"' <<< "${2:-null}")
  [ "$got" = "$4" ] || f "$1: $3's requests are ${got:-unread}, want $4: $(grep -oE 'share: .*|failing runs: .*' "$T/out" | head -1 | cut -c1-260)"
}

log a3 c_t_edit all 10,50,90 ''
log t1 c_t_edit_tr1 requests '' 5
log t2 c_t_edit_tr2 requests '' ''
v=$(verdicts a3 t1 t2)
for l in c_t_edit c_t_edit_tr1 c_t_edit_tr2; do requests cluster "$v" $l pass; done
grep -q "head 1.0% of the act's 300 runs, main 0.2% of its 420, this label's head 3.0% of 100 (usual 0)" "$T/out" ||
  f "printed: the line of the label's own share is $(grep -oE "runs above main's usual count: [^|]*" "$T/out" | head -1)"
log a2 c_t_edit all 10,50 ''
log s1 c_t_edit_tr1 requests 1,2,3 5
log s2 c_t_edit_tr2 requests 1,2,3 ''
log s3 c_t_edit_tr3 requests 1,2,3 ''
v=$(verdicts a2 s1 s2 s3)
for l in c_t_edit c_t_edit_tr1 c_t_edit_tr2 c_t_edit_tr3; do requests spread "$v" $l fail; done
grep -q "this label's head 2.0% of 100 (usual 0): fail" "$T/out" || f "spread: no share line for the label at 2.0%"

log ctl c_ctl4 all "$(seq -s, 1 100)" ''
log a0 c_t_edit all '' 5
v=$(verdicts a0 ctl)
requests control "$v" c_t_edit pass
requests control "$v" c_ctl4 fail
log ctl1 c_ctl4 all 7 ''
requests control "$(verdicts ctl1)" c_ctl4 fail

log a1 c_t_edit all 7 ''
requests joins "$(verdicts a1)" c_t_edit 'needs the larger sample'
requests joins "$(verdicts a1 t1)" c_t_edit pass

WARM=1 log warm c_t_edit_tr1 requests '' ''
requests chain "$(verdicts a1 warm)" c_t_edit 'needs the larger sample'
requests chain "$(verdicts ctl1 warm)" c_ctl4 fail
for l in c_t_edit c_ctl4; do
  WARM=1 log own-warm "$l" all 7 ''
  requests chain "$(verdicts own-warm)" "$l" pass
done

EVERY='head main' log sends c_t_edit all '' ''
EVERY=main log drops c_t_edit_tr1 requests '' ''
EVERY=main log drops2 c_t_edit_tr2 requests '' ''
EVERY=main log drops-ctl c_ctl4 all '' ''
v=$(verdicts sends drops drops-ctl)
for l in c_t_edit c_t_edit_tr1; do requests dropped "$v" $l pass; done
requests dropped "$v" c_ctl4 fail
v=$(verdicts drops drops2)
for l in c_t_edit_tr1 c_t_edit_tr2; do requests dropped "$v" $l fail; done

log slow c_t_edit_tr1 requests '' '' 400 90
got=$(verdicts slow)
[ "$(jq -cS . <<< "$got")" = '{"c_t_edit_tr1|playwright_head":"pass","c_t_edit_tr1|playwright_main":"pass","c_t_edit_tr1|requests":"pass"}' ] ||
  f "alone: a trace log's verdicts are ${got:-none}"

for i in 1 2 3; do log "n$i" "c_t_edit$i" all '' '' 50 90; done
verdicts n1 n2 n3 > /dev/null
grep -q '^pooled (v29) click: ' "$T/out" || f "set-asides: three noisy logs that decide everything give no pooled judgement"
verdicts n1 n2 slow > /dev/null
! grep -q '^pooled (v29) click: ' "$T/out" || f "set-asides: a trace log is counted among the noisy ones"

# sample <row> <verdict> <head runs> <those that send the extra read> <main runs> <those that send it>
sample() {
  HEAD_RUNS=$3 MAIN_RUNS=$5 SPREAD=0 log sample c_t_edit all "$4" "$6"
  requests "$1" "$(verdicts sample)" c_t_edit "$2"
}
sample share fail 400 "$(seq -s, 1 20)" 400 ''
sample share pass 400 1,2,3,4 400 1,2,3,4
sample forced 'waits for forced runs' 400 7 400 ''
grep '^  requests above every run of main: run 7 of ' "$T/out" | grep -F "/sample: GET /api/v2/comments/{id}/body sent 1, main at most 0" |
  grep -qF "['PATCH /api/v2/comments/0b7c2d1e-0000-4000-8000-000000000001', 'GET /api/v2/comments/0b7c2d1e-0000-4000-8000-000000000001/body']" ||
  f "forced: run 7 is not named with its log and its requests: $(grep 'above every run of main' "$T/out" | cut -c1-260)"
sample short 'needs the larger sample' 399 7 400 ''
sample short 'needs the larger sample' 400 7 399 ''
sample one-in-ten 'needs the larger sample' 100 "$(seq -s, 1 10)" 100 ''
sample one-in-ten fail 100 "$(seq -s, 1 11)" 100 ''
HEAD_RUNS=20 MAIN_RUNS=20 SPREAD=0 log own c_t_edit all 3 ''
HEAD_RUNS=380 MAIN_RUNS=380 SPREAD=0 log rest c_t_edit_tr1 requests '' ''
v=$(verdicts own rest)
for l in c_t_edit c_t_edit_tr1; do requests every-job "$v" $l 'waits for forced runs'; done
HEAD_RUNS=379 MAIN_RUNS=379 SPREAD=0 log rest c_t_edit_tr1 requests '' ''
log first c_t_edit_first first-save '' ''
requests every-job "$(verdicts own rest first)" c_t_edit 'needs the larger sample'
EXTRA='GET /api/v1/issues/SHAPEA-1' NOTICES=1 sample notice pass 400 7 400 ''
EXTRA='GET /api/v1/issues/SHAPEA-1' sample notice 'waits for forced runs' 400 7 400 ''

# ---- render/cpage.sh, over a copy whose Job tool writes an empty Job
mkdir -p "$T/tools/inputs"
cp -r "$tools/render" "$tools/runtime" "$tools/params-frozen.conf" "$T/tools"/
for x in "$tools"/inputs/*; do ln -s "$x" "$T/tools/inputs/$(basename "$x")"; done
mkdir -p "$T/external"
# shellcheck disable=SC2016
printf '%s\n' '#!/usr/bin/env bash' 'while [ $# -gt 0 ]; do [ "$1" != --out ] || out=$2; shift; done' \
  'echo "{\"spec\":{\"template\":{\"spec\":{\"containers\":[{\"name\":\"test\",\"env\":[]}]}}}}" > "${out%.log}.job.json"' > "$T/external/legion-remote-test.sh"
chmod +x "$T/external/legion-remote-test.sh"
FROZEN_REMOTE_TEST_DIR=$(python3 -B "$here/external_runner_fixture.py" "$tools" "$T/tools" "$T/external/legion-remote-test.sh") || exit 1
export FROZEN_REMOTE_TEST_DIR
params() { export FROZEN=$1 HEAD; set -a; . "$tools/params-frozen.conf"; HEAD=0000000000000000000000000000000000000000; set +a; }
trace_parts() { # trace_parts <make-manifest.sh> <dir>: its manifest, and each trace part rendered by its own line there
  mkdir -p "$2"
  (params "$T/tools" && bash "$1") > "$2/manifest.jsonl" 2> "$T/manifest.err"
  while IFS=$'\t' read -r id render; do
    (params "$T/tools" && OUT=$2/${id#cpage-}.json bash -c "$render") > "$T/render.log" 2>&1 || f "rendered: $id does not render: $(tail -1 "$T/render.log")"
  done < <(jq -r 'select(.id | test("^cpage-tr")) | [.id, .render] | @tsv' "$2/manifest.jsonl")
}
trace_parts "$tools/make-manifest.sh" "$T/parts"
for pre in "$T"/parts/*.pre; do
  got="$(sed -n 's/^POOL_IDLE=//p' "$pre") $(sed -n 's/^JUDGES=//p' "$pre")"
  [ "$got" = "production requests" ] || f "rendered: $(basename "$pre" .pre) has '$got', want 'production requests'"
done
for w in 'c chromium' 'i iphone'; do
  read -r c project <<< "$w"
  grep -h '^pair|' "$T/parts/tr${c}1.pre" "$T/parts/tr${c}2.pre" > "$T/pairs"
  n=$(grep -cE "^pair\|${c}_t_edit_tr[1-6]\|AwaitedSave/today/Edit a comment that adds or removes a citation\|$project\|head\|cpage100\|$" "$T/pairs")
  [ "$n" = 6 ] && [ "$(cut -d'|' -f2 "$T/pairs" | sort -u | wc -l)" = 6 ] && [ "$(wc -l < "$T/pairs")" = 6 ] ||
    f "rendered: the $project lines are $(cut -c1-60 "$T/pairs" | paste -sd';')"
done
for pre in "$T"/parts/trm*.pre; do
  n=$(basename "$pre" .pre) n=${n#trm}
  got=$(grep '^pair|' "$pre" | cut -d'|' -f2,4,5,7 | paste -sd' ')
  [ "$got" = "c_t_reject_tr$n|chromium|head| i_t_request_tr$n|iphone|head|" ] || f "rendered: Job $n of the larger sample holds '$got'"
  judges=$(sed -n 's/^JUDGES=//p' "$pre")
  while IFS='|' read -r _ label title _; do
    own=${label%_tr*}
    own_title=$(grep -h "^pair|$own|" "$pages"/fz-M9-[ci][1-5].pre | cut -d'|' -f3)
    ACT=${own_title#AwaitedSave/today/} log own "$own" all 7 ''
    ACT=${title#AwaitedSave/today/} log traced "$label" "$judges" '' 5 400 90
    v=$(verdicts own traced)
    for l in "$own" "$label"; do requests pooled "$v" "$l" pass; done
    [ "$(grep -c "of the act's 200 runs, main [0-9.]*% of its 280, " "$T/out")" = 2 ] || f "pooled: $label's runs do not join $own's"
    got=$(jq -c --arg l "$label|" '[keys[] | select(startswith($l)) | ltrimstr($l)]' <<< "$v")
    [ "$got" = '["playwright_head","playwright_main","requests"]' ] || f "requests-alone: $label is judged for ${got:-nothing}"
  done < <(grep '^pair|' "$pre")
done
got=$(jq -r 'select(.id | test("^cpage-tr")) | "\(.id) \(.timed)"' "$T/parts/manifest.jsonl" | paste -sd,)
[[ $got =~ ^cpage-trc1\ true,cpage-trc2\ true,cpage-tri1\ true,cpage-tri2\ true(,cpage-trm[1-9]\ true)+$ ]] || f "manifest: the trace parts are $got"
(CPAGE_DIR=$pages bash "$here/../make-smoke.sh" < "$T/parts/manifest.jsonl") > "$T/smoke.jsonl" 2> "$T/smoke.err"
[ -s "$T/smoke.jsonl" ] && ! grep -q '"cpage-tr' "$T/smoke.jsonl" || f "manifest: the smoke takes a trace part, or is empty: $(tail -1 "$T/smoke.err")"

eval "$(sed -n '/^schedule() {/,/^}/p' "$pages/cpagefz.sh")"
sed 's/^sample_jobs=.*/sample_jobs=3/' "$tools/make-manifest.sh" > "$T/three-jobs.sh"
trace_parts "$T/three-jobs.sh" "$T/three"
for parts in "$T/parts" "$T/three"; do
  for row in 'chromium Reject a suggestion whose insert cites an issue' 'iphone Request changes on an open approval request with a reason that cites an issue'; do
    jq -r 'select(.check == "c-page" and .timed) | .render | split(" ")[-1]' "$parts/manifest.jsonl" | while read -r line; do
      pre=$parts/$line.pre
      [ -f "$pre" ] || pre=$pages/fz-M9-$line.pre
      awk -F'|' -v project="${row%% *}" -v title="AwaitedSave/today/${row#* }" '$1 == "pair" && $3 == title && $4 == project && $2 !~ /_ctl/ { print $6 }' "$pre" 2> /dev/null
    done | while read -r sched; do schedule "$sched"; done > "$T/turns"
    for side in head main; do
      n=$(grep -c "^$side paired\$" "$T/turns")
      [ "$n" -ge 400 ] || f "size: '$row' has $n timed runs of $side in $(ls "$parts"/trm*.json | wc -l) sample Jobs, fewer than 400"
    done
  done
done

# ---- cpagefz.sh's inputs and pair(), with no server, database or browser
{
  cat "$T/parts/trc1.pre"
  sed '/^HEAD_ROOT=\$PWD$/,$d' "$pages/cpagefz.sh"
  cat << 'SH'
W=$(mktemp -d) SPEC_AWAITED=spec
HEAD_ROOT=$W
mkdir -p "$W/packages/dispatch"
: > "$W/pg.log"
declare -A SERVER_BIN=([head]=h) TEMPLATE=([head]=t) WEB_DIST=([head]=h [base]=b) WEB_SRC=([head]=h [base]=b)
PGURL() { :; }
q() { :; }
clone() { :; }
drains() { :; }
dropdb_() { :; }
python3() { :; }
rx() { echo "$1"; }
frozen_browser_run() { echo "$*" >> "$PLAYWRIGHT_RUNS"; }
SH
  sed -n '/^schedule() {/,/^}/p; /^side() {/,/^}/p; /^pair() {/,/^}/p' "$pages/cpagefz.sh"
  echo "pair c_t_x AwaitedSave/today/x chromium head cpage1 ''"
} > "$T/pair.sh"
PLAYWRIGHT_RUNS=$T/runs TMPDIR=$T bash "$T/pair.sh" > "$T/pair.log" 2>&1
got=$(sed -n 's/^CPF-REQUEST-WINDOW-MS //p' "$T/pair.log")
for side in head main; do
  got+=" $(grep " DISPATCH_E2E_TURN_SIDE=$side " "$T/runs" | grep -oE ' DISPATCH_E2E_REQUEST_WINDOW_MS=[^ ]*' | cut -d= -f2)"
done
[ "$got" = "2500 2500 2500" ] || f "window: the log, the head's run and main's say '$got', want 2500 in each"

if [ "${#fails[@]}" = 0 ]; then
  echo "PASS cpage-share-test"
  rm -rf "$T"
  exit 0
fi
printf 'FAIL %s\n' "${fails[@]}"
echo "work dir $T"
exit 1
