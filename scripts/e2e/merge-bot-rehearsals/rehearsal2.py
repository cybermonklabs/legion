#!/usr/bin/env python3
"""Runner for the merge bot's rehearsals 2a and 2b on cybermonklabs/legion in stage mode (INFRA-7964).

The judge is `merge-bot-check build-shadow` (lane Checkers5). It reads every source itself: Dispatch's
stagings, groups and comments, the bot's Jobs and objects, GitHub, and the runs this runner starts. This
runner gives it what it cannot make itself:

  2a  a staging of the largest group, TRAIN's full suite at that staging's commit (every test target of
      `bazel query //...` there, not tagged manual, in legion-remote-test --bazel parts of at most 130
      labels, each label in exactly one part), and the query files of --query-dir;
  2b  the planted break's record, posted on the issue before the group starts, and the query files of the
      staging that holds it.

Then it runs the judge and keeps its exit (0 PASS, 1 FAIL, 3 UNKNOWN, 2 bad arguments) and output.

Each step writes its files under --work and is safe to run again: a part with a stored run record is
not started again. Every time it records comes from the clock at the moment it writes.

Steps, in order (each has --help):
  stagings    read the stagings of a UTC day from Dispatch, and keep the answer and its SHA-256
  pick        choose the staging: a group of the largest size (members == --size), ended, of a tester
  query       start the query Job at a commit and write <commit>.jsonl and <commit>.json in --query-dir
  parts       split the query's tests into parts of at most --part-size labels
  launch      start the parts on the build service, --max-jobs at a time, and record each run
  status      read each part's end from its log or the bucket, and check that the stored run records
              cover every test exactly once; prints the --train-run arguments
  plant       2b: check that no staging holds the planted head yet, then write the planted record and
              (with --post) post it on the issue
  wait        2b: wait until a staging that holds the planted pull request at its head has ended
  judge-build build merge-bot-check at lane Checkers5's commit on the build service and copy it here
  judge       run the judge with the runner's arguments; keep exit and output
"""

import argparse
import concurrent.futures
import datetime
import hashlib
import json
import os
import re
import shlex
import subprocess
import sys
import tarfile
import tempfile
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
from pathlib import Path

HERE = Path(__file__).resolve().parent
POD = HERE / "pod"
REPO = "cybermonklabs/legion"
LRT_DEFAULT = "/work/.tmp/lrt-main-0f087c3e/legion/remote-test/legion-remote-test.sh"
RUN_RE = re.compile(r"\brun (\d{8}T\d{6}Z-[0-9a-f]{12}-[0-9a-f]{4})")
JOB_RE = re.compile(r"\bjob (builds/legion-rt-[a-z0-9]+)")
ARTIFACTS_RE = re.compile(r"--artifacts: \S+ is (gs://\S+/artifacts\.tar\.gz)")
EXIT_RE = re.compile(r"^LEGION_REMOTE_TEST_EXIT=(\d+)$", re.M)
SHA_RE = re.compile(r"^[0-9a-f]{40}$")
LABEL_RE = re.compile(r"^//[^\s:]*:[^\s]+$")
# Every change to a shared record and every write of one holds this lock: launch's threads share runs.json,
# and json.dumps of a dict that another thread changes raises, which ended a part's thread while its Job ran.
lock = threading.RLock()


def run_record_url(run: str) -> str:
    """The judge's --train-run: the gs:// URL of a part's run record, which legion-remote-test stores for
    --bazel. A bare run id becomes that URL; a URL stays as it is."""
    if run.startswith("gs://"):
        if not run.endswith("/run-record.json"):
            die(f"--train-run {run!r} is a gs:// URL that does not end in /run-record.json")
        return run
    return f"gs://theorem-build-io/out/legion/{run}/run-record.json"


def now() -> str:
    return datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def parse_time(text: str) -> datetime.datetime:
    t = datetime.datetime.fromisoformat(text.replace("Z", "+00:00"))
    if t.tzinfo is None:
        die(f"time {text!r} names no zone; give it in UTC with Z")
    return t


def die(msg: str, code: int = 2) -> None:
    print(f"rehearsal2: {msg}", file=sys.stderr)
    sys.exit(code)


def sha256_bytes(b: bytes) -> str:
    return hashlib.sha256(b).hexdigest()


def read_json(path: Path):
    return json.loads(path.read_text())


def write_json(path: Path, value) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    with lock:
        text = json.dumps(value, indent=1, sort_keys=False) + "\n"
        tmp = path.with_suffix(path.suffix + f".{threading.get_ident()}.tmp")
        tmp.write_text(text)
        tmp.replace(path)


def full_sha(value: str, what: str) -> str:
    if not SHA_RE.match(value or ""):
        die(f"{what} must be 40 lower-case hex characters, not {value!r}")
    return value


def run(cmd, **kw) -> subprocess.CompletedProcess:
    return subprocess.run(cmd, capture_output=True, text=True, **kw)


_gcs_token: list = []


