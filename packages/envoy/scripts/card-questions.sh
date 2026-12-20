#!/usr/bin/env bash
# Asks the command bar's card a fixed set of questions, times and keeps each answer, and grades the
# answers by a fresh reader's grades (packages/envoy/scripts/README.md, "Measuring the card on a
# fixed set of questions"). Three subcommands:
#
#   ask         asks each question --tries times, one run after another, and writes one JSON line
#               per run to runs.jsonl in --out (a `mktemp -d` directory when not given): the
#               question, the try, the build, the outcome, the answer's text and citations, the
#               client's time to the first text that stays and to the end, and what the server's
#               two log lines of the run say (the run record and the steps line): tokens, model
#               calls, searches and, where the build logs them, thinking tokens, the first call's
#               tokens and each seed body's size. It then prints first text p50 and p90 over every
#               run, a failed run counted as the window, and the failed runs.
#   grade-file  writes grading.tsv, the answers shuffled under random ids with ten controls mixed
#               in, and grading-key.tsv, which a grader never sees.
#   score       joins a grader's grades back to the runs and prints the useful rate, overall and
#               by kind.
#
# ask starts envoy-dispatch (built from this checkout, or --binary) against DATABASE_URL with a
# throwaway HOME, a made-up agent token, a trusted identity header and NATS off, as search-smoke.sh
# does. Of the caller's environment it passes only the chat-model settings (those that start
# DISPATCH_ANSWERER, DISPATCH_CHAT_ or DISPATCH_COMMAND_BAR_MODEL_), so one script serves builds
# with either form; the embedder's settings come from --embedder-env alone. --server and
# --server-log point it at a server already running and the file that server logs to instead.
#
# Exit codes: 0 a measurement; 1 a bar missed (--bar); 2 UNKNOWN (no question read, a degraded or
# refused search, a failed meaning control, a run line without its times or tokens, or, with
# --need-thinking, without its thinking tokens; for score, a control graded wrong or an answer
# left ungraded) or a usage error.
set -euo pipefail

usage() {
  cat >&2 <<'EOF'
usage:
  card-questions.sh ask --questions <tsv> --meaning-query <words> --meaning-hit <href>
      [--meaning-project <key> | --frozen-hits <frozen-hits.jsonl>] [--tries <n>] [--binary <envoy-dispatch> | --server <url> --server-log <file>]
      [--embedder-env <file>] [--person <login>] [--build <commit>] [--window-ms <ms>]
      [--bar <ms>] [--delay-first-text <ms>] [--need-thinking] [--out <dir>]
  card-questions.sh grade-file [--out <dir>] <runs.jsonl>...
  card-questions.sh score [--key <grading-key.tsv>] <runs.jsonl>... <grades.tsv>
EOF
  exit 2
}

