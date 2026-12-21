#!/usr/bin/env bash
# Proves, on a booted server, that the real envoy-dispatch binary answers a question over HTTP and
# streams it: it builds ./cmd/dispatch, starts it against DATABASE_URL with the command bar's model
# group (DISPATCH_COMMAND_BAR_MODEL_*) pointed at a fake Anthropic Messages model this script starts
# itself, seeds a project and an issue through the API, asks a question of that issue over POST
# /api/v2/going-requests, and prints every frame of GET /api/v2/going-requests/{id}/stream as
# `<elapsed ms> <event> <data>`, so two builds' runs diff and the first text frame's arrival is a
# number on its own line.
#
# The model is a fake and no cloud model is ever called. It serves plain HTTP on 127.0.0.1, which a
# group's endpoint takes for a loopback host. The fake refuses any call that does not present the
# key DISPATCH_COMMAND_BAR_MODEL_KEY_FILE holds, so a run that reports OK is one whose key file
# reached the model, and any call that asks for reasoning, so it is one whose card asked for none.
#
# The server runs with a throwaway HOME, a made-up agent token and a trusted identity header, so it
# reads no operator configuration and holds no credential; NATS is off. DATABASE_URL names the
# server: the run makes a database of its own on it and drops it at the end, both because the
# binary migrates whatever database it is given and because the pod's own test server
# (LEGION_TEST_PG_DSN) hands its role no table of the database that DSN names.
set -euo pipefail

usage() {
  printf 'usage: DATABASE_URL=<postgres server> %s [--binary <envoy-dispatch>] [--model-status <code>] [--no-model]\n' "$0" >&2
  exit 2
}

binary=""
model_status=0
no_model=0
while (($# > 0)); do
  case "$1" in
    --binary) binary="${2:?}"; shift 2 ;;
    --model-status) model_status="${2:?}"; shift 2 ;;
    --no-model) no_model=1; shift ;;
    *) usage ;;
  esac