def gcs_cat(uri: str):
    """The object's text, or None when it does not exist or cannot be read. It reads the storage JSON API with
    one access token from gcloud: `gcloud storage cat` took about a minute of several cores for each 8 KiB
    object in this pod, which made `status` over 38 parts run past 15 minutes."""
    m = re.match(r"^gs://([^/]+)/(.+)$", uri)
    if not m:
        die(f"not a gs:// object: {uri}")
    with lock:
        if not _gcs_token:
            p = run(["gcloud", "auth", "print-access-token"])
            if p.returncode != 0 or not p.stdout.strip():
                die(f"gcloud auth print-access-token failed: {p.stderr[:300]}", 3)
            _gcs_token.append(p.stdout.strip())
    url = f"https://storage.googleapis.com/storage/v1/b/{m.group(1)}/o/{urllib.parse.quote(m.group(2), safe='')}?alt=media"
    req = urllib.request.Request(url, headers={"Authorization": f"Bearer {_gcs_token[0]}"})
    for attempt in range(3):
        try:
            with urllib.request.urlopen(req, timeout=120) as r:
                return r.read().decode("utf-8", errors="replace")
        except urllib.error.HTTPError as e:
            if e.code == 404:
                return None
            if e.code < 500 and e.code != 429:
                print(f"rehearsal2: reading {uri}: HTTP {e.code}", file=sys.stderr)
                return None
        except (urllib.error.URLError, TimeoutError) as e:
            print(f"rehearsal2: reading {uri}: {e}", file=sys.stderr)
        time.sleep(5 * (attempt + 1))
    return None


# ---------------------------------------------------------------- stagings and pick


def read_stagings(repo: str, day: str, from_file: str | None):
    if from_file:
        raw = Path(from_file).read_bytes()
        source = {"file": str(Path(from_file).resolve())}
    else:
        p = subprocess.run(["dispatch", "merge-bot-staging", "--repo", repo, "--day", day, "--json"], capture_output=True)
        if p.returncode != 0:
            die(f"dispatch merge-bot-staging --day {day} exited {p.returncode}: {p.stderr.decode(errors='replace')[:500]}", 3)
        raw = p.stdout
        source = {"command": f"dispatch merge-bot-staging --repo {repo} --day {day} --json"}
    start = raw.find(b"{")
    if start < 0:
        die(f"the stagings of {day} are not JSON", 3)
    answer = json.loads(raw[start:])
    if not isinstance(answer, dict) or not isinstance(answer.get("stagings"), list):
        die(f"the stagings of {day} have no list of stagings", 3)
    return answer, {"repo": repo, "day": day, "read_at": now(), "sha256": sha256_bytes(raw[start:]), **source}


def cmd_stagings(a) -> None:
    answer, read = read_stagings(a.repo, a.day, a.from_file)
    work = Path(a.work)
    write_json(work / f"stagings-{a.day}.json", {"read": read, "answer": answer})
    print(f"stagings {a.day}: {len(answer['stagings'])} read at {read['read_at']} sha256 {read['sha256']}")


def tester_of(s) -> str:
    # A release before the build tester's field gives none: its stagings are GitHub-tested.
    return s.get("tester") or "github"


def cmd_pick(a) -> None:
    work = Path(a.work)
    days = a.day or []
    if not days:
        die("pick needs --day, once for each day to read")
    stagings = []
    reads = []
    for day in days:
        kept = work / f"stagings-{day}.json"
        if not kept.exists():
            die(f"{kept} is missing: run `stagings --day {day}` first", 3)
        doc = read_json(kept)
        reads.append(doc["read"])
        stagings += doc["answer"]["stagings"]
    if a.staging:
        chosen = [s for s in stagings if s["id"] == a.staging]
        if len(chosen) != 1:
            die(f"staging {a.staging} is not in the stagings read ({len(chosen)} found)", 3)
        s = chosen[0]
    else:
        fits = [
            s for s in stagings
            if len(s.get("members") or []) == a.size and s.get("ended_at") and not s.get("half_of")
            and (a.tester == "any" or tester_of(s) == a.tester)
            and (not a.since or parse_time(s["started_at"]) > parse_time(a.since))
        ]
        if not fits:
            die(f"no ended first staging of {a.size} members with tester {a.tester} in {', '.join(days)}: nothing to judge", 3)
        s = sorted(fits, key=lambda x: x["started_at"])[-1 if a.newest else 0]
    problems = []
    if len(s.get("members") or []) != a.size:
        problems.append(f"it has {len(s.get('members') or [])} members, not {a.size}")
    if not s.get("ended_at"):
        problems.append("it has not ended")
    if a.since and parse_time(s["started_at"]) <= parse_time(a.since):
        problems.append(f"it started {s['started_at']}, not after --since {a.since}")
    if a.tester != "any" and tester_of(s) != a.tester:
        problems.append(f"its tester is {tester_of(s)}, not {a.tester}")
    for f in ("sha", "base_sha"):
        if not SHA_RE.match(s.get(f) or ""):
            problems.append(f"its {f} is not a commit")
    pick = {
        "picked_at": now(), "repo": a.repo, "size": a.size, "since": a.since, "tester": tester_of(s), "problems": problems,
        "staging": {k: s.get(k) for k in ("id", "group_id", "half_of", "sha", "base_sha", "tree", "started_at", "ended_at", "verdict")},
        "members": [{"number": m["number"], "head": m["head"]} for m in s.get("members") or []],
        "left": s.get("left") or [], "pushes": s.get("pushes") or [], "reads": reads,
    }
    write_json(work / "pick.json", pick)
    print(json.dumps({k: pick[k] for k in ("picked_at", "size", "tester", "problems")}))
    print(json.dumps(pick["staging"]))
    print("members", " ".join(f"#{m['number']}@{m['head'][:8]}" for m in pick["members"]))
    print("left", " ".join(f"#{l['number']}:{l['reason']}" for l in pick["left"]))
    if problems:
        sys.exit(3)