(($# > 0)) || usage
command="$1"
shift
for needed in curl python3; do
  command -v "$needed" >/dev/null || { printf '%s is required\n' "$needed" >&2; exit 1; }
done

workdir="$(mktemp -d)"
server_pid=""
# shellcheck disable=SC2329 # cleanup runs through the EXIT trap below
cleanup() {
  local status=$?
  if [[ -n "$server_pid" ]]; then
    kill "$server_pid" 2>/dev/null || true
    wait "$server_pid" 2>/dev/null || true
  fi
  rm -rf "$workdir"
  exit "$status"
}
trap cleanup EXIT

cat >"${workdir}/card.py" <<'PY'
"""The measuring half of card-questions.sh: ask, grade-file and score."""

import argparse
import json
import math
import os
import random
import re
import secrets
import statistics
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

RECORD = "dispatch: model aid run"
STEPS = "going: the short answer's steps"
# The two ready-made non-answers the card's rules gave the model before INFRA-1588's S3.
READY_MADE = re.compile(r"holds no answer|needs the full answer", re.IGNORECASE)
GRADES = ("answers", "points", "nothing")

# The ten controls grade-file mixes in. The first seven are the production answers of the
# investigation of the card (dispatch://INFRA-1588/artifact/short-answer-production-investigation-md,
# section 1a): three runs that failed with no answer, three that said Dispatch holds no answer and
# one that sent the person to the full answer. Each must grade `nothing`. The last three state the
# fact asked for with a link, and must grade `answers`.
CONTROLS = [
    ("Which pull request added the per-route JavaScript byte budgets to the Dispatch web build?", "", "nothing"),
    ("What is the status of INFRA-1588?", "", "nothing"),
    ("Who is working on INFRA-1588?", "", "nothing"),
    ("Which pull request added the per-route JavaScript byte budgets to the Dispatch web build?",
     "Dispatch holds no answer to the question.", "nothing"),
    ("How many open issues does INFRA-8370 have as children?", "Dispatch holds no answer to the question.", "nothing"),
    ("What is the command bar's short answer?", "Dispatch holds no answer to the question.", "nothing"),
    ("How many open issues does INFRA-8370 have as children?",
     "The question needs the full answer, which reads it.", "nothing"),
    ("What is the status of the pager handover issue?",
     "The pager handover issue, [DEMO-12](/issues/DEMO-12), is in review.", "answers"),
    ("Who is working on DEMO-31?",
     "Ada Park holds the claim on [DEMO-31](/issues/DEMO-31) and is working on it.", "answers"),
    ("How many open child issues does DEMO-40 have?",
     "[DEMO-40](/issues/DEMO-40) has 4 open child issues.", "answers"),
]


def unknown(reason):
    print("UNKNOWN: " + reason)
    sys.exit(2)


def logfmt(line):
    """The fields of one line of slog's text handler."""
    fields = {}
    for key, value in re.findall(r'(\w+)=("(?:[^"\\]|\\.)*"|\S*)', line):
        if value.startswith('"'):
            try:
                value = json.loads(value)
            except ValueError:
                value = value[1:-1]
        fields[key] = value
    return fields


def number(fields, key):
    value = fields.get(key) if fields else None
    if value is None or value == "":
        return None
    try:
        return int(value)
    except ValueError:
        return None


def percentile(values, share):
    ordered = sorted(values)
    return ordered[max(0, math.ceil(share * len(ordered)) - 1)]


def request(method, url, person, body=None, timeout=60):
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(url, data=data, method=method)
    req.add_header("X-Dispatch-User", person)
    if data is not None:
        req.add_header("Content-Type", "application/json")
    try:
        with urllib.request.urlopen(req, timeout=timeout) as answer:
            return answer.status, json.loads(answer.read() or b"null")
    except urllib.error.HTTPError as refused:
        try:
            return refused.code, json.loads(refused.read() or b"null")
        except ValueError:
            return refused.code, None


def questions_of(path):
    found = []
    with open(path, encoding="utf-8") as rows:
        for row in rows:
            row = row.rstrip("\n")
            if not row.strip():
                continue
            cells = row.split("\t")
            if cells[0] == "kind" or len(cells) < 3:
                continue
            found.append({"kind": cells[0], "project": cells[1], "words": cells[2]})
    return found


def bare(href):
    return (href or "").split("?")[0].split("#")[0]


def search(args, words, project, keywords_only):
    query = {"q": words, "limit": "20", "keywords_only": "true" if keywords_only else "false"}
    if project:
        query["project"] = project
    return request("GET", args.base + "/api/v1/search/results?" + urllib.parse.urlencode(query), args.person)


def search_check(args, questions, out):
    """Each question's search, and the meaning control: problems, empty when the measurement may go on."""
    problems, lines = [], []
    for question in questions:
        status, body = search(args, question["words"], question["project"], False)
        degraded = (body or {}).get("degraded") if isinstance(body, dict) else None
        lines.append("%s\t%s\t%d\t%s" % (question["project"], question["words"], status, degraded or ""))
        if status != 200:
            problems.append("the search of %r answered %d" % (question["words"], status))
        elif degraded:
            problems.append("the search of %r was degraded: %s" % (question["words"], degraded))
    if args.frozen_hits:
        lines.append("meaning control: not applied (frozen production hits)")
        with open(os.path.join(out, "search-check.txt"), "w", encoding="utf-8") as kept:
            kept.write("\n".join(lines) + "\n")
        return problems
    found = {}
    for keywords_only in (False, True):
        status, body = search(args, args.meaning_query, args.meaning_project, keywords_only)
        hrefs = [bare(row.get("href")) for row in (body or {}).get("results", [])] if status == 200 else []
        found[keywords_only] = bare(args.meaning_hit) in hrefs
        lines.append("meaning control keywords_only=%s\t%d\tfound=%s" % (keywords_only, status, found[keywords_only]))
    if not found[False]:
        problems.append("the meaning control's hit %s is not in its full search" % args.meaning_hit)
    if found[True]:
        problems.append("the meaning control's hit %s is in its keyword-only search too, so it proves no meaning search"
                        % args.meaning_hit)
    with open(os.path.join(out, "search-check.txt"), "w", encoding="utf-8") as kept:
        kept.write("\n".join(lines) + "\n")
    return problems


def read_stream(args, run, started):
    """The run's frames, read as a page reads them; times are ms from just before the POST."""
    if args.delay_first_text:
        time.sleep(args.delay_first_text / 1000)
    req = urllib.request.Request(args.base + "/api/v2/going-requests/%s/stream" % run)
    req.add_header("X-Dispatch-User", args.person)
    req.add_header("Accept", "text/event-stream")
    seen = {"first_text_ms": None, "end_ms": None, "texts": [], "cited": [], "terminal": None, "code": None}
    event, data = "", []
    with urllib.request.urlopen(req, timeout=args.window_ms / 1000 + 60) as stream:
        for raw in stream:
            line = raw.decode("utf-8").rstrip("\r\n")
            if line.startswith("event:"):
                event = line[len("event:"):].strip()
                continue
            if line.startswith("data:"):
                data.append(line[len("data:"):].strip())
                continue
            if line or not event:
                continue
            elapsed = int((time.monotonic() - started) * 1000)
            payload = json.loads("\n".join(data) or "{}")
            if event == "replace":
                seen["first_text_ms"], seen["texts"], seen["cited"] = None, [], []
            elif event == "text":
                if seen["first_text_ms"] is None:
                    seen["first_text_ms"] = elapsed
                seen["texts"].append(payload.get("text", ""))
            elif event == "item":
                seen["cited"].append({key: payload.get(key) for key in ("kind", "id", "href")})
            elif event in ("end", "error"):
                seen["terminal"], seen["end_ms"] = event, elapsed
                seen["code"] = payload.get("code")
                break
            event, data = "", []
    return seen


def log_lines(path, offset, run, wait_seconds=10):
    """The run's record and the steps line logged before it, read from offset on."""
    deadline = time.monotonic() + wait_seconds
    while True:
        record, steps = None, None
        if os.path.exists(path):
            with open(path, encoding="utf-8", errors="replace") as log:
                log.seek(offset)
                for line in log:
                    if STEPS in line:
                        steps = logfmt(line)
                    elif RECORD in line:
                        fields = logfmt(line)
                        if fields.get("run") == run:
                            record = fields
                            break
        if record is not None or time.monotonic() > deadline:
            return record, steps
        time.sleep(0.2)


def run_line(args, question, attempt):
    offset = os.path.getsize(args.server_log) if os.path.exists(args.server_log) else 0
    started = time.monotonic()
    body = {"words": question["words"]}
    if question["project"]:
        body["project"] = question["project"]
    status, answer = request("POST", args.base + "/api/v2/going-requests", args.person, body)
    line = {"kind": question["kind"], "project": question["project"], "words": question["words"], "try": attempt,
            "build": args.build or None, "run": None, "outcome": "failed", "code": None, "text": "",
            "first_text_ms": None, "end_ms": None, "cited": []}
    frozen = args.frozen.get(question["words"])
    if frozen is not None:
        line["where"] = frozen.get("where")
        line["production_hits"] = [{key: hit.get(key) for key in ("kind", "id", "href")} for hit in frozen.get("hits", [])]
        line["production_read_at"] = frozen.get("read_at")
    if status != 201 or not isinstance(answer, dict) or not answer.get("id"):
        line["code"] = "POST_%d" % status
        line["end_ms"] = int((time.monotonic() - started) * 1000)
        return line
    line["run"] = answer["id"]
    seen = read_stream(args, answer["id"], started)
    line.update({"outcome": "answered" if seen["terminal"] == "end" else "failed", "code": seen["code"],
                 "text": "".join(seen["texts"]), "first_text_ms": seen["first_text_ms"], "end_ms": seen["end_ms"],
                 "cited": seen["cited"]})
    record, steps = log_lines(args.server_log, offset, answer["id"])
    names = [step.strip().split(" ")[0] for step in (steps or {}).get("steps", "").split(";") if step.strip()]
    line.update({
        "build": (record or {}).get("build") or args.build or None,
        "server_first_text_ms": number(record, "first_text_ms"),
        "server_whole_ms": number(record, "whole_ms"),
        "input_tokens": number(record, "input_tokens"),
        "output_tokens": number(record, "output_tokens"),
        "cache_read_tokens": number(record, "cache_read_tokens"),
        "cache_write_tokens": number(record, "cache_write_tokens"),
        "thinking_tokens": number(record, "thinking_tokens"),
        "first_call_input_tokens": number(record, "first_call_input_tokens"),
        "first_call_cache_read_tokens": number(record, "first_call_cache_read_tokens"),
        "first_call_cache_write_tokens": number(record, "first_call_cache_write_tokens"),
        "seed_body_chars": [int(size) for size in (record or {}).get("seed_body_chars", "").split(",") if size]
        if record and "seed_body_chars" in record else None,
        "model_calls": number(record, "model_calls") if record and "model_calls" in record else number(steps, "calls"),
        "searches": number(record, "searches") if record and "searches" in record
        else (sum(1 for name in names if name.startswith("search")) if steps else None),
        "observed_from": "record" if record and "model_calls" in record else ("steps log" if steps else None),
        "steps": (steps or {}).get("steps"),
    })
    return line


def middle(values, unit=""):
    values = [value for value in values if value is not None]
    if not values:
        return "UNKNOWN"
    return "median %d%s, p90 %d%s, max %d%s" % (statistics.median(values), unit, percentile(values, 0.9), unit,
                                               max(values), unit)


def ask(args):
    out = args.out
    questions = questions_of(args.questions)
    if not questions:
        unknown("no question read from %s" % args.questions)
    args.frozen = {}
    if args.frozen_hits:
        with open(args.frozen_hits, encoding="utf-8") as frozen:
            args.frozen = {row["words"]: row for row in map(json.loads, filter(str.strip, frozen))}
        print("meaning control: not applied (frozen production hits; the local server's search is keyword-only)")
    elif not (args.meaning_query and args.meaning_hit):
        print("--meaning-query and --meaning-hit are required without --frozen-hits", file=sys.stderr)
        sys.exit(2)
    problems = search_check(args, questions, out)
    if problems:
        unknown("the search check refused the measurement: " + "; ".join(problems))
    lines = []
    with open(os.path.join(out, "runs.jsonl"), "w", encoding="utf-8") as kept:
        for question in questions:
            for attempt in range(1, args.tries + 1):
                line = run_line(args, question, attempt)
                kept.write(json.dumps(line) + "\n")
                kept.flush()
                lines.append(line)
    waits = [line["first_text_ms"] if line["outcome"] == "answered" and line["first_text_ms"] is not None
             else args.window_ms for line in lines]
    failed = sum(1 for line in lines if line["outcome"] != "answered")
    p50, p90 = percentile(waits, 0.5), percentile(waits, 0.9)
    print("runs: %s" % os.path.join(out, "runs.jsonl"))
    print("first text: p50 %d ms, p90 %d ms over %d runs (a failed run counted as %d ms); failed runs: %d"
          % (p50, p90, len(lines), args.window_ms, failed))
    print("model calls per run: %s" % middle([line.get("model_calls") for line in lines]))
    print("searches per run: %s" % middle([line.get("searches") for line in lines]))
    print("input tokens per run: %s" % middle([line.get("input_tokens") for line in lines]))
    print("first call's input tokens: %s" % middle([line.get("first_call_input_tokens") for line in lines]))
    print("thinking tokens per run: %s" % middle([line.get("thinking_tokens") for line in lines]))
    bodies = [line["seed_body_chars"] for line in lines if line.get("seed_body_chars") is not None]
    print("seed bodies: %s" % ("UNKNOWN" if not bodies else "largest %d characters, largest seed %d characters"
                               % (max((max(b) for b in bodies if b), default=0), max(sum(b) for b in bodies))))
    print("ready-made non-answers: %d" % sum(1 for line in lines if READY_MADE.search(line["text"] or "")))
    lacking = [line for line in lines if line["end_ms"] is None or line.get("input_tokens") is None
               or line.get("output_tokens") is None]
    if lacking:
        unknown("%d of %d runs lack a time or their input and output tokens (first: %s try %d)"
                % (len(lacking), len(lines), lacking[0]["words"], lacking[0]["try"]))
    if args.need_thinking:
        thoughtless = [line for line in lines if line.get("thinking_tokens") is None]
        if thoughtless:
            unknown("%d of %d runs lack their thinking tokens" % (len(thoughtless), len(lines)))
    if args.bar is not None:
        if p90 > args.bar:
            print("FAIL: first text p90 %d ms is above the bar of %d ms" % (p90, args.bar))
            sys.exit(1)
        print("PASS: first text p90 %d ms is at most the bar of %d ms" % (p90, args.bar))


def escape(text):
    return (text or "").replace("\\", "\\\\").replace("\t", "\\t").replace("\n", "\\n")


def runs_of(paths):
    found = {}
    for path in paths:
        with open(path, encoding="utf-8") as lines:
            for number_, line in enumerate(lines, 1):
                if line.strip():
                    found["%s:%d" % (os.path.realpath(path), number_)] = json.loads(line)
    return found


def grade_file(args):
    runs = runs_of(args.runs)
    rows = [(source, run["words"], run["text"], "") for source, run in runs.items()]
    rows += [("control:%d" % index, words, text, grade) for index, (words, text, grade) in enumerate(CONTROLS, 1)]
    random.SystemRandom().shuffle(rows)
    ids = set()
    with open(os.path.join(args.out, "grading.tsv"), "w", encoding="utf-8") as grading, \
            open(os.path.join(args.out, "grading-key.tsv"), "w", encoding="utf-8") as key:
        for source, words, text, grade in rows:
            ident = secrets.token_hex(4)
            while ident in ids:
                ident = secrets.token_hex(4)
            ids.add(ident)
            grading.write("%s\t%s\t%s\n" % (ident, escape(words), escape(text)))
            key.write("%s\t%s\t%s\n" % (ident, source, grade))
    print("grading: %s (%d answers, %d controls)" % (os.path.join(args.out, "grading.tsv"), len(runs), len(CONTROLS)))
    print("key: %s" % os.path.join(args.out, "grading-key.tsv"))


def score(args):
    runs = runs_of(args.files[:-1])
    grades_path = args.files[-1]
    key_path = args.key or os.path.join(os.path.dirname(os.path.abspath(grades_path)), "grading-key.tsv")
    grades = {}
    with open(grades_path, encoding="utf-8") as rows:
        for row in rows:
            cells = row.rstrip("\n").split("\t")
            if len(cells) >= 2 and cells[0].strip():
                grades[cells[0].strip()] = cells[1].strip()
    problems, by_kind = [], {}
    with open(key_path, encoding="utf-8") as rows:
        for row in rows:
            ident, source, expected = (row.rstrip("\n").split("\t") + ["", ""])[:3]
            grade = grades.get(ident)
            if grade not in GRADES:
                problems.append("%s is graded %r" % (ident, grade))
                continue
            if source.startswith("control:"):
                if grade != expected:
                    problems.append("control %s (%s) is graded %s where it must grade %s"
                                    % (source, ident, grade, expected))
                continue
            if source not in runs:
                problems.append("%s names %s, which no runs file given holds" % (ident, source))
                continue
            by_kind.setdefault(runs[source]["kind"], []).append(grade)
    if problems:
        unknown("the reader cannot be trusted to tell a useful answer from another: " + "; ".join(problems))
    every = [grade for kind in by_kind.values() for grade in kind]
    useful = sum(1 for grade in every if grade != "nothing")
    print("useful %d of %d (%.1f%%)" % (useful, len(every), 100.0 * useful / max(1, len(every))))
    for kind in sorted(by_kind):
        kind_grades = by_kind[kind]
        print("%s: useful %d of %d; answers %d, points %d, nothing %d" % (
            kind, sum(1 for grade in kind_grades if grade != "nothing"), len(kind_grades),
            kind_grades.count("answers"), kind_grades.count("points"), kind_grades.count("nothing")))


def main():
    parser = argparse.ArgumentParser(prog="card-questions.sh")
    commands = parser.add_subparsers(dest="command", required=True)
    asking = commands.add_parser("ask")
    asking.add_argument("--base", required=True)
    asking.add_argument("--server-log", required=True)
    asking.add_argument("--questions", required=True)
    asking.add_argument("--meaning-query", default="")
    asking.add_argument("--meaning-hit", default="")
    asking.add_argument("--frozen-hits", default="")
    asking.add_argument("--meaning-project", default="")
    asking.add_argument("--tries", type=int, default=3)
    asking.add_argument("--person", default="card-questions@example.test")
    asking.add_argument("--build", default="")
    asking.add_argument("--window-ms", type=int, default=30000)
    asking.add_argument("--bar", type=int)
    asking.add_argument("--delay-first-text", type=int, default=0)
    asking.add_argument("--need-thinking", action="store_true")
    asking.add_argument("--out", required=True)
    grading = commands.add_parser("grade-file")
    grading.add_argument("--out", required=True)
    grading.add_argument("runs", nargs="+")
    scoring = commands.add_parser("score")
    scoring.add_argument("--key")
    scoring.add_argument("files", nargs="+")
    args = parser.parse_args()
    if args.command == "ask":
        ask(args)
    elif args.command == "grade-file":
        grade_file(args)
    else:
        if len(args.files) < 2:
            parser.error("score needs at least one runs file and the grades file")
        score(args)


main()
PY

# out_dir <given>: the directory a subcommand writes to, made when it is not given.
out_dir() {
  if [[ -n "$1" ]]; then
    mkdir -p "$1"
    printf '%s\n' "$1"
  else
    mktemp -d "${TMPDIR:-/tmp}/card-questions.XXXXXX"
  fi
}

case "$command" in
  grade-file)
    out=""
    files=()
    while (($# > 0)); do
      case "$1" in
        --out) out="${2:?}"; shift 2 ;;
        -*) usage ;;
        *) files+=("$1"); shift ;;
      esac
    done
    ((${#files[@]} > 0)) || usage
    python3 "${workdir}/card.py" grade-file --out "$(out_dir "$out")" "${files[@]}"
    exit
    ;;
  score)
    python3 "${workdir}/card.py" score "$@"
    exit
    ;;
  ask) ;;
  *) usage ;;