done
[[ "$model_status" =~ ^[0-9]+$ ]] || usage
: "${DATABASE_URL:?DATABASE_URL must name a Postgres server a test database may be made on}"
[[ "$DATABASE_URL" =~ ^(postgres(ql)?://[^/]+)/([^?]*)(\?.*)?$ ]] ||
  { printf 'DATABASE_URL is not a postgres:// URL with a database path\n' >&2; exit 2; }
readonly pg_server="${BASH_REMATCH[1]}" pg_params="${BASH_REMATCH[4]}"
for command in curl jq python3 psql; do
  command -v "$command" >/dev/null || { printf '%s is required\n' "$command" >&2; exit 1; }
done
# psql is given DATABASE_URL without its password, and the password in PGPASSWORD.
# shellcheck source-path=SCRIPTDIR source=lib/pg-url.sh
. "$(dirname "$0")/lib/pg-url.sh"

workdir="$(mktemp -d)"
server_pid=""
model_pid=""
database=""
# shellcheck disable=SC2329 # cleanup runs through the EXIT trap below
cleanup() {
  # The run's own status, kept and handed back: waiting on a process this trap killed answers 143
  # (SIGTERM), and under errexit that would end the trap and make 143 the status of a run that
  # passed, so each step of the stopping is allowed to fail.
  local status=$?
  if [[ -n "$server_pid" ]]; then
    kill "$server_pid" 2>/dev/null || true
    wait "$server_pid" 2>/dev/null || true
  fi
  if [[ -n "$model_pid" ]]; then
    kill "$model_pid" 2>/dev/null || true
    wait "$model_pid" 2>/dev/null || true
  fi
  if [[ -n "$database" ]]; then
    pg_url_run "$DATABASE_URL" psql -qtA -c "drop database if exists \"$database\" with (force)" >/dev/null 2>&1 ||
      printf 'going-smoke: the database %s could not be dropped\n' "$database" >&2
  fi
  rm -rf "$workdir"
  exit "$status"
}
trap cleanup EXIT

database="going_smoke_$$_$(od -An -N3 -tx1 /dev/urandom | tr -d ' \n')"
pg_url_run "$DATABASE_URL" psql -qtA -c "create database \"$database\"" >/dev/null ||
  { printf 'the database %s could not be made on the server DATABASE_URL names\n' "$database" >&2; exit 1; }
readonly database_url="${pg_server}/${database}${pg_params}"

# refuse ends the run naming what was missing, with both logs, since either side may hold why. A
# log is printed on stderr (>&2 first, so it duplicates the real stderr) and its own absence is
# not: a refusal before either process started has nothing to print and still names its reason.
refuse() {
  local reason
  for reason in "$@"; do
    printf 'going-smoke: %s\n' "$reason" >&2
  done
  printf '\n--- the fake model log ---\n' >&2
  cat "${workdir}/model.log" >&2 2>/dev/null || true
  printf '\n--- the server log ---\n' >&2
  cat "${workdir}/server.log" >&2 2>/dev/null || true
  exit 1
}

if [[ -z "$binary" ]]; then
  binary="${workdir}/envoy-dispatch"
  (cd "$(dirname "$0")/.." && go build -o "$binary" ./cmd/dispatch)
fi
root="$(cd "$(dirname "$0")/../../.." && pwd)"
readonly root
# shellcheck source-path=SCRIPTDIR source=../../../scripts/e2e/lib/port-file.sh
. "${root}/scripts/e2e/lib/port-file.sh"

cat >"${workdir}/model.py" <<'PY'
"""The fake Anthropic Messages model going-smoke.sh answers with: it serves plain HTTP on a port the
kernel chose, answers POST /v1/messages with a streamed message whose text links the issue the server
named in the items it was given, and refuses any call that does not present the key the script's key
file holds, which is how the run proves the key file reached the call, or that asks for reasoning."""

import argparse
import http.server
import json
import os
import time

parser = argparse.ArgumentParser()
parser.add_argument("--port-file", required=True)
# The key Dispatch must present, read from the file DISPATCH_COMMAND_BAR_MODEL_KEY_FILE names, so it
# is in no command line.
parser.add_argument("--key-file", required=True)
parser.add_argument("--refusal", required=True)
parser.add_argument("--status", type=int, default=0)
parser.add_argument("--chunk", type=int, default=18)
parser.add_argument("--pause", type=float, default=0.12)
args = parser.parse_args()
with open(args.key_file) as handle:
    args.key = handle.read().strip()


def say(message):
    print("going-smoke model: " + message, flush=True)


def refuse(message):
    """Say what the model refused and leave it where the script reads it after the stream."""
    say("REFUSED " + message)
    with open(args.refusal, "a", encoding="utf-8") as out:
        out.write(message + "\n")


def text_of(content):
    """A message's text: a string, or the text of its blocks."""
    if isinstance(content, str):
        return content
    return "\n".join(block.get("text") or "" for block in content or [] if block.get("type") == "text")


def items_of(messages):
    """The item blocks written by writeItem in going/search.go."""
    text = "\n".join(text_of(message.get("content")) for message in messages if message.get("role") == "user")
    found, block, in_body = [], None, False
    for line in text.splitlines():
        if line == "--- item":
            block, in_body = {"body": []}, False
            found.append(block)
            continue
        if block is None:
            continue
        if line == "body:":
            in_body = True
            continue
        if in_body:
            block["body"].append(line)
            continue
        for field in ("kind", "id", "title", "ref"):
            if line.startswith(field + ": ") and field not in block:
                block[field] = line[len(field) + 2:]
    return found


def answer_text(item):
    """A short answer that cites the item's numbered reference and quotes its own text:
    the first sentence of its body, which is neither its title nor the heading that repeats it."""
    quoted = ""
    for line in item["body"]:
        stripped = line.strip().lstrip("#").strip()
        if len(stripped) > 30 and stripped != item.get("title"):
            sentence, stop, _ = stripped.partition(". ")
            quoted = (sentence + "." if stop else sentence)[:200]
            break
    answer = "Dispatch holds one issue on this: [%s](%s)." % (item["title"], item["ref"])
    if quoted:
        answer += " Its own text says: %s" % quoted
    return answer


class Model(http.server.BaseHTTPRequestHandler):
    def log_message(self, template, *values):
        say(template % values)

    def answer(self, code, error):
        body = json.dumps({"type": "error", "error": {"type": error, "message": "the fake model refused this call"}}).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def event(self, payload):
        self.wfile.write(("event: %s\ndata: " % payload["type"]).encode() + json.dumps(payload, separators=(",", ":")).encode() + b"\n\n")
        self.wfile.flush()

    def stream(self, text):
        """The message, its text in several deltas with a pause between them."""
        say("streaming %d characters in deltas of %d, %.0f ms apart" % (len(text), args.chunk, args.pause * 1000))
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.send_header("Cache-Control", "no-cache")
        self.end_headers()
        self.event({"type": "message_start", "message": {"id": "msg_going_smoke", "type": "message", "role": "assistant",
                                                         "model": "going-smoke-fake", "content": [], "stop_reason": None,
                                                         "usage": {"input_tokens": 400, "output_tokens": 1}}})
        self.event({"type": "content_block_start", "index": 0, "content_block": {"type": "text", "text": ""}})
        for start in range(0, len(text), args.chunk):
            self.event({"type": "content_block_delta", "index": 0, "delta": {"type": "text_delta", "text": text[start:start + args.chunk]}})
            time.sleep(args.pause)
        self.event({"type": "content_block_stop", "index": 0})
        self.event({"type": "message_delta", "delta": {"stop_reason": "end_turn"}, "usage": {"output_tokens": len(text) // 4}})
        self.event({"type": "message_stop"})

    def do_GET(self):
        self.answer(404, "not_found_error")

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers.get("Content-Length") or 0)) or b"{}")
        if self.path != "/v1/messages":
            refuse("a call to %s, which is not /v1/messages" % self.path)
            return self.answer(404, "not_found_error")
        key = self.headers.get("X-Api-Key", "")
        if not key:
            refuse("a call carrying no X-Api-Key header")
            return self.answer(401, "authentication_error")
        if key != args.key:
            refuse("a call whose key is not the one DISPATCH_COMMAND_BAR_MODEL_KEY_FILE holds")
            return self.answer(401, "authentication_error")
        if (body.get("thinking") or {}).get("type") != "disabled":
            refuse("a call that asks for reasoning: thinking %s" % body.get("thinking"))
            return self.answer(400, "invalid_request_error")
        say("a call of model %s, presenting the key file's key" % body.get("model"))
        if args.status:
            say("answering %d, as --model-status asked" % args.status)
            return self.answer(args.status, "api_error")
        items = items_of(body.get("messages") or [])
        issues = [item for item in items if item.get("kind") == "issue"]
        if not issues:
            say("the items this call carried: %s" % [(item.get("kind"), item.get("id")) for item in items])
            refuse("a call whose items named no issue to cite")
            return self.answer(502, "api_error")
        if not issues[0].get("ref", "").isdecimal():
            refuse("a call whose issue had no numbered reference")
            return self.answer(502, "api_error")
        say("citing %s by numbered reference %s" % (issues[0]["id"], issues[0]["ref"]))
        self.stream(answer_text(issues[0]))


server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Model)
port = server.server_address[1]
with open(args.port_file + ".tmp", "w", encoding="ascii") as out:
    out.write("%d\n" % port)
os.rename(args.port_file + ".tmp", args.port_file)
say("serving http://127.0.0.1:%d" % port)
server.serve_forever()
PY

cat >"${workdir}/stream.py" <<'PY'
"""Prints every frame of one answer stream as `<elapsed ms> <event> <data>` as it arrives, then the
first text frame's elapsed time on its own line, and leaves what the stream came to in the JSON
file named by its one argument, which the script's refusals read."""

import json
import sys
import time

summary_path = sys.argv[1]
start = time.monotonic()
counts = {name: 0 for name in ("text", "item", "cut", "changed", "none", "end", "error")}
summary = {
    "frames": 0,
    "counts": counts,
    "first_text_ms": None,
    "terminal": None,
    "terminal_ms": None,
    "last_ms": 0,
    "items": [],
    "error_code": None,
}
event = ""
for line in iter(sys.stdin.readline, ""):
    line = line.rstrip("\n")
    if line.startswith("event:"):
        event = line[len("event:"):].strip()
        continue
    if not line.startswith("data:"):
        continue
    data = line[len("data:"):].strip()
    elapsed = int((time.monotonic() - start) * 1000)
    print("%d %s %s" % (elapsed, event, data), flush=True)
    summary["frames"] += 1
    summary["last_ms"] = elapsed
    counts[event] = counts.get(event, 0) + 1
    if event == "text" and summary["first_text_ms"] is None:
        summary["first_text_ms"] = elapsed
    elif event == "item":
        summary["items"].append(json.loads(data))
    elif event == "error":
        summary["error_code"] = json.loads(data).get("code")
    if event in ("end", "error"):
        summary["terminal"] = event
        summary["terminal_ms"] = elapsed
with open(summary_path, "w", encoding="utf-8") as out:
    json.dump(summary, out)
if summary["first_text_ms"] is None:
    print("first text frame: none")
else:
    print("first text frame: %d ms" % summary["first_text_ms"])
PY

readonly model_key="going-smoke-not-a-credential-${RANDOM}"
printf '%s\n' "$model_key" >"${workdir}/model-key"
python3 "${workdir}/model.py" \
  --port-file "${workdir}/model-port" \
  --key-file "${workdir}/model-key" --refusal "${workdir}/model-refusal" --status "$model_status" \
  >"${workdir}/model.log" 2>&1 &
model_pid=$!

model_port=""
model_waited=0
read_port_file "${workdir}/model-port" "$model_pid" model_port || model_waited=$?
case $model_waited in
  0) ;;
  1)
    printf 'the fake model exited before it served; its log:\n' >&2
    cat "${workdir}/model.log" >&2
    exit 1
    ;;
  *) printf 'the fake model did not serve within %d seconds\n' "$port_file_seconds" >&2; exit 1 ;;
