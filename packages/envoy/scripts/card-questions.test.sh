#!/usr/bin/env bash
# packages/envoy/scripts/card-questions.test.sh
#
# Tests card-questions.sh, the harness that measures the command bar's card on a fixed set of
# questions, with no Dispatch server, no database and no model: `ask` runs over a stand-in server
# (a small python3 server that answers POST /api/v2/going-requests and its stream as Dispatch does,
# and writes the run's record and steps line, as captured from a real server's log, to the file
# --server-log names); `read` runs over a stand-in for `dispatch api` (CARD_QUESTIONS_API); `load`'s
# plan is read as written; and `load` runs over stand-ins for the binary and for psql. Each control
# has a run beside it that must pass, so a harness that refuses everything fails here too:
#
#   1. a first text at 6 s fails --bar 5000 with exit 1 and the bar's FAIL line; a first text at 1 s
#      passes it, and its line keeps the seed's hits, the frozen read the server logged it served
#      and the item that holds the answer, read from slog's text lines and from
#      logging.NewCloudHandler's JSON lines alike;
#   2. a first text at 1 s read with --delay-first-text 6000 fails --bar 5000 the same way (the
#      delayed-delivery control); a first text over the bar says whether the held seed or the
#      answer's part puts it over;
#   3. a questions file with no question prints UNKNOWN and exits 2;
#   4. with --need-thinking, a run record with no thinking tokens prints UNKNOWN and exits 2, and one
#      with them passes;
#   5. a run whose record, steps line or seeding search step never reaches the log, or an answered
#      run whose record says 0 input and 0 output tokens, prints UNKNOWN and exits 2; so does a
#      server binary that exits at once, and the server's environment holds the test hooks and none
#      of the caller's own variables;
#   6. a frozen search whose read of the question is degraded, that holds no answer to it, or that
#      names it twice, prints UNKNOWN and exits 2;
#   7. read keeps each question's reads and the items they name; a read degraded once is read again
#      and kept; one degraded on every try, a meaning control whose hit keyword search finds too, or
#      a hit whose item answers 404, prints UNKNOWN and exits 2;
#   8. load's plan writes the issue with its claim and its children, each block's text cut by its
#      byte range under production's id after a non-ASCII heading, and a body holding a quote as it
#      was, and gives the document's version to load-card-corpus as a version, at production's
#      number and read time, with no statement of its own that writes artifact_versions; load gives
#      that plan to the binary's load-card-corpus, with DATABASE_URL and PATH and none of the
#      caller's other variables, where the database has the version accessor, and to psql as SQL
#      with each version a whole row where it has none; a binary with no load-card-corpus beside the
#      accessor, a load that fails, even with that refusal's words inside a line of its log, or a
#      read of the accessor that answers neither true nor false, prints UNKNOWN and exits 2;
#   9. score passes with every control graded as it must be, and prints UNKNOWN with exit 2 when a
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
FIXTURES="$SCRIPT_DIR/fixtures/card-questions"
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
"""A stand-in for Dispatch's card routes: POST /api/v2/going-requests and the run's stream. Each
stream sends its first text --first-text-ms after it opens, then an item and the end frame, and then
appends the run's frozen seed, steps line and record to --log: the lines a real server logged for
one run (--captured), with this run's id and times written in, in the form they were captured."""

import argparse
import http.server
import json
import os
import re
import time
import uuid

parser = argparse.ArgumentParser()
parser.add_argument("--port-file", required=True)
parser.add_argument("--log", required=True)
parser.add_argument("--captured", required=True)
parser.add_argument("--first-text-ms", type=int, default=1000)
parser.add_argument("--thinking", action="store_true")
parser.add_argument("--no-record", action="store_true")
parser.add_argument("--seed-ms", type=int)
parser.add_argument("--no-steps", action="store_true")
parser.add_argument("--no-search-step", action="store_true")
parser.add_argument("--zero-tokens", action="store_true")
args = parser.parse_args()
with open(args.captured, encoding="utf-8") as captured:
    lines = captured.read().splitlines()
STEPS = next(line for line in lines if "going: the short answer's steps" in line)
RECORD = next(line for line in lines if "dispatch: model aid run" in line)
# The text capture holds no frozen seed's line, so the stand-in writes one in that form.
SEED = next((line for line in lines if "dispatch going: the frozen seed" in line),
            'time=2026-12-20T00:00:00Z level=INFO msg="dispatch going: the frozen seed" run=0 read=1 took_ms=1201')


