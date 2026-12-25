#!/usr/bin/env bash
# tests/cpage-first-save-test.sh [tools dir]: the c-page Jobs that decide the status move's first-save
# mean alone (JUDGES=first-save), in <tools dir> (default: this script's parent), on files alone.
# The analyzer over logs of 100 paired status-move turns written here:
#   every-first  20 saves that are no first save, then first saves of 30 ms: fail, so the mean takes
#                the first saves after the 20th other save too; at 15 ms pass, at 15.1 ms fail;
#   none         no first save in the 100 turns: "no reading (no timed first save in the 100 turns)";
#   short        60 turns, their first saves at 3 ms: "no reading (60 of the 100 timed turns)";
#   early-fixed  60 turns whose 30 first saves take 51 ms each, 1,530 ms in all: fail; at 50 ms each,
#                1,500 ms: no reading;
#   all-first    100 first saves at 3 ms: pass, though no save is left for the 20 others;
#   main-slow    main's page over 200 ms in every run: pass on the mean;
#   alone        head clicks over 200 ms and other saves at 40 ms: pass on the mean; in each row above
#                the mean's verdict is the log's only one;
#   today-alone  today's page in a first-save log read by itself: pass on the mean, its requests read
#                against its own main;
#   recorded     the same runs in a log that decides everything else: no verdict of the mean, and its
#                line says "recorded, decides nothing";
#   pool         a log that decides everything else reads the same beside a first-save log, whose main
#                sends one request more, as it does alone; the first-save log records that request;
#   set-asides   a first-save log is no third noisy Job of an act: two others and it pool nothing;
#   two-logs     one label in two first-save logs: the analyzer stops, exit 1.
# analyze/controls.sh over control 10's part:
#   no-reading   a first-save log with no first save: NO-READING, never MATCH.
# render/cpage.sh, with the Job tool stubbed:
#   rendered     v25fct, v25fcn, v25fit, v25fin and control 10 carry CPAGE_FIRST_SAVE_POOL_IDLE and
#                JUDGES=first-save, the four under a _status_first label; v25ct and c1 carry
#                CPAGE_POOL_IDLE and JUDGES=all; the manifest holds the four as parts.
# cpagefz.sh:
#   printed      its log names the idle time and what it decides, and its servers get that idle time;
#   refused      JUDGES=first-save under POOL_IDLE=production stops before anything runs.
# Prints PASS or each FAIL; exits non-zero on any.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tools=$(cd "${1:-$(dirname "$here")}" && pwd)
A=$tools/inputs/step2-m9/page/analyze_v29.py
T=$(mktemp -d)
fails=()
f() { fails+=("$*"); }