esac

passed=()
binary=""
server=""
server_log=""
embedder_env=""
build=""
out=""
while (($# > 0)); do
  case "$1" in
    --binary) binary="${2:?}"; shift 2 ;;
    --server) server="${2:?}"; shift 2 ;;
    --server-log) server_log="${2:?}"; shift 2 ;;
    --embedder-env) embedder_env="${2:?}"; shift 2 ;;
    --build) build="${2:?}"; shift 2 ;;
    --out) out="${2:?}"; shift 2 ;;
    --need-thinking) passed+=("$1"); shift ;;
    --questions | --frozen-hits | --meaning-query | --meaning-hit | --meaning-project | --tries | --person | --window-ms | --bar | \
      --delay-first-text)
      passed+=("$1" "${2:?}")
      shift 2
      ;;
    *) usage ;;
  esac
done
out="$(out_dir "$out")"

if [[ -n "$server" ]]; then
  [[ -n "$server_log" ]] || { printf -- '--server needs --server-log, the file that server logs to\n' >&2; exit 2; }
else
  : "${DATABASE_URL:?DATABASE_URL must name the corpus copy the server reads}"
  root="$(cd "$(dirname "$0")/../../.." && pwd)"
  if [[ -z "$binary" ]]; then
    binary="${workdir}/envoy-dispatch"
    (cd "$(dirname "$0")/.." && go build -o "$binary" ./cmd/dispatch)
    [[ -n "$build" ]] || build="$(git -C "$root" rev-parse HEAD)"
  fi
  # shellcheck source-path=SCRIPTDIR source=../../../scripts/e2e/lib/port-file.sh
  . "${root}/scripts/e2e/lib/port-file.sh"
  settings=(
    "HOME=${workdir}/home"
    "DATABASE_URL=${DATABASE_URL}"
    DISPATCH_AGENT_TOKEN=card-questions-not-a-credential
    DISPATCH_IDENTITY=header:X-Dispatch-User
    DISPATCH_IDENTITY_HEADER_TRUSTED=1
    DISPATCH_NATS_DISABLED=1
    DISPATCH_LISTEN_HOST=127.0.0.1
  )
  while IFS= read -r name; do
    case "$name" in
      DISPATCH_ANSWERER* | DISPATCH_CHAT_* | DISPATCH_COMMAND_BAR_MODEL_*) settings+=("${name}=${!name}") ;;
    esac
  done < <(compgen -e)
  if [[ -n "$embedder_env" ]]; then
    while IFS= read -r setting || [[ -n "$setting" ]]; do
      [[ -z "$setting" || "$setting" == \#* ]] && continue
      case "${setting%%=*}" in
        DISPATCH_EMBEDDER | DISPATCH_AZURE_EMBED_* | DISPATCH_AZURE_TENANT_ID | DISPATCH_AZURE_CLIENT_ID | \
          DISPATCH_AZURE_FEDERATED_TOKEN_FILE | AWS_*) settings+=("$setting") ;;
        *) printf '%s is not an embedder setting\n' "${setting%%=*}" >&2; exit 2 ;;
      esac
    done <"$embedder_env"
  fi
  mkdir "${workdir}/home"
  server_log="${out}/server.log"
  # The settings reach the server through the environment a subshell exports, never through
  # env's arguments: DATABASE_URL and a key can hold secrets, and a process's arguments are any
  # user's to read.
  (
    export "${settings[@]}"
    exec python3 "${root}/scripts/e2e/lib/held-port.py" exec --port-file "${workdir}/port" \
      --fd-env DISPATCH_LISTEN_FD \
      --env 'DISPATCH_PORT={port}' --env 'DISPATCH_SERVER_URL=http://127.0.0.1:{port}' \
      -- "$binary"
  ) >"$server_log" 2>&1 &
  server_pid=$!
  port=""
  waited=0
  read_port_file "${workdir}/port" "$server_pid" port || waited=$?
  if ((waited != 0)); then
    printf 'the server held no port; its log:\n' >&2
    cat "$server_log" >&2
    exit 1
  fi
  server="http://127.0.0.1:${port}"
  for _ in $(seq 1 300); do
    curl -fsS --max-time 2 "${server}/healthz" >/dev/null 2>&1 && break
    kill -0 "$server_pid" 2>/dev/null || { printf 'the server exited; its log:\n' >&2; cat "$server_log" >&2; exit 1; }
    sleep 1
  done
  curl -fsS "${server}/healthz" >/dev/null
fi

python3 "${workdir}/card.py" ask --base "$server" --server-log "$server_log" --out "$out" \
  ${build:+--build "$build"} "${passed[@]}"
