#!/usr/bin/env bash
# packages/envoy/scripts/card-questions.test.sh
#
# Tests card-questions.sh, the harness that asks the command bar's card a fixed set of questions,
# times each answer and grades it, over a stand-in server: a small python3 server that answers the
# search route, POST /api/v2/going-requests and its stream as Dispatch does, and writes the two log
# lines a run of the card logs (the run record and the steps line) to the file --server-log names.
# No Dispatch server and no model runs. Each control has a run beside it that must pass, so a
# harness that refuses everything fails here too:
#
#   1. a first text at 6 s fails --bar 5000 with exit 1; a first text at 1 s passes it;
#   2. a first text at 1 s read with --delay-first-text 6000 fails --bar 5000 (the delayed-delivery
#      control);
#   3. a questions file with no question prints UNKNOWN and exits 2;
#   4. with --need-thinking, a run record with no thinking tokens prints UNKNOWN and exits 2, and one
#      with them passes;
#   5. a run whose record never reaches the log has no tokens: UNKNOWN, exit 2;
#   6. a degraded search answer prints UNKNOWN and exits 2;
#   7. the meaning control: a hit that keyword search finds too, or that meaning search does not
#      find, prints UNKNOWN and exits 2;
#   8. score passes with every control graded as it must be, and prints UNKNOWN with exit 2 when a
#      control that must grade `nothing` is graded `answers`.
#
# It prints a PASS: or FAIL: line per property and then `card-questions.test.sh: passed` or
# `card-questions.test.sh: failed (<n> of <m>)`, and exits 0 or 1.
#
# Usage: packages/envoy/scripts/card-questions.test.sh
#
# Needs curl, jq and python3.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
HARNESS="$SCRIPT_DIR/card-questions.sh"
WORK="$(mktemp -d)"
SERVER_PID=""
# shellcheck disable=SC2329 # cleanup runs through the EXIT trap below
cleanup() {
  if [ -n "$SERVER_PID" ]; then
    kill "$SERVER_PID" 2>/dev/null || true
    wait "$SERVER_PID" 2>/dev/null || true
  fi
  rm -rf "$WORK"
}
trap cleanup EXIT

PASSED=0
FAILED=0
judge() { # <0 for a pass> <property> <what was seen>
  if [ "$1" = 0 ]; then
    PASSED=$((PASSED + 1))
    echo "PASS: $2"
  else
    FAILED=$((FAILED + 1))
    echo "FAIL: $2 ($3)"
  fi
}

cat >"$WORK/stand-in.py" <<'PY'
"""A stand-in for Dispatch's card routes: search, POST /api/v2/going-requests and the run's stream.
Each stream sends its first text --first-text-ms after it opens, then an item and the end frame,
and then appends the card's steps line and run record to --log, as the server's text log does."""

import argparse
import http.server
import json
import os
import time
import urllib.parse
import uuid

parser = argparse.ArgumentParser()
parser.add_argument("--port-file", required=True)
parser.add_argument("--log", required=True)
parser.add_argument("--first-text-ms", type=int, default=1000)
parser.add_argument("--thinking", action="store_true")
parser.add_argument("--no-record", action="store_true")
parser.add_argument("--degraded", action="store_true")
parser.add_argument("--meaning", choices=("live", "off", "everywhere"), default="live")
args = parser.parse_args()

MEANING_WORDS = "the hand-over of the pager"
MEANING_HREF = "/issues/DEMO-7"


def log(line):
    with open(args.log, "a", encoding="utf-8") as out:
        out.write(line + "\n")


