#!/usr/bin/env bash
# Tests the split replay's load guard and the export's resume. The guard's admission, monitor and
# retries run with fake GET attempts and a fake clock, so the test need not wait ten minutes. get
# goes through a running guard to a fake HTTP server; the version text refusals use a fake curl;
# and the export of a tiny project on the same fake server is stopped by a failed request, or by a
# write that fails part way through its join, and then resumed by the same command.
set -euo pipefail

script_dir="$(cd "$(dirname "$0")" && pwd)"
workdir="$(mktemp -d "${TMPDIR:-/tmp}/ask-repeat-replay-test.XXXXXX")"
fake_pid=""
cleanup() {
  [[ -z "$fake_pid" ]] || kill "$fake_pid" 2>/dev/null || true
  rm -rf "$workdir"
}
trap cleanup EXIT

PYTHONPATH="$script_dir/lib" python3 -B - <<'PY'
from concurrent.futures import ThreadPoolExecutor
import io
import re
import threading
import time

import dispatch_replay_guard as replay

cooldown = 1
clock = 0
log = io.StringIO()
requests = io.StringIO()
waits = []
guard = replay.Guard(log, requests, cooldown, clock=lambda: clock, sleep=waits.append)


def fast():
    return "200", 0.010, None


def run(path, attempt=fast):
    return guard.run(path, attempt)


def check_limit(label, expected, *, advance=0):
    global clock
    active = peak = 0
    lock = threading.Lock()
    started = threading.Barrier(6)
    first = threading.Event()
    admitted = threading.Event()
    release = threading.Event()

    def hold():
        nonlocal active, peak
        with lock:
            active += 1
            peak = max(peak, active)
            first.set()
            if active == expected:
                admitted.set()
        if not release.wait(5):
            raise AssertionError(f"{label}: test did not release the requests")
        with lock:
            active -= 1
        return fast()

    def request(i):
        started.wait(5)
        return run(f"/hold/{i}", hold)

    with ThreadPoolExecutor(max_workers=6) as pool:
        results = [pool.submit(request, i) for i in range(6)]
        try:
            if advance:
                # One request began in the cooldown. It must not block the return to four.
                assert first.wait(5), f"{label}: never admitted the first request"
                clock += advance
            assert admitted.wait(5), f"{label}: never admitted {expected} requests"
            # Keep the admitted requests open while the other callers try to get a slot.
            time.sleep(0.15)
        finally:
            release.set()
        assert all(result.result(5) == "200" for result in results)
    assert peak == expected, f"{label}: expected {expected} requests in flight, saw {peak}"
    print(f"PASS: {label}: peak {peak}", flush=True)


def fail_once(path, status, failure=None):
    replies = iter([(status, 0.010, failure), fast()])
    meanwhile = []

    def wait_to_retry(seconds):
        waits.append(seconds)
        # A request waiting to retry holds no place in flight: another gets in, even at one.
        other = threading.Thread(target=lambda: meanwhile.append(run("/meanwhile")), daemon=True)
        other.start()
        other.join(5)
        assert meanwhile == ["200"], f"{path}: a request waiting to retry kept its place in flight"

    guard.sleep = wait_to_retry
    try:
        assert run(path, lambda: next(replies)) == "200"
    finally:
        guard.sleep = waits.append
    assert next(replies, None) is None
    print(f"PASS: {path} retried {failure or 'HTTP ' + status} after {waits[-1]:g}s outside admission "
          "and returned HTTP 200", flush=True)


check_limit("before baseline", 4)
for _ in range(493):
    assert run("/baseline") == "200"
assert "baseline: median=" not in log.getvalue()
assert run("/baseline") == "200"
assert "baseline: median=0.010000s requests=500 limit=4 in flight" in log.getvalue()
check_limit("after baseline", 4)

fail_once("/refused", "000", "ConnectionRefusedError: [Errno 111] Connection refused")
assert "\t000\t0.010000\t/refused\n" in requests.getvalue()
assert "drop to 1" not in log.getvalue(), log.getvalue()