def changed(line, changes, drop=()):
    """line in the form it was captured, with each field of changes set and each name of drop taken
    away."""
    if line.startswith("{"):
        fields = {name: value for name, value in json.loads(line).items() if name not in drop}
        fields.update(changes)
        return json.dumps(fields, separators=(",", ":"))
    for name in drop:
        line = re.sub(r" %s=\S+" % name, "", line)
    for name, value in changes.items():
        if re.search(r"\b%s=" % name, line):
            line = re.sub(r"\b%s=\S+" % name, "%s=%s" % (name, value), line)
        else:
            line += " %s=%s" % (name, value)
    return line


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
        if self.path == "/healthz":
            return self.json(200, {"ok": True})
        if self.path.startswith("/api/v2/going-requests/") and self.path.endswith("/stream"):
            run = self.path.split("/")[4]
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.end_headers()
            time.sleep(args.first_text_ms / 1000)
            # The answer as the stream carries one: markdown-escaped, its link a separate item frame.
            self.frame("text", {"text": "DEMO\\-1 is in progress\\, "})
            self.frame("text", {"text": "worked by Ada\\."})
            self.frame("item", {"kind": "issue", "id": "DEMO-1", "title": "Demo", "href": "/issues/DEMO-1"})
            self.frame("end", {"words": 8, "items": 1})
            with open(args.log, "a", encoding="utf-8") as log:
                log.write(changed(SEED, {"run": run}) + "\n")
                if not args.no_steps:
                    steps = STEPS if args.seed_ms is None else re.sub(r"search 0-\d+", "search 0-%d" % args.seed_ms, STEPS)
                    if args.no_search_step:
                        steps = re.sub(r"search 0-\d+; ", "", steps)
                    log.write(steps + "\n")
                if not args.no_record:
                    record = {"run": run, "first_text_ms": args.first_text_ms}
                    if args.zero_tokens:
                        record.update(input_tokens=0, output_tokens=0)
                    if args.thinking and "thinking_tokens" not in RECORD:
                        record["thinking_tokens"] = 40
                    log.write(changed(RECORD, record, () if args.thinking else ("thinking_tokens",)) + "\n")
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
  python3 "$WORK/stand-in.py" --port-file "$WORK/port" --log "$LOG" --captured "$FIXTURES/server-log.txt" "$@" &
  SERVER_PID=$!
  for _ in $(seq 1 100); do
    [ -s "$WORK/port" ] && break
    sleep 0.1
  done
  BASE="http://127.0.0.1:$(cat "$WORK/port")"
}

QUESTION="What is the status of DEMO-1?"
printf 'kind\tproject\twords\twhere\nstatus\tDEMO\t%s\tdispatch://DEMO-1\n' "$QUESTION" >"$WORK/one.tsv"
printf 'kind\tproject\twords\twhere\n' >"$WORK/none.tsv"
# frozen <degraded> <words>: a frozen search file of one question and three reads, the second of
# them degraded where <degraded> names why.
frozen() {
  python3 - "$1" "$2" <<'PY'
import json, sys
degraded, words = sys.argv[1], sys.argv[2]
reads = []
for number in (1, 2, 3):
    answer = {"results": [{"kind": "issue", "id": "DEMO-%d" % number, "href": "/issues/DEMO-%d" % number}],
              "total": 1, "limit": 20, "offset": 0, "took_ms": 1200 + number}
    if number == 2 and degraded:
        answer["degraded"] = degraded
    reads.append({"read_at": "2026-12-20T01:26:0%dZ" % number, "answer": answer})
print(json.dumps({"kind": "status", "project": "DEMO", "words": words, "where": "dispatch://DEMO-1", "reads": reads}))
PY
}
frozen "" "$QUESTION" >"$WORK/frozen.jsonl"
frozen "meaning_timeout" "$QUESTION" >"$WORK/frozen-degraded.jsonl"
frozen "" "Another question" >"$WORK/frozen-other.jsonl"

# ask <questions> <out dir> <flags...>: runs the harness against the stand-in, one try, seeded by
# $FROZEN, and leaves its output in <out dir>/stdout; prints the exit status.
FROZEN="$WORK/frozen.jsonl"
ask() {
  local questions="$1" out="$2" status=0
  shift 2
  mkdir -p "$out"
  bash "$HARNESS" ask --questions "$questions" --frozen-hits "$FROZEN" --tries 1 --server "$BASE" --server-log "$LOG" \
    --out "$out" "$@" >"$out/stdout" 2>&1 || status=$?
  echo "$status"
}

# 1. The time bar.
start_stand_in --first-text-ms 6000
status="$(ask "$WORK/one.tsv" "$WORK/slow" --bar 5000)"
judge "$([ "$status" = 1 ] && grep -q '^FAIL: first text p90' "$WORK/slow/stdout" && echo 0 || echo 1)" "a first text at 6 s fails --bar 5000 with exit 1" \
  "exit $status: $(tail -n 3 "$WORK/slow/stdout")"
start_stand_in --first-text-ms 1000
status="$(ask "$WORK/one.tsv" "$WORK/fast" --bar 5000)"
judge "$([ "$status" = 0 ] && echo 0 || echo 1)" "a first text at 1 s passes --bar 5000" \
  "exit $status: $(tail -n 3 "$WORK/fast/stdout")"
line="$(head -n 1 "$WORK/fast/runs.jsonl" 2>/dev/null || true)"
seen="$(jq -r '[.kind, .try, .outcome, (.first_text_ms >= 1000 and .first_text_ms < 5000), (.input_tokens > 0),
  (.output_tokens > 0), .model_calls, .searches, (.text | length > 0), (.cited | length), .seed_read, .seed_took_ms,
  (.seed_hits | map(.id) | join(",")), .where, .held_seed_ms] | @tsv' <<<"$line" 2>/dev/null || true)"