# log <file> <label> <page> <judges> <turns> <first: a Python test of the turn n> <first ms> <other ms>
#     [main click ms] [head click ms] [main's extra request]
log() {
  python3 - "$@" > "$T/$1" << 'PY'
import json, sys
name, label, page, judges, turns, first, first_ms, other_ms, *rest = sys.argv[1:]
main_click, head_click, extra = (rest + [None, None, None])[:3]
print("CPF-POOL-IDLE " + ("15s" if judges == "first-save" else "production"))
print("CPF-JUDGES " + judges)
print("CPF-BUILT 1s /w/dispatch-ctl-ctl10 from x")
for side in ("head", "main"):
    for n in range(1, int(turns) + 1):
        is_first = bool(eval(first, {"n": n}))
        reqs = ["PATCH /api/v1/issues/SHAPEA-1"] + ([extra] if extra and side == "main" else [])
        r = {"check": "c-page:awaited-save", "server": side, "page": page, "width": "chromium", "set": "paired", "run": n, "turn": n,
             "act": "Status move that unlinks children", "save_ms": 30, "notices": 0, "requests": reqs, "page_issue": "SHAPEA-1",
             "request_window": {"found": True, "late_requests": []},
             "elapsed_ms": float((main_click if side == "main" else head_click) or 50)}
        if side == "head":
            ms = float(first_ms if is_first else other_ms)
            r["marks"] = {"total_ms": ms, "self_ms": ms, "calls": 9, "by_function": {"issue_backlink_mark_refs()": [1, ms, ms]}}
        print(f"CPF-PAIRJSON {label} | {side} | {json.dumps(r)}")
        print(f"CPF-SAVEPID {label} side={side} run={n} set=paired turn={n} save=30 pid={1000 + n} logged=1 db_calls=1 first={'yes' if is_first else 'no'}")
    print(f"CPF-PAIR {side}:{label} status=0 seconds=1 [1 passed]")
PY
}
verdicts() { python3 -B "$A" "${@/#/$T/}" 2>&1 > "$T/out" | jq -c . 2> /dev/null; }
only() { # only <row> <file> <verdict> [label]: the log's one verdict is the first-save mean's, at <verdict>
  local got
  got=$(verdicts "$2")
  [ "$got" = "{\"${4:-c_n_status_first}|marks_v25_first\":\"$3\"}" ] || f "$1: the verdicts are ${got:-none}, want the first-save mean's alone, $3"
}
n=c_n_status_first
log every.log $n new first-save 100 'n > 20 and n % 2 == 0' 30 1
only every-first every.log fail
log at15.log $n new first-save 100 'n > 20 and n % 2 == 0' 15 1
only every-first at15.log pass
log over15.log $n new first-save 100 'n > 20 and n % 2 == 0' 15.1 1
only every-first over15.log fail
log none.log $n new first-save 100 'False' 30 1
only none none.log "no reading (no timed first save in the 100 turns)"
log short.log $n new first-save 60 'n % 2 == 0' 3 1
only short short.log "no reading (60 of the 100 timed turns)"
log fixed.log $n new first-save 60 'n % 2 == 0' 51 1
only early-fixed fixed.log fail
log unfixed.log $n new first-save 60 'n % 2 == 0' 50 1
only early-fixed unfixed.log "no reading (60 of the 100 timed turns)"
log all.log $n new first-save 100 'True' 3 1
only all-first all.log pass
log mainslow.log $n new first-save 100 'n % 2 == 0' 3 1 400
only main-slow mainslow.log pass
log alone.log $n new first-save 100 'n % 2 == 0' 3 40 50 400
only alone alone.log pass
log todayalone.log c_t_status_first today first-save 100 'n % 2 == 0' 3 1
only today-alone todayalone.log pass c_t_status_first
log rec.log c_n_status_v25 new all 100 'n % 5 == 0' 400 1
got=$(verdicts rec.log)
[ "$(jq -c '[has("c_n_status_v25|marks_v25_first"), ."c_n_status_v25|marks_v25_p90"]' <<< "$got")" = '[false,"pass"]' ] ||
  f "recorded: the verdicts of a log that decides everything else are $got"
grep -q 'first-save mean=400.0 (n=[0-9]*) bound=15 verdict=recorded, decides nothing' "$T/out" ||
  f "recorded: the mean's line is $(grep -o 'first-save mean=.*' "$T/out")"
log today.log c_t_status_v25 today all 100 'n % 5 == 0' 3 1
log leak.log c_t_status_first today first-save 100 'n % 2 == 0' 3 1 50 50 'GET /api/v1/only-in-the-first-save-job'
section() { sed -n "/^ACT $1 /,/^\(ACT\|#\) /p" "$T/out" | sed '1b; /^\(ACT\|#\) /d'; } # section <label>: the lines of its act
verdicts today.log > /dev/null
alone=$(section c_t_status_v25)
verdicts today.log leak.log > /dev/null
beside=$(section c_t_status_v25)
[ -n "$alone" ] && [ "$beside" = "$alone" ] ||
  f "pool: a log reads otherwise beside a first-save log: $(diff <(echo "$alone") <(echo "$beside") | grep '^[<>]' | head -2 | cut -c1-200 | paste -sd'|')"