esac
readonly model_origin="http://127.0.0.1:${model_port}"
printf 'going-smoke: the fake model serves %s\n' "$model_origin"

# held-port.py opens 127.0.0.1:0 and hands the socket to the server, so the port the kernel chose
# stays held until the server serves on it; it then runs as the server, so $! is the server's PID.
# The settings reach it through the environment a subshell exports, never through env's
# arguments: DATABASE_URL can hold a password, and a process's arguments are any user's to read.
mkdir "${workdir}/home"
settings=(
  "HOME=${workdir}/home"
  "DATABASE_URL=${database_url}"
  DISPATCH_AGENT_TOKEN=going-smoke-not-a-credential
  DISPATCH_IDENTITY=header:X-Dispatch-User
  DISPATCH_IDENTITY_HEADER_TRUSTED=1
  DISPATCH_NATS_DISABLED=1
  DISPATCH_LISTEN_HOST=127.0.0.1
)
if ((no_model == 0)); then
  settings+=(
    DISPATCH_COMMAND_BAR_MODEL_KIND=anthropic
    "DISPATCH_COMMAND_BAR_MODEL_ENDPOINT=${model_origin}"
    DISPATCH_COMMAND_BAR_MODEL_DEPLOYMENT=going-smoke-fake
    "DISPATCH_COMMAND_BAR_MODEL_KEY_FILE=${workdir}/model-key"
    DISPATCH_COMMAND_BAR_MODEL_TOKENS_PER_MINUTE=300000
  )