judge "$([ "$seen" = "$(printf 'status\t1\tanswered\ttrue\ttrue\ttrue\t1\t1\ttrue\t1\t1\t1201\tDEMO-1\tdispatch://DEMO-1\t1333')" ] && echo 0 || echo 1)" \
  "the run's line keeps its client time, tokens, calls, searches, answer, seed hits, seed read and the answer's holder" \
  "line: $line"

# 1b. The same run, its frozen seed, steps line and record as a server that installs
# logging.NewCloudHandler writes them: one JSON object each, captured from a real server's log
# (fixtures/card-questions/server-log-json.txt).
start_stand_in --first-text-ms 1000 --captured "$FIXTURES/server-log-json.txt"
status="$(ask "$WORK/one.tsv" "$WORK/fast-json" --bar 5000)"
line="$(head -n 1 "$WORK/fast-json/runs.jsonl" 2>/dev/null || true)"
seen="$(jq -r '[.kind, .try, .outcome, (.first_text_ms >= 1000 and .first_text_ms < 5000), (.input_tokens > 0),
  (.output_tokens > 0), .model_calls, .searches, (.text | length > 0), (.cited | length), .seed_read, .seed_took_ms,
  (.seed_hits | map(.id) | join(",")), .where, .held_seed_ms] | @tsv' <<<"$line" 2>/dev/null || true)"
judge "$([ "$status" = 0 ] && [ "$seen" = "$(printf 'status\t1\tanswered\ttrue\ttrue\ttrue\t2\t1\ttrue\t1\t1\t1201\tDEMO-1\tdispatch://DEMO-1\t1211')" ] && echo 0 || echo 1)" \
  "the run's line read from the JSON lines keeps the same fields" "exit $status, line: $line"
start_stand_in --first-text-ms 1000

# 2. The delayed-delivery control.
status="$(ask "$WORK/one.tsv" "$WORK/delayed" --bar 5000 --delay-first-text 6000)"
judge "$([ "$status" = 1 ] && grep -q '^FAIL: first text p90' "$WORK/delayed/stdout" && echo 0 || echo 1)" "a first text at 1 s read 6 s late fails --bar 5000" \
  "exit $status: $(tail -n 3 "$WORK/delayed/stdout")"

# 2b. A first text over the bar, split into the held seed (the seeding search step) and the
# answer's part, whose share is 3,000 ms: with a seed of 3.5 s the answer's 2.5 s fits its share,
# so the seed puts it over; with a seed of 0.5 s the answer's 5.5 s is over its share.
for case in "3500 the held seed puts it over" "500 the answer's part is over its share"; do
  seed="${case%% *}"
  verdict="${case#* }"
  start_stand_in --first-text-ms 6000 --seed-ms "$seed"
  status="$(ask "$WORK/one.tsv" "$WORK/split-$seed" --bar 5000)"
  judge "$([ "$status" = 1 ] && grep -qF "$verdict" "$WORK/split-$seed/stdout" && echo 0 || echo 1)" \
    "a first text at 6 s with a held seed of $seed ms misses the bar and says: $verdict" \
    "exit $status: $(tail -n 4 "$WORK/split-$seed/stdout")"
done
start_stand_in --first-text-ms 1000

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

# 5b. No steps line: a run whose held seed the log does not say prints UNKNOWN and exits 2.
start_stand_in --first-text-ms 200 --no-steps
status="$(ask "$WORK/one.tsv" "$WORK/nosteps")"
judge "$([ "$status" = 2 ] && grep -q '^UNKNOWN' "$WORK/nosteps/stdout" && echo 0 || echo 1)" \
  "a run whose steps line never reaches the log prints UNKNOWN and exits 2" \
  "exit $status: $(tail -n 3 "$WORK/nosteps/stdout")"

# 5d. A steps line whose first step is not the seeding search says no held seed: UNKNOWN, exit 2.
start_stand_in --first-text-ms 200 --no-search-step
status="$(ask "$WORK/one.tsv" "$WORK/nosearch")"
judge "$([ "$status" = 2 ] && grep -q '^UNKNOWN' "$WORK/nosearch/stdout" && echo 0 || echo 1)" \
  "a steps line with no seeding search step prints UNKNOWN and exits 2" \
  "exit $status: $(tail -n 3 "$WORK/nosearch/stdout")"

# 5e. An answered run whose record says 0 input and 0 output tokens reported none: UNKNOWN, exit 2.
start_stand_in --first-text-ms 200 --zero-tokens
status="$(ask "$WORK/one.tsv" "$WORK/zero")"
judge "$([ "$status" = 2 ] && grep -q '^UNKNOWN' "$WORK/zero/stdout" && echo 0 || echo 1)" \
  "an answered run with 0 input and 0 output tokens prints UNKNOWN and exits 2" \
  "exit $status: $(tail -n 3 "$WORK/zero/stdout")"