class Server(http.server.BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def json(self, code, body):
        data = json.dumps(body).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def frame(self, event, data):
        self.wfile.write(("event: %s\ndata: %s\n\n" % (event, json.dumps(data))).encode())
        self.wfile.flush()

    def do_GET(self):
        url = urllib.parse.urlparse(self.path)
        query = urllib.parse.parse_qs(url.query)
        if url.path == "/healthz":
            return self.json(200, {"ok": True})
        if url.path == "/api/v1/search/results":
            words = query.get("q", [""])[0]
            keywords_only = query.get("keywords_only", ["false"])[0] == "true"
            results = [{"kind": "issue", "id": "DEMO-1", "href": "/issues/DEMO-1"}]
            meaning_hit = {"kind": "issue", "id": "DEMO-7", "href": MEANING_HREF}
            if words == MEANING_WORDS and (
                (args.meaning == "live" and not keywords_only) or args.meaning == "everywhere"
            ):
                results.append(meaning_hit)
            body = {"results": results, "total": len(results)}
            if args.degraded and not keywords_only:
                body["degraded"] = "embed_timeout"
            return self.json(200, body)
        if url.path.startswith("/api/v2/going-requests/") and url.path.endswith("/stream"):
            run = url.path.split("/")[4]
            started = time.monotonic()
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.end_headers()
            time.sleep(args.first_text_ms / 1000)
            self.frame("text", {"text": "DEMO-1 is in progress, "})
            self.frame("text", {"text": "worked by Ada ([DEMO-1](/issues/DEMO-1))."})
            self.frame("item", {"kind": "issue", "id": "DEMO-1", "title": "Demo", "href": "/issues/DEMO-1"})
            self.frame("end", {"words": 8, "items": 1})
            whole = int((time.monotonic() - started) * 1000)
            log('time=2026-12-20T00:00:00Z level=INFO msg="going: the short answer\'s steps" '
                'steps="search 0-12; model 12-%d drew 900 spent 1000" total_ms=%d calls=1 reads=0 '
                'drew=900 spent=1000 asked_again=false ended=answer code=""' % (whole, whole))
            if not args.no_record:
                thinking = " thinking_tokens=40" if args.thinking else ""
                log('time=2026-12-20T00:00:00Z level=INFO msg="dispatch: model aid run" aid=bar-card run=%s '
                    'outcome=answered build=abc123 started=2026-12-20T00:00:00Z first_text_ms=%d whole_ms=%d '
                    'refined_ms=0 input_tokens=3500 output_tokens=60 cache_write_tokens=0 cache_read_tokens=800%s'
                    % (run, args.first_text_ms, whole, thinking))
            return
        self.json(404, {"error": {"code": "NOT_FOUND"}})

    def do_POST(self):
        length = int(self.headers.get("Content-Length") or 0)
        body = json.loads(self.rfile.read(length) or b"{}")
        if self.path != "/api/v2/going-requests" or not body.get("words"):
            return self.json(400, {"error": {"code": "GOING_INPUT"}})
        return self.json(201, {"id": str(uuid.uuid4()), "ends_at": "2026-12-20T00:00:30Z"})


server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Server)
with open(args.port_file + ".tmp", "w", encoding="ascii") as out:
    out.write("%d\n" % server.server_address[1])
os.rename(args.port_file + ".tmp", args.port_file)
server.serve_forever()
PY

# start_stand_in <flags...>: stops the stand-in left running, starts one with the flags given, and
# sets BASE and LOG for the run that follows.
start_stand_in() {
  if [ -n "$SERVER_PID" ]; then
    kill "$SERVER_PID" 2>/dev/null || true
    wait "$SERVER_PID" 2>/dev/null || true
  fi
  LOG="$(mktemp "$WORK/server-log.XXXXXX")"
  rm -f "$WORK/port"
  python3 "$WORK/stand-in.py" --port-file "$WORK/port" --log "$LOG" "$@" &
  SERVER_PID=$!
  for _ in $(seq 1 100); do
    [ -s "$WORK/port" ] && break
    sleep 0.1
  done
  BASE="http://127.0.0.1:$(cat "$WORK/port")"
}

printf 'kind\tproject\twords\twhere\nstatus\tDEMO\tWhat is the status of DEMO-1?\t/issues/DEMO-1\n' >"$WORK/one.tsv"
printf 'kind\tproject\twords\twhere\n' >"$WORK/none.tsv"
MEANING=(--meaning-query "the hand-over of the pager" --meaning-project DEMO --meaning-hit /issues/DEMO-7)

# ask <questions> <out dir> <flags...>: runs the harness against the stand-in, one try, and leaves
# its output in <out dir>/stdout; prints the exit status.
ask() {
  local questions="$1" out="$2" status=0
  shift 2
  mkdir -p "$out"
  bash "$HARNESS" ask --questions "$questions" --tries 1 --server "$BASE" --server-log "$LOG" \
    --out "$out" "${MEANING[@]}" "$@" >"$out/stdout" 2>&1 || status=$?
  echo "$status"
}

# 1. The time bar.
start_stand_in --first-text-ms 6000
status="$(ask "$WORK/one.tsv" "$WORK/slow" --bar 5000)"
judge "$([ "$status" = 1 ] && echo 0 || echo 1)" "a first text at 6 s fails --bar 5000 with exit 1" \
  "exit $status: $(tail -n 3 "$WORK/slow/stdout")"