fail_once("/unavailable", "503")
assert "drop to 1 request in flight for 1s: HTTP 503 GET /unavailable" in log.getvalue()
check_limit("after HTTP 503", 1)
check_limit("after HTTP cooldown with a request still open", 4, advance=cooldown)

for _ in range(99):
    run("/slow", lambda: ("200", 0.050, None))
assert "last 200 requests median=" not in log.getvalue()
run("/slow", lambda: ("200", 0.050, None))
assert "last 200 requests median=0.030000s baseline=0.010000s" in log.getvalue()
check_limit("after slow requests", 1)
for _ in range(200):
    run("/recover")
clock += cooldown
check_limit("after latency cooldown", 4)

fail_once("/rate-limited", "429")
clock += 2 * cooldown
check_limit("after the third drop and its cooldown", 1)
report = log.getvalue()
assert report.count("drop to 1 request in flight") == 3, report
assert report.count("return to 4 requests in flight") == 2, report
assert "stay at 1 request in flight: 3 drops in a rolling hour" in report, report
assert set(waits) == {10}, waits

# An exhausted retry must fail the run even if a caller treats the request as a refused read.
tries = 0


def still_unavailable():
    global tries
    tries += 1
    return "503", 0.010, None


reason = "GET /down answered 503 after 3 retries"
try:
    run("/down", still_unavailable)
except replay.GuardError as error:
    assert str(error) == reason
else:
    raise AssertionError("an exhausted request did not stop")
assert tries == 4, tries
last = requests.getvalue().splitlines()[-1]
assert re.fullmatch(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}\+00:00\t503\t0\.010000\t/down", last), last


def never():
    raise AssertionError("a request after the first error was made")


try:
    run("/later", never)
except replay.GuardError as error:
    assert str(error) == reason
else:
    raise AssertionError("a request after the first error did not fail with it")
try:
    guard.finish()
except replay.GuardError as error:
    assert str(error) == reason
else:
    raise AssertionError("an exhausted request did not stop the export")
assert len(requests.getvalue().splitlines()) == 849
assert "finished: requests=849 median=0.010000s" in log.getvalue(), log.getvalue()
print(log.getvalue(), end="")
print("PASS: retry exhaustion names the request and stops every later request and the export")

# A transport failure is retried twelve times.
tries = 0


def refused():
    global tries
    tries += 1
    return "000", 0.010, "ConnectionRefusedError: [Errno 111] Connection refused"


other_log = io.StringIO()
other = replay.Guard(other_log, io.StringIO(), cooldown, clock=lambda: clock, sleep=lambda seconds: None)
reason = "GET /gone failed with ConnectionRefusedError: [Errno 111] Connection refused after 12 retries"
try:
    other.run("/gone", refused)
except replay.GuardError as error:
    assert str(error) == reason
else:
    raise AssertionError("an exhausted transport retry did not stop")
assert tries == 13, tries
assert reason in other_log.getvalue(), other_log.getvalue()
print("PASS: a transport failure is retried 12 times and then names the request")

# Before a request is admitted at one, every request already in flight ends.
dropped_to_one = threading.Event()
draining = replay.Guard(io.StringIO(), io.StringIO(), cooldown, clock=lambda: clock,
                        sleep=lambda seconds: dropped_to_one.set())
holding = threading.Barrier(4)
release = threading.Event()
open_requests = 3


def held():
    global open_requests
    holding.wait(5)
    assert release.wait(5), "the test did not release the requests"
    open_requests -= 1
    return fast()


def after_drop():
    assert open_requests == 0, f"admitted at one with {open_requests} requests in flight"
    return fast()


attempts = iter([lambda: ("503", 0.010, None), after_drop])
with ThreadPoolExecutor(max_workers=5) as pool:
    holds = [pool.submit(draining.run, f"/held/{i}", held) for i in range(3)]
    holding.wait(5)
    # The 503 is the fourth request in flight; its retry and a later request wait at one.
    dropped = pool.submit(draining.run, "/drop", lambda: next(attempts)())
    assert dropped_to_one.wait(5), "the 503 did not drop the limit"
    late = pool.submit(draining.run, "/late", after_drop)
    time.sleep(0.15)
    assert not dropped.done() and not late.done(), "a request was admitted at one before the others ended"
    release.set()
    assert [request.result(5) for request in holds + [dropped, late]] == ["200"] * 5
