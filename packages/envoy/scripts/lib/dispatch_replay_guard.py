"""Gate and measure the GET attempts of a split replay export.

Admission and completion use one state lock. A request keeps a slot locked until
its result updates that state, so the next caller sees a drop before it can start.
"""

import contextlib
import datetime
import fcntl
import json
import math
import os
from pathlib import Path
import statistics
import subprocess
import sys
import time

BASELINE_REQUESTS = 500
WINDOW_REQUESTS = 200
DROP_WINDOW = 3600
HTTP_RETRIES = 3
TRANSPORT_RETRIES = 12


def timestamp():
    return datetime.datetime.now(datetime.timezone.utc).isoformat(timespec="milliseconds")


class GuardError(Exception):
    pass


class Guard:
    def __init__(self, directory, log):
        self.directory = Path(directory)
        self.log = log
        self.state = self.directory / "state.json"
        self.attempts = self.directory / "requests.tsv"

    def init(self, cooldown):
        if not math.isfinite(cooldown) or cooldown <= 0:
            raise GuardError("DISPATCH_REPLAY_DROP_SECONDS must be a positive number of seconds")
        self.directory.mkdir()
        self.attempts.touch()
        self.save(dict(cooldown=cooldown, baseline=None, times=[], first=None, last=None,
                       resume=0, drops=[], stay=False, error=None))

    def save(self, state):
        self.state.write_text(json.dumps(state), encoding="utf-8")

    def say(self, message):
        print(f"{timestamp()} replay load guard: {message}", file=self.log, flush=True)

    @contextlib.contextmanager
    def locked(self):
        with (self.directory / "lock").open("a") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            yield json.loads(self.state.read_text(encoding="utf-8"))

    @contextlib.contextmanager
    def admit(self):
        while True:
            with contextlib.ExitStack() as slots:
                with self.locked() as state:
                    if state["error"]:
                        raise GuardError(state["error"])
                    if state["resume"] and time.monotonic() >= state["resume"]:
                        state["resume"] = 0
                        self.save(state)
                        if state["baseline"] is not None:
                            self.say("return to 4 requests in flight")
                    serial = state["baseline"] is None or state["resume"] != 0 or state["stay"]
                    acquired = 0
                    # At one, check all slots so earlier requests must drain. Keep only one
                    # slot, so a request that outlasts the cooldown does not hold up the return.
                    for index in range(4):
                        slot = slots.enter_context((self.directory / f"slot-{index}").open("a"))
                        try:
                            fcntl.flock(slot, fcntl.LOCK_EX | fcntl.LOCK_NB)
                        except BlockingIOError:
                            if serial:
                                break
                        else:
                            acquired += 1
                            if not serial:
                                break
                            if acquired > 1:
                                slot.close()
                    admitted = acquired == (4 if serial else 1)
                    if not admitted:
                        slots.close()  # Release partial claims before another caller checks.
                if admitted:
                    yield
                    return
            time.sleep(0.05)

    def baseline_line(self, state, partial=False):
        times = state["times"]
        self.say(f"baseline: median={statistics.median(times):.6f}s requests={len(times)} "
                 f"first={state['first']} last={state['last']}" +
                 (f" (fewer than {BASELINE_REQUESTS}; remained at one)" if partial else ""))

    def observe(self, path, status, elapsed, started, error):
        ended = timestamp()
        with self.locked() as state:
            with self.attempts.open("a", encoding="utf-8") as attempts:
                attempts.write(f"{ended}\t{status}\t{elapsed:.6f}\t{path}\n")
            state["first"] = state["first"] or started
            state["last"] = ended
            times = state["times"]
            times.append(elapsed)
            if state["baseline"] is None and len(times) == BASELINE_REQUESTS:
                state["baseline"] = statistics.median(times)
                self.baseline_line(state)
            baseline = state["baseline"]
            if baseline is not None:
                state["times"] = times[-WINDOW_REQUESTS:]

            if not state["stay"] and not state["resume"]:
                cause = None
                if retryable_http(status):
                    cause = f"HTTP {status} GET {path}"
                elif baseline is not None:
                    recent = statistics.median(state["times"])
                    if recent > 2 * baseline:
                        cause = f"last {WINDOW_REQUESTS} requests median={recent:.6f}s baseline={baseline:.6f}s"
                if cause is not None:
                    now = time.monotonic()
                    drops = [drop for drop in state["drops"] if now - drop < DROP_WINDOW] + [now]
                    state["drops"] = drops
                    state["resume"] = now + state["cooldown"]
                    self.say(f"drop to 1 request in flight for {state['cooldown']:g}s: {cause}")
                    if len(drops) >= 3:
                        state["stay"] = True
                        state["resume"] = 0
                        self.say("stay at 1 request in flight: 3 drops in a rolling hour")
            if error and not state["error"]:
                # Some GET callers expect a refusal. Even if one handles this error as a
                # refusal, the other workers and the final export must still stop.
                state["error"] = error
                self.say(error)
            self.save(state)

    def run(self, path, attempt, *, retry_delay=10):
        http_retries = transport_retries = 0
        while True:
            with self.admit():
                started = timestamp()
                status, elapsed, curl_exit = attempt()
                error = None
                if retryable_http(status):
                    if http_retries == HTTP_RETRIES:
                        error = f"GET {path} answered {status} after {HTTP_RETRIES} retries"
                    http_retries += 1
                elif curl_exit:
                    if transport_retries == TRANSPORT_RETRIES:
                        error = f"GET {path} failed with curl exit {curl_exit} after {TRANSPORT_RETRIES} retries"
                    transport_retries += 1
                self.observe(path, status, elapsed, started, error)
                if error:
                    raise GuardError(error)
            if not retryable_http(status) and not curl_exit:
                return status
            # Retry through admission too; a transient error cannot retry at full concurrency.
            time.sleep(retry_delay)

    def finish(self):
        with self.locked() as state:
            with self.attempts.open(encoding="utf-8") as attempts:
                times = [float(line.split("\t", 3)[2]) for line in attempts]
            if times and state["baseline"] is None:
                self.baseline_line(state, partial=True)
            median = f"{statistics.median(times):.6f}s" if times else "n/a"
            self.say(f"finished: requests={len(times)} median={median}")
            if state["error"]:
                raise GuardError(state["error"])


def retryable_http(status):
    return status == "429" or status.startswith("5")


def curl_attempt(curl_args):
    # curl must not retry internally: every attempt has to pass the gate and update the monitor.
    result = subprocess.run(
        ["curl", "--disable", "--silent", "--show-error", "--max-time", "120",
         "-w", "%{http_code}\t%{time_total}", *curl_args],
        stdout=subprocess.PIPE, text=True, check=False,
    )
    status, elapsed = result.stdout.split("\t")
    return status, float(elapsed), result.returncode


def main():
    mode, directory, *args = sys.argv[1:]
    try:
        with os.fdopen(3, "w", encoding="utf-8") as log:
            guard = Guard(directory, log)
            if mode == "init":
                try:
                    cooldown = float(os.environ.get("DISPATCH_REPLAY_DROP_SECONDS", "600"))
                except ValueError as e:
                    raise GuardError("DISPATCH_REPLAY_DROP_SECONDS must be a positive number of seconds") from e
                guard.init(cooldown)
            elif mode == "finish":
                guard.finish()
            elif mode == "get":
                path, *curl_args = args
                print(guard.run(path, lambda: curl_attempt(curl_args)))
            else:
                raise GuardError(f"unknown operation {mode}")
    except (GuardError, OSError, ValueError) as e:
        print(f"replay load guard: {e}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