start_stand_in --first-text-ms 1000
status="$(ask "$WORK/one.tsv" "$WORK/fast" --bar 5000)"
judge "$([ "$status" = 0 ] && echo 0 || echo 1)" "a first text at 1 s passes --bar 5000" \
  "exit $status: $(tail -n 3 "$WORK/fast/stdout")"
line="$(head -n 1 "$WORK/fast/runs.jsonl" 2>/dev/null || true)"
seen="$(jq -r '[.kind, .try, .outcome, .build, (.first_text_ms >= 1000 and .first_text_ms < 5000),
  .input_tokens, .output_tokens, .model_calls, .searches, (.text | length > 0), (.cited | length)] | @tsv' \
  <<<"$line" 2>/dev/null || true)"
judge "$([ "$seen" = "$(printf 'status\t1\tanswered\tabc123\ttrue\t3500\t60\t1\t1\ttrue\t1')" ] && echo 0 || echo 1)" \
  "the run's line keeps its kind, try, outcome, build, client time, tokens, calls, searches, text and citations" \
  "line: $line"

# 2. The delayed-delivery control.
status="$(ask "$WORK/one.tsv" "$WORK/delayed" --bar 5000 --delay-first-text 6000)"
judge "$([ "$status" = 1 ] && echo 0 || echo 1)" "a first text at 1 s read 6 s late fails --bar 5000" \
  "exit $status: $(tail -n 3 "$WORK/delayed/stdout")"

# 3. No question.
status="$(ask "$WORK/none.tsv" "$WORK/empty")"
judge "$([ "$status" = 2 ] && grep -q '^UNKNOWN' "$WORK/empty/stdout" && echo 0 || echo 1)" \
  "a questions file with no question prints UNKNOWN and exits 2" "exit $status: $(tail -n 3 "$WORK/empty/stdout")"

# 4. Thinking tokens.
status="$(ask "$WORK/one.tsv" "$WORK/nothinking" --need-thinking)"
judge "$([ "$status" = 2 ] && grep -q '^UNKNOWN' "$WORK/nothinking/stdout" && echo 0 || echo 1)" \
  "with --need-thinking, a record with no thinking tokens prints UNKNOWN and exits 2" \
  "exit $status: $(tail -n 3 "$WORK/nothinking/stdout")"
start_stand_in --first-text-ms 1000 --thinking
status="$(ask "$WORK/one.tsv" "$WORK/thinking" --need-thinking)"
judge "$([ "$status" = 0 ] && echo 0 || echo 1)" "with --need-thinking, a record with thinking tokens passes" \
  "exit $status: $(tail -n 3 "$WORK/thinking/stdout")"

# 5. No record.
start_stand_in --first-text-ms 200 --no-record
status="$(ask "$WORK/one.tsv" "$WORK/norecord")"
judge "$([ "$status" = 2 ] && grep -q '^UNKNOWN' "$WORK/norecord/stdout" && echo 0 || echo 1)" \
  "a run whose record never reaches the log prints UNKNOWN and exits 2" \
  "exit $status: $(tail -n 3 "$WORK/norecord/stdout")"

# 6. A degraded search.
start_stand_in --first-text-ms 200 --degraded
status="$(ask "$WORK/one.tsv" "$WORK/degraded")"
judge "$([ "$status" = 2 ] && grep -q '^UNKNOWN' "$WORK/degraded/stdout" && echo 0 || echo 1)" \
  "a degraded search answer prints UNKNOWN and exits 2" "exit $status: $(tail -n 3 "$WORK/degraded/stdout")"

# 7. The meaning control.
for meaning in off everywhere; do
  start_stand_in --first-text-ms 200 --meaning "$meaning"
  status="$(ask "$WORK/one.tsv" "$WORK/meaning-$meaning")"
  judge "$([ "$status" = 2 ] && grep -q '^UNKNOWN' "$WORK/meaning-$meaning/stdout" && echo 0 || echo 1)" \
    "a meaning hit that search finds with meaning search $meaning prints UNKNOWN and exits 2" \
    "exit $status: $(tail -n 3 "$WORK/meaning-$meaning/stdout")"
done

# 7b. A frozen-hit corpus: production's own hits are recorded with each question, so the meaning
# control is not applied, says so, and each run line carries the question's production hits.
printf '%s\n' '{"words": "What is the status of DEMO-1?", "where": "dispatch://DEMO-1", "read_at": "2026-12-20T01:26:06Z", "hits": [{"kind": "issue", "id": "DEMO-1", "href": "/issues/DEMO-1?q=x"}, {"kind": "comment", "id": "c1", "href": "/issues/DEMO-2#comment-c1"}]}' \
  >"$WORK/frozen-hits.jsonl"