# 5c. A server that does not start is a harness that could not measure, never a bar missed.
mkdir -p "$WORK/nobinary"
status=0
DATABASE_URL=postgres://card-questions.invalid/none bash "$HARNESS" ask --questions "$WORK/one.tsv" \
  --frozen-hits "$FROZEN" --tries 1 --binary /bin/false --bar 5000 --out "$WORK/nobinary" \
  >"$WORK/nobinary/stdout" 2>&1 || status=$?
judge "$([ "$status" = 2 ] && grep -q '^UNKNOWN' "$WORK/nobinary/stdout" && echo 0 || echo 1)" \
  "ask with a server binary that exits at once prints UNKNOWN and exits 2" \
  "exit $status: $(tail -n 3 "$WORK/nobinary/stdout")"

# 5e2. A flag given last with no value is a usage error, never a bar missed.
status=0
bash "$HARNESS" ask --questions "$WORK/one.tsv" --frozen-hits "$FROZEN" --out >"$WORK/novalue.out" 2>&1 || status=$?
judge "$([ "$status" = 2 ] && echo 0 || echo 1)" "ask with --out last and no value exits 2" \
  "exit $status: $(tail -n 2 "$WORK/novalue.out")"

# 5f. The server's environment is the harness's settings alone: a caller's own variable never
# reaches it, and the test hooks do. The binary writes its environment and exits.
mkdir -p "$WORK/environment"
printf '#!/usr/bin/env bash\nenv >"%s"\n' "$WORK/environment/env" >"$WORK/environment/binary"
chmod +x "$WORK/environment/binary"
status=0
CARD_PROBE=1 DATABASE_URL=postgres://card-questions.invalid/none bash "$HARNESS" ask --questions "$WORK/one.tsv" \
  --frozen-hits "$FROZEN" --tries 1 --binary "$WORK/environment/binary" --out "$WORK/environment" \
  >"$WORK/environment/stdout" 2>&1 || status=$?
judge "$([ "$status" = 2 ] && [ -s "$WORK/environment/env" ] && ! grep -q '^CARD_PROBE=' "$WORK/environment/env" &&
  grep -q '^DISPATCH_TEST_HOOKS=1$' "$WORK/environment/env" && echo 0 || echo 1)" \
  "the server is given the test hooks and none of the caller's own variables" \
  "exit $status, env: $(tr '\n' ' ' <"$WORK/environment/env" 2>/dev/null | cut -c1-300)"

# 6. A question the frozen search cannot seed.
start_stand_in --first-text-ms 200
cat "$WORK/frozen.jsonl" "$WORK/frozen.jsonl" >"$WORK/frozen-twice.jsonl"
for case in degraded other twice; do
  FROZEN="$WORK/frozen-$case.jsonl"
  status="$(ask "$WORK/one.tsv" "$WORK/frozen-$case")"
  judge "$([ "$status" = 2 ] && grep -q '^UNKNOWN' "$WORK/frozen-$case/stdout" && echo 0 || echo 1)" \
    "a frozen search whose answer to the question is $case prints UNKNOWN and exits 2" \
    "exit $status: $(tail -n 3 "$WORK/frozen-$case/stdout")"
done
FROZEN="$WORK/frozen.jsonl"

# 7. read, over a stand-in for `dispatch api` that answers from canned reads.
cat >"$WORK/api.py" <<'PY'
"""A stand-in for `dispatch api --path <path>`: prints the canned answer to the path, or exits 1.
The first $STUB_DEGRADED full searches of the question answer degraded, $STUB_MEANING=everywhere
puts the meaning control's hit in its keyword-only search too, and $STUB_MISSING=1 adds a hit whose
item answers 404. A block's from and to are a byte range of the markdown's UTF-8, as Dispatch's are."""

import json, os, sys, urllib.parse

path = sys.argv[-1]
url = urllib.parse.urlparse(path)
query = dict(urllib.parse.parse_qsl(url.query))
state = os.environ["STUB_STATE"]
if url.path == "/api/v1/search/results":
    keywords_only = query.get("keywords_only") == "true"
    if query["q"] == "the hand-over of the pager":
        hits = [{"kind": "issue", "id": "DEMO-9", "href": "/issues/DEMO-9"}]
        if not keywords_only or os.environ.get("STUB_MEANING") == "everywhere":
            hits.append({"kind": "issue", "id": "DEMO-7", "href": "/issues/DEMO-7?q=x"})
        print(json.dumps({"results": hits, "took_ms": 900}))
        sys.exit(0)
    count = int(open(state).read() or 0) if os.path.exists(state) else 0
    open(state, "w").write(str(count + 1))
    answer = {"results": [{"kind": "issue", "id": "DEMO-1", "href": "/issues/DEMO-1"},
                          {"kind": "comment", "id": "c1", "href": "/issues/DEMO-1#comment-c1"}],
              "total": 2, "limit": 20, "offset": 0, "took_ms": 1500 + count}
    if os.environ.get("STUB_MISSING"):
        answer["results"].append({"kind": "message", "id": "m-gone", "href": "/issues/DEMO-1#message-m-gone"})
    if count < int(os.environ.get("STUB_DEGRADED", "0")):
        answer["degraded"] = "meaning_timeout"
    print(json.dumps(answer))
    sys.exit(0)