# ---------------------------------------------------------------- build service


def lrt_cmd(a, ref: str, log: Path, extra: list[str]) -> list[str]:
    return [a.lrt, "--ref", ref, "--owner", "engineering", "--project", "infra", "--title", a.title,
            "--out", str(log), "--tail", "40"] + extra


def launch_one(a, ref: str, name: str, logs: Path, extra: list[str], record: dict) -> dict:
    """One build-service Job, tried again only when nothing was submitted. Blocks until it ends."""
    env = dict(os.environ, LEGION_REMOTE_TEST_SRC_BUNDLE="off")
    for _ in range(3):
        # Number each try after every earlier try of this record, so a later call never writes over an earlier log.
        with lock:
            attempt = len(record.get("tries", [])) + 1
        log, client = logs / f"{name}.try{attempt}.log", logs / f"{name}.client{attempt}.log"
        t = {"try": attempt, "log": str(log), "client": str(client), "started_at": now()}
        with lock:
            record.setdefault("tries", []).append(t)
        with open(client, "w") as out:
            proc = subprocess.Popen(lrt_cmd(a, ref, log, extra), stdout=out, stderr=subprocess.STDOUT, env=env)
            # The run id is on the client's first line: record it as soon as it is there.
            while proc.poll() is None:
                text = client.read_text(errors="replace")
                if "run" not in t and (m := RUN_RE.search(text)):
                    with lock:
                        t["run"] = m.group(1)
                        if j := JOB_RE.search(text):
                            t["job"] = j.group(1)
                    a.save()
                time.sleep(10)
        text = client.read_text(errors="replace")
        with lock:
            t["client_exit"] = proc.returncode
            t["ended_at"] = now()
            if m := RUN_RE.search(text):
                t["run"] = m.group(1)
            if j := JOB_RE.search(text):
                t["job"] = j.group(1)
            if m := ARTIFACTS_RE.search(text):
                t["artifacts"] = m.group(1)
            podlog = log.read_text(errors="replace") if log.exists() else ""
            if m := EXIT_RE.findall(podlog):
                t["exit"] = int(m[-1])
        a.save()
        if "nothing was submitted" not in text:
            return t
        time.sleep(60)
    return t


# ---------------------------------------------------------------- query


def pod_script(kind: str, head: str, base: str, part: str, **more: str) -> str:
    text = (POD / "setup.sh").read_text() + "\n" + (POD / f"{kind}.sh").read_text()
    for key, value in {"HEAD": head, "BASE": base, "PART": part, **more}.items():
        text = text.replace(f"__{key}__", value)
    return text


def between(text: str, begin: str, end: str):
    m = re.search(rf"^{re.escape(begin)}$\n(.*?)^{re.escape(end)}$", text, re.S | re.M)
    return None if m is None else [l for l in m.group(1).splitlines() if l.strip()]