print("PASS: at one, a request waits until every request in flight has ended")
PY

(
  # shellcheck source-path=SCRIPTDIR source=lib/dispatch-export.sh
  . "$script_dir/lib/dispatch-export.sh"
  # shellcheck source-path=SCRIPTDIR source=lib/dispatch-blocks.sh
  . "$script_dir/lib/dispatch-blocks.sh"

  base=http://127.0.0.1/api/v1
  _dispatch_guard_port="" _dispatch_requests_log="" _dispatch_export_auth="$workdir/auth"
  id=example at=2026-11-01T00:00:00Z
  text_path="/artifacts/example/text?as_of=$(uri "$at")&blocks=true"
  fail() { printf '%s\n' "$*" >&2; exit 1; }

  # Leave the last response body in place on a transport error, as curl can.
  curl() {
    if [[ "$status" == 000 ]]; then
      printf 'connection refused\n' >&2
      return 7
    fi
    while [[ "$1" != -o ]]; do shift; done
    printf '{"code":"%s"}\n' "$code" >"$2"
    printf '%s\t0.01' "$status"
  }

  status=409
  for code in DOC_SCHEMA DOC_NEWER_CONTENT; do
    if read_version_text; then
      fail "version text read unexpectedly succeeded for $status $code"
    fi
    [[ "$refused_code" == "$code" ]] || fail "wanted a refused version with code $code"
    printf 'PASS: HTTP %s %s withholds the version\n' "$status" "$code"
  done

  for status in 401 404 409 429 500 503 000; do
    code=DOC_SCHEMA
    [[ "$status" != 409 ]] || code=OTHER_CONFLICT
    if (read_version_text || exit 0) 2>"$workdir/failure"; then
      fail "$status $code did not stop the run"
    fi
    [[ "$(<"$workdir/failure")" == *"reading GET $text_path failed"* ]] ||
      fail "$status $code did not name GET $text_path"
    printf 'PASS: %s stops the run and names the request\n' "$status"
  done

  printf '{"markdown":"","blocks":[]}\n' >"$workdir/empty.json"
  : >"$workdir/empty"
  for operation in ids texts wanted candidates; do
    blocks "$operation" "$workdir/empty.json" "$workdir/empty" >"$workdir/list"
    [[ ! -s "$workdir/list" ]] || fail "$operation wrote bytes for an empty list"
  done
  printf 'PASS: all four empty block lists write zero bytes\n'
)

# The fake Dispatch: the routes get's test reads, and a tiny project ACME for the export, in which
# the token may not read ACME-3, ACME-6 was made after the window, and two documents, each with one
# file version, are the project's own. Each request is logged as
# "<connection number>\t<status>\t<path>"; a path written to the file `fail` is answered 400.
fake="$workdir/fake"
mkdir "$fake"
python3 -B - "$fake" <<'PY' &
import http.server
import json
from pathlib import Path
import re
import sys
import threading
import urllib.parse

state = Path(sys.argv[1])
lock = threading.Lock()
connections = 0
flaky = 0
log = (state / "requests.log").open("a", encoding="utf-8", buffering=1)

created = {
    "ACME-1": "2026-11-02T10:00:00.5Z",
    "ACME-2": "2026-11-03T10:00:00Z",
    "ACME-3": "2026-11-04T10:00:00Z",
    "ACME-4": "2026-11-05T10:00:00Z",
    "ACME-5": "2026-11-06T10:00:00Z",
    "ACME-6": "2026-12-02T10:00:00Z",
    "OTHER-1": "2026-10-01T00:00:00Z",
}


def opened(key, title, parent=None):
    return {"seq": 1, "type": "issue.created", "created_at": created[key],
            "payload": {"title": title, "parent": parent}}