canned = {
    "/api/v1/issues/DEMO-1": {"key": "DEMO-1", "project": "DEMO", "title": "The pager handover", "status": "in_progress",
                              "assignee": "ada@example.test", "rank": "0|b", "created_by": {"kind": "user", "id": "ada@example.test"},
                              "claim": {"actor": {"kind": "session", "id": "s-1"}, "at": "2026-12-19T10:00:00Z"},
                              "children": [{"key": "DEMO-2", "title": "Write it down", "status": "done", "blockers": []},
                                           {"key": "DEMO-3", "title": "Hand it over", "status": "triage", "blockers": []}],
                              "primary_artifact_id": "a1", "parent": None},
    "/api/v1/artifacts/a1": {"id": "a1", "issue_key": "DEMO-1", "project": "DEMO", "slug": "spec", "name": "spec.md",
                             "kind": "doc", "primary": True, "ref_key": "DEMO-1/spec"},
    "/api/v1/artifacts/a1/text?blocks=true": {"markdown": "# Spec — v2\n\nThe night watch hands the pager over.", "version": 2,
                                               "blocks": [{"id": "b-head", "type": "heading", "from": 0, "to": 13},
                                                          {"id": "b-body", "type": "paragraph", "from": 15, "to": 52}]},
    "/api/v1/comments/c1": {"comment": {"id": "c1", "issue_key": "DEMO-1", "author": {"kind": "user", "id": "ada@example.test"},
                                        "body": "It's handed over at 06:00.", "created_at": "2026-12-19T11:00:00Z"}},
    "/api/v1/projects": [{"key": "OTHER", "name": "Other"}, {"key": "DEMO", "name": "Demo", "gated_steps": []}],
}
if path not in canned:
    print("404 NOT_FOUND " + path, file=sys.stderr)
    sys.exit(1)
print(json.dumps(canned[path]))
PY
# read_corpus <out dir> <env...>: runs read over the stand-in; prints the exit status.
read_corpus() {
  local out="$1" status=0
  shift
  mkdir -p "$out"
  env CARD_QUESTIONS_API="python3 $WORK/api.py" STUB_STATE="$out/state" "$@" \
    bash "$HARNESS" read --questions "$WORK/one.tsv" --reads 2 --meaning-query "the hand-over of the pager" \
    --meaning-project DEMO --meaning-hit /issues/DEMO-7 --out "$out" >"$out/stdout" 2>&1 || status=$?
  echo "$status"
}
status="$(read_corpus "$WORK/read")"
seen="$(jq -r '[(.reads | length), (.reads | map(.answer.took_ms) | join(","))] | @tsv' "$WORK/read/frozen-search.jsonl" 2>/dev/null || true)"
items="$(jq -r '"\(.kind):\(.id)"' "$WORK/read/items.jsonl" 2>/dev/null | sort | tr '\n' ' ' || true)"
judge "$([ "$status" = 0 ] && [ "$seen" = "$(printf '2\t1500,1501')" ] &&
  [ "$items" = "comment:c1 document:a1 issue:DEMO-1 project:DEMO " ] && echo 0 || echo 1)" \
  "read keeps each question's reads with their took_ms, and every item the hits name" \
  "exit $status, reads $seen, items $items: $(tail -n 3 "$WORK/read/stdout")"
status="$(read_corpus "$WORK/read-retried" STUB_DEGRADED=1)"
seen="$(jq -r '.reads | map(.answer.took_ms) | join(",")' "$WORK/read-retried/frozen-search.jsonl" 2>/dev/null || true)"
judge "$([ "$status" = 0 ] && [ "$seen" = "1501,1502" ] && echo 0 || echo 1)" \
  "a read degraded once is read again, and the whole read is kept" "exit $status, took $seen: $(tail -n 3 "$WORK/read-retried/stdout")"
status="$(read_corpus "$WORK/read-degraded" STUB_DEGRADED=99)"
judge "$([ "$status" = 2 ] && grep -q '^UNKNOWN' "$WORK/read-degraded/stdout" && echo 0 || echo 1)" \
  "a read degraded on every try prints UNKNOWN and exits 2" "exit $status: $(tail -n 3 "$WORK/read-degraded/stdout")"
status="$(read_corpus "$WORK/read-meaning" STUB_MEANING=everywhere)"
judge "$([ "$status" = 2 ] && grep -q 'meaning control failed' "$WORK/read-meaning/stdout" && echo 0 || echo 1)" \
  "a meaning control whose hit keyword search finds too prints UNKNOWN and exits 2" \
  "exit $status: $(tail -n 3 "$WORK/read-meaning/stdout")"
status="$(read_corpus "$WORK/read-missing" STUB_MISSING=1)"
judge "$([ "$status" = 2 ] && grep -q '^UNKNOWN.*could not be read' "$WORK/read-missing/stdout" && echo 0 || echo 1)" \
  "a hit whose item answers 404 makes read print UNKNOWN and exit 2" \
  "exit $status: $(tail -n 3 "$WORK/read-missing/stdout")"

