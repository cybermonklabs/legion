#!/usr/bin/env python3
"""Run go tests one at a time in the tester's fixed-path tree.

  runner.py <queue.json>

queue.json is a list of {"id", "check", "pkg", "run", "overlay"?, "tags"?, "timeout"?}.
Each run writes logs/<id>.log and results/<id>.json, and skips an id whose result exists.
Before each run it waits until no other go test/build/vet/run/install runs in the pod.
"""
import datetime, json, os, re, subprocess, sys, time

ROOT = os.path.dirname(os.path.abspath(__file__))
ENVOY = os.path.join(os.path.dirname(ROOT), "src", "packages", "envoy")
LOGS = os.path.join(ROOT, "logs")
RESULTS = os.path.join(ROOT, "results")
HEAD = "ca3b8fb53af3f72dc506696122fef40bfa108572"
BASE_ENV = {"GOMAXPROCS": "2", "GOFLAGS": "-p=2", "GOGC": "25", "GOCACHE": "/legion/go/build",
            "GOMODCACHE": "/legion/go/mod", "TMPDIR": "/legion/scratch/tmp"}


def now():
    return datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def ancestors(pid):
    seen = set()
    while pid > 1 and pid not in seen:
        seen.add(pid)
        try:
            stat = open(f"/proc/{pid}/stat").read()
        except OSError:
            break
        pid = int(stat.rsplit(")", 1)[1].split()[1])
    return seen


def other_go_work():
    mine = os.getpid()
    found = []
    for name in os.listdir("/proc"):
        if not name.isdigit():
            continue
        try:
            argv = open(f"/proc/{name}/cmdline", "rb").read().split(b"\0")
        except OSError:
            continue
        if len(argv) < 2 or os.path.basename(argv[0].decode(errors="replace")) != "go":
            continue
        if argv[1].decode(errors="replace") not in {"test", "build", "vet", "run", "install"}:
            continue
        if mine in ancestors(int(name)):
            continue
        found.append(name + " " + b" ".join(argv).decode(errors="replace")[:200])
    return found


def gate(label):
    waited = 0
    while True:
        others = other_go_work()
        if not others:
            return waited
        if waited % 300 == 0:
            print(f"{now()} gate {label}: waiting for {others}", flush=True)
        time.sleep(15)
        waited += 15


def summarize(text):
    lines = text.splitlines()
    fail_at = next((i for i, l in enumerate(lines) if l.lstrip().startswith("--- FAIL")), None)
    failing = []
    if fail_at is not None:
        failing = [l.strip() for l in lines[:fail_at] if re.match(r"^\s+\S+\.go:\d+: ", l)][-12:]
    return {
        "pass_lines": sum(1 for l in lines if l.lstrip().startswith("--- PASS")),
        "fail_lines": sum(1 for l in lines if l.lstrip().startswith("--- FAIL")),
        "skip_lines": sum(1 for l in lines if l.lstrip().startswith("--- SKIP")),
        "ok_line": next((l for l in lines if re.match(r"^ok\s", l)), None),
        "fail_pkg_line": next((l for l in lines if re.match(r"^FAIL\s+\S+", l)), None),
        "timed_out": any("panic: test timed out" in l for l in lines),
        "build_failed": any("[build failed]" in l or "[setup failed]" in l for l in lines),
        "assertions_before_first_fail": failing,
    }


def run(item):
    rid = item["id"]
    res_path = os.path.join(RESULTS, rid + ".json")
    if os.path.exists(res_path):
        print(f"{now()} skip {rid}: result exists", flush=True)
        return
    waited = gate(rid)
    env = dict(os.environ, **BASE_ENV)
    env["DISPATCH_TEST_DATABASE_URL"] = os.environ["LEGION_TEST_PG_DSN"]
    env.pop("ENVOY_TEST_GO_OVERLAY", None)
    argv = ["go", "test", "-count=1", "-v", "-timeout", item.get("timeout", "30m")]
    shown_env = " ".join(f"{k}={v}" for k, v in BASE_ENV.items()) + ' DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"'
    if item.get("overlay"):
        env["ENVOY_TEST_GO_OVERLAY"] = item["overlay"]
        shown_env += " ENVOY_TEST_GO_OVERLAY=" + item["overlay"]
        argv += ["-overlay", item["overlay"]]
    if item.get("tags"):
        argv += ["-tags", item["tags"]]
    argv += ["-run", item["run"], item["pkg"]]
    log = os.path.join(LOGS, rid + ".log")
    start = now()
    t0 = time.time()
    with open(log, "w") as f:
        f.write(f"# id: {rid}\n# check: {item['check']}\n# head: {HEAD}\n# cwd: src/packages/envoy\n")
        f.write(f"# command: {shown_env} {' '.join(argv)}\n# start: {start}\n\n")
        f.flush()
        rc = subprocess.run(argv, cwd=ENVOY, env=env, stdout=f, stderr=subprocess.STDOUT).returncode
        end = now()
        f.write(f"\n# exit: {rc}\n# end: {end}\n")
    text = open(log, errors="replace").read()
    res = dict(item, exit=rc, start=start, end=end, elapsed_s=round(time.time() - t0, 1),
               gate_wait_s=waited, command=f"{shown_env} {' '.join(argv)}", **summarize(text))
    with open(res_path, "w") as f:
        json.dump(res, f, indent=2)
    print(f"{now()} done {rid}: exit {rc}, {res['pass_lines']} PASS, {res['fail_lines']} FAIL, "
          f"{res['elapsed_s']}s", flush=True)


def main():
    os.makedirs(LOGS, exist_ok=True)
    os.makedirs(RESULTS, exist_ok=True)
    for item in json.load(open(sys.argv[1])):
        run(item)


if __name__ == "__main__":
    main()