fi
(
  export "${settings[@]}"
  exec python3 "${root}/scripts/e2e/lib/held-port.py" exec --port-file "${workdir}/port" \
    --fd-env DISPATCH_LISTEN_FD \
    --env 'DISPATCH_PORT={port}' --env 'DISPATCH_SERVER_URL=http://127.0.0.1:{port}' \
    -- "$binary"
) >"${workdir}/server.log" 2>&1 &
server_pid=$!

port=""
waited=0
read_port_file "${workdir}/port" "$server_pid" port || waited=$?
case $waited in
  0) ;;
  1)
    printf 'the server exited before its port was held; its log:\n' >&2
    cat "${workdir}/server.log" >&2
    exit 1
    ;;
  *) printf 'no port was held for the server within %d seconds\n' "$port_file_seconds" >&2; exit 1 ;;
esac
readonly base="http://127.0.0.1:${port}"

# The held socket queues a request until the server serves it, so each poll is bounded.
for _ in $(seq 1 300); do
  if curl -fsS --max-time 2 "${base}/healthz" >/dev/null 2>&1; then
    break
  fi
  if ! kill -0 "$server_pid" 2>/dev/null; then
    printf 'the server exited; its log:\n' >&2
    cat "${workdir}/server.log" >&2
    exit 1
  fi
  sleep 1
done
curl -fsS "${base}/healthz" >/dev/null
printf 'going-smoke: the server serves %s\n' "$base"

readonly person="going-smoke@example.test"
api() {
  curl -fsS -H "X-Dispatch-User: ${person}" -H 'Content-Type: application/json' "$@"
}

capability="$(api "${base}/api/v1/going/capability" | tr -d '[:space:]')" ||
  refuse 'the capability route could not be read'
want_capability='{"model_configured":true,"answer":{"configured":true,"model":"going-smoke-fake"}}'
[[ "$capability" == "$want_capability" ]] ||
  refuse "the capability route answered ${capability}, want ${want_capability}"
printf 'going-smoke: capability %s\n' "$capability"