grep -q 'only-in-the-first-save-job' <<< "$(section c_t_status_first)" || f "pool: the first-save log's own requests line does not hold its main's requests"
# noisy <file> <label> <judges>: 20 turns of another act whose two sets of main against main differ by 30 ms.
noisy() {
  python3 - "$@" > "$T/$1" << 'PY'
import json, sys
_, label, judges = sys.argv[1:]
print("CPF-JUDGES " + judges)
n = 0
for side, name, ms in (("main", "spread-1", 30), ("main", "spread-2", 60), ("main", "paired", 30), ("head", "paired", 30)):
    for turn in range(1, 21):
        n += 1
        r = {"check": "c-page:awaited-save", "server": side, "page": "new", "width": "chromium", "set": name, "run": n, "turn": turn,
             "act": "Save blocked by", "save_ms": ms, "elapsed_ms": 50}
        print(f"CPF-PAIRJSON {label} | {side} | {json.dumps(r)}")
        print(f"CPF-SAVEPID {label} side={side} run={n} set={name} turn={turn} save={ms} pid=1 logged=1 db_calls=1 first=no")
PY
}
for i in 1 2 3; do noisy "noisy$i.log" "c_n_act$i" all; done
noisy noisy4.log c_n_act4 first-save
verdicts noisy1.log noisy2.log noisy3.log > /dev/null
grep -q '^pooled (v29) save: ' "$T/out" || f "set-asides: three noisy logs that decide everything give no pooled judgement"
verdicts noisy1.log noisy2.log noisy4.log > /dev/null
! grep -q '^pooled (v29) save: ' "$T/out" && grep -q 'noisy readings for this act and width in the logs read: 2' "$T/out" ||
  f "set-asides: a first-save log is counted among the noisy ones: $(grep -o 'noisy readings.*: [0-9]*' "$T/out" | sort -u | paste -sd'|')"
cp "$T/every.log" "$T/again.log"
python3 -B "$A" "$T/every.log" "$T/again.log" > /dev/null 2> "$T/two.err"
rc=$?
[ "$rc" = 1 ] && grep -q "$n is in 2 logs" "$T/two.err" || f "two-logs: exit $rc, $(tail -1 "$T/two.err")"

# ---- controls.sh
mkdir -p "$T/run/ends" "$T/run/keep/j1" "$T/run/keep/j2"
cp "$tools/params-frozen.conf" "$T/run/run.conf"
log keep1 c_ctl10v new first-save 100 'False' 700 1
log keep2 i_ctl10v new first-save 100 'n % 2 == 0' 700 1
cp "$T/keep1" "$T/run/keep/j1/pod.log" && cp "$T/keep2" "$T/run/keep/j2/pod.log"
echo '{}' > "$T/run/ends/j1.json" && echo '{}' > "$T/run/ends/j2.json"
printf '%s\n' '{"id":"cpage-v25w10c","job":"j1"}' '{"id":"cpage-v25w10i","job":"j2"}' > "$T/run/submitted.jsonl"
bash "$tools/analyze/controls.sh" "$T/run" > "$T/controls.out" 2>&1
grep -q '^NO-READING cpage-ctl10 cpage-v25w10c j1: c_ctl10v|marks_v25_first no reading' "$T/controls.out" ||
  f "no-reading: control 10 with no first save is $(grep 'v25w10c' "$T/controls.out" | cut -c1-160)"
grep -q '^MATCH cpage-ctl10 cpage-v25w10i j2: i_ctl10v|marks_v25_first fail$' "$T/controls.out" ||
  f "no-reading: control 10 failing on the mean is $(grep 'v25w10i' "$T/controls.out" | cut -c1-160)"