mkdir -p "$WORK/frozen"
status=0
bash "$HARNESS" ask --questions "$WORK/one.tsv" --tries 1 --server "$BASE" --server-log "$LOG" --out "$WORK/frozen" \
  --frozen-hits "$WORK/frozen-hits.jsonl" >"$WORK/frozen/stdout" 2>&1 || status=$?
seen="$(jq -r '[(.production_hits | length), .where] | @tsv' "$WORK/frozen/runs.jsonl" 2>/dev/null || true)"
judge "$([ "$status" = 0 ] && grep -q '^meaning control: not applied' "$WORK/frozen/stdout" &&
  [ "$seen" = "$(printf '2\tdispatch://DEMO-1')" ] && echo 0 || echo 1)" \
  "with --frozen-hits, the meaning control is not applied and each line carries its production hits" \
  "exit $status, line $seen: $(tail -n 3 "$WORK/frozen/stdout")"
status=0
bash "$HARNESS" ask --questions "$WORK/one.tsv" --tries 1 --server "$BASE" --server-log "$LOG" --out "$WORK/frozen" \
  >"$WORK/frozen/bare" 2>&1 || status=$?
judge "$([ "$status" = 2 ] && echo 0 || echo 1)" \
  "without --frozen-hits, a run with no meaning control is refused with exit 2" "exit $status: $(tail -n 2 "$WORK/frozen/bare")"

# 8. Grading.
graded="$WORK/graded"
status=0
bash "$HARNESS" grade-file --out "$graded" "$WORK/fast/runs.jsonl" "$WORK/thinking/runs.jsonl" \
  >"$WORK/grade-file.out" 2>&1 || status=$?
rows="$(wc -l <"$graded/grading.tsv" 2>/dev/null || echo 0)"
columns="$(awk -F'\t' '{ print NF }' "$graded/grading.tsv" 2>/dev/null | sort -u | tr '\n' ' ' || true)"
judge "$([ "$status" = 0 ] && [ "$rows" = 12 ] && [ "$columns" = "3 " ] && echo 0 || echo 1)" \
  "grade-file writes 2 answers and 10 controls, each an id, the words and the answer alone" \
  "exit $status, $rows rows, columns $columns: $(cat "$WORK/grade-file.out")"
# The grades a reader that tells the answers apart writes: each control as it must grade, and
# each answer `answers`.
awk -F'\t' '{ print $1 "\t" ($3 == "" ? "answers" : $3) }' "$graded/grading-key.tsv" \
  >"$graded/grades.tsv" 2>/dev/null || true
status=0
bash "$HARNESS" score "$WORK/fast/runs.jsonl" "$WORK/thinking/runs.jsonl" "$graded/grades.tsv" \
  >"$WORK/score.out" 2>&1 || status=$?
judge "$([ "$status" = 0 ] && grep -q 'useful 2 of 2' "$WORK/score.out" && echo 0 || echo 1)" \
  "score with every control graded as it must be prints the useful rate" "exit $status: $(cat "$WORK/score.out")"
wrong="$(awk -F'\t' '$3 == "nothing" { print $1; exit }' "$graded/grading-key.tsv" 2>/dev/null || true)"
awk -F'\t' -v id="$wrong" 'BEGIN { OFS = "\t" } $1 == id { $2 = "answers" } { print }' \
  "$graded/grades.tsv" >"$graded/wrong.tsv" 2>/dev/null || true
status=0
bash "$HARNESS" score --key "$graded/grading-key.tsv" "$WORK/fast/runs.jsonl" "$WORK/thinking/runs.jsonl" \
  "$graded/wrong.tsv" >"$WORK/wrong.out" 2>&1 || status=$?
judge "$([ "$status" = 2 ] && grep -q '^UNKNOWN' "$WORK/wrong.out" && echo 0 || echo 1)" \
  "a control graded answers where it must grade nothing makes score print UNKNOWN and exit 2" \
  "exit $status: $(cat "$WORK/wrong.out")"

TOTAL=$((PASSED + FAILED))
if [ "$FAILED" = 0 ]; then
  echo "card-questions.test.sh: passed"
  exit 0
fi
echo "card-questions.test.sh: failed ($FAILED of $TOTAL)"
exit 1