events = {
    "ACME-1": [opened("ACME-1", "First", "OTHER-1")],
    "ACME-2": [opened("ACME-2", "Second"),
               {"seq": 2, "type": "issue.updated", "created_at": "2026-11-03T11:00:00Z",
                "payload": {"title": "Second, renamed", "changed": ["title"]}}],
    "ACME-4": [opened("ACME-4", "Fourth")],
    "ACME-5": [opened("ACME-5", "Fifth", "ACME-1")],
}


def document(number, slug, at):
    return {"id": f"doc-{number}", "slug": slug, "name": f"{slug}.png", "kind": "file", "issue_key": None,
            "created_at": at, "versions": [{"number": 1, "created_at": at, "mime": "image/png"}]}


documents = [document(1, "context", "2026-11-07T10:00:00Z"), document(2, "layout", "2026-11-08T10:00:00Z")]


def answer(path, query):
    global flaky
    if path == "/api/v1/ok":
        return 200, {"answer": "ok"}
    if path == "/api/v1/missing":
        return 404, {"error": "not found"}
    if path == "/api/v1/flaky":
        with lock:
            flaky += 1
            first = flaky == 1
        return (503, {"error": "unavailable"}) if first else (200, {"answer": "after 503"})
    if path == "/api/v1/issues" and query.get("project") == ["ACME"]:
        rows = [{"key": key, "created_at": at} for key, at in created.items() if key.startswith("ACME-")]
        return 200, {"issues": rows, "total": len(rows)}
    if path == "/api/v1/references":
        return (404, {"error": "not found"}) if query.get("to") == ["dispatch://ACME-3"] else (200, {})
    if path == "/api/v1/projects/ACME/artifacts":
        return 200, documents
    if re.fullmatch(r"/api/v1/artifacts/doc-[0-9]+/events", path):
        return 200, []
    match = re.fullmatch(r"/api/v1/issues/([A-Z]+-[0-9]+)(/events)?", path)
    if match and match[1] in created:
        if match[2]:
            return 200, events.get(match[1], [])
        return 200, {"key": match[1], "project": match[1].split("-")[0],
                     "created_at": created[match[1]], "artifacts": []}
    return 404, {"error": f"no route {path}"}


