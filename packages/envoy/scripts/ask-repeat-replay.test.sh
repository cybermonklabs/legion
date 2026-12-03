#!/usr/bin/env bash
# Tests the split replay's admission and monitor with fake GET attempts. The clock advances between
# bursts rather than making the test wait ten minutes or depend on measured network latency.
set -euo pipefail

script_dir="$(cd "$(dirname "$0")" && pwd)"
workdir="$(mktemp -d "${TMPDIR:-/tmp}/ask-repeat-replay-test.XXXXXX")"
trap 'rm -rf "$workdir"' EXIT

DISPATCH_REPLAY_DROP_SECONDS=1 PYTHONPATH="$script_dir/lib" python3 -B - "$workdir" <<'PY'
from concurrent.futures import ThreadPoolExecutor
import io
import os
from pathlib import Path
import sys
import threading
import time
from types import SimpleNamespace

import dispatch_replay_guard as replay

cooldown = float(os.environ["DISPATCH_REPLAY_DROP_SECONDS"])
clock = 0
replay.time = SimpleNamespace(monotonic=lambda: clock, sleep=time.sleep)
log = io.StringIO()
guard = replay.Guard(Path(sys.argv[1]) / "guard", log)
guard.init(cooldown)


def fast():
    return "200", 0.010, 0


def run(path, attempt=fast):
    return guard.run(path, attempt, retry_delay=0)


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


def fail_once(path, status):
    replies = iter([(status, 0.010, 0), fast()])
    assert run(path, lambda: next(replies)) == "200"
    assert next(replies, None) is None
    print(f"PASS: {path} retried HTTP {status} and returned HTTP 200", flush=True)


check_limit("before baseline", 1)
for _ in range(494):
    assert run("/baseline") == "200"
assert "baseline: median=0.010000s requests=500" in log.getvalue()
check_limit("after baseline", 4)

fail_once("/unavailable", "503")
assert "HTTP 503 GET /unavailable" in log.getvalue()
check_limit("after HTTP 503", 1)
check_limit("after HTTP cooldown with a request still open", 4, advance=cooldown)

for _ in range(99):
    run("/slow", lambda: ("200", 0.050, 0))
assert "last 200 requests median=" not in log.getvalue()
run("/slow", lambda: ("200", 0.050, 0))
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

# An exhausted retry must fail the run even if a caller treats the request as a refused read.
tries = 0


def still_unavailable():
    global tries
    tries += 1
    return "503", 0.010, 0


reason = "GET /down answered 503 after 3 retries"
try:
    run("/down", still_unavailable)
except replay.GuardError as error:
    assert str(error) == reason
else:
    raise AssertionError("an exhausted request did not stop")
assert tries == 4, tries
try:
    guard.finish()
except replay.GuardError as error:
    assert str(error) == reason
else:
    raise AssertionError("an exhausted request did not stop the export")
assert "finished: requests=844 median=0.010000s" in log.getvalue(), log.getvalue()
print(log.getvalue(), end="")
print("PASS: retry exhaustion names the request and stops the export")
PY