# 8. load's plan, as written for the corpus read above: its statements, and its one version.
status=0
python3 "$SCRIPT_DIR/card_questions.py" load-plan --corpus "$WORK/read" >"$WORK/load-plan.jsonl" 2>"$WORK/load-plan.err" || status=$?
jq -r 'select(.sql) | .sql' "$WORK/load-plan.jsonl" >"$WORK/corpus.sql" 2>>"$WORK/load-plan.err" || status=1
checks=0
grep -q "insert into issues .*'DEMO-1', 'DEMO', 1, 'The pager handover', 'in_progress'.*'{\"kind\": \"session\", \"id\": \"s-1\"}'::jsonb, '2026-12-19T10:00:00Z'" "$WORK/corpus.sql" || checks=1
grep -q "update issues set parent_key = 'DEMO-1' where key = 'DEMO-3';" "$WORK/corpus.sql" || checks=1
grep -q "insert into document_block_texts .*'a1', 'b-head', 2, '# Spec — v2')" "$WORK/corpus.sql" || checks=1
grep -q "insert into document_block_texts .*'a1', 'b-body', 2, 'The night watch hands the pager over.')" "$WORK/corpus.sql" || checks=1
grep -q "'It''s handed over at 06:00.'" "$WORK/corpus.sql" || checks=1
! grep -qi 'into artifact_versions' "$WORK/corpus.sql" || checks=1
version="$(jq -c 'select(.version) | .version' "$WORK/load-plan.jsonl" 2>/dev/null || true)"
read_at="$(jq -r 'select(.kind == "document" and .id == "a1") | .read_at' "$WORK/read/items.jsonl" 2>/dev/null || true)"
[ -n "$read_at" ] && [ "$version" = "$(jq -cn --arg at "$read_at" \
  '{artifact_id: "a1", number: 2, markdown: "# Spec — v2\n\nThe night watch hands the pager over.", created_at: $at}')" ] || checks=1
judge "$([ "$status" = 0 ] && [ "$checks" = 0 ] && echo 0 || echo 1)" \
  "load's plan writes the issue's claim and children, each block's text cut by its byte range under production's id, a quoted body as it was, and the document's version as a version at production's number and read time" \
  "exit $status, checks $checks, version $version: $(cat "$WORK/load-plan.err")"

# 8b. verify, over a stand-in server answering the corpus's reads as a loaded server does, and the
# stored blocks as the database holds them: production's block texts pass; a block whose stored
# text differs prints UNKNOWN and exits 2.
cat >"$WORK/loaded.py" <<'PY'
"""A stand-in for a server that loaded the corpus at sys.argv[2]: it answers each issue, document
version and comment read with production's own read."""
import http.server, json, os, sys

items = [json.loads(line) for line in open(os.path.join(sys.argv[2], "items.jsonl"))]
answers = {}
for item in items:
    if item["kind"] == "issue":
        answers["/api/v1/issues/" + item["id"]] = item["read"]
    elif item["kind"] == "document":
        answers["/api/v1/artifacts/%s/versions/%d" % (item["id"], item["text"]["version"])] = item["text"]
    elif item["kind"] in ("comment", "message"):
        answers["/api/v1/%ss/%s" % (item["kind"], item["id"])] = item["read"]


class Server(http.server.BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_GET(self):
        body = json.dumps(answers.get(self.path, {"error": {"code": "NOT_FOUND"}})).encode()
        self.send_response(200 if self.path in answers else 404)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Server)
open(sys.argv[1] + ".tmp", "w").write("%d\n" % server.server_address[1])
os.rename(sys.argv[1] + ".tmp", sys.argv[1])
server.serve_forever()
PY
if [ -n "$SERVER_PID" ]; then
  kill "$SERVER_PID" 2>/dev/null || true
  wait "$SERVER_PID" 2>/dev/null || true
fi
rm -f "$WORK/loaded-port"
python3 "$WORK/loaded.py" "$WORK/loaded-port" "$WORK/read" &
SERVER_PID=$!
for _ in $(seq 1 100); do
  [ -s "$WORK/loaded-port" ] && break
  sleep 0.1
done
printf '[{"a": "a1", "b": "b-head", "t": "# Spec — v2"}, {"a": "a1", "b": "b-body", "t": "The night watch hands the pager over."}]' \
  >"$WORK/blocks.json"
sed 's/hands the pager/passes the pager/' "$WORK/blocks.json" >"$WORK/blocks-wrong.json"
for case in blocks blocks-wrong; do
  status=0
  python3 "$SCRIPT_DIR/card_questions.py" verify --corpus "$WORK/read" --base "http://127.0.0.1:$(cat "$WORK/loaded-port")" \
    --blocks "$WORK/$case.json" >"$WORK/verify-$case.out" 2>&1 || status=$?
  want=0
  [ "$case" = blocks ] || want=2
  judge "$([ "$status" = "$want" ] && { [ "$want" = 0 ] || grep -q '^UNKNOWN' "$WORK/verify-$case.out"; } && echo 0 || echo 1)" \
    "verify with $case: exit $want, each stored block held to production's text" \
    "exit $status: $(tail -n 3 "$WORK/verify-$case.out")"
done

# 8c. load over a stand-in for envoy-dispatch (--binary) and one for psql. The binary serves the
# corpus's reads on the socket the harness holds for it, as a loaded server answers them; its
# load-card-corpus is given DATABASE_URL and PATH alone, so it takes its case from the URL's
# database name, keeps the plan and its environment, and answers as that case's binary does. psql
# answers whether the database has the version accessor as FAKE_ACCESSOR says, keeps the SQL file
# it is given and answers the stored blocks.
cat >"$WORK/serving.py" <<'PY'
"""The stand-in binary's server: /healthz and each read of the corpus at sys.argv[1] as a loaded
server answers it, on the socket held-port.py holds for it (DISPATCH_LISTEN_FD)."""
import http.server, json, os, socket, sys

items = [json.loads(line) for line in open(os.path.join(sys.argv[1], "items.jsonl"))]
answers = {"/healthz": {"status": "ok"}}
for item in items:
    if item["kind"] == "issue":
        answers["/api/v1/issues/" + item["id"]] = item["read"]
    elif item["kind"] == "document":
        answers["/api/v1/artifacts/%s/versions/%d" % (item["id"], item["text"]["version"])] = item["text"]
    elif item["kind"] in ("comment", "message"):
        answers["/api/v1/%ss/%s" % (item["kind"], item["id"])] = item["read"]


class Server(http.server.BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_GET(self):
        body = json.dumps(answers.get(self.path, {"error": {"code": "NOT_FOUND"}})).encode()
        self.send_response(200 if self.path in answers else 404)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Server, bind_and_activate=False)
server.socket.close()
server.socket = socket.socket(fileno=int(os.environ["DISPATCH_LISTEN_FD"]))
server.serve_forever()
PY
cat >"$WORK/fake-envoy-dispatch" <<'SH'
#!/usr/bin/env bash
if [ "${1:-}" = load-card-corpus ]; then
  case="${DATABASE_URL##*/}"
  env >"@WORK@/load-$case/out/load-env"
  case "$case" in
    nocommand)
      echo 'envoy-dispatch: unknown subcommand "load-card-corpus"; the subcommands are census, and envoy-dispatch with no argument serves' >&2
      exit 2
      ;;
    quoted)
      echo 'load-card-corpus: step 1, a statement: ERROR: syntax error at or near "envoy-dispatch: unknown subcommand "load-card-corpus"; the subcommands are"; nothing of the plan is written' >&2
      exit 1
      ;;
  esac
  cp "$2" "@WORK@/load-$case/out/loaded-plan.jsonl"
  exit 0