# The seed is one project and one issue whose own text is worth citing, written through the API as
# the identity header's person, which is who asks the question below.
readonly project="GOING${RANDOM}"
readonly title="The pager handover at the end of the night watch"
readonly spec="# The pager handover

The night watch hands the pager to the morning shift before it leaves, and writes one handover line naming every alarm it silenced.
A watch that leaves with the pager still in hand is the one failure this rule exists to prevent."
# Keyword search ranks an item higher for each word of the query it holds (BM25), and the issue row holds its
# title, so the question is asked in the title's words: that is what puts the issue itself among
# the hits the answerer shows the model, beside its spec.
readonly question="What is the pager handover at the end of the night watch?"

api -X POST "${base}/api/v1/projects" \
  -d "$(jq -nc --arg key "$project" '{key: $key, name: "Going smoke"}')" >/dev/null ||
  refuse "the project ${project} could not be seeded"
issue="$(api -X POST "${base}/api/v1/issues" \
  -d "$(jq -nc --arg project "$project" --arg title "$title" --arg spec "$spec" \
    '{project: $project, title: $title, spec: $spec}')")" ||
  refuse "the issue of ${project} could not be seeded"
issue_key="$(jq -er '.key' <<<"$issue")" || refuse "the seeded issue answered no key: ${issue}"
readonly issue_key
printf 'going-smoke: seeded %s %s\n' "$issue_key" "$title"

# The answer's first step is a keyword search of the project, and the stand-in model refuses a call
# whose items name no issue: so the question is asked once that search finds the issue, which the
# server's search index holds a moment after the POST answered, and not at a guess of a time. The
# keyword search alone is asked for on /api/v1/search/results, the route that declares keywords_only.
findable=""
for _ in $(seq 1 100); do
  if api -G "${base}/api/v1/search/results" --data-urlencode "q=${question}" --data-urlencode "project=${project}" \
    --data-urlencode "keywords_only=true" |
    jq -e --arg href "/issues/${issue_key}" '[.results[]? | select(.kind == "issue" and .href == $href)] | length > 0' >/dev/null; then
    findable=yes
    break
  fi
  sleep 0.2
done
[[ -n "$findable" ]] || refuse "the search of ${project} did not find ${issue_key} within 20 s of its POST"

run="$(api -X POST "${base}/api/v2/going-requests" \
  -d "$(jq -nc --arg words "$question" --arg project "$project" '{words: $words, project: $project}')")" ||
  refuse 'the question could not be asked'
run_id="$(jq -er '.id' <<<"$run")" || refuse "the run answered no id: ${run}"
printf 'going-smoke: run %s ends_at %s\n' "$run_id" "$(jq -er '.ends_at' <<<"$run")"

# Every frame as it arrives, so two builds' runs diff.
if ! curl -fsS -N -H "X-Dispatch-User: ${person}" -H 'Accept: text/event-stream' \
  "${base}/api/v2/going-requests/${run_id}/stream" | python3 "${workdir}/stream.py" "${workdir}/stream.json"; then
  refuse "the stream of run ${run_id} could not be read"
fi

if [[ -s "${workdir}/model-refusal" ]]; then
  refuse "the fake model refused a call, so the server did not call it as it must: $(tr '\n' ';' <"${workdir}/model-refusal")"
fi

summary="${workdir}/stream.json"
missing=()
texts="$(jq -r '.counts.text' "$summary")"
((texts >= 1)) || missing+=('the stream carried no text frame')
item_count="$(jq -r '.counts.item' "$summary")"
cited="$(jq -r --arg href "/issues/${issue_key}" '[.items[] | select(.href == $href)] | length' "$summary")"
if ((item_count != 1)) || ((cited != 1)); then
  missing+=("the stream carried ${item_count} item frame(s), ${cited} of them naming ${issue_key}, want exactly one naming it")
fi
terminals="$(jq -r '.counts.end + .counts.error' "$summary")"
if ((terminals != 1)); then
  missing+=("the stream carried ${terminals} terminal frame(s), want exactly one")
fi
if [[ "$(jq -r '.first_text_ms == null or .terminal_ms == null or .first_text_ms >= .terminal_ms' "$summary")" == true ]]; then
  missing+=('no text frame arrived before the stream ended')
fi
if ((${#missing[@]} > 0)); then
  missing+=("the stream ended $(jq -r '"\(.terminal // "with no terminal frame") \(.error_code // "")"' "$summary")")
  refuse "${missing[@]}"
fi

printf 'going-smoke: OK\n'
