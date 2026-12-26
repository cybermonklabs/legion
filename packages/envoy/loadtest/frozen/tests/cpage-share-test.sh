#!/usr/bin/env bash
# tests/cpage-share-test.sh [tools dir]: c-page's request gate over an act's Jobs, the trace Jobs
# (JUDGES=requests) among them, in <tools dir> (default: this script's parent), on files alone.
# analyze_v29.py over written logs of today's comment edit, each label 100 head runs and 140 of main:
#   cluster      one label's head sends the extra read in 3 of its 100 runs, which is over main's share
#                plus 2 points, and the act's pooled share is not: every label passes;
#   printed      that label's own share stands beside the pooled one;
#   spread       the pooled share is over main's plus 2 points and one label's own is not: every label
#                fails, that one too;
#   control      a control's label is judged on its own runs, and the act's share leaves them out;
#   joins        a head run that sends the extra read fails alone, and passes beside a trace log
#                whose main sent it;
#   alone        a trace log's only verdicts are its requests and its Playwright ends, whatever its
#                times are;
#   set-asides   a trace log is no third noisy Job of an act: two others and it pool nothing.
# render/cpage.sh and make-manifest.sh:
#   rendered     trc1, trc2, tri1 and tri2 carry JUDGES=requests and CPAGE_POOL_IDLE, and give each
#                width six labels of their own, 100 paired turns each, of that one act;
#   manifest     the four are parts, marked timed for their placement, and the smoke takes none.
# Prints PASS or each FAIL; exits non-zero on any.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tools=$(cd "${1:-$(dirname "$here")}" && pwd)
A=$tools/inputs/step2-m9/page/analyze_v29.py
T=$(mktemp -d)
fails=()
f() { fails+=("$*"); }

# log <file> <label> <judges> <head's runs that send the extra read> <main's> [head click ms] [spread-2 click ms]
log() {
  python3 - "$@" > "$T/$1" << 'PY'
import json, sys
_, label, judges, head_extra, main_extra, *rest = sys.argv[1:]
head_click, spread2 = rest + ["50", "50"][len(rest):]
extra = {"head": {int(x) for x in head_extra.split(",") if x}, "main": {int(x) for x in main_extra.split(",") if x}}
print("CPF-POOL-IDLE production")
print("CPF-JUDGES " + judges)
for side, name, turns, ms in (("main", "spread-1", 20, 50), ("main", "spread-2", 20, spread2), ("head", "paired", 100, head_click), ("main", "paired", 100, 50)):
    for n in range(1, turns + 1):
        reqs = ["PATCH /api/v2/comments/0b7c2d1e-0000-4000-8000-000000000001"]
        if name == "paired" and n in extra[side]:
            reqs.append("GET /api/v2/comments/0b7c2d1e-0000-4000-8000-000000000001/body")
        r = {"check": "c-page:awaited-save", "server": side, "page": "today", "width": "chromium", "set": name, "run": n, "turn": 2 * n + (side == "main"),
             "act": "Edit a comment that adds or removes a citation", "save_ms": 30, "elapsed_ms": float(ms), "notices": 0,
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
v=$(verdicts a2 s1 s2)
for l in c_t_edit c_t_edit_tr1 c_t_edit_tr2; do requests spread "$v" $l fail; done
grep -q "this label's head 2.0% of 100 (usual 0): more than main's + 2" "$T/out" || f "spread: no share line for the label at 2.0%"

log ctl c_ctl4 all "$(seq -s, 1 100)" ''
log a0 c_t_edit all '' 5
v=$(verdicts a0 ctl)
requests control "$v" c_t_edit pass
requests control "$v" c_ctl4 fail

log a1 c_t_edit all 7 ''
requests joins "$(verdicts a1)" c_t_edit fail
requests joins "$(verdicts a1 t1)" c_t_edit pass

log slow c_t_edit_tr1 requests '' '' 400 90
got=$(verdicts slow)
[ "$(jq -cS . <<< "$got")" = '{"c_t_edit_tr1|playwright_head":"pass","c_t_edit_tr1|playwright_main":"pass","c_t_edit_tr1|requests":"pass"}' ] ||
  f "alone: a trace log's verdicts are ${got:-none}"

for i in 1 2 3; do log "n$i" "c_t_edit$i" all '' '' 50 90; done
verdicts n1 n2 n3 > /dev/null
grep -q '^pooled (v29) click: ' "$T/out" || f "set-asides: three noisy logs that decide everything give no pooled judgement"
verdicts n1 n2 slow > /dev/null
! grep -q '^pooled (v29) click: ' "$T/out" || f "set-asides: a trace log is counted among the noisy ones"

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
for line in trc1 trc2 tri1 tri2; do
  if ! (params "$T/tools" && OUT=$T/$line.json bash "$T/tools/render/cpage.sh" "$line") > "$T/render.log" 2>&1; then
    f "rendered: $line does not render: $(tail -1 "$T/render.log")"
    continue
  fi
  got="$(sed -n 's/^POOL_IDLE=//p' "$T/$line.pre") $(sed -n 's/^JUDGES=//p' "$T/$line.pre")"
  [ "$got" = "production requests" ] || f "rendered: $line has '$got', want 'production requests'"
done
for w in 'c chromium' 'i iphone'; do
  read -r c project <<< "$w"
  grep -h '^pair|' "$T/tr${c}1.pre" "$T/tr${c}2.pre" > "$T/pairs"
  n=$(grep -cE "^pair\|${c}_t_edit_tr[1-6]\|AwaitedSave/today/Edit a comment that adds or removes a citation\|$project\|head\|cpage100\|$" "$T/pairs")
  [ "$n" = 6 ] && [ "$(cut -d'|' -f2 "$T/pairs" | sort -u | wc -l)" = 6 ] && [ "$(wc -l < "$T/pairs")" = 6 ] ||
    f "rendered: the $project lines are $(cut -c1-60 "$T/pairs" | paste -sd';')"
done
(params "$tools" && bash "$tools/make-manifest.sh") > "$T/manifest.jsonl" 2> "$T/manifest.err"
[ "$(jq -r 'select(.id | test("^cpage-tr")) | "\(.id) \(.timed)"' "$T/manifest.jsonl" | paste -sd,)" = "cpage-trc1 true,cpage-trc2 true,cpage-tri1 true,cpage-tri2 true" ] ||
  f "manifest: the trace parts are $(jq -r 'select(.id | test("^cpage-tr")) | "\(.id) \(.timed)"' "$T/manifest.jsonl" | paste -sd,)"
(CPAGE_DIR=$tools/inputs/step2-m9/page bash "$here/../make-smoke.sh" < "$T/manifest.jsonl") > "$T/smoke.jsonl" 2> "$T/smoke.err"
[ -s "$T/smoke.jsonl" ] && ! grep -q '"cpage-tr' "$T/smoke.jsonl" || f "manifest: the smoke takes a trace part, or is empty: $(tail -1 "$T/smoke.err")"

if [ "${#fails[@]}" = 0 ]; then
  echo "PASS cpage-share-test"
  rm -rf "$T"
  exit 0
fi
printf 'FAIL %s\n' "${fails[@]}"
echo "work dir $T"
exit 1