def cmd_query(a) -> None:
    commit, base = full_sha(a.commit, "--commit"), full_sha(a.base, "--base")
    work = Path(a.work) / "query" / commit[:12]
    logs = work / "logs"
    logs.mkdir(parents=True, exist_ok=True)
    state_path = work / "query-run.json"
    state = read_json(state_path) if state_path.exists() else {"commit": commit, "base": base}
    a.save = lambda: write_json(state_path, state)
    done = [t for t in state.get("tries", []) if t.get("exit") == 0]
    if not done or a.again:
        script = pod_script("query", commit, base, "query", NATIVE=a.native_platform, ARM=a.arm_platform)
        extra = ["--sh", script, "--artifacts", "/work/tmp/mbrout", "--class", "build-nosandbox-spot", "--cpus", "16",
                 "--mem", "64Gi", "--work-disk", "96Gi", "--deadline", "7200"]
        t = launch_one(a, commit, "query", logs, extra, state)
        a.save()
        if t.get("exit") != 0:
            die(f"the query Job {t.get('run')} ended with exit {t.get('exit')} (client {t.get('client_exit')}); see {t['log']}", 3)
        done = [t]
    t = done[-1]
    text = Path(t["log"]).read_text(errors="replace")
    lists = {k: between(text, f"MBR_BEGIN_TESTS_{k}", f"MBR_END_TESTS_{k}") for k in ("native", "arm", "neither")}
    tags = between(text, "MBR_BEGIN_TAGS", "MBR_END_TAGS")
    if any(v is None for v in lists.values()) or tags is None:
        die(f"the query log {t['log']} lacks a test list; the run is {t.get('run')}", 3)
    # The platforms of the split are the ones the pod's script named, read from its log, not from this call's flags.
    used = {arch: re.search(rf"^{var}=(\S+)$", text, re.M) for arch, var in (("amd64", "NATIVE"), ("arm64", "ARM"))}
    if not all(used.values()):
        die(f"the query log {t['log']} names no NATIVE= or ARM= platform; the run is {t.get('run')}", 3)
    state["platforms"] = {arch: m.group(1) for arch, m in used.items()}
    state["platforms_run"] = t.get("run")
    a.save()
    for k, v in lists.items():
        (work / f"tests-{k}.txt").write_text("".join(f"{l}\n" for l in v))
    (work / "tests-tags.tsv").write_text("".join(f"{l}\n" for l in tags))
    # The query files come from the run's stored artifacts.
    qdir = Path(a.query_dir)
    qdir.mkdir(parents=True, exist_ok=True)
    tarball = work / f"artifacts-{t.get('run')}.tar.gz"
    if not tarball.exists():
        if not t.get("artifacts"):
            die(f"the query run {t.get('run')} names no stored artifacts", 3)
        p = run(["gcloud", "storage", "cp", t["artifacts"], str(tarball)])
        if p.returncode != 0:
            die(f"cannot copy {t['artifacts']}: {p.stderr[:400]}", 3)
    with tarfile.open(tarball) as tf:
        for name in (f"{commit}.jsonl", f"{commit}.json"):
            member = next((m for m in tf.getmembers() if m.isfile() and Path(m.name).name == name), None)
            if member is None:
                die(f"{tarball} holds no {name}", 3)
            (qdir / name).write_bytes(tf.extractfile(member).read())
    record = read_json(qdir / f"{commit}.json")
    print(f"query run {t.get('run')} at {commit}: {json.dumps(record)}")
    print(f"tests: native {len(lists['native'])}, arm only {len(lists['arm'])}, neither {len(lists['neither'])}")
    for label in lists["neither"]:
        print(f"  no platform runs {label}")
    if record.get("commit") != commit or record.get("exit") != 0:
        sys.exit(3)


# ---------------------------------------------------------------- parts and launch