fi
exec python3 @WORK@/serving.py @WORK@/read
SH
sed -i "s#@WORK@#$WORK#g" "$WORK/fake-envoy-dispatch"
mkdir -p "$WORK/fakebin"
cat >"$WORK/fakebin/psql" <<'SH'
#!/usr/bin/env bash
sql="" file=""
while [ $# -gt 0 ]; do
  case "$1" in
    -c) sql="$2"; shift 2 ;;
    -f) file="$2"; shift 2 ;;
    *) shift ;;
  esac
done
if [ -n "$file" ]; then
  cp "$file" "$FAKE_OUT/psql-file.sql"
  exit 0
fi
case "$sql" in
  *to_regprocedure*) printf '%s\n' "$FAKE_ACCESSOR" ;;
  *document_block_texts*) cat "$FAKE_BLOCKS" ;;
  *) echo "the stand-in psql was asked: $sql" >&2; exit 1 ;;
esac
SH
chmod +x "$WORK/fake-envoy-dispatch" "$WORK/fakebin/psql"
# load_case <name> <accessor answer> [setting...]: loads a copy of the corpus read above, on a
# database named for the case; prints the exit status.
load_case() {
  local name="$1" accessor="$2" status=0
  shift 2
  mkdir -p "$WORK/load-$name/out"
  cp -r "$WORK/read" "$WORK/load-$name/corpus"
  env PATH="$WORK/fakebin:$PATH" DATABASE_URL="postgres://card-questions.invalid/$name" FAKE_ACCESSOR="$accessor" \
    FAKE_OUT="$WORK/load-$name/out" FAKE_BLOCKS="$WORK/blocks.json" "$@" \
    bash "$HARNESS" load --corpus "$WORK/load-$name/corpus" --binary "$WORK/fake-envoy-dispatch" \
    >"$WORK/load-$name/stdout" 2>&1 || status=$?
  echo "$status"
}
python3 "$SCRIPT_DIR/card_questions.py" load-plan --corpus "$WORK/read" >"$WORK/plan-expected.jsonl"
status="$(load_case accessor true CARD_PROBE=1)"
judge "$([ "$status" = 0 ] && cmp -s "$WORK/load-accessor/out/loaded-plan.jsonl" "$WORK/plan-expected.jsonl" &&
  [ ! -e "$WORK/load-accessor/out/psql-file.sql" ] && echo 0 || echo 1)" \
  "load on a database with the version accessor gives the plan to load-card-corpus, and no SQL to psql" \
  "exit $status: $(tail -n 3 "$WORK/load-accessor/stdout")"