class Handler(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def setup(self):
        global connections
        super().setup()
        with lock:
            connections += 1
            self.number = connections

    def do_GET(self):
        url = urllib.parse.urlsplit(self.path)
        fail = state / "fail"
        if self.headers.get("Authorization") != "Bearer test-token":
            status, body = 401, {"error": "no token"}
        elif fail.exists() and fail.read_text(encoding="utf-8").strip() == url.path:
            status, body = 400, {"error": "stopped by the test"}
        else:
            status, body = answer(url.path, urllib.parse.parse_qs(url.query))
        data = json.dumps(body).encode()
        with lock:
            log.write(f"{self.number}\t{status}\t{self.path}\n")
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def log_message(self, format, *args):
        pass


server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
server.daemon_threads = True
(state / "port.tmp").write_text(str(server.server_address[1]), encoding="utf-8")
(state / "port.tmp").rename(state / "port")
server.serve_forever()
PY
fake_pid="$!"
for ((tries = 0; tries < 100; tries++)); do
  [[ ! -s "$fake/port" ]] || break
  sleep 0.05
done
[[ -s "$fake/port" ]] || { printf 'FAIL: the fake server did not listen\n' >&2; exit 1; }
fake_port="$(<"$fake/port")"
printf 'test-token\n' >"$workdir/token"

(
  # shellcheck source-path=SCRIPTDIR source=lib/dispatch-export.sh
  . "$script_dir/lib/dispatch-export.sh"
  fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
  # served PATH: the fake server's log lines of GET PATH under /api/v1.
  served() { awk -F'\t' -v path="/api/v1$1" '$3 == path' "$fake/requests.log"; }

  DISPATCH_URL="http://127.0.0.1:$fake_port" DISPATCH_TOKEN_FILE="$workdir/token"
  dispatch_export_open ask-repeat-replay-guard-test
  : >"$fake/requests.log"
  dispatch_requests_log "$workdir/requests.tsv"
  dispatch_guard_open 2>"$workdir/guard.log"

  get /ok >"$workdir/ok.json"
  [[ "$(<"$workdir/ok.json")" == '{"answer": "ok"}' && "$(<"$workdir/body")" == '{"answer": "ok"}' ]] ||
    fail "GET /ok did not print its body or leave it in the body file"
  printf 'PASS: a 200 body lands in the file get names and get prints it\n'

  status=0
  get /missing http_status >/dev/null 2>"$workdir/missing.err" || status=$?
  ((status == 4)) || fail "GET /missing returned $status, not 4"
  [[ "$http_status" == 404 && "$(<"$workdir/missing.err")" == "GET /missing answered 404" ]] ||
    fail "GET /missing set status $http_status and said: $(<"$workdir/missing.err")"
  [[ "$(served /missing | wc -l)" == 1 ]] || fail "GET /missing was retried"
  printf 'PASS: a 404 returns 4, names the status and is not retried\n'

  started="${EPOCHREALTIME/[.,]/}"
  get /flaky >"$workdir/flaky.json"
  waited=$((${EPOCHREALTIME/[.,]/} - started))
  [[ "$(<"$workdir/flaky.json")" == '{"answer": "after 503"}' ]] || fail "GET /flaky printed $(<"$workdir/flaky.json")"
  [[ "$(served /flaky | cut -f2 | paste -sd' ')" == "503 200" ]] || fail "GET /flaky was not retried once"
  ((waited >= 10000000)) || fail "GET /flaky was retried after $waited microseconds, not 10 s"
  [[ "$(<"$workdir/guard.log")" == *"drop to 1 request in flight for 600s: HTTP 503 GET /flaky"* ]] ||
    fail "the guard did not log the drop the 503 makes"
  printf 'PASS: a 503 is retried after 10 s through the guard, which drops to one, and get prints the 200 body\n'

  (get /ok >/dev/null)
  get /ok >/dev/null
  mapfile -t connections < <(cut -f1 "$fake/requests.log")
  ((${#connections[@]} == 6)) || fail "the fake server served ${#connections[@]} requests, not 6"
  for i in 1 2 3 5; do
    [[ "${connections[i]}" == "${connections[0]}" ]] || fail "the GETs of one process did not share one connection"
  done
  [[ "${connections[4]}" != "${connections[0]}" ]] || fail "a subshell sent its GET on its parent's connection"
  printf 'PASS: the GETs of one process share one connection, and a subshell opens its own\n'

  dispatch_guard_finish
  [[ "$(<"$workdir/guard.log")" == *"replay load guard: finished: requests=6 median="* ]] ||
    fail "finish did not log the request count: $(<"$workdir/guard.log")"
  awk -F'\t' 'NF != 4 || $2 !~ /^[0-9][0-9][0-9]$/ || $3 !~ /^[0-9]+\.[0-9]{6}$/ || $4 !~ /^\// { bad = 1 }
    END { exit bad || NR != 6 }' "$workdir/requests.tsv" ||
    fail "the guard's request log is not 6 lines of <time> <status> <seconds> <path>: $(<"$workdir/requests.tsv")"
  printf 'PASS: finish logs the request count, and the request log holds a line for each attempt\n'
)

# export_run OUTPUT ARGS...: the export of ACME from the fake server.
export_run() {
  DISPATCH_URL="http://127.0.0.1:$fake_port" DISPATCH_TOKEN_FILE="$workdir/token" \
    "$BASH" "$script_dir/ask-repeat-replay.sh" ACME "$@"
}
# records FILE: the records, the end record without the requests and their median, which count
# every run's requests.
records() { jq -c 'if .record == "end" then del(.requests, .request_median_seconds) else . end' "$1"; }
# summary FILE: stdout without the lines that count requests or measure the output.
summary() { awk '!/^(resumed|requests|bytes|sha256): /' "$1"; }
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
window=(--from 2026-11-01T00:00:00Z --to 2026-12-01T00:00:00Z)

# The cat an export runs where $stubs is first on PATH: STUB_CAT, the real one, except that it
# writes half of the file STUB_STOP names and fails, as a write fails part way on a full disk; and
# where STUB_MEASURE names a file, it adds a line to it after each call: the bytes the output
# STUB_OUTPUT and its .work/ hold in .jsonl files (the records), in the issue file the call
# appended (0 for any other call), in every file, and in the counts files.
stubs="$workdir/stubs" real_cat="$(type -P cat)"
mkdir "$stubs"
cat >"$stubs/cat" <<'STUB'
#!/usr/bin/env bash
if [[ -n "${STUB_STOP:-}" && $# == 1 && "$1" == "$STUB_STOP" ]]; then
  head -c "$(($(wc -c <"$1") / 2))" "$1"
  : >"$STUB_STOPPED"
  exit 1
fi
status=0
"$STUB_CAT" "$@" || status=$?
if [[ -n "${STUB_MEASURE:-}" ]]; then
  appended=0
  [[ $# != 1 || "$1" != "$STUB_OUTPUT.work/issue-"*.jsonl ]] || appended="$(wc -c <"$1")"
  find "$STUB_OUTPUT" "$STUB_OUTPUT.work" -maxdepth 1 -type f -printf '%f\t%s\n' 2>/dev/null |
    awk -F'\t' -v appended="$appended" '{ all += $2 } $1 ~ /\.jsonl$/ { records += $2 }
      $1 ~ /\.counts$/ { counts += $2 } END { printf "%d\t%d\t%d\t%d\n", records, appended, all, counts }' \
      >>"$STUB_MEASURE"
fi
exit "$status"
STUB
chmod 700 "$stubs/cat"

PATH="$stubs:$PATH" STUB_CAT="$real_cat" STUB_MEASURE="$workdir/measure.tsv" STUB_OUTPUT="$workdir/reference.jsonl" \
  export_run "$workdir/reference.jsonl" "${window[@]}" >"$workdir/reference.out" 2>"$workdir/reference.err" ||
  fail "the uninterrupted export failed: $(<"$workdir/reference.err")"
[[ "$(<"$workdir/reference.out")" == *"issues exported: 4 (hidden: 1)"*"filed after the window, not read: issues 1,"* ]] ||
  fail "the uninterrupted export did not read the fake project: $(<"$workdir/reference.out")"
[[ ! -e "$workdir/reference.jsonl.work" ]] || fail "a run that succeeded kept its progress directory"

# The join holds each issue's records once: at each issue it appends, the records the output and
# its .work/ hold besides that issue's are the same, the corpus record and every issue once,
# whichever issue the join has reached. A join that kept the issues joined would hold more at each.
mapfile -t held < <(awk -F'\t' '$2 > 0 { print $1 - $2 }' "$workdir/measure.tsv" | sort -u)
read -r appends largest peak counts < <(awk -F'\t' '$2 > 0 { n++; if ($2 > l) l = $2; if ($3 > p) p = $3; c = $4 }
  END { print n + 0, l + 0, p + 0, c + 0 }' "$workdir/measure.tsv")
one_copy="$(wc -c <"$workdir/reference.jsonl")"
((appends == 5 && ${#held[@]} == 1 && held[0] < one_copy)) ||
  fail "the join did not hold each issue once; <records> <issue appended> at each of its $appends appends: $(awk -F'\t' '$2 > 0 { print $1, $2 }' "$workdir/measure.tsv" | paste -sd,)"
printf 'PASS: the join holds each issue once: at each of its %d appends, %d bytes of records besides the issue appended (at most %d), and at most %d bytes in all in the output and its .work/, %d of them in counts files; the output is %d bytes\n' \
  "$appends" "${held[0]}" "$largest" "$peak" "$counts" "$one_copy"

for parts in 1 4; do
  output="$workdir/resumed-$parts.jsonl" work="$workdir/resumed-$parts.jsonl.work"
  printf '/api/v1/issues/ACME-4\n' >"$fake/fail"
  : >"$fake/requests.log"
  status=0
  export_run "$output" "${window[@]}" --parts "$parts" >"$workdir/first.out" 2>"$workdir/first.err" || status=$?
  ((status != 0)) || fail "--parts $parts: the export a 400 stops succeeded"
  [[ -d "$work" && ! -e "$output" && "$(stat -c %a "$work")" == 700 ]] ||
    fail "--parts $parts: the stopped run did not keep its progress in $work, mode 700"
  [[ "$(<"$workdir/first.err")" == *"stopped; $work keeps the issues exported so far, and the same command resumes the run"* ]] ||
    fail "--parts $parts: stderr did not name $work and say how to resume: $(<"$workdir/first.err")"
  ! grep -rq test-token "$work" || fail "--parts $parts: $work holds the token"
  if ((parts == 4)); then
    [[ "$(<"$workdir/first.err")" == *"replay load guard: finished: requests="* ]] ||
      fail "--parts 4: the stopped run did not finish its guard"
    exported=4 left="ACME-4"
  else
    exported=3 left="ACME-4 ACME-5"
  fi
  first_requests="$(wc -l <"$fake/requests.log")"

  if ((parts == 1)); then
    status=0
    export_run "$output" --from 2026-11-01T00:00:00Z --to 2026-11-30T00:00:00Z --parts 1 \
      >/dev/null 2>"$workdir/other.err" || status=$?
    ((status == 1)) || fail "a run with other arguments exited $status, not 1"
    [[ "$(<"$workdir/other.err")" == *"$work holds the run of \"ACME --from 2026-11-01T00:00:00Z --to 2026-12-01T00:00:00Z --parts 1\", not of \"ACME --from 2026-11-01T00:00:00Z --to 2026-11-30T00:00:00Z --parts 1\""*"a run without --to ends at the time it starts"* ]] ||
      fail "the refusal of other arguments did not name $work and both sets of arguments: $(<"$workdir/other.err")"
    [[ "$(wc -l <"$fake/requests.log")" == "$first_requests" ]] || fail "a run with other arguments made requests"
    printf 'PASS: a run with other arguments is refused, naming the directory and both sets of arguments\n'
  fi

  rm "$fake/fail"
  : >"$fake/requests.log"
  export_run "$output" "${window[@]}" --parts "$parts" >"$workdir/second.out" 2>"$workdir/second.err" ||
    fail "--parts $parts: the resumed export failed: $(<"$workdir/second.err")"
  [[ "$(head -n 1 "$workdir/second.out")" == "resumed: $exported of 5 issues already exported in $work" ]] ||
    fail "--parts $parts: the resumed run said $(head -n 1 "$workdir/second.out")"
  [[ "$(awk -F'\t' '$3 ~ /^\/api\/v1\/references\?to=dispatch%3A%2F%2FACME-/ { sub(/.*%2F%2F/, "", $3); print $3 }' \
    "$fake/requests.log" | sort | paste -sd' ')" == "$left" ]] ||
    fail "--parts $parts: the resumed run did not read exactly $left: $(<"$fake/requests.log")"
  ! awk -F'\t' '$3 ~ /^\/api\/v1\/issues\?project=/ { found = 1 } END { exit !found }' "$fake/requests.log" ||
    fail "--parts $parts: the resumed run listed the issues again"
  [[ "$(records "$output")" == "$(records "$workdir/reference.jsonl")" ]] ||
    fail "--parts $parts: the resumed output differs from the uninterrupted one"
  [[ "$(summary "$workdir/second.out")" == "$(summary "$workdir/reference.out")" ]] ||
    fail "--parts $parts: the resumed run's stdout differs from the uninterrupted one's"
  requests=$((first_requests + $(wc -l <"$fake/requests.log")))
  [[ "$(jq 'select(.record == "end") | .requests' "$output")" == "$requests" ]] ||
    fail "--parts $parts: the end record does not count the $requests requests of both runs"
  [[ ! -e "$work" && "$(stat -c %a "$output")" == 600 ]] ||
    fail "--parts $parts: the resumed run did not write its output with mode 600 and remove $work"
  printf 'PASS: --parts %s: a stopped export resumes, reads only the %s issues left, and writes the uninterrupted output\n' \
    "$parts" "$((5 - exported))"
done

# resumes_whole LABEL OUTPUT FIRST_REQUESTS: the same command resumes the run of OUTPUT that stopped
# after it exported every issue, having made FIRST_REQUESTS requests. It finds every issue
# exported, reads none of them again, and writes the uninterrupted run's output and stdout, its end
# record counting the requests of both runs.
resumes_whole() {
  local label="$1" output="$2" first_requests="$3" work="$2.work" requests
  : >"$fake/requests.log"
  export_run "$output" "${window[@]}" >"$workdir/second.out" 2>"$workdir/second.err" ||
    fail "$label: the resumed export failed: $(<"$workdir/second.err")"
  [[ "$(head -n 1 "$workdir/second.out")" == "resumed: 5 of 5 issues already exported in $work" ]] ||
    fail "$label: the resumed run said $(head -n 1 "$workdir/second.out")"
  ! awk -F'\t' '$3 ~ /^\/api\/v1\/(issues(\/|\?)|references\?to=dispatch%3A%2F%2FACME-)/ { found = 1 } END { exit !found }' \
    "$fake/requests.log" || fail "$label: the resumed run read an issue again: $(<"$fake/requests.log")"
  [[ "$(records "$output")" == "$(records "$workdir/reference.jsonl")" ]] ||
    fail "$label: the resumed output differs from the uninterrupted one"
  [[ "$(summary "$workdir/second.out")" == "$(summary "$workdir/reference.out")" ]] ||
    fail "$label: the resumed run's stdout differs from the uninterrupted one's"
  requests=$((first_requests + $(wc -l <"$fake/requests.log")))
  [[ "$(jq 'select(.record == "end") | .requests' "$output")" == "$requests" ]] ||
    fail "$label: the end record does not count the $requests requests of both runs"
  [[ ! -e "$work" && "$(stat -c %a "$output")" == 600 ]] ||
    fail "$label: the resumed run did not write its output with mode 600 and remove $work"
}

# A write that fails part way through ACME-4, the fourth issue the join appends, stops the join
# after it joined three; the same command cuts the partial append off and joins the rest.
output="$workdir/join-stopped.jsonl" work="$workdir/join-stopped.jsonl.work"
: >"$fake/requests.log"
status=0
PATH="$stubs:$PATH" STUB_CAT="$real_cat" STUB_STOP="$work/issue-3.jsonl" STUB_STOPPED="$workdir/join-stopped" \
  export_run "$output" "${window[@]}" >"$workdir/first.out" 2>"$workdir/first.err" || status=$?
((status != 0)) || fail "the export whose join a failed write stops succeeded"
[[ -e "$workdir/join-stopped" && -d "$work" && ! -e "$output" ]] ||
  fail "the join did not stop at ACME-4 and keep $work: $(<"$workdir/first.err")"
! awk -F'\t' '$3 == "/api/v1/projects/ACME/artifacts" { found = 1 } END { exit !found }' "$fake/requests.log" ||
  fail "the run whose join stopped read the project's documents"
resumes_whole "a join stopped part way" "$output" "$(wc -l <"$fake/requests.log")"
printf 'PASS: a join stopped part way through an issue resumes, reads no issue again, and writes the uninterrupted output\n'

# A run stopped while it exports the project's own documents, after it joined every issue and
# wrote the first document: the same command exports the documents again, each once.
output="$workdir/documents-stopped.jsonl" work="$workdir/documents-stopped.jsonl.work"
printf '/api/v1/artifacts/doc-2/events\n' >"$fake/fail"
: >"$fake/requests.log"
status=0
export_run "$output" "${window[@]}" >"$workdir/first.out" 2>"$workdir/first.err" || status=$?
((status != 0)) || fail "the export a 400 on the second document stops succeeded"
[[ -d "$work" && ! -e "$output" ]] || fail "the run stopped in the project's documents did not keep $work"
awk -F'\t' '$3 ~ /^\/api\/v1\/artifacts\/doc-1\/events/ { found = 1 } END { exit !found }' "$fake/requests.log" ||
  fail "the run did not export the first document before it stopped: $(<"$fake/requests.log")"
rm "$fake/fail"
resumes_whole "a run stopped in the project's documents" "$output" "$(wc -l <"$fake/requests.log")"
printf '%s\n' "PASS: a run stopped in the project's documents resumes, reads no issue again, and writes the uninterrupted output"