def cmd_parts(a) -> None:
    commit = full_sha(a.commit, "--commit")
    qwork = Path(a.work) / "query" / commit[:12]
    work = Path(a.work) / "train" / commit[:12]
    if (work / "parts.json").exists() and not a.force:
        die(f"{work / 'parts.json'} exists; pass --force to split again (only before any part started)")
    parts = []
    for arch, file in (("amd64", "tests-native.txt"), ("arm64", "tests-arm.txt")):
        labels = [l.strip() for l in (qwork / file).read_text().splitlines() if l.strip()]
        bad = [l for l in labels if not LABEL_RE.match(l)]
        if bad:
            die(f"{file} holds labels that --bazel refuses: {bad[:5]}")
        n = max(1, -(-len(labels) // a.part_size)) if labels else 0
        # Dealt round-robin, as the bot's plan deals them, so that no package fills one pod.
        for i in range(n):
            chunk = labels[i::n]
            name = f"{'t' if arch == 'amd64' else 'a'}{i + 1:02d}"
            (work / "parts").mkdir(parents=True, exist_ok=True)
            body = "".join(f"{l}\n" for l in chunk)
            (work / "parts" / f"{name}.txt").write_text(body)
            parts.append({"name": name, "arch": arch, "labels": len(chunk), "sha256": sha256_bytes(body.encode())})
    every = sorted(l for p in parts for l in (work / "parts" / f"{p['name']}.txt").read_text().split())
    if len(every) != len(set(every)):
        die("a label is in two parts")
    platforms = read_json(qwork / "query-run.json").get("platforms")
    write_json(work / "parts.json", {"commit": commit, "made_at": now(), "part_size": a.part_size, "parts": parts,
                                     "query_run": [t.get("run") for t in read_json(qwork / "query-run.json").get("tries", []) if t.get("exit") == 0][-1:],
                                     "compatibility_platforms": platforms,
                                     "run_as": "legion-remote-test --bazel (its Bazel flags, --config=ci): amd64 parts on its --bazel default class build-nosandbox-spot, arm64 parts with --arch arm64 on build-arm-spot"})
    print(f"{len(parts)} parts of at most {a.part_size} labels, {len(every)} labels: " + " ".join(f"{p['name']}={p['labels']}" for p in parts))


def cmd_launch(a) -> None:
    commit = full_sha(a.commit, "--commit")
    work = Path(a.work) / "train" / commit[:12]
    plan = read_json(work / "parts.json")
    if plan["commit"] != commit:
        die(f"parts.json is for {plan['commit']}, not {commit}")
    state_path = work / "runs.json"
    state = read_json(state_path) if state_path.exists() else {"commit": commit, "parts": {}}
    a.save = lambda: write_json(state_path, state)
    logs = work / "logs"
    logs.mkdir(parents=True, exist_ok=True)
    wanted = [p for p in plan["parts"] if not a.only or p["name"] in a.only]

    def settled(rec) -> bool:
        tries = rec.get("tries", [])
        # A part whose last Job got a run id but whose client stopped is not started again: read it with status.
        return bool(tries) and ("exit" in tries[-1] or ("run" in tries[-1] and "client_exit" not in tries[-1]))

    todo = []
    for p in wanted:
        rec = state["parts"].setdefault(p["name"], {"arch": p["arch"], "labels": p["labels"], "sha256": p["sha256"]})
        if settled(rec) and not (a.again and rec["tries"][-1].get("exit") not in (0, None)):
            continue
        todo.append(p)
    a.save()
    print(f"{now()} launching {len(todo)} of {len(wanted)} parts at {commit}, {a.max_jobs} at a time", flush=True)

    def one(p):
        labels = (work / "parts" / f"{p['name']}.txt").read_text().split()
        extra = []
        for l in labels:
            extra += ["--bazel", l]
        extra += ["--cpus", str(a.cpus), "--mem", a.mem, "--work-disk", a.work_disk, "--deadline", str(a.deadline)]
        if p["arch"] == "arm64":
            extra += ["--arch", "arm64"]
        t = launch_one(a, commit, p["name"], logs, extra, state["parts"][p["name"]])
        print(f"{now()} part {p['name']} run {t.get('run')} exit {t.get('exit')} client {t.get('client_exit')}", flush=True)

    with concurrent.futures.ThreadPoolExecutor(max_workers=a.max_jobs) as pool:
        for f in concurrent.futures.as_completed([pool.submit(one, p) for p in todo]):
            f.result()
    a.save()


def cmd_status(a) -> None:
    commit = full_sha(a.commit, "--commit")
    work = Path(a.work) / "train" / commit[:12]
    qwork = Path(a.work) / "query" / commit[:12]
    plan = read_json(work / "parts.json")
    state_path = work / "runs.json"
    state = read_json(state_path) if state_path.exists() else {"commit": commit, "parts": {}}
    expected = set()
    for file in ("tests-native.txt", "tests-arm.txt"):
        expected |= {l.strip() for l in (qwork / file).read_text().splitlines() if l.strip()}
    neither = [l.strip() for l in (qwork / "tests-neither.txt").read_text().splitlines() if l.strip()]
    covered: dict[str, list[str]] = {}
    train_runs, unknown, failed_parts = [], [], []
    rids = [((state["parts"].get(p["name"], {}).get("tries") or [{}])[-1]).get("run") for p in plan["parts"]]
    with concurrent.futures.ThreadPoolExecutor(max_workers=8) as pool:
        records = dict(zip([r for r in rids if r], pool.map(
            lambda r: gcs_cat(f"gs://theorem-build-io/out/legion/{r}/run-record.json"), [r for r in rids if r])))
    for p in plan["parts"]:
        rec = state["parts"].get(p["name"], {})
        tries = rec.get("tries", [])
        t = tries[-1] if tries else {}
        rid = t.get("run")
        if not rid:
            unknown.append(f"{p['name']}: not started")
            continue
        if "exit" not in t:
            # A part whose launch thread stopped has no exit in runs.json: its followed log has it, else the stored pod log.
            local = Path(t["log"]).read_text(errors="replace") if t.get("log") and Path(t["log"]).exists() else ""
            pod = local if EXIT_RE.findall(local) else gcs_cat(f"gs://theorem-build-io/out/legion/{rid}/pod.log")
            if pod and (m := EXIT_RE.findall(pod)):
                t["exit"] = int(m[-1])
        record_text = records.get(rid)
        if record_text is None:
            unknown.append(f"{p['name']}: run {rid} has no stored run record (exit {t.get('exit', 'not yet')})")
            continue
        try:
            record = json.loads(record_text)
        except ValueError:
            unknown.append(f"{p['name']}: run {rid}'s run record is not JSON")
            continue
        test_run = record.get("test_run") or {}
        labels = test_run.get("labels") or []
        if test_run.get("commit") != commit:
            unknown.append(f"{p['name']}: run {rid} tested {test_run.get('commit')!r}, not {commit}")
            continue
        want = set((work / "parts" / f"{p['name']}.txt").read_text().split())
        if set(labels) != want:
            unknown.append(f"{p['name']}: run {rid}'s record names {len(labels)} labels, the part {len(want)}")
        for l in labels:
            covered.setdefault(l, []).append(rid)
        train_runs.append(rid)
        if test_run.get("exit") not in (0, None):
            failed_parts.append(f"{p['name']}={rid} exit {test_run.get('exit')}")
    write_json(state_path, state)
    missing = sorted(expected - set(covered))
    twice = sorted(l for l, r in covered.items() if len(r) > 1)
    extra = sorted(set(covered) - expected)
    print(f"{now()} {len(train_runs)} of {len(plan['parts'])} parts have a run record at {commit}")
    print(f"tests in the query that a platform runs: {len(expected)}; covered {len(set(covered) & expected)}; missing {len(missing)}; twice {len(twice)}; outside the query {len(extra)}")
    print(f"tests no platform runs (no part can cover them): {len(neither)}")
    for u in unknown:
        print(f"UNREAD {u}")
    for f in failed_parts:
        print(f"PART_WITH_FAILURES {f}")
    for l in missing[:50]:
        print(f"MISSING {l}")
    for l in twice[:50]:
        print(f"TWICE {l} {covered[l]}")
    print("TRAIN_RUN_ARGS " + " ".join(f"--train-run {run_record_url(r)}" for r in train_runs))
    write_json(work / "train-runs.json", {"commit": commit, "read_at": now(), "runs": [run_record_url(r) for r in train_runs],
                                          "run_ids": train_runs, "missing": missing,
                                          "compatibility_platforms": plan.get("compatibility_platforms"), "run_as": plan.get("run_as"),
                                          "twice": twice, "outside": extra, "neither": neither, "unread": unknown})
    if unknown or missing or twice or extra or not train_runs:
        sys.exit(3)


# ---------------------------------------------------------------- 2b


def stagings_holding(stagings, pr: int, head: str):
    return [s for s in stagings if any(m.get("number") == pr and m.get("head") == head for m in s.get("members") or [])]


def plant_comment(pr: int, head: str, test: str, recorded_at: str) -> str:
    return (f"Planted break for rehearsal 2b of the merge bot (stage mode): #{pr} at `{head}` adds a failing test, "
            f"`{test}`. The group that holds #{pr} at this head must fail, and the bot must name #{pr} and `{test}`. "
            f"Recorded at {recorded_at}, before that group starts.")


def cmd_plant(a) -> None:
    head = full_sha(a.head, "--head")
    if not LABEL_RE.match(a.test):
        die(f"--test must be a full label //pkg:target, not {a.test!r}")
    work = Path(a.work)
    planted_path = work / "planted-2b.json"
    if planted_path.exists():
        die(f"{planted_path} exists: a planted break is recorded once")
    today = datetime.datetime.now(datetime.timezone.utc).date()
    for day in (today - datetime.timedelta(days=1), today):
        answer, read = read_stagings(a.repo, day.isoformat(), None)
        held = stagings_holding(answer["stagings"], a.pr, head)
        if held:
            die(f"a staging already holds #{a.pr} at {head[:12]} ({held[0]['id']}, started {held[0]['started_at']}): too late to plant it", 1)
    recorded_at = now()
    body = plant_comment(a.pr, head, a.test, recorded_at)
    planted = {"kind": "2b", "repo": a.repo, "pr": a.pr, "head": head, "expected_test": a.test,
               "recorded_at": recorded_at, "issue": a.issue, "comment_body": body, "comment": None}
    if a.post:
        p = run(["dispatch", "comment", "--issue", a.issue, "--body", body])
        planted["comment_output"] = (p.stdout + p.stderr)[-2000:]
        planted["comment_exit"] = p.returncode
        if m := re.search(r"comment[/=]([0-9a-f-]{36})", p.stdout + p.stderr):
            planted["comment"] = m.group(1)
    write_json(planted_path, planted)
    print(json.dumps({k: planted[k] for k in ("pr", "head", "expected_test", "recorded_at", "issue", "comment")}))
    if not a.post:
        print("not posted (no --post): the judge finds the planted break only in a comment on the issue")
    elif planted.get("comment_exit") != 0:
        die(f"dispatch comment exited {planted.get('comment_exit')}: {planted.get('comment_output')}", 3)


def cmd_wait(a) -> None:
    work = Path(a.work)
    planted = read_json(work / "planted-2b.json")
    pr, head = planted["pr"], planted["head"]
    since = datetime.datetime.fromisoformat(planted["recorded_at"].replace("Z", "+00:00"))
    deadline = time.time() + a.timeout
    while True:
        today = datetime.datetime.now(datetime.timezone.utc).date()
        found = []
        day = since.date()
        while day <= today:
            answer, _ = read_stagings(a.repo, day.isoformat(), None)
            found += stagings_holding(answer["stagings"], pr, head)
            day += datetime.timedelta(days=1)
        early = [s for s in found if datetime.datetime.fromisoformat(s["started_at"].replace("Z", "+00:00")) <= since]
        if early:
            die(f"staging {early[0]['id']} holds #{pr} at {head[:12]} and started {early[0]['started_at']}, not after the record {planted['recorded_at']}", 1)
        ended = [s for s in found if s.get("ended_at")]
        if ended:
            s = sorted(ended, key=lambda x: x["started_at"])[0]
            out = {"found_at": now(), "planted": planted,
                   "staging": {k: s.get(k) for k in ("id", "group_id", "half_of", "sha", "base_sha", "started_at", "ended_at", "verdict")},
                   "left": s.get("left") or [], "members": [{"number": m["number"], "head": m["head"]} for m in s.get("members") or []]}
            write_json(work / "staging-2b.json", out)
            print(json.dumps(out["staging"]))
            print("left", json.dumps(out["left"]))
            return
        if time.time() > deadline:
            die(f"no ended staging holds #{pr} at {head[:12]} by the deadline ({len(found)} started)", 3)
        print(f"{now()} {len(found)} staging(s) hold #{pr} at {head[:12]}, none ended; next read in {a.poll}s", flush=True)
        time.sleep(a.poll)


# ---------------------------------------------------------------- judge


def cmd_judge_build(a) -> None:
    """Build the judge on the build service at lane Checkers5's commit and copy the binary here: this
    pod runs no go build. The binary runs here, where the Dispatch, GitHub, bucket and audit-log reads
    have their credentials."""
    ref = full_sha(a.ref, "--ref")
    work = Path(a.work) / "judge-bin" / ref[:12]
    logs = work / "logs"
    logs.mkdir(parents=True, exist_ok=True)
    state_path = work / "build-run.json"
    state = read_json(state_path) if state_path.exists() else {"ref": ref}
    a.save = lambda: write_json(state_path, state)
    binary = work / "merge-bot-check"
    if not binary.exists():
        script = ("set -euo pipefail\nmkdir -p /work/tmp/mbrout\ncd packages/envoy\n"
                  "CGO_ENABLED=0 go build -trimpath -o /work/tmp/mbrout/merge-bot-check ./cmd/merge-bot-check\n"
                  "sha256sum /work/tmp/mbrout/merge-bot-check\n")
        t = launch_one(a, ref, "build", logs, ["--sh", script, "--artifacts", "/work/tmp/mbrout", "--deadline", "3600"], state)
        a.save()
        if t.get("exit") != 0 or not t.get("artifacts"):
            die(f"the judge build {t.get('run')} ended with exit {t.get('exit')}; see {t['log']}", 3)
        tarball = work / "artifacts.tar.gz"
        p = run(["gcloud", "storage", "cp", t["artifacts"], str(tarball)])
        if p.returncode != 0:
            die(f"cannot copy {t['artifacts']}: {p.stderr[:400]}", 3)
        with tarfile.open(tarball) as tf:
            member = next((m for m in tf.getmembers() if m.isfile() and Path(m.name).name == "merge-bot-check"), None)
            if member is None:
                die(f"{tarball} holds no merge-bot-check", 3)
            binary.write_bytes(tf.extractfile(member).read())
        binary.chmod(0o755)
    print(f"judge binary {binary} sha256 {sha256_bytes(binary.read_bytes())} built at {ref}")


def cmd_judge(a) -> None:
    if not os.environ.get("DISPATCH_TOKEN"):
        # merge-bot-check reads Dispatch over HTTP with DISPATCH_URL and DISPATCH_TOKEN; an agent session has
        # no token of its own, so run this command again under `dispatch proxy`, which gives the session's
        # credential, through dispatch-tcp.py's loopback port. judge-<name>.json keeps the judge's own exit.
        sock = Path(tempfile.mkdtemp(prefix="rehearsal2-dispatch-")) / "s"
        argv = ["dispatch", "proxy", "--socket", str(sock), "--", sys.executable, "-I", str(HERE / "dispatch-tcp.py"), "--",
                sys.executable, "-I", str(Path(__file__).resolve())] + sys.argv[1:]
        os.execvpe("dispatch", argv, dict(os.environ, DISPATCH_TOKEN_BROKER="1"))
    if not os.environ.get("GH_TOKEN"):
        die("GH_TOKEN is unset: the judge reads GitHub with it (GH_TOKEN=$(/opt/sami/bin/gh-app-token agent --owner cybermonklabs))")
    work = Path(a.work)
    args = [a.judge_bin, "build-shadow", "--repo", a.repo, "--group", full_sha(a.group, "--group")]
    if a.planted:
        args += ["--planted", full_sha(a.planted, "--planted")]
    runs = read_json(Path(a.train_runs))["runs"] if a.train_runs else []
    for r in runs:
        args += ["--train-run", run_record_url(r)]
    for flag in ("objects", "query_dir", "cluster", "project", "namespace", "principal"):
        if getattr(a, flag):
            args += [f"--{flag.replace('_', '-')}", getattr(a, flag)]
    record = work / f"judge-{a.name}-record.json"
    args += ["--record", str(record)] + (a.extra or [])
    started = now()
    p = run(args)
    result = {"name": a.name, "started_at": started, "ended_at": now(), "argv": args, "exit": p.returncode,
              "verdict": {0: "PASS", 1: "FAIL", 2: "BAD_ARGUMENTS", 3: "UNKNOWN"}.get(p.returncode, "OTHER"),
              "stdout": p.stdout, "stderr": p.stderr, "record": str(record) if record.exists() else None}
    write_json(work / f"judge-{a.name}.json", result)
    sys.stdout.write(p.stdout)
    sys.stderr.write(p.stderr)
    print(f"judge {a.name}: exit {p.returncode} ({result['verdict']}); kept in {work / f'judge-{a.name}.json'}")
    sys.exit(p.returncode)


# ---------------------------------------------------------------- main


def main() -> None:
    ap = argparse.ArgumentParser(prog="rehearsal2.py", description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--work", required=True, help="directory for every file the runner writes")
    ap.add_argument("--repo", default=REPO, help=f"owner/name (default {REPO})")
    ap.add_argument("--lrt", default=os.environ.get("LRT", LRT_DEFAULT), help="legion-remote-test.sh (default $LRT or %(default)s)")
    ap.add_argument("--title", default="INFRA-7964 rehearsal 2", help="the Jobs' session title")
    sub = ap.add_subparsers(dest="cmd", required=True)

    s = sub.add_parser("stagings", help="read and keep the stagings of a UTC day")
    s.add_argument("--day", required=True, help="YYYY-MM-DD, UTC")
    s.add_argument("--from-file", help="a saved answer of GET /api/v2/merge-bot/staging, in place of Dispatch")
    s.set_defaults(fn=cmd_stagings)

    s = sub.add_parser("pick", help="choose the 2a staging from the kept stagings")
    s.add_argument("--day", action="append", help="a day kept by `stagings`; repeat for more")
    s.add_argument("--size", type=int, required=True, help="the largest group size the deployment allows")
    s.add_argument("--tester", choices=("github", "build", "any"), default="build", help="the staging's tester (default build)")
    s.add_argument("--staging", help="this staging id, in place of the first that fits")
    s.add_argument("--newest", action="store_true", help="take the newest staging that fits, not the oldest")
    s.add_argument("--since", help="RFC 3339 time: take only a staging that started after it (the release's T0)")
    s.set_defaults(fn=cmd_pick)

    s = sub.add_parser("query", help="list //... at a commit on the build service; write the --query-dir files")
    s.add_argument("--commit", required=True)
    s.add_argument("--base", required=True, help="the staging's base_sha (setup fetches it)")
    s.add_argument("--query-dir", required=True)
    # The bot's build plan defaults to @rules_go//go/platform:linux_amd64, which Legion's Bazel refuses as
    # a platform at 99ad2770 ("does not provide PlatformInfo"); these are the repository's own platforms.
    s.add_argument("--native-platform", default="//bazel/remote:linux_x86_64")
    s.add_argument("--arm-platform", default="//bazel/remote:linux_arm64")
    s.add_argument("--again", action="store_true", help="start a new query Job even when one ended")
    s.set_defaults(fn=cmd_query)

    s = sub.add_parser("parts", help="split the query's tests into --bazel parts")
    s.add_argument("--commit", required=True)
    s.add_argument("--part-size", type=int, default=130)
    s.add_argument("--force", action="store_true")
    s.set_defaults(fn=cmd_parts)

    s = sub.add_parser("launch", help="run the parts on the build service")
    s.add_argument("--commit", required=True)
    s.add_argument("--max-jobs", type=int, default=1, help="Jobs at once (default 1)")
    s.add_argument("--only", action="append", help="only this part; repeat for more")
    s.add_argument("--again", action="store_true", help="start again each part whose last Job ended with no result")
    s.add_argument("--cpus", type=int, default=16)
    s.add_argument("--mem", default="64Gi")
    s.add_argument("--work-disk", default="96Gi")
    s.add_argument("--deadline", type=int, default=10800)
    s.set_defaults(fn=cmd_launch)

    s = sub.add_parser("status", help="read the parts' ends and run records; print the --train-run arguments")
    s.add_argument("--commit", required=True)
    s.set_defaults(fn=cmd_status)

    s = sub.add_parser("plant", help="2b: record the planted break before its group starts")
    s.add_argument("--pr", type=int, required=True)
    s.add_argument("--head", required=True)
    s.add_argument("--test", required=True, help="the planted failing test's full label")
    s.add_argument("--issue", default="INFRA-7964")
    s.add_argument("--post", action="store_true", help="post the record as a comment on --issue")
    s.set_defaults(fn=cmd_plant)

    s = sub.add_parser("wait", help="2b: wait for an ended staging that holds the planted head")
    s.add_argument("--poll", type=int, default=300, help="seconds between reads of Dispatch (default 300)")
    s.add_argument("--timeout", type=int, default=86400, help="seconds before UNKNOWN (default 86400)")
    s.set_defaults(fn=cmd_wait)

    s = sub.add_parser("judge-build", help="build merge-bot-check on the build service at a commit and copy it here")
    s.add_argument("--ref", required=True, help="the commit of lane Checkers5's judge, pushed")
    s.set_defaults(fn=cmd_judge_build)

    s = sub.add_parser("judge", help="run merge-bot-check build-shadow and keep its exit and output")
    s.add_argument("--name", required=True, help="name of this judgment's files (judge-<name>.json)")
    s.add_argument("--judge-bin", required=True, help="the merge-bot-check binary of lane Checkers5's branch")
    s.add_argument("--group", required=True, help="the 2a staging commit")
    s.add_argument("--planted", help="the 2b staging commit")
    s.add_argument("--train-runs", help="train-runs.json that `status` wrote")
    s.add_argument("--objects")
    s.add_argument("--query-dir")
    s.add_argument("--cluster")
    s.add_argument("--project")
    s.add_argument("--namespace")
    s.add_argument("--principal")
    s.add_argument("extra", nargs="*", help="more arguments for the judge, after --")
    s.set_defaults(fn=cmd_judge)

    a = ap.parse_args()
    Path(a.work).mkdir(parents=True, exist_ok=True)
    a.save = lambda: None
    a.fn(a)


if __name__ == "__main__":
    main()