judge "$(grep -qx 'DATABASE_URL=postgres://card-questions.invalid/accessor' "$WORK/load-accessor/out/load-env" &&
  ! grep -q '^CARD_PROBE=' "$WORK/load-accessor/out/load-env" && echo 0 || echo 1)" \
  "load-card-corpus is given DATABASE_URL and none of the caller's own variables" \
  "env: $(tr '\n' ' ' <"$WORK/load-accessor/out/load-env" 2>/dev/null | cut -c1-300)"
status="$(load_case none false)"
sql="$WORK/load-none/out/psql-file.sql"
judge "$([ "$status" = 0 ] && [ ! -e "$WORK/load-none/out/loaded-plan.jsonl" ] && [ -s "$sql" ] &&
  grep -qF "insert into artifact_versions (artifact_id, number, markdown, created_at) values ('a1', 2, '# Spec — v2" "$sql" &&
  [ "$(head -n 1 "$sql")" = "begin;" ] && [ "$(tail -n 1 "$sql")" = "commit;" ] && echo 0 || echo 1)" \
  "load on a database with no version accessor gives psql the plan as one transaction, each version a whole row, and runs no load-card-corpus" \
  "exit $status: $(tail -n 3 "$WORK/load-none/stdout")"
status="$(load_case nocommand true)"
judge "$([ "$status" = 2 ] && grep -q '^UNKNOWN: .*no load-card-corpus' "$WORK/load-nocommand/stdout" && echo 0 || echo 1)" \
  "load on a database with the version accessor and a binary with no load-card-corpus prints UNKNOWN and exits 2" \
  "exit $status: $(tail -n 3 "$WORK/load-nocommand/stdout")"
status="$(load_case quoted true)"
judge "$([ "$status" = 2 ] && grep -q '^UNKNOWN: the corpus could not be loaded' "$WORK/load-quoted/stdout" && echo 0 || echo 1)" \
  "a load that fails with the unknown-subcommand words inside a line of its log prints UNKNOWN for a failed load, not for a missing load-card-corpus" \
  "exit $status: $(tail -n 3 "$WORK/load-quoted/stdout")"
status="$(load_case odd maybe)"
judge "$([ "$status" = 2 ] && grep -q '^UNKNOWN: .*neither true nor false' "$WORK/load-odd/stdout" && echo 0 || echo 1)" \
  "load whose read of the version accessor answers neither true nor false prints UNKNOWN and exits 2" \
  "exit $status: $(tail -n 3 "$WORK/load-odd/stdout")"

# 9. Grading.
graded="$WORK/graded"
status=0
bash "$HARNESS" grade-file --out "$graded" "$WORK/fast/runs.jsonl" "$WORK/thinking/runs.jsonl" \
  >"$WORK/grade-file.out" 2>&1 || status=$?
rows="$(wc -l <"$graded/grading.tsv" 2>/dev/null || echo 0)"
columns="$(awk -F'\t' '{ print NF }' "$graded/grading.tsv" 2>/dev/null | sort -u | tr '\n' ' ' || true)"
judge "$([ "$status" = 0 ] && [ "$rows" = 13 ] && [ "$columns" = "3 " ] && echo 0 || echo 1)" \
  "grade-file writes 2 answers and 11 controls, each an id, the words and the answer alone" \
  "exit $status, $rows rows, columns $columns: $(cat "$WORK/grade-file.out")"
judge "$(grep -qF 'DEMO-1 is in progress, worked by Ada.\n\nLinked items: Demo (issue, /issues/DEMO-1)' "$graded/grading.tsv" &&
  echo 0 || echo 1)" \
  "grade-file shows each answer as the bar does: its text rendered, then the items it links" \
  "grading.tsv: $(head -c 600 "$graded/grading.tsv")"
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
# A grader that counts links as an answer grades the reply that only lists two items `points`.
links="$(awk -F'\t' '$2 == "control:8" { print $1 }' "$graded/grading-key.tsv" 2>/dev/null || true)"
awk -F'\t' -v id="$links" 'BEGIN { OFS = "\t" } $1 == id { $2 = "points" } { print }' \
  "$graded/grades.tsv" >"$graded/links.tsv" 2>/dev/null || true
status=0
bash "$HARNESS" score --key "$graded/grading-key.tsv" "$WORK/fast/runs.jsonl" "$WORK/thinking/runs.jsonl" \
  "$graded/links.tsv" >"$WORK/links.out" 2>&1 || status=$?
judge "$([ -n "$links" ] && [ "$status" = 2 ] && grep -q '^UNKNOWN.*control:8' "$WORK/links.out" && echo 0 || echo 1)" \
  "a reply that only lists links, graded points, makes score print UNKNOWN and exit 2" \
  "exit $status: $(cat "$WORK/links.out")"

TOTAL=$((PASSED + FAILED))
if [ "$FAILED" = 0 ]; then
  echo "card-questions.test.sh: passed"
  exit 0
fi
echo "card-questions.test.sh: failed ($FAILED of $TOTAL)"
exit 1