# ---- render/cpage.sh, over a copy whose Job tool writes an empty Job
mkdir -p "$T/tools/inputs"
cp -r "$tools/render" "$tools/runtime" "$tools/params-frozen.conf" "$tools/make-manifest.sh" "$T/tools"/
for x in "$tools"/inputs/*; do ln -s "$x" "$T/tools/inputs/$(basename "$x")"; done
mkdir -p "$T/external"
# shellcheck disable=SC2016
printf '%s\n' '#!/usr/bin/env bash' 'while [ $# -gt 0 ]; do [ "$1" != --out ] || out=$2; shift; done' \
  'echo "{\"spec\":{\"template\":{\"spec\":{\"containers\":[{\"name\":\"test\",\"env\":[]}]}}}}" > "${out%.log}.job.json"' > "$T/external/legion-remote-test.sh"
chmod +x "$T/external/legion-remote-test.sh"
FROZEN_REMOTE_TEST_DIR=$(python3 -B "$here/external_runner_fixture.py" "$tools" "$T/tools" "$T/external/legion-remote-test.sh") || exit 1
export FROZEN_REMOTE_TEST_DIR
for row in 'v25fct 15s first-save c_t_status_first' 'v25fcn 15s first-save c_n_status_first' 'v25fit 15s first-save i_t_status_first' \
  'v25fin 15s first-save i_n_status_first' 'v25w10c 15s first-save c_ctl10v' 'v25w10i 15s first-save i_ctl10v' \
  'v25ct production all c_t_status_v25' 'c1 production all -'; do
  read -r line idle judges label <<< "$row"
  if ! (export FROZEN=$T/tools && set -a && . "$T/tools/params-frozen.conf" && HEAD=0000000000000000000000000000000000000000 OUT=$T/$line.json && bash "$T/tools/render/cpage.sh" "$line") > "$T/render.log" 2>&1; then
    f "rendered: $line does not render: $(tail -1 "$T/render.log")"
    continue
  fi
  got="$(sed -n 's/^POOL_IDLE=//p' "$T/$line.pre") $(sed -n 's/^JUDGES=//p' "$T/$line.pre")"
  [ "$got" = "$idle $judges" ] || f "rendered: $line has '$got', want '$idle $judges'"
  [ "$label" = - ] || grep -q "|$label|AwaitedSave/.*/Status move that unlinks children|.*|cpage100|MARK_STATS" "$T/$line.pre" || f "rendered: $line holds no pair $label"
done
(export FROZEN=$tools && set -a && . "$tools/params-frozen.conf" && HEAD=0000000000000000000000000000000000000000 && bash "$tools/make-manifest.sh") > "$T/manifest.jsonl" 2> /dev/null
[ "$(jq -r 'select(.id | test("^cpage-v25f")) | .id' "$T/manifest.jsonl" | paste -sd' ')" = "cpage-v25fct cpage-v25fcn cpage-v25fit cpage-v25fin" ] ||
  f "rendered: the manifest's first-save parts are [$(jq -r 'select(.id | test("^cpage-v25f")) | .id' "$T/manifest.jsonl" | paste -sd' ')]"

# ---- cpagefz.sh, stopped at its first check of the tree, its environment printed there
mkdir -p "$T/root"
/usr/bin/git -C "$T/root" init -q
# shellcheck disable=SC2016
fz() { (cd "$T/root" && git() { echo "GIT idle=[${DISPATCH_TEST_POOL_IDLE-unset}]" >&2; echo x; } && export -f git &&
  env HEAD_SHA=h BASE_SHA=b FROZEN_HEAD=f PLAN=p RT_SECOND_ROOT="$T/root" TMPDIR="$T" "$@" bash "$tools/inputs/step2-m9/page/cpagefz.sh") 2>&1; }
got=$(fz POOL_IDLE=15s JUDGES=first-save)
grep -qx 'CPF-POOL-IDLE 15s' <<< "$got" && grep -qx 'CPF-JUDGES first-save' <<< "$got" && grep -qF 'GIT idle=[15s]' <<< "$got" ||
  f "printed: cpagefz.sh at 15s prints $(head -3 <<< "$got" | paste -sd'|')"
got=$(fz POOL_IDLE=production)
grep -qx 'CPF-JUDGES all' <<< "$got" && grep -qF 'GIT idle=[]' <<< "$got" || f "printed: cpagefz.sh at production prints $(head -3 <<< "$got" | paste -sd'|')"
got=$(fz POOL_IDLE=production JUDGES=first-save)
[[ $got == "CPF-FAILED a Job that decides the first-save bound"* ]] || f "refused: cpagefz.sh went on: $(head -2 <<< "$got" | paste -sd'|')"

if [ "${#fails[@]}" = 0 ]; then
  echo "PASS cpage-first-save-test"
  rm -rf "$T"
  exit 0
fi
printf 'FAIL %s\n' "${fails[@]}"
echo "work dir $T"
exit 1
