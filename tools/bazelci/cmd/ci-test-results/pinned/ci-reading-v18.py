#!/usr/bin/env python3
"""One reading of cybermonklabs/legion's CI and merge path over a window, printed as one markdown report.

Usage:
  ci-reading.py [--end 2026-12-04T05:00:00Z] [--days 7] [--seed 6469] [--sample-pr-runs 400]
  ci-reading.py --start 2026-12-07T04:00:00Z --merges 100 [...]   (a window counted in merges, INFRA-6469 R1)
                [--sample-minutes-runs 600] [--cache-dir DIR] [--log-dir DIR] [--skip-logs]
                [--floor 2500] [--graphql-floor 1000] [--extra-pr N ...] > reading.md

It reads GitHub only: REST through `gh api`, GraphQL through `gh api graphql`, never more than 4 calls at once.
It stops with exit 3 when the core budget (X-RateLimit-Remaining) or the GraphQL budget falls below its floor.
With --cache-dir, every REST answer is kept as <sha1(path)>.json, which is the layout of the INFRA-6469 review's
`ghc` cache, and every GraphQL batch as <sha1(query and variables)>.json. A second run reads the cache and
makes no call. Answers never expire, so a fresh reading of a recent window needs an empty directory.
Job logs are kept gzipped as <log-dir>/<job id>.log.gz (default <cache-dir>/logs), the layout of the review's
queue-churn/logs.

Methods (from the INFRA-6469 review's scripts; the report states each one where it prints it):
- The window holds runs created, pull requests merged and queue removals made in [start, end). By default
  start = end - days. With --start, the window starts there; with --merges N as well, it ends one second after
  the merge of the Nth pull request merged into main strictly after start (a pull request merged at start, the
  change's own, is in the window but not counted) (INFRA-6469 spec v45, R1), and the
  reading refuses (exit 4) while fewer than N have merged.
- The run listing is the review's runner-capacity listing: `actions/runs?created=a..b`, cut into 3-hour
  slices and halved while a slice holds more than the 1,000 runs that GitHub lists.
- Jobs: `runs/<id>/jobs?filter=latest` for attempt-1 runs and `filter=all` for later attempts. Re-run copies
  (the same name, start and end) are dropped. A job's runner-minutes are its seconds rounded up to a whole minute.
- Last push = the first `pull_request` workflow run on the PR's final head commit; green = the first
  successful `ci-ok` check run of a CI pull-request run on that commit; merge = `MergedEvent`; the merging
  merge-group run is the run whose head is the merge commit. Percentiles are nearest-rank.
- Critical path, from the `needs:` of the workflow files at each run's head (ci.yaml and each workflow it
  calls): from the verdict job (`ci-ok`) back to the latest-ending job it judges, then to the latest-ending
  declared predecessor, until a job declares none that ran.
- Every line whose figures depend on when the reading ran carries the words "at read time", so a replay of the
  same cohorts (`--runs-file`) compares equal on every other line.
"""
import argparse, collections, gzip, hashlib, json, math, os, random, re, subprocess, sys, threading, time
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timedelta, timezone

REPO = "cybermonklabs/legion"
R = f"repos/{REPO}/actions"
VERDICT = "ci-ok"                # the required check ci.yaml reports; `pr-title` is the other required check
SLICE = timedelta(hours=3)
LOOKBACK = timedelta(hours=24)   # merge-group runs before the window, for PRs merged early in it
FOLLOWS = 6                      # seconds: a job created within 0.1 min of another's end follows it
CONTROL_RUN = 45990383360        # printed: at its head, `dispatch-browser / shard (2)` needs only `binaries`
# Printed controls of jobs cancelled on their own: #6861's `test` (the deciding job of the failed_checks removal 6 s
# later), #6680's `envoy-go-build` (other jobs of its run ran on) and #6307's `daemon-go-race (leg 2)` (its own
# 75-min limit, the deciding job of the removal 1 s later), and #6057's `dispatch-browser / shard (3)`, a lost runner
# (concluded failure, `Initialize containers` cancelled, the runner's shutdown signal in its log).
CONTROL_CANCEL = (144773559520, 143634587585, 144788370169, 143030674554)
# Printed controls of the entry's own fault (dispatch://INFRA-7852/comment/bb854fa9-f684-4e17-980e-ec81e9f727f1): the
# deciding jobs of 10 failed_checks removals whose named failing test was right to fail on the entry's own change.
CONTROL_OWN = (141930077019, 142378006153, 140968436076, 140985736518, 142524175984, 144290698039, 144130830539,
               143095061705, 141652473534, 141411149000)
EVENT_CLASSES = ("pull_request", "merge_group", "push", "schedule", "other")
RUNNING = ("queued", "in_progress", "waiting", "pending", "requested")   # run states with no conclusion yet
Run = collections.namedtuple("Run", "id path event status conclusion created updated started attempt head_sha head_branch "
                                    "title")
Job = collections.namedtuple("Job", "id name conclusion created started completed stepend runner bad_steps attempt")


class Budget(Exception):
    pass


class ApiError(Exception):
    pass


def ts(s):
    """RFC3339 text -> epoch seconds; None for none."""
    if not s:
        return None
    return datetime.strptime(s[:19], "%Y-%m-%dT%H:%M:%S").replace(tzinfo=timezone.utc).timestamp()


def iso(t):
    if not isinstance(t, datetime):
        t = datetime.fromtimestamp(t, timezone.utc)
    return t.strftime("%Y-%m-%dT%H:%M:%SZ")


def pct(xs, q):
    """Nearest-rank percentile, as the review computed them."""
    xs = sorted(xs)
    if not xs:
        return None
    return xs[max(0, min(len(xs) - 1, math.ceil(q * len(xs)) - 1))]


def m1(x):
    return "n/a" if x is None else f"{x:,.1f}"


def p50_90(xs, scale=60.0):
    """'p50 / p90' of values in seconds, shown in minutes."""
    if not xs:
        return "n/a"
    return f"{m1(pct(xs, .5) / scale)} / {m1(pct(xs, .9) / scale)}"


# ---------------------------------------------------------------------------------------------- GitHub access
class GitHub:
    def __init__(self, cache_dir, floor, gql_floor):
        self.cache_dir, self.floor, self.gql_floor = cache_dir, floor, gql_floor
        self.sem = threading.Semaphore(4)
        self.lock = threading.Lock()
        self.rest_calls = self.rest_cached = self.gql_calls = self.gql_cached = self.gql_points = 0
        self.remaining = self.reset = self.gql_remaining = None
        self.times = {}   # kind -> [earliest, latest] time GitHub gave the answers read (a cached answer's file time)
        if cache_dir:
            os.makedirs(cache_dir, exist_ok=True)

    def stamp(self, kind, key):
        f = self._file(key)
        t = os.path.getmtime(f) if f and os.path.exists(f) else time.time()
        with self.lock:
            lo, hi = self.times.get(kind, (t, t))
            self.times[kind] = (min(lo, t), max(hi, t))

    def read_time(self, kind):
        lo, hi = self.times.get(kind, (None, None))
        return f"at read time, {iso(lo)} to {iso(hi)}" if lo else "at read time"

    def _file(self, key):
        return os.path.join(self.cache_dir, hashlib.sha1(key.encode()).hexdigest() + ".json") if self.cache_dir else None

    @staticmethod
    def _load(f):
        if f and os.path.exists(f) and os.path.getsize(f) > 0:
            with open(f) as fh:
                return json.load(fh)
        return None

    @staticmethod
    def _store(f, data, mode="w"):
        if f:
            tmp = f"{f}.tmp.{os.getpid()}.{threading.get_ident()}"
            with (gzip.open(tmp, "wb") if mode == "gz" else open(tmp, "w")) as fh:
                fh.write(data)
            os.replace(tmp, f)

    def rate_limit(self):
        """Read the core budget from /rate_limit, which costs no call."""
        p = subprocess.run(["gh", "api", "rate_limit"], capture_output=True, text=True)
        if p.returncode == 0:
            core = json.loads(p.stdout)["resources"]["core"]
            with self.lock:
                self.remaining, self.reset = core["remaining"], core["reset"]
        return self.remaining

    def _note_remaining(self, n):
        with self.lock:
            self.remaining = n
        if self.cache_dir:   # the ghc helper reads the same file
            self._store(os.path.join(self.cache_dir, ".remaining"), str(n))

    def _check_floor(self):
        if self.remaining is None or self.remaining < self.floor:
            self.rate_limit()   # the budget may have been reset since the last answer
        if self.remaining is not None and self.remaining < self.floor:
            raise Budget(f"the core budget is {self.remaining} calls, below the floor of {self.floor}; "
                         f"it resets at {iso(self.reset) if self.reset else 'an unknown time'}")

    def rest(self, path):
        f = self._file(path)
        d = self._load(f)
        if d is not None:
            with self.lock:
                self.rest_cached += 1
            return d
        status, err = None, ""
        for attempt in range(4):
            self._check_floor()
            with self.sem:
                p = subprocess.run(["gh", "api", "-i", path], capture_output=True, text=True)
            parts = re.split(r"\r?\n\r?\n", p.stdout, maxsplit=1)
            head, body = parts[0], (parts[1] if len(parts) > 1 else "")
            m = re.match(r"HTTP/\S+ (\d+)", head)
            status = int(m.group(1)) if m else None
            rem = re.search(r"(?im)^x-ratelimit-remaining:\s*(\d+)", head)
            with self.lock:
                self.rest_calls += 1
            if rem:
                self._note_remaining(int(rem.group(1)))
            if p.returncode == 0 and status == 200:
                d = json.loads(body)
                self._store(f, body)
                return d
            err = p.stderr.strip()[:200]
            if status in (403, 429) and self.remaining == 0:
                raise Budget("the core budget is spent")
            if status in (401, 403, 404, 410, 422):
                raise ApiError(f"HTTP {status} on {path}")
            time.sleep(5 * (attempt + 1))   # 5xx and timeouts
        raise ApiError(f"HTTP {status} on {path} after 4 tries: {err}")

    run = staticmethod(subprocess.run)   # the self-test replaces it with a fake gh
    escape_flag = None                   # whether this gh takes --allow-escape-sequences (read once)

    def log_args(self, job_id):
        """`gh api` for a job log. A log holds the terminal escapes of the tools it ran, and gh 2.98 refuses them
        unless it gets --allow-escape-sequences; an older gh has no such flag."""
        if self.escape_flag is None:
            p = self.run(["gh", "api", "--help"], capture_output=True)
            self.escape_flag = b"--allow-escape-sequences" in (p.stdout or b"") + (p.stderr or b"")
        return ["gh", "api"] + (["--allow-escape-sequences"] if self.escape_flag else []) + [f"{R}/jobs/{job_id}/logs"]

    def job_log(self, log_dir, job_id):
        """A job's log as a list of lines, from <log_dir>/<id>.log.gz or one call. None when GitHub has none (a
        404 or 410, remembered as <id>.err, as queue-churn/fetch_logs.py did). ApiError for any other refusal,
        such as gh refusing the log's escape sequences, so that it never reads as a gone log."""
        f = os.path.join(log_dir, f"{job_id}.log.gz") if log_dir else None
        if f and os.path.exists(f[:-7] + ".err"):
            return None
        if not (f and os.path.exists(f)):
            self._check_floor()
            with self.sem:
                p = self.run(self.log_args(job_id), capture_output=True)
            with self.lock:
                self.rest_calls += 1
                if self.remaining:
                    self.remaining -= 1   # the redirect hides the header; count the call
            if p.returncode != 0:
                said = (p.stderr or b"") + (p.stdout or b"")[:2000]
                if re.search(rb"HTTP 4(04|10)|BlobNotFound", said):
                    if f:
                        os.makedirs(log_dir, exist_ok=True)
                        self._store(f[:-7] + ".err", said[:4000].decode(errors="replace"))
                    return None
                raise ApiError(f"the log of job {job_id} was refused: {said[:200].decode(errors='replace').strip()}")
            if not f:
                return p.stdout.decode(errors="replace").splitlines()
            os.makedirs(log_dir, exist_ok=True)
            self._store(f, p.stdout, "gz")
        else:
            with self.lock:
                self.rest_cached += 1
        with gzip.open(f, "rt", errors="replace") as fh:
            return fh.read().splitlines()

    def graphql(self, query, cache=True, **variables):
        f = self._file("graphql\n" + query + "\n" + json.dumps(variables, sort_keys=True)) if cache else None
        d = self._load(f)
        if d is not None:
            with self.lock:
                self.gql_cached += 1
            return d
        args = ["gh", "api", "graphql", "-f", f"query={query}"]
        for k, v in variables.items():
            args += ["-F" if isinstance(v, int) else "-f", f"{k}={v}"]
        d = None
        for attempt in range(4):
            if self.gql_remaining is not None and self.gql_remaining < self.gql_floor:
                raise Budget(f"the GraphQL budget is {self.gql_remaining} points, below the floor of {self.gql_floor}")
            with self.sem:
                p = subprocess.run(args, capture_output=True, text=True)
            with self.lock:
                self.gql_calls += 1
            try:
                d = json.loads(p.stdout)
            except ValueError:
                d = None
            if d and d.get("data") is not None:
                rl = d["data"].get("rateLimit") or {}
                with self.lock:
                    self.gql_points += rl.get("cost", 0)
                    if "remaining" in rl:
                        self.gql_remaining = rl["remaining"]
                # NOT_FOUND names a number that is no pull request: a final answer. Anything else is retried.
                if all(e.get("type") == "NOT_FOUND" for e in d.get("errors") or []):
                    self._store(f, p.stdout)
                    return d
            time.sleep(5 * (attempt + 1))
        if d and d.get("data") is not None:
            return d   # partial answer: the caller reports each missing part as UNKNOWN
        raise ApiError(f"GraphQL failed after 4 tries: {p.stderr.strip()[:200]}")


def pmap(fn, items):
    with ThreadPoolExecutor(4) as ex:
        return list(ex.map(fn, items))


# ---------------------------------------------------------------------------------------------- runs and jobs
def slim_run(r):
    return Run(r["id"], sys.intern(r.get("path") or ""), sys.intern(r["event"]), r["status"], r["conclusion"],
               ts(r["created_at"]), ts(r["updated_at"]), ts(r.get("run_started_at")), r["run_attempt"],
               r["head_sha"], r.get("head_branch") or "", r.get("display_title") or "")


def list_runs(gh, start, end):
    """Every workflow run of the repository created in [start, end)."""
    def page(s, e, n):
        path = f"{R}/runs?created={iso(s)}..{iso(e)}&per_page=100&page={n}"
        d = gh.rest(path)
        gh.stamp("listing", path)
        return d

    def walk(s, e):
        d = page(s, e, 1)
        if d["total_count"] > 1000:
            mid = s + (e - s) / 2
            return walk(s, mid) + walk(mid, e)
        out, n = [], 1
        while True:
            out += [slim_run(r) for r in d["workflow_runs"]]
            if n * 100 >= d["total_count"] or not d["workflow_runs"]:
                return out
            n += 1
            d = page(s, e, n)

    slices, t = [], start
    while t < end:
        slices.append((t, min(t + SLICE, end)))
        t += SLICE
    runs = {}
    for part in pmap(lambda se: walk(*se), slices):
        for r in part:
            if start.timestamp() <= r.created < end.timestamp():
                runs[r.id] = r
    return runs


def list_mg_lookback(gh, start):
    """ci.yaml merge-group runs created in the day before the window (critical-path/list_runs.py's paths)."""
    def walk(a):
        b = a + SLICE - timedelta(seconds=1)
        out, n = [], 1
        while True:
            d = gh.rest(f"{R}/workflows/ci.yaml/runs?event=merge_group&created={iso(a)}..{iso(b)}&per_page=100&page={n}")
            out += [slim_run(r) for r in d["workflow_runs"]]
            if len(d["workflow_runs"]) < 100 or n * 100 >= d["total_count"]:
                return out
            n += 1
    slices = [start - LOOKBACK + i * SLICE for i in range(int(LOOKBACK / SLICE))]
    return {r.id: r for part in pmap(walk, slices) for r in part}


def jobs_of(gh, run):
    """The run's jobs, without the copies a re-run makes of unchanged jobs (runner-capacity/h.py, jobsdb.py)."""
    filt = "all" if run.attempt > 1 else "latest"
    small = gh._file(f"{R}/runs/{run.id}/jobs?filter={filt}&per_page=30&page=1")
    # GitHub sometimes answers 502 when it builds a large page; read it in pages of 30 (and again so, once cached)
    for per in ((30,) if small and os.path.exists(small) else (100, 30)):
        try:
            out, n = [], 1
            while True:
                d = gh.rest(f"{R}/runs/{run.id}/jobs?filter={filt}&per_page={per}&page={n}")
                for j in d["jobs"]:
                    steps = j.get("steps") or []
                    ends = [ts(s["completed_at"]) for s in steps if s.get("completed_at") and s.get("conclusion") != "skipped"]
                    out.append(Job(j["id"], j["name"], j["conclusion"], ts(j.get("created_at")), ts(j.get("started_at")),
                                   ts(j.get("completed_at")), max(ends) if ends else ts(j.get("completed_at")),
                                   j.get("runner_name"), tuple((s["name"], ts(s.get("started_at")), ts(s.get("completed_at")),
                                                                s.get("conclusion")) for s in steps
                                                               if s.get("conclusion") in ("failure", "timed_out", "cancelled")),
                                   j.get("run_attempt") or 1))
                if n * per >= d["total_count"] or not d["jobs"]:
                    break
                n += 1
            break
        except ApiError as e:
            if per == 100 and re.search(r"HTTP 50[24]", str(e)):
                continue
            raise
    if filt == "all":
        seen, kept = set(), []
        for j in out:
            k = (j.name, j.started, j.completed)
            if k not in seen:
                seen.add(k)
                kept.append(j)
        out = kept
    return out


def job_minutes(j):
    """Runner-minutes of one job: its seconds rounded up; 0 for a job that never got a runner."""
    if j.conclusion == "skipped" or j.started is None or j.completed is None:
        return 0
    sec = j.completed - j.started
    if sec <= 0 or (j.runner is None and sec < 1):
        return 0
    return math.ceil(sec / 60)


# ---------------------------------------------------------------------------------------------- critical path
# ci.yaml's CI_OK_EXEMPT at main 6fe28d84: used only for a run whose workflow files cannot be read at all.
EXEMPT_6FE28D84 = frozenset({"cancel-started", "changelog-fragments", "ci-ok", "dispatch-references", "pr-title",
                             "private-names"})


def ran_jobs(jobs):
    return [dict(name=j.name, family=j.name.split(" / ", 1)[0].strip(), c=j.created, s=j.started, e=j.completed,
                 se=j.stepend or j.completed) for j in jobs
            if j.conclusion != "skipped" and j.started and j.completed and j.created]


def parse_exempt(text):
    """CI_OK_EXEMPT's JSON list from ci.yaml's text (a quoted one-line list, or a block under `|`); an empty set
    when the file has no such list."""
    lines = text.splitlines()
    for i, l in enumerate(lines):
        if m := re.match(r"^(\s*)CI_OK_EXEMPT:\s*(.*)$", l):
            rest = m.group(2).strip()
            if rest[:1] in ("|", ">"):
                block = []
                for b in lines[i + 1:]:
                    if b.strip() and len(b) - len(b.lstrip()) <= len(m.group(1)):
                        break
                    block.append(b)
                rest = "\n".join(block)
            return frozenset(json.loads(rest.strip().strip("'\"")))
    return frozenset()


def parse_jobs(text):
    """Job id -> {name, needs, uses, timeout, steps} from a workflow file's top-level `jobs:` block (no YAML
    library: job ids sit at indent 2, their keys at indent 4, steps at indent 6 and step keys at indent 8; needs is
    a word, a [flow, list] or a block list; steps keep (name, timeout-minutes) when a step sets a number)."""
    jobs, cur, in_jobs, in_steps, lines, i = {}, None, False, False, text.splitlines(), 0
    num = lambda v: int(v) if re.fullmatch(r"\d+", v.strip("'\"")) else None
    while i < len(lines):
        l = lines[i]
        i += 1
        if not l.strip() or l.lstrip().startswith("#"):
            continue
        ind = len(l) - len(l.lstrip())
        if ind == 0:
            in_jobs, cur = bool(re.match(r"^jobs:\s*(#.*)?$", l)), None
            continue
        if in_jobs and ind == 2 and (m := re.match(r"^  ([A-Za-z0-9_-]+):\s*(#.*)?$", l)):
            cur, in_steps = jobs.setdefault(m.group(1), {"name": None, "needs": [], "uses": None, "timeout": None,
                                                         "steps": []}), False
            continue
        if not (in_jobs and cur is not None):
            continue
        if in_steps and ind in (6, 8) and (m := re.match(r"^\s*(- )?(name|timeout-minutes):\s*(.*?)\s*$", l)):
            if m.group(1) or not cur["steps"]:
                cur["steps"].append([None, None])
            val = re.sub(r"\s+#.*$", "", m.group(3))
            cur["steps"][-1][0 if m.group(2) == "name" else 1] = val.strip("'\"") if m.group(2) == "name" else num(val)
            continue
        if in_steps and ind == 6 and l.strip().startswith("- "):
            cur["steps"].append([None, None])
            continue
        if ind != 4 or not (m := re.match(r"^    ([A-Za-z0-9_-]+):\s*(.*?)\s*$", l)):
            continue
        key, val = m.group(1), re.sub(r"\s+#.*$", "", m.group(2))
        in_steps = key == "steps"
        if key == "timeout-minutes":
            cur["timeout"] = num(val)
        elif key in ("name", "uses"):
            cur[key] = val.strip("'\"")
        elif key != "needs":
            continue
        elif val.startswith("["):
            while "]" not in val and i < len(lines):
                val, i = val + re.sub(r"\s+#.*$", "", lines[i].strip()), i + 1
            cur["needs"] = [x.strip().strip("'\"") for x in val.strip().strip("[]").split(",") if x.strip()]
        elif val:
            cur["needs"] = [val.strip("'\"")]
        else:
            while i < len(lines) and (not lines[i].strip() or len(lines[i]) - len(lines[i].lstrip()) > 4):
                if (s := lines[i].strip()).startswith("- "):
                    cur["needs"].append(re.sub(r"\s+#.*$", "", s[2:]).strip().strip("'\""))
                i += 1
    return jobs


def time_limit_hit(job, graph):
    """'job limit N min' or 'step "<name>" limit N min' when the job's run time, or a failing step's, came within a
    minute of its own timeout-minutes in the workflow file at the run's head; None otherwise."""
    ids = graph.resolve(job.name) if graph else None
    if not ids or not job.started or not job.completed:
        return None
    d = graph.inner[ids[0]][ids[1]] if ids[1] else graph.top[ids[0]]
    if d.get("timeout") and job.completed - job.started >= d["timeout"] * 60 - 60:
        return f"job limit {d['timeout']} min"
    for name, st, en, _ in job.bad_steps:
        for tmpl, lim in d.get("steps") or []:
            if lim and tmpl and st and en and en - st >= lim * 60 - 60 and re.fullmatch(
                    ".+?".join(map(re.escape, re.split(r"\$\{\{.*?\}\}", tmpl))), name):
                return f'step "{name}" limit {lim} min'
    return None


class Graph:
    """The needs: graph of one head: ci.yaml's jobs and, under each job that calls a workflow, that file's jobs."""
    def __init__(self, top, inner, exempt):
        self.top, self.inner, self.exempt, self.memo = top, inner, exempt, {}

    @staticmethod
    def match(api, jobs):
        """The job id an Actions job name belongs to: its literal name or id, then a name with expressions in it,
        then a literal name or id with GitHub's matrix suffix, then a name that is one expression."""
        tiers = [[], [], [], []]
        for jid, d in jobs.items():
            name = d["name"]
            if name is None or "${{" not in name:
                lit = name or jid
                if api in (lit, jid):
                    tiers[0].append(jid)
                elif re.fullmatch(re.escape(lit) + r" \(.*\)", api):
                    tiers[2].append(jid)
            else:
                parts = re.split(r"\$\{\{.*?\}\}", name)
                if re.fullmatch(".+?".join(map(re.escape, parts)), api):
                    tiers[1 if "".join(parts).strip() else 3].append(jid)
                if api == jid:
                    tiers[0].append(jid)
        return next((t[0] for t in tiers if t), None)

    def resolve(self, name):
        if name not in self.memo:
            caller, _, inner = (p.strip() for p in name.partition(" / "))
            c = self.match(caller, self.top)
            i = self.match(inner, self.inner.get(c) or {}) if c and inner else None
            self.memo[name] = None if c is None or (inner and i is None) else (c, i)
        return self.memo[name]


def workflow_graphs(gh, heads):
    """Each head's Graph, from the workflow files at that commit: one GraphQL read of .github/workflows' entries per
    50 heads, one of each distinct file blob (cached by its blob id). None for a head whose ci.yaml was not read."""
    heads = sorted(set(heads))

    def trees(hs):
        q = 'query{repository(owner:"cybermonklabs",name:"legion"){' + " ".join(
            f'h{h}:object(oid:"{h}"){{... on Commit{{file(path:".github/workflows"){{object{{... on Tree{{entries{{name oid}}}}}}}}}}}}'
            for h in hs) + "} rateLimit{remaining cost}}"
        repo = gh.graphql(q)["data"].get("repository") or {}
        return {h: {e["name"]: e["oid"] for e in ((((repo.get(f"h{h}") or {}).get("file") or {}).get("object") or {})
                                                   .get("entries") or [])} for h in hs}
    entries = {}
    for got in pmap(trees, [heads[i:i + 50] for i in range(0, len(heads), 50)]):
        entries.update(got)
    texts = {}

    def blob(oid):
        q = f'query{{repository(owner:"cybermonklabs",name:"legion"){{object(oid:"{oid}"){{... on Blob{{text}}}}}} rateLimit{{remaining cost}}}}'
        return oid, ((gh.graphql(q)["data"].get("repository") or {}).get("object") or {}).get("text")
    ci = sorted({e["ci.yaml"] for e in entries.values() if e.get("ci.yaml")})
    texts.update(pmap(blob, ci))
    parsed = {b: parse_jobs(t) for b, t in texts.items() if t}
    called = sorted({e.get(d["uses"].rsplit("/", 1)[-1]) for e in entries.values() if e.get("ci.yaml") in parsed
                     for d in parsed[e["ci.yaml"]].values() if (d["uses"] or "").startswith("./.github/workflows/")} - {None})
    texts.update(pmap(blob, [b for b in called if b not in texts]))
    graphs, made = {}, {}
    for h, e in entries.items():
        b = e.get("ci.yaml")
        if b not in parsed:
            graphs[h] = None
            continue
        top = parsed[b]
        files = tuple(sorted((jid, e.get(d["uses"].rsplit("/", 1)[-1])) for jid, d in top.items()
                             if (d["uses"] or "").startswith("./.github/workflows/")))
        if (b, files) not in made:
            made[(b, files)] = Graph(top, {jid: parse_jobs(texts.get(fb) or "") for jid, fb in files},
                                     parse_exempt(texts[b]))
        graphs[h] = made[(b, files)]
    return graphs


def needs_of(ran, graph):
    """For each job that ran: (its declared predecessors that ran, those of them in its own called workflow), from
    the graph; None for a job the graph cannot place. A called job's predecessors are its caller's needs plus its
    own needs inside the called workflow; a job that needs a caller needs every job of that caller."""
    for j in ran:
        j["ids"] = graph.resolve(j["name"]) if graph else None
    by_caller = collections.defaultdict(list)
    for j in ran:
        if j["ids"]:
            by_caller[j["ids"][0]].append(j)
    out = {}
    for j in ran:
        if not j["ids"]:
            out[id(j)] = None
            continue
        c, i = j["ids"]
        outer = [x for n in graph.top[c]["needs"] for x in by_caller.get(n, [])]
        own = [x for x in by_caller.get(c, []) if x["ids"][1] in graph.inner[c][i]["needs"]] if i else []
        out[id(j)] = (outer + own, own)
    return out


def critical_path(run, ran, graph, declared):
    """The run's critical path, or None without a verdict job that ran. From the verdict (`ci-ok`) to the
    latest-ending job it judges (every job but those CI_OK_EXEMPT names, a missing list naming none) that ended
    before it, whenever the verdict was created; from there to the latest-ending declared predecessor, until a job
    declares none that ran. A job the graph cannot place goes to the latest-ending job that ended within 0.1 min
    before it was created, and the hop is counted. Returns the chain (first job first) and, in seconds: runner wait
    on the path, run created -> verdict completed, verdict tail and verdict wait."""
    exempt = graph.exempt if graph else EXEMPT_6FE28D84
    v = next((j for j in ran if j["name"] == VERDICT), None)
    judged = [j for j in ran if j is not v and not any(j["family"] == x or j["family"].startswith(x + " ") for x in exempt)]
    others = [j for j in judged if j["e"] <= (v or {}).get("e", 0)]
    if v is None or not others:
        return None
    last = max(others, key=lambda x: x["e"])
    chain, cur, guessed = [v, last], last, 0
    while True:
        d = declared.get(id(cur))
        if d is None:
            guessed += 1
            p = [x for x in judged if x is not cur and cur["c"] - FOLLOWS <= x["e"] <= cur["c"] + 2]
        else:
            p = [x for x in d[0] if x["e"] <= cur["c"] + 2]
        if not p:
            break
        cur = max(p, key=lambda x: x["e"])
        chain.append(cur)
    verdict_wait = max(0, v["s"] - last["e"])
    wait = verdict_wait + sum(max(0, j["s"] - j["c"]) for j in chain[1:])
    return dict(chain=[(j["name"], j["s"] - j["c"], j["e"] - j["s"]) for j in reversed(chain)], wait=wait,
                total=v["e"] - run.created, tail=v["e"] - last["e"], vwait=verdict_wait, late=v["s"] >= last["e"],
                guessed=guessed)


def family_work(ran, family, declared):
    """Longest chain of (job started -> last step's end) through the family's own needs: (its called workflow's),
    runner waits left out. A job the graph cannot place follows each job of its family that ended before it was
    created."""
    fam = [j for j in ran if j["family"] == family]
    memo = {}

    def longest(j):
        if id(j) not in memo:
            d = declared.get(id(j))
            ps = d[1] if d is not None else [p for p in fam if p is not j and p["e"] <= j["c"] + 2]
            memo[id(j)] = max(0, j["se"] - j["s"]) + max((longest(p) for p in ps if p is not j), default=0)
        return memo[id(j)]
    return max(longest(j) for j in fam)


def summarize(gh, run, unknown, detail, keep_fails=False, graph=None):
    """Read one run's jobs and keep only what the measures need."""
    try:
        jobs = jobs_of(gh, run)
    except ApiError as e:
        unknown.append((f"run {run.id}", f"its jobs could not be read ({e})"))
        return None
    got = [j for j in jobs if job_minutes(j) > 0 or (j.started and j.runner)]   # jobs that got a runner
    s = {"minutes": sum(job_minutes(j) for j in jobs), "ciok": None, "verdict": None,
         "waits": [max(0, j.started - j.created) for j in got if j.created],
         "last_ok": max((j.completed for j in jobs if j.completed and j.conclusion not in ("cancelled", "skipped")),
                        default=None)}
    for j in jobs:
        if j.name == VERDICT and j.completed and j.conclusion in ("success", "failure"):
            s["verdict"] = min(s["verdict"] or j.completed, j.completed)
            if j.conclusion == "success":
                s["ciok"] = max(s["ciok"] or 0, j.completed)
    if detail:
        ran = ran_jobs(jobs)
        if graph is None:
            unknown.append((f"run {run.id}", "its workflow files could not be read; its critical path went by "
                            "timestamps and main 6fe28d84's CI_OK_EXEMPT"))
        declared = needs_of(ran, graph)
        s["cp"] = critical_path(run, ran, graph, declared)
        s["started"] = len(got)
        s["families"] = {f: (family_work(ran, f, declared),
                             sum(job_minutes(j) for j in jobs if j.name.split(" / ", 1)[0].strip() == f))
                         for f in {j["family"] for j in ran}}
    if keep_fails:
        s["fails"] = [j for j in jobs if j.conclusion in ("failure", "timed_out", "cancelled")]
    return s


# ---------------------------------------------------------------------------------------------- failure logs
# From queue-churn/parse_logs.py: the failure signatures of one job log.
ANSI, TSRE = re.compile(r"\x1b\[[0-9;]*m"), re.compile(r"^\d{4}-\d\d-\d\dT[\d:.]+Z ?")
INFRA = [
    ("runner-lost", re.compile(r"lost communication with the server|The runner has received a shutdown signal|runner .* did not connect|The hosted runner encountered an error")),
    ("apt", re.compile(r"(Could not resolve|Failed to fetch|Temporary failure resolving).*(ubuntu|apt|archive)", re.I)),
    ("no-space", re.compile(r"No space left on device")),
    ("oom-137", re.compile(r"exit code 137|Killed\b.*signal 9|signal: killed")),
    ("registry", re.compile(r"toomanyrequests|rate limit exceeded|429 Too Many Requests|manifest unknown|error pulling image|failed to resolve source metadata|TLS handshake timeout", re.I)),
    ("network", re.compile(r"ECONNRESET|connection reset by peer|i/o timeout|502 Bad Gateway|503 Service Unavailable|504 Gateway|Could not resolve host|getaddrinfo|ETIMEDOUT|Connection timed out", re.I)),
    ("gh-api", re.compile(r"HTTP 5\d\d|gh: .*\(HTTP 5|API rate limit|secondary rate limit", re.I)),
    ("cache", re.compile(r"Failed to restore|Cache service responded with 5|Unable to reserve cache", re.I)),
]
CHEAP = ("rror", "fail", "Fail", "FAIL", "imeout", "timed out", "Killed", "killed", "exit code", "reset", "refused",
         "lost", "shutdown", "space", "429", "50", "resolve", "toomany", "rate limit")
AGG = ("Pass only when every leg passed", "Fail when a leg failed or the merged report holds a failed row")
NAMED_TESTS = ("go", "pw", "bun", "sh")   # signature kinds that name a failing test


FILE_TOKEN = re.compile(r"(?<![\w/.-])((?:[\w@.-]+/)+[\w@.-]+\.[A-Za-z]\w{0,5})\b")
RUNNER_ROOT = re.compile(r"/home/runner/work/[^/\s]+/[^/\s]+/")


def file_tokens(line):
    """Repository paths a line names (the runner's checkout root stripped), without dependencies' own files."""
    return [p for p in FILE_TOKEN.findall(RUNNER_ROOT.sub("", line)) if "node_modules" not in p
            and not p.startswith(("github.com/", "go/pkg/"))]


def log_signatures(raw):
    """The failure signatures of one job log, named tests first (go:, pw:, bun:, sh: a `*.test.*` script whose
    group ends in a non-zero exit), then the files the failures name: `test:` the failing bun test's own file,
    `file:` a file named in a failing script's FAIL line, in a failing bun test's output, or in the indented output
    around a Go `--- FAIL:` line (a path, `../` stripped, or a Go file's name)."""
    sigs, kinds, pending, files, recent = [], set(), [], [], collections.deque(maxlen=40)
    go_tail = False   # inside the indented output that follows a Go `--- FAIL:` line

    def go_files(line):
        line = RUNNER_ROOT.sub("", line)
        return ["file:" + re.sub(r"^(\.\./|\./)+", "", p) for p in file_tokens(line)] + \
               ["file:" + b for b in re.findall(r"(?<![\w/.-])([\w.-]+\.go):\d+", line)]
    for l in raw:
        l = ANSI.sub("", TSRE.sub("", l))
        recent.append(l)
        if go_tail and re.match(r"^(\t| {4})", l):
            files += go_files(l)
        else:
            go_tail = False
        if l.startswith("##[group]") and (m := re.match(r"^##\[group\](\S+\.test\.\w+): exit [1-9]", l)):
            sigs.append("sh:" + m.group(1))
            continue
        if re.match(r"^(##\[error\])?\s*FAIL: ", l):
            files += ["file:" + p for p in file_tokens(l)]
        if not ("FAIL" in l or "✘" in l or "(fail)" in l or "##[error]" in l or "panic" in l or "DATA RACE" in l
                or "canceled" in l or any(w in l for w in CHEAP)):
            continue
        if m := re.match(r"^=== FAIL: (\S+) (Test\S+)", l):
            sigs.append(f"go:{m.group(1)}:{m.group(2)}")
            go_tail = True
            continue
        if m := re.match(r"^--- FAIL: (\S+)", l):
            pending.append(m.group(1))
            go_tail = True
            files += [f for r in list(recent)[-16:-1] if re.match(r"^(\t| {4})", r) for f in go_files(r)]
            continue
        if m := re.match(r"^FAIL\s+(\S+)\s+\[build failed\]", l):
            sigs.append("gobuild:" + m.group(1).split("/", 3)[-1]); continue
        if m := re.match(r"^FAIL\s+(\S+/\S+)\s+(Test\S+)\s*$", l):
            sigs.append(f"go:{m.group(1).split('/', 3)[-1]}:{m.group(2)}"); continue
        if m := re.match(r"^FAIL\s+(\S+/\S+)(\s+[\d.]+s|\s+\(cached\))?\s*$", l):
            pkg = m.group(1).split("/", 3)[-1]
            sigs += [f"go:{pkg}:{t}" for t in pending] or [f"gopkg:{pkg}"]
            pending = []
            continue
        if "panic: test timed out" in l:
            sigs.append("gotimeout")
        if "✘" in l and (m := re.match(r"^\s*✘\s+\d+\s+\[(\S+)\]\s+›\s+(\S+?):\d+:\d+\s+›\s+(.*?)(\s+\(retry #\d+\))?\s+\([\d.]+m?s\)\s*$", l)):
            sigs.append(f"pw:{m.group(2)}:{m.group(3)[:120]}")
        if "(fail)" in l and (m := re.match(r"^\s*\(fail\)\s+(.*?)\s+\[[\d.]+m?s\]", l)):
            sigs.append("bun:" + m.group(1)[:140])
            for r in recent:
                if (at := re.search(r"\bat .*?\(?(\S+?\.\w+):\d+:\d+\)?\s*$", RUNNER_ROOT.sub("", r))) and \
                        "node_modules" not in at.group(1):
                    files.append("test:" + at.group(1).lstrip("("))
                else:
                    files += ["file:" + p for p in file_tokens(r)]
        if "##[error]vet:" in l or re.match(r"^##\[error\].*\.go:\d+:\d+: ", l):
            sigs.append("govet:" + re.sub(r":\d+:\d+:.*", "", l.replace("##[error]", "").replace("vet: ", "")))
        if re.search(r"exceeded the maximum execution time|has timed out after|timed out after \d+ minutes", l):
            kinds.add("timeout")
        if any(w in l for w in CHEAP):
            kinds.update("infra:" + name for name, rx in INFRA if rx.search(l))
    sigs += [f"go:?:{t}" for t in pending]
    # classify_fc.py's clean(): drop bare package lines when a test is named, and subtests
    named = [x for x in dict.fromkeys(sigs) if not x.startswith("gopkg:")] or list(dict.fromkeys(sigs))
    named = list(dict.fromkeys(x if not x.startswith("go:") else ":".join(x.split(":", 2)[:2] + [x.split(":", 2)[2].split("/")[0]])
                               for x in named))
    return named + [f for f in dict.fromkeys(files) if f not in named], sorted(kinds)


def deciding_job(fails, t):
    """queue-churn/fc_table.py: the first failing leaf job to complete; failing aggregator steps alone do not count;
    with none, the first job cancelled by 30 s after the removal."""
    cand = [j for j in fails if j.completed and j.name != VERDICT and not (j.bad_steps and all(s[0] in AGG for s in j.bad_steps))]
    hard = sorted((j for j in cand if j.conclusion in ("failure", "timed_out")), key=lambda j: j.completed)
    soft = sorted((j for j in cand if j.conclusion == "cancelled" and j.completed <= t + 30), key=lambda j: j.completed)
    return (hard or soft or [None])[0]


def classify_failed_checks(gh, log_dir, skip_logs, fc_rows, mg_fails, unknown, graphs, ctx=None):
    """Cause of each failed_checks removal (queue-churn/classify_fc.py's rules without its 25 hand-read overrides):
    priority-conflicts -> policy; a build or vet error -> the entry's own fault; a named test whose failure follows
    the entry's head (follows_head_decision) -> the entry's own fault; a named test that failed for 2 or
    more PRs over 12 h or more -> flaky; for 2 or more PRs inside 12 h -> several entries within 12 h (a fault on main);
    for this PR alone and merged later at the same head -> flaky; else the entry's own fault. Without a named test:
    a job that ran to its own timeout-minutes (job or failing step, within a minute, from the workflow file at the
    group's head) or whose log names a timeout -> cancelled by its own time limit; an infrastructure pattern in the
    log -> infrastructure; a cancelled job -> cancelled from outside."""
    jobs = {}
    for r in fc_rows:
        if r["job"]:
            jobs[r["job"].id] = (r["job"], r["pr"], r["group"])
    for pr, fails, run in mg_fails:   # every failing leaf job of every failed merge-group run feeds the recurrence count
        for j in fails:
            if j.conclusion in ("failure", "timed_out") and j.name != VERDICT and not (
                    j.bad_steps and all(s[0] in AGG for s in j.bad_steps)):
                jobs.setdefault(j.id, (j, pr, run))
    sig = {}
    if not skip_logs:
        def read(jid):
            try:
                raw = gh.job_log(log_dir, jid)
            except ApiError as e:
                return jid, str(e)   # refused, not gone
            return jid, (log_signatures(raw) if raw is not None else None)
        sig = dict(pmap(read, list(jobs)))
    occ = collections.defaultdict(list)
    for jid, (j, pr, run) in jobs.items():
        for s in (sig[jid][0] if isinstance(sig.get(jid), tuple) else []):
            occ[s].append((j.completed, pr, run))
    # First pass: what the entry's-own-fault rule reads for each removal on a named test, and per signature the PRs
    # whose removal is their own fault by a later push (rule (2)), which rule (1) does not count as other PRs.
    facts, own_by_push = {}, collections.defaultdict(set)
    for r in fc_rows if ctx and not skip_logs else []:
        sg = sig.get(r["job"].id) if r["job"] else None
        first = sg[0][0] if isinstance(sg, tuple) and sg[0] else None
        if first and first.split(":")[0] in NAMED_TESTS and r["job"].name.split(" / ")[0] != "priority-conflicts":
            x = facts[id(r)] = head_facts(gh, log_dir, r, first, ctx)
            if x and not x["passed_later"] and any(test_touched(s, x["changed"] or []) for s in sg[0]):
                own_by_push[first].add(r["pr"])
    for r in fc_rows:
        j = r["job"]
        sg = sig.get(j.id) if j else None
        if isinstance(sg, str):
            r["cause"] = "unknown: log not readable"
            unknown.append((f"PR {r['pr']}", f"failed_checks at {iso(r['t'])}: {sg}"))
            continue
        first = sg[0][0] if sg and sg[0] else None
        if j is None:
            r["cause"] = "unknown: no failing job in its group"
        elif j.name.split(" / ")[0] == "priority-conflicts":
            r["cause"] = "policy: priority-conflicts"
        elif skip_logs:
            r["cause"] = "flaky or not the entry's fault (merged later at the same head; logs not read)" \
                if r["same_head"] else "the entry's own fault or unknown (logs not read)"
        elif sg is None:
            r["cause"] = "log gone (unknown)"
            unknown.append((f"PR {r['pr']}", f"failed_checks at {iso(r['t'])}: the log of job {j.id} is gone "
                            "(GitHub answers 404)"))
        elif first and first.split(":")[0] in ("gobuild", "govet"):
            r["cause"] = "the entry's own fault (build or vet)"
        elif first and first.split(":")[0] in NAMED_TESTS:
            x = facts.get(id(r))
            why = follows_head_decision(r["same_head"], x["passed_later"], x["failed_again"], x["changed"], sg[0],
                                        counted_others(occ[first], r, own_by_push[first], ctx)) if x else None
            if why:
                r["cause"], r["evidence"] = "the entry's own fault (test)", why
                continue
            o = occ[first]
            prs, times = {p for _, p, _ in o}, sorted(t for t, _, _ in o)
            span = (times[-1] - times[0]) / 3600 if times else 0
            r["cause"] = ("flaky test" if len(prs) >= 2 and span >= 12 else "several entries within 12 h (a fault on main)"
                          if len(prs) >= 2 else "flaky test" if r["same_head"] else "the entry's own fault (test)")
        elif (lim := time_limit_hit(j, graphs.get(r["group"].head_sha) if r["group"] else None)) or \
                "timeout" in sg[1] or j.conclusion == "timed_out":
            r["cause"], r["limit"] = "cancelled by its own time limit", lim or "a timeout named in its log"
        elif any(k.startswith("infra:") for k in sg[1]):
            r["cause"] = "infrastructure"
        elif j.conclusion == "cancelled":
            r["cause"] = "cancelled from outside"
        else:
            r["cause"] = "unclassified" + (" (job timed out)" if j.conclusion == "timed_out" else "")
    return len(jobs), sum(1 for v in sig.values() if isinstance(v, tuple))


def log_or_none(gh, log_dir, job_id):
    try:
        return gh.job_log(log_dir, job_id)
    except ApiError:
        return None


def head_history(prs, runs):
    """PR number -> [(first seen, head sha)], sorted: each head's first pull_request run on the PR's branch, and the
    final head's."""
    first = collections.defaultdict(dict)
    for r in runs.values():
        if r.event == "pull_request":
            d = first[r.head_branch]
            d[r.head_sha] = min(d.get(r.head_sha, r.created), r.created)
    out = {}
    for n, p in prs.items():
        d = dict(first.get(p["branch"], {}))
        if p["head"] and p["push"]:
            d[p["head"]] = min(d.get(p["head"], p["push"]), p["push"])
        out[n] = sorted((t, s) for s, t in d.items())
    return out


def head_at(hist, t):
    return max((x for x in hist if x[0] <= t), default=(None, None))[1]


def test_touched(sig, files):
    """The changed files that are the failing test's own file or a file its failure names: the Playwright spec, the
    shell test script, the bun test's file (`test:`), or a file named in the failure's output (`file:`, which is how
    a Go test's own file shows: Go names a test by package and function only). Matched as far as the path goes."""
    kind, _, rest = sig.partition(":")
    if kind in ("pw", "sh"):
        name = rest.split(":", 1)[0]
    elif kind in ("test", "file"):
        name = rest
    else:
        return []
    name = re.sub(r"^(\.\./|\./)+", "", name)
    return [f for f in files if f == name or f.endswith("/" + name)]


def follows_head_decision(same_head, passed_later, failed_again, changed, sigs, others_failing):
    """The rule as a pure function, so --self-test can hold it. A named failing test is the entry's own fault when
    the entry did not merge at the failing head, the test did not pass later at that head, and either (2) a later
    push (up to its merge, or up to the window's end when it did not merge in the window) changed the failing test's
    own file or a file the failure names, or (1) the same test fails again at that head in another run and its
    signature fails at no other PR's head in the window (others_failing: those PRs, less the ones whose removal for
    this signature is their own fault by (2)). Anything else stays with the other rules."""
    if same_head or passed_later:
        return None
    touched = sorted({f for s in sigs for f in test_touched(s, changed or [])})
    if touched:
        return "a push after the failing head changed " + ", ".join(f"`{f}`" for f in touched[:3])
    if failed_again and not others_failing:
        return f"fails again at the same head (run {failed_again}) and at no other PR's head"
    return None


QUEUE_BASE = re.compile(r"gh-readonly-queue/[^/]+/pr-\d+-([0-9a-f]{40})")


def built_on(run, entry_heads, by_head):
    """Whether a merge-group run was built on top of one of the entry's groups. The queue names a group's branch
    gh-readonly-queue/<base branch>/pr-<n>-<sha>, where <sha> is the head commit of the group ahead of it in the
    queue (or the base branch's); the chain of those commits from the run reaches one of entry_heads."""
    m, seen = QUEUE_BASE.match(run.head_branch or ""), set()
    base = m.group(1) if m else None
    while base and base not in seen:
        if base in entry_heads:
            return True
        seen.add(base)
        ahead = by_head.get(base)
        m = QUEUE_BASE.match(ahead.head_branch or "") if ahead else None
        base = m.group(1) if m else None
    return False


def counted_others(occurrences, r, own_by_push, ctx):
    """The other PRs whose failure with the signature counts against rule (1): not the entry, not a PR whose removal
    for the signature is its own fault by (2), and not a merge group built on top of one of the entry's groups at its
    failing head, which carries the entry's own change."""
    n, g = r["pr"], r["group"]
    hist = ctx["hist"].get(n, [])
    h = head_at(hist, g.created) if g else None
    entry_heads = {x.head_sha for x in ctx["by_pr"].get(n, []) if head_at(hist, x.created) == h}
    return {p for _, p, run in occurrences if p != n and p not in own_by_push
            and not (run is not None and run.event == "merge_group" and built_on(run, entry_heads, ctx["by_head"]))}


COMMITS = """query($n:Int!){repository(owner:"cybermonklabs",name:"legion"){pullRequest(number:$n){
 commits(last:100){nodes{commit{oid parents{totalCount}}}}}} rateLimit{remaining cost}}"""


def head_facts(gh, log_dir, r, first, ctx):
    """What follows_head_decision needs for one removal, or None when the group or the PR's head H at the group's
    creation is unknown, or the PR merged at H: whether the test passed later at H, the run where it failed again at
    H (the PR's ci.yaml pull_request runs at H, its other merge-group runs while H was its head, other attempts of the
    group; the logs of their failing jobs of the same suite), and the files the PR's own pushes after H changed."""
    n, g, j = r["pr"], r["group"], r["job"]
    p = ctx["prs"].get(n)
    if not p or not g:
        return None
    hist = ctx["hist"].get(n, [])
    h = head_at(hist, g.created)
    if not h or r["same_head"]:
        return None
    fam = j.name.split(" / ")[0].strip()
    same_suite = lambda x: x.name.split(" / ")[0].strip() in (fam, fam + "-pr", fam.removesuffix("-pr"))
    others = [x for x in ctx["ci_by_sha"].get(h, [])] + \
             [x for x in ctx["by_pr"].get(n, []) if x.id != g.id and head_at(hist, x.created) == h]
    passed_later, failed_again = False, None
    for x in sorted(others, key=lambda x: x.created):
        s = ctx["mg_sum"].get(x.id)
        try:
            jobs = jobs_of(gh, x) if s is None or x.event != "merge_group" else None
        except ApiError:
            continue
        if jobs is None:   # a merge-group run already read: its failing jobs are kept; a pass shows as no failure
            fails = [y for y in s.get("fails") or [] if y.conclusion in ("failure", "timed_out")]
            if x.created > g.created and x.conclusion == "success":
                passed_later = True
        else:
            if x.created > g.created and any(y.name == j.name and y.conclusion == "success" for y in jobs):
                passed_later = True
            fails = [y for y in jobs if y.conclusion in ("failure", "timed_out")]
        for y in fails:
            if failed_again or not same_suite(y) or y.name == VERDICT:
                continue
            raw = log_or_none(gh, log_dir, y.id)
            if raw is not None and first in log_signatures(raw)[0]:
                failed_again = x.id
    for y in (ctx["mg_sum"].get(g.id) or {}).get("fails") or []:   # a re-run attempt of the group itself
        if not failed_again and y.id != j.id and y.name == j.name and y.attempt != j.attempt:
            raw = log_or_none(gh, log_dir, y.id)
            if raw is not None and first in log_signatures(raw)[0]:
                failed_again = g.id
    merged_by_end = p["merged"] is not None and p["merged"] < ctx["end"]
    target = p["head"] if merged_by_end else head_at(hist, ctx["end"])   # pushes after the window do not count
    changed = pushed_files(gh, n, h, target) if not passed_later and target and target != h else None
    return dict(passed_later=passed_later, failed_again=failed_again, changed=changed)


def pushed_files(gh, n, h, target):
    """Files the PR's own pushes after head h changed, up to head target: each non-merge commit's files, and a merge
    commit's files that are also among the PR's own (`pulls/N/files`), so that main's changes merged in do not count.
    When h or target is no longer among the PR's commits (a force push), the compare of h...target, held to the
    PR's own files (the compare lists a range's first 300 files)."""
    try:
        nodes = gh.graphql(COMMITS, n=n)["data"]["repository"]["pullRequest"]["commits"]["nodes"]
        oids = [c["commit"]["oid"] for c in nodes]
        own, page = set(), 1
        while True:
            fs = gh.rest(f"repos/{REPO}/pulls/{n}/files?per_page=100&page={page}")
            own |= {f["filename"] for f in fs}
            if len(fs) < 100 or page >= 30:
                break
            page += 1
        if h in oids and target in oids and oids.index(h) < oids.index(target):
            out = []
            for c in nodes[oids.index(h) + 1:oids.index(target) + 1]:
                fs = commit_files(gh, c["commit"]["oid"])
                out += fs if c["commit"]["parents"]["totalCount"] == 1 else [f for f in fs if f in own]
            return out
        return [f["filename"] for f in gh.rest(f"repos/{REPO}/compare/{h}...{target}").get("files") or []
                if f["filename"] in own]
    except ApiError:
        return None


def commit_files(gh, oid):
    """A commit's changed files, 300 a page up to 3,000; a merge commit's are its diff with its first parent, which
    holds what the merge brought in."""
    out, page = [], 1
    while True:
        fs = [f["filename"] for f in gh.rest(f"repos/{REPO}/commits/{oid}?page={page}").get("files") or []]
        out += fs
        if len(fs) < 300 or page >= 10:
            return out
        page += 1


# ---------------------------------------------------------------------------------------------- pull requests
SEARCH = """query($q:String!,$after:String){search(query:$q,type:ISSUE,first:100,after:$after){issueCount
 pageInfo{hasNextPage endCursor} nodes{... on PullRequest{number}}} rateLimit{remaining cost}}"""
EVENTS = """itemTypes:[ADDED_TO_MERGE_QUEUE_EVENT,REMOVED_FROM_MERGE_QUEUE_EVENT,MERGED_EVENT]){
 pageInfo{hasNextPage endCursor}
 nodes{__typename ... on AddedToMergeQueueEvent{createdAt}
  ... on RemovedFromMergeQueueEvent{createdAt reason actor{login}}
  ... on MergedEvent{createdAt commit{oid}}}}"""
PR_FIELDS = """fragment F on PullRequest{number state mergedAt baseRefName headRefName
 reviews(first:50, states:[APPROVED]){nodes{submittedAt commit{oid}}}
 timelineItems(first:100, """ + EVENTS + """
 commits(last:1){nodes{commit{oid checkSuites(first:40){nodes{workflowRun{event createdAt workflow{name}}
  ok:checkRuns(first:10, filterBy:{checkName:"ci-ok", checkType:ALL}){nodes{conclusion completedAt}}
  title:checkRuns(first:5, filterBy:{checkName:"pr-title", checkType:ALL}){nodes{conclusion completedAt}}}}}}}}"""
TL_MORE = """query($n:Int!,$after:String){repository(owner:"cybermonklabs",name:"legion"){pullRequest(number:$n){
 timelineItems(first:100, after:$after, """ + EVENTS + """}} rateLimit{remaining cost}}"""


MERGED = """query($q:String!,$after:String){search(query:$q,type:ISSUE,first:100,after:$after){issueCount
 pageInfo{hasNextPage endCursor} nodes{... on PullRequest{number mergedAt baseRefName}}} rateLimit{remaining cost}}"""


def merged_into_main(gh, start, until):
    """(merge time, number) of every PR merged into main in [start, until], by day slices, halved past 1,000."""
    def walk(a, b):
        q = f"repo:{REPO} is:pr is:merged base:main merged:{iso(a)}..{iso(b)}"
        got, after = {}, None
        while True:
            v = {"q": q} | ({"after": after} if after else {})
            s = gh.graphql(MERGED, cache=False, **v)["data"]["search"]
            if s["issueCount"] > 1000 and b - a > timedelta(minutes=10):
                mid = a + (b - a) / 2
                return walk(a, mid) | walk(mid, b)
            got.update({n["number"]: when(n["mergedAt"]) for n in s["nodes"]
                        if n and n.get("mergedAt") and n.get("baseRefName") == "main"})
            if not s["pageInfo"]["hasNextPage"]:
                return got
            after = s["pageInfo"]["endCursor"]

    slices, t = [], start
    while t < until:
        slices.append((t, min(t + timedelta(days=1), until)))
        t += timedelta(days=1)
    merged = {}
    for part in pmap(lambda ab: walk(*ab), slices):
        merged.update(part)
    return sorted((t, n) for n, t in merged.items())


def when(s):
    """RFC3339 text -> an aware UTC datetime."""
    return datetime.fromisoformat(s.replace("Z", "+00:00")).astimezone(timezone.utc)


def nth_merge_end(merges, start, n):
    """One second after the merge of the nth PR merged strictly after start (the change's own PR, merged at start,
    is not counted), or None while fewer have merged."""
    after = sorted((t, k) for t, k in merges if t > start)
    return after[n - 1][0] + timedelta(seconds=1) if len(after) >= n else None


def pr_numbers(gh, start):
    """Every PR updated since the window start (a queue event updates its PR), 6-hour slices, halved past 1,000."""
    def walk(a, b):
        q = f"repo:{REPO} is:pr updated:{iso(a)}..{iso(b)}"
        nums, after = set(), None
        while True:
            v = {"q": q} | ({"after": after} if after else {})
            s = gh.graphql(SEARCH, cache=False, **v)["data"]["search"]
            if s["issueCount"] > 1000 and b - a > timedelta(minutes=10):
                mid = a + (b - a) / 2
                return walk(a, mid) | walk(mid, b)
            nums.update(n["number"] for n in s["nodes"] if n)
            if not s["pageInfo"]["hasNextPage"]:
                return nums
            after = s["pageInfo"]["endCursor"]

    now = datetime.now(timezone.utc).replace(minute=0, second=0, microsecond=0) + timedelta(hours=2)
    slices, t = [], start
    while t < now:
        slices.append((t, min(t + timedelta(hours=6), now)))
        t += timedelta(hours=6)
    return set().union(*pmap(lambda ab: walk(*ab), slices))


def read_prs(gh, numbers, unknown):
    """Timeline, reviews, final head and its suites of each PR; batches of the numbers that share n // 10
    (GitHub answers 502 to larger batches of this query)."""
    buckets = collections.defaultdict(list)
    for n in sorted(numbers):
        buckets[n // 10].append(n)

    def batch(ns):
        parts = " ".join(f"p{n}:pullRequest(number:{n}){{...F}}" for n in ns)
        q = PR_FIELDS + ' query{repository(owner:"cybermonklabs",name:"legion"){' + parts + "} rateLimit{remaining cost}}"
        d = gh.graphql(q)
        gh.stamp("timelines", "graphql\n" + q + "\n{}")
        errs = {e.get("path", [None, None])[-1]: e.get("message") for e in d.get("errors") or []}
        out = {}
        for n in ns:
            pr = (d["data"].get("repository") or {}).get(f"p{n}")
            if pr is None:
                out[n] = errs.get(f"p{n}") or "GitHub returned no pull request"
                continue
            tl = pr["timelineItems"]
            events, after = list(tl["nodes"]), tl["pageInfo"]["endCursor"] if tl["pageInfo"]["hasNextPage"] else None
            while after:
                t2 = gh.graphql(TL_MORE, n=n, after=after)["data"]["repository"]["pullRequest"]["timelineItems"]
                events += t2["nodes"]
                after = t2["pageInfo"]["endCursor"] if t2["pageInfo"]["hasNextPage"] else None
            out[n] = slim_pr(pr, events)
        return out

    prs = {}
    for got in pmap(batch, list(buckets.values())):
        for n, v in got.items():
            if isinstance(v, str):
                unknown.append((f"PR {n}", f"cannot be read: {v}"))
            else:
                prs[n] = v
    return prs


def suite_times(commit):
    """(last push, first green ci-ok of a CI pull-request run, first green pr-title) of one commit's suites."""
    push, green, title = [], [], []
    for s in commit["checkSuites"]["nodes"]:
        wr = s.get("workflowRun") or {}
        if wr.get("event") != "pull_request":
            continue
        push.append(ts(wr["createdAt"]))
        title += [ts(c["completedAt"]) for c in s["title"]["nodes"] if c["conclusion"] == "SUCCESS" and c["completedAt"]]
        if (wr.get("workflow") or {}).get("name") == "CI":
            green += [ts(c["completedAt"]) for c in s["ok"]["nodes"] if c["conclusion"] == "SUCCESS" and c["completedAt"]]
    return min(push, default=None), min(green, default=None), min(title, default=None)


def slim_pr(pr, events):
    commits = pr["commits"]["nodes"]
    commit = commits[0]["commit"] if commits else {"oid": None, "checkSuites": {"nodes": []}}
    push, green, title = suite_times(commit)
    ev = sorted(((ts(e["createdAt"]), e["__typename"], (e.get("reason") or "").lower() or None,
                  (e.get("actor") or {}).get("login"), (e.get("commit") or {}).get("oid"))
                 for e in events if e.get("createdAt")), key=lambda e: e[0])
    approvals = {}   # head -> its first approving review
    for r in pr["reviews"]["nodes"]:
        oid = (r.get("commit") or {}).get("oid")
        if r["submittedAt"] and oid:
            approvals[oid] = min(approvals.get(oid, ts(r["submittedAt"])), ts(r["submittedAt"]))
    return {"state": pr["state"], "merged": ts(pr["mergedAt"]), "head": commit["oid"], "base": pr["baseRefName"],
            "branch": pr["headRefName"], "push": push, "green": green, "title": title, "approvals": approvals,
            "events": ev}


HEAD_FIELDS = """fragment H on Commit{oid checkSuites(first:40){nodes{workflowRun{event createdAt workflow{name}}
  ok:checkRuns(first:10, filterBy:{checkName:"ci-ok", checkType:ALL}){nodes{conclusion completedAt}}
  title:checkRuns(first:5, filterBy:{checkName:"pr-title", checkType:ALL}){nodes{conclusion completedAt}}}}}"""


def first_ready(gh, prs, numbers):
    """Each PR's first ready head: the head, of any push, whose latest of (first approving review on it, first
    green ci-ok, first green pr-title) is earliest. Approved heads other than the final one are read by GraphQL."""
    heads = sorted({h for n in numbers for h in prs[n]["approvals"] if h != prs[n]["head"]})

    def batch(hs):
        q = HEAD_FIELDS + ' query{repository(owner:"cybermonklabs",name:"legion"){' + " ".join(
            f'h{h}:object(oid:"{h}"){{...H}}' for h in hs) + "} rateLimit{remaining cost}}"
        repo = gh.graphql(q)["data"].get("repository") or {}
        return {h: suite_times(repo[f"h{h}"]) for h in hs if repo.get(f"h{h}")}
    checks = {}
    for got in pmap(batch, [heads[i:i + 10] for i in range(0, len(heads), 10)]):
        checks.update(got)
    for n in numbers:
        p = prs[n]
        cand = []
        for h, appr in p["approvals"].items():
            _, green, title = (p["push"], p["green"], p["title"]) if h == p["head"] else checks.get(h, (None, None, None))
            if green and title:
                cand.append((max(appr, green, title), h))
        p["ready"] = min(cand) if cand else None


# ---------------------------------------------------------------------------------------------- measures
def mg_by_pr(mg_runs):
    by = collections.defaultdict(list)
    for r in mg_runs.values():
        if m := re.match(r"gh-readonly-queue/main/pr-(\d+)-", r.head_branch):
            by[int(m.group(1))].append(r)
    return by


def merged_split(prs, mg_runs, mg_sum, start, end, unknown):
    """Last push -> merge of each PR merged into main in the window, cut at monotone points (a later point never
    precedes an earlier one, so the parts add up to the total). PRs merged into other branches are only counted."""
    by_pr, by_sha = mg_by_pr(mg_runs), {r.head_sha: r for r in mg_runs.values()}
    parts = {k: [] for k in ("own CI: last push -> first green ci-ok", "green -> first enqueue at the final head",
                             "wait for a build slot: last enqueue -> first merge-group run of that entry",
                             "earlier queue rounds and rebuilds", "the merge-group run that merged",
                             "ci-ok -> merged")}
    times = {k: [] for k in ("last enqueue -> merge", "first enqueue (any head) -> merge",
                             "first ready head -> merge")}
    totals, merged, elsewhere, ready_not_final = [], [], [], 0
    for n, p in sorted(prs.items()):
        if p["merged"] is None or not start.timestamp() <= p["merged"] < end.timestamp():
            continue
        if p["base"] != "main":
            elsewhere.append(n)
            continue
        merged.append(n)
        me = next((e for e in p["events"] if e[1] == "MergedEvent"), None)
        t_merge = me[0] if me else p["merged"]
        enq = [e[0] for e in p["events"] if e[1] == "AddedToMergeQueueEvent" and e[0] <= t_merge]
        if enq:
            times["last enqueue -> merge"].append(t_merge - enq[-1])
            times["first enqueue (any head) -> merge"].append(t_merge - enq[0])
        if p.get("ready"):
            times["first ready head -> merge"].append(max(0, t_merge - p["ready"][0]))
            ready_not_final += p["ready"][1] != p["head"]
        why = None
        run = by_sha.get(me[4]) if me and me[4] else None
        if p["push"] is None:
            why = "no pull_request run on its final head"
        elif p["green"] is None:
            why = "no green ci-ok on its final head"
        elif not enq:
            why = "no enqueue before its merge"
        elif run is None:
            why = "no merge-group run whose head is its merge commit"
        elif (mg_sum.get(run.id) or {}).get("ciok") is None:
            why = f"the ci-ok of its merging run {run.id} was not read"
        if why:
            unknown.append((f"PR {n}", f"merged, left out of the split: {why}"))
            continue
        first_enq = next((t for t in enq if t >= p["push"]), enq[-1])
        first_mg = min((r.created for r in by_pr[n] if r.created >= enq[-1]), default=run.created)
        pts = [p["push"], p["green"], first_enq, enq[-1], first_mg, run.created, mg_sum[run.id]["ciok"], t_merge]
        for i in range(1, len(pts)):
            pts[i] = max(pts[i], pts[i - 1])
        d = [pts[i + 1] - pts[i] for i in range(7)]
        for k, v in zip(parts, (d[0], d[1], d[3], d[2] + d[4], d[5], d[6])):
            parts[k].append(v)
        totals.append(pts[-1] - pts[0])
    return merged, elsewhere, parts, totals, times, ready_not_final


def push_times(prs, runs):
    """PR number -> sorted push times: the first pull_request run of each head on its branch (listed runs), and its
    final head's first run."""
    first_seen = collections.defaultdict(dict)
    for r in runs.values():
        if r.event == "pull_request":
            d = first_seen[r.head_branch]
            d[r.head_sha] = min(d.get(r.head_sha, r.created), r.created)
    return {n: sorted(set(first_seen.get(p["branch"], {}).values()) | ({p["push"]} if p["push"] else set()))
            for n, p in prs.items()}


def removals(prs, runs, mg_runs, start, end):
    """Every RemovedFromMergeQueueEvent in the window, with the review's classes (queue-churn/removals.py).
    A push is the first pull_request run of a new head on the PR's branch (listed runs), or its final head's."""
    all_pushes = push_times(prs, runs)
    by_pr = mg_by_pr(mg_runs)
    rows = []
    for n, p in prs.items():
        pushes = all_pushes[n]
        pushed = lambda a, b: any(a < x <= b for x in pushes)
        ev = p["events"]
        for i, (t, typ, reason, actor, _) in enumerate(ev):
            if typ != "RemovedFromMergeQueueEvent" or not start.timestamp() <= t < end.timestamp():
                continue
            readd = next((e[0] for e in ev[i + 1:] if e[1] == "AddedToMergeQueueEvent"), None)
            same = readd is not None and not pushed(t, readd)
            jump = readd is not None and readd - t <= 600 and any(readd <= r.created <= readd + 180 for r in by_pr[n])
            push_near = any(t - 180 <= x <= t + 120 for x in pushes)
            merged_same = p["merged"] is not None and p["merged"] > t and p["push"] is not None and p["push"] <= t
            group = max((r for r in by_pr[n] if r.created <= t), key=lambda r: r.created, default=None)
            rows.append(dict(pr=n, t=t, reason=reason, actor=actor, readd_same_head=same, jump=jump,
                             app_unchanged=reason == "manual" and (actor or "").startswith("legion-") and not push_near
                             and (same or merged_same),
                             same_head=merged_same, merged=p["merged"] is not None and p["merged"] > t, group=group))
    return rows


def queued_at_end(prs, end):
    out = []
    for n, p in prs.items():
        last = [e for e in p["events"] if e[0] < end.timestamp() and e[1] in
                ("AddedToMergeQueueEvent", "RemovedFromMergeQueueEvent", "MergedEvent")]
        if last and last[-1][1] == "AddedToMergeQueueEvent":
            out.append((end.timestamp() - last[-1][0], n))
    return sorted(out, reverse=True)


def cancelled_jobs(mg, mg_sum, prs, runs, graphs, deciding, lost, pushes):
    """Every job of a merge-group run that ended `cancelled` on its own, whatever the run concluded (re-run attempts'
    copies left out): (a) another job of the run that was not cancelled ended more than 60 s after it, or (b) the
    PR's next removal is failed_checks and this job decided it. A cancellation where every other unfinished job of
    the run was cancelled within 60 s of it, with neither, is the run cancelled as a whole and only counted. With
    its replacement: a workflow_dispatch run of ci.yaml on the same gh-readonly-queue/ branch at the same head whose
    run name (ci.yaml's run-name, dispatch://INFRA-7797 R2) names `replaces-run` = that run and `job` = the job's
    ci.yaml id, its caller's, or `changes`; and the entry's next removal, if any. The two exceptions the root's R2
    names, a lost runner of the verdict job `ci-ok` and a cancelled `pr-title`, are printed again with their removal
    and the count of same-head re-entries after it (an enqueue with no push between)."""
    exceptions, by_pr = [], mg_by_pr(mg)
    dispatches = collections.defaultdict(list)
    for r in runs.values():
        if r.event == "workflow_dispatch" and r.path.endswith("/ci.yaml") and r.head_branch.startswith("gh-readonly-queue/"):
            dispatches[(r.head_branch, r.head_sha)].append(r)
    rows, gaps, whole, other, inf = [], [], 0, 0, float("inf")
    for i, r in sorted(mg.items()):
        if i not in mg_sum:
            continue
        n = int(m.group(1)) if (m := re.match(r"gh-readonly-queue/main/pr-(\d+)-", r.head_branch)) else None
        removals_of = [(t, why) for t, typ, why, _, _ in (prs.get(n) or {}).get("events", [])
                       if typ == "RemovedFromMergeQueueEvent"]
        cancelled = [j for j in mg_sum[i].get("fails") or [] if j.completed and j.attempt >= r.attempt
                     and (j.conclusion == "cancelled" or j.id in lost)]
        last_ok = mg_sum[i].get("last_ok") or -inf
        g = graphs.get(r.head_sha)
        for j in cancelled:
            rem = next(((t, why) for t, why in removals_of if t >= j.completed), None)
            decided = (rem is not None and rem[1] == "failed_checks" and rem[0] - j.completed <= 900 and rem[0] < min(
                (x.created for x in by_pr.get(n, []) if x.created > j.completed), default=inf))
            kind = ("lost runner of the verdict job" if j.name == VERDICT and j.id in lost and decided else
                    "cancelled `pr-title`" if j.name.split(" / ")[0].strip() == "pr-title" and j.conclusion == "cancelled"
                    and decided else None)
            if kind:
                # Re-entries count from this removal to the PR's next removal or next push, whichever comes first.
                until = min([x for x in pushes.get(n, []) if x > rem[0]] + [t for t, _ in removals_of if t > rem[0]],
                            default=inf)
                again = sum(1 for t, typ, *_ in (prs.get(n) or {}).get("events", [])
                            if typ == "AddedToMergeQueueEvent" and rem[0] < t < until)
                exceptions.append([r.id, f"#{n}", f"`{j.name}` ({j.id})", iso(j.completed), kind,
                                   f"{rem[1]} at {iso(rem[0])}" if rem else "none", again if rem else "n/a",
                                   "passes" if rem and again == 1 else "FAILS (needs exactly 1)"])
            a = last_ok > j.completed + 60
            b = rem is not None and rem[1] == "failed_checks" and deciding.get((n, rem[0])) == j.id
            if not (a or b):
                if last_ok < j.completed and all(x.completed <= j.completed + 60 for x in cancelled
                                                 if x is not j and x.completed >= j.completed):
                    whole += 1
                else:
                    other += 1
                continue
            ids = {"changes", j.name.split(" / ", 1)[0].strip()} | set((g.resolve(j.name) or ()) if g else ())
            rep = min((x for x in dispatches[(r.head_branch, r.head_sha)] if x.created >= j.completed
                       and str(r.id) in x.title and any(re.search(rf"\b{re.escape(k)}\b", x.title) for k in ids if k)),
                      key=lambda x: x.created, default=None)
            if rep:
                gaps.append((rep.created - j.completed) / 60)
            rows.append([r.id, f"#{n}", f"`{j.name}` ({j.id})", iso(j.completed), r.conclusion or r.status,
                         ("(a) and (b)" if a and b else "(a)" if a else "(b)") + (", lost runner" if j.id in lost else ""),
                         f"{m1(gaps[-1])} min (run {rep.id})" if rep else "none",
                         f"{rem[1]} at {iso(rem[0])}" if rem else "none"])
    ctl = [next((" | ".join(map(str, x)) for x in rows if x[2].endswith(f"({c})")), f"job {c} missing from the table")
           for c in CONTROL_CANCEL]
    return ["## Jobs cancelled on their own in merge-group runs", "",
            f"{len(rows)} jobs in {len({x[0] for x in rows})} runs ended `cancelled` on their own, or lost their runner "
            "(concluded `failure` with no failing step and the runner's shutdown signal in the log; "
            f"{sum(1 for x in rows if 'lost runner' in x[5])} of them): (a) another job of "
            "the run that was not cancelled ended more than 60 s after it, or (b) the PR's next removal is "
            "`failed_checks` and this job decided it. Left out: "
            f"{whole:,} cancellations of a run as a whole (every other unfinished job of the run cancelled within 60 s, "
            f"with neither (a) nor (b)) and {other:,} other cancellations with neither (a) nor (b). Replacement: a "
            "`workflow_dispatch` run of `ci.yaml` on the same `gh-readonly-queue/` branch at the same head whose run "
            "name names `replaces-run` = that run and `job` = the job's id, its caller's or `changes` "
            f"(dispatch://INFRA-7797 R2). Job end -> replacement created: p50 / p90 {m1(pct(gaps, .5))} / "
            f"{m1(pct(gaps, .9))} min (n={len(gaps)}; {len(rows) - len(gaps)} with none).", ""] + \
        table(["Run", "PR", "Job", "Ended", "Run concluded", "Why listed", "Replacement run", "Entry's next removal"],
              rows) + ["", "Controls (#6861 `test`, #6680 `envoy-go-build`, #6307 `daemon-go-race (leg 2)`, "
                           "#6057's lost runner):", ""] + \
        [f"- {c}" for c in ctl] + ["", f"The two exceptions the root's R2 names, each its own row whatever (a) and "
                                   f"(b) say: a confirmed lost runner of `{VERDICT}`, and a cancelled `pr-title` that "
                                   "the removal it decided follows: the PR's next removal is `failed_checks`, within "
                                   "15 min and before the PR's next merge-group run. Each needs exactly one "
                                   f"same-head re-entry (an enqueue before the PR's next push) after that removal: "
                                   f"{len(exceptions)} in the window.", ""] + \
        (table(["Run", "PR", "Job", "Ended", "Exception", "Next removal", "Same-head re-entries", "Check"], exceptions)
         + [""] if exceptions else [])


def event_class(ev):
    return ev if ev in EVENT_CLASSES else "other"


def minutes_strata(runs, total, seed):
    """Seeded sample of the runs other than merge groups, by stratum (event, workflow, conclusion). Each stratum
    gets runs in proportion to its summed run wall time (at least one), so the big strata are read most."""
    strata = collections.defaultdict(list)
    for r in runs.values():
        if r.event != "merge_group":
            strata[(r.event, r.path, r.conclusion or r.status)].append(r)
    wall = {k: sum(max(0, (r.updated or 0) - (r.started or r.updated or 0)) for r in v) for k, v in strata.items()}
    W = sum(wall.values()) or 1
    plan = {}
    for k, v in sorted(strata.items(), key=lambda kv: tuple(map(str, kv[0]))):
        n = min(len(v), max(1, round(total * wall[k] / W)))
        plan[k] = (len(v), random.Random(f"{seed}|{k[0]}|{k[1]}|{k[2]}").sample(sorted(v, key=lambda r: r.id), n))
    return plan


# ---------------------------------------------------------------------------------------------- report
def table(head, rows):
    out = ["| " + " | ".join(head) + " |", "| " + " | ".join("---" for _ in head) + " |"]
    return out + ["| " + " | ".join(str(c) for c in r) + " |" for r in rows]


def self_test():
    """Fixtures: a merge-group run whose verdict job `ci-ok` lost its runner, then a failed_checks removal 10 s later,
    then 0, 1 or 2 enqueues with no push between (a push after the removal ends the same head): exactly one passes;
    a push between two enqueues leaves one same-head re-entry, which passes. A cancelled `pr-title` followed by a
    failed_checks removal within 15 min gets a row; one followed by a merge_conflict removal gets none. Returns the
    exit code."""
    run = Run(1, ".github/workflows/ci.yaml", "merge_group", "completed", "failure", 1000.0, 2000.0, 1000.0, 1,
              "abc", "gh-readonly-queue/main/pr-7-def", "")
    ciok = Job(11, VERDICT, "failure", 1000.0, 1100.0, 1500.0, 1500.0, "runner",
               (("Judge every job", 1100.0, 1500.0, "cancelled"),), 1)
    title = Job(12, "pr-title", "cancelled", 1000.0, 1010.0, 1500.0, 1500.0, "runner", (), 1)
    cases = [("ci-ok lost, 0 re-entries", ciok, "failed_checks", [], [], "FAILS"),
             ("ci-ok lost, 1 re-entry", ciok, "failed_checks", [1600.0], [], "passes"),
             ("ci-ok lost, 2 re-entries", ciok, "failed_checks", [1600.0, 1700.0], [], "FAILS"),
             ("ci-ok lost, 2 enqueues, a push between", ciok, "failed_checks", [1600.0, 1800.0], [1700.0], "passes"),
             ("pr-title cancelled, failed_checks, 1 re-entry", title, "failed_checks", [1600.0], [], "passes"),
             ("pr-title cancelled, merge_conflict", title, "merge_conflict", [1600.0], [], "no row")]
    bad = 0
    for label, job, reason, adds, push, want in cases:
        events = [(1510.0, "RemovedFromMergeQueueEvent", reason, "github-merge-queue", None)] + \
                 [(t, "AddedToMergeQueueEvent", None, None, None) for t in adds]
        out = cancelled_jobs({1: run}, {1: {"fails": [job], "last_ok": 1400.0}}, {7: {"events": events}}, {}, {}, {},
                             {11}, {7: push})
        rows = [l for l in out if l.startswith(f"| 1 | #7 | `{job.name}` ({job.id})") and "Exception" not in l
                and ("lost runner of the verdict job" in l or "cancelled `pr-title`" in l)]
        got = "passes" if rows and rows[0].rstrip(" |").endswith("passes") else "FAILS" if rows else "no row"
        bad += got != want
        print(f"self-test {label}: {got} (expected {want})")
    # Two lost `ci-ok` runners on one head, each followed by its failed_checks removal and one re-entry: each row reads
    # 1, passes (re-entries stop at the next removal).
    run2 = run._replace(id=2, created=2000.0, updated=3000.0, head_branch="gh-readonly-queue/main/pr-7-ghi")
    ciok2 = ciok._replace(id=21, created=2000.0, started=2100.0, completed=2500.0, stepend=2500.0)
    events = [(1510.0, "RemovedFromMergeQueueEvent", "failed_checks", "github-merge-queue", None),
              (1600.0, "AddedToMergeQueueEvent", None, None, None),
              (2510.0, "RemovedFromMergeQueueEvent", "failed_checks", "github-merge-queue", None),
              (2600.0, "AddedToMergeQueueEvent", None, None, None)]
    out = cancelled_jobs({1: run, 2: run2}, {1: {"fails": [ciok], "last_ok": 1400.0},
                                             2: {"fails": [ciok2], "last_ok": 2400.0}},
                         {7: {"events": events}}, {}, {}, {}, {11, 21}, {7: []})
    for rid, jid in ((1, 11), (2, 21)):
        row = next((l for l in out if l.startswith(f"| {rid} | #7 | `ci-ok` ({jid})")
                    and "lost runner of the verdict job" in l), None)
        got = "no row" if row is None else f"{row.split(' | ')[6]}, {row.rstrip(' |').rsplit(' | ', 1)[-1]}"
        bad += got != "1, passes"
        print(f"self-test two losses on one head, run {rid}: {got} (expected 1, passes)")
    # The entry's own fault, tight form (dispatch://INFRA-7852/comment/bb854fa9-f684-4e17-980e-ec81e9f727f1, tightened
    # by Main): (2) a later push changes the failing test's own file or a file the failure names (#4209, #6296); a
    # push into the test's package or spec directory alone does not count; (1) fails again at the head counts only
    # when no other PR fails with the signature; and the two that stay flaky (merged at the failing head, or passed
    # later there).
    go = ["go:internal/dispatch/legion:TestPass", "file:internal/dispatch/delivery/commit_pull_reads_test.go"]
    pw = ["pw:e2e/bare-references.e2e.ts:a reference row"]
    own_cases = [("a later push changes a file the failure names", (False, False, None,
                  ["packages/envoy/internal/dispatch/delivery/commit_pull_reads_test.go"], go, set()), True),
                 ("a later push changes the spec itself", (False, False, None,
                  ["packages/dispatch/e2e/bare-references.e2e.ts"], pw, set()), True),
                 ("a later push changes only the test's Go package", (False, False, None,
                  ["packages/envoy/internal/dispatch/legion/pass_test.go"], go, set()), False),
                 ("a later push changes only the spec's directory", (False, False, None,
                  ["packages/dispatch/e2e/settled.ts"], pw, set()), False),
                 ("fails again at the head, no other PR fails with it", (False, False, 47, None, go, set()), True),
                 ("fails again at the head, another PR fails with it", (False, False, 47, None, go, {6182}), False),
                 ("merged at the failing head", (True, False, 47, None, go, set()), False),
                 ("passed later at the same head", (False, True, 47,
                  ["packages/envoy/internal/dispatch/delivery/commit_pull_reads_test.go"], go, set()), False)]
    for label, args, want in own_cases:
        got = follows_head_decision(*args) is not None
        bad += got != want
        print(f"self-test entry's own fault, {label}: {'own fault' if got else 'other rules'} "
              f"(expected {'own fault' if want else 'other rules'})")
    # Rule (1)'s other PRs: a group built on top of the entry's group (its branch's base chain reaches the entry's group
    # head, as #6471's run 47070707704 behind #6856) carries the entry's own change and does not count; a group built
    # on main does.
    mk = lambda i, n, head, base: Run(i, ".github/workflows/ci.yaml", "merge_group", "completed", "failure", 1000.0 + i,
                                      2000.0, 1000.0, 1, head * 40, f"gh-readonly-queue/main/pr-{n}-{base * 40}", "")
    entry, behind, behind2, on_main = mk(1, 7, "a", "0"), mk(2, 8, "b", "a"), mk(3, 9, "c", "b"), mk(4, 10, "d", "0")
    qctx = {"hist": {7: [(0.0, "h7")]}, "by_pr": {7: [entry]},
            "by_head": {x.head_sha: x for x in (entry, behind, behind2, on_main)}}
    rem = {"pr": 7, "group": entry}
    for label, occs, want in (("the only other failures are in groups built on the entry",
                               [(1, 7, entry), (2, 8, behind), (3, 9, behind2)], True),
                              ("another failure is in a group built on main", [(1, 7, entry), (2, 8, behind),
                                                                                (4, 10, on_main)], False)):
        got = follows_head_decision(False, False, 47, None, go, counted_others(occs, rem, set(), qctx)) is not None
        bad += got != want
        print(f"self-test entry's own fault, fails again at the head, {label}: {'own fault' if got else 'other rules'} "
              f"(expected {'own fault' if want else 'other rules'})")
    # Job logs under gh 2.98 (dispatch://INFRA-6469/comment/bc6d5534-45f6-46ae-adbd-9676b8d09ee0): a gh that takes
    # --allow-escape-sequences gets it and reads the log; a log refused for its escapes reads as refused, not gone;
    # a 404 reads as gone. Fake gh answers; nothing is fetched or written.
    escapes = b"the response contains terminal escape sequences; pass --allow-escape-sequences to output it anyway\n"
    Done = collections.namedtuple("Done", "returncode stdout stderr")

    def fake(knows_flag, refuse_always=False, gone=False):
        def run(args, capture_output=True):
            if args[-1] == "--help":
                return Done(0, b"--allow-escape-sequences  Allow ..." if knows_flag else b"--hostname string", b"")
            if gone:
                return Done(1, b"", b"gh: Not Found (HTTP 404)\n")
            if refuse_always or "--allow-escape-sequences" not in args:
                return Done(1, b"", escapes)
            return Done(0, b"\x1b[36;1m--- FAIL: TestX\x1b[0m\n", b"")
        return run
    log_cases = [("gh 2.98 with the flag", fake(True), "read"), ("gh refusing the log's escapes", fake(False), "refused"),
                 ("a log GitHub no longer holds", fake(True, gone=True), "gone")]
    for label, run, want in log_cases:
        g = GitHub(None, 0, 0)
        g.run, g.remaining = run, 10 ** 6
        try:
            got = "gone" if g.job_log(None, 1) is None else "read"
        except ApiError:
            got = "refused"
        bad += got != want
        print(f"self-test job log, {label}: {got} (expected {want})")
    print(f"self-test: {'all passed' if not bad else f'{bad} wrong'}")
    return 1 if bad else 0


def main():
    ap = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    now = datetime.now(timezone.utc).replace(minute=0, second=0, microsecond=0)
    ap.add_argument("--end", default=iso(now), help="window end, RFC3339 (default: now, rounded down to the hour)")
    ap.add_argument("--days", type=int, default=7)
    ap.add_argument("--start", help="window start, RFC3339; the window is [start, end) and --days is not used")
    ap.add_argument("--merges", type=int, help="with --start: end the window at the Nth merge into main strictly after it")
    ap.add_argument("--seed", type=int, default=6469)
    ap.add_argument("--sample-pr-runs", type=int, default=400, help="pull-request runs read for feedback time")
    ap.add_argument("--sample-minutes-runs", type=int, default=600,
                    help="runs other than merge groups read for runner-minutes")
    ap.add_argument("--cache-dir", help="keep every answer here (the layout of the review's ghc cache)")
    ap.add_argument("--log-dir", help="job logs, gzipped (default: <cache-dir>/logs)")
    ap.add_argument("--skip-logs", action="store_true", help="classify failed_checks without reading job logs")
    ap.add_argument("--floor", type=int, default=2500, help="stop below this many core calls left")
    ap.add_argument("--graphql-floor", type=int, default=1000, help="stop below this many GraphQL points left")
    ap.add_argument("--extra-pr", type=int, action="append", default=[], help="also read this PR number")
    ap.add_argument("--runs-file", help="replay: measure exactly the cohorts of run ids this file holds")
    ap.add_argument("--runs-out", help="write the run ids of every cohort this reading measures to this file")
    ap.add_argument("--self-test", action="store_true", help="run the fixture tests and exit (no GitHub access)")
    a = ap.parse_args()
    if a.self_test:
        sys.exit(self_test())
    a.log_dir = a.log_dir or (os.path.join(a.cache_dir, "logs") if a.cache_dir else None)
    if a.merges is not None and (not a.start or a.merges < 1):
        ap.error("--merges needs --start and a count of at least 1")
    gh = GitHub(a.cache_dir, a.floor, a.graphql_floor)
    if a.start:
        start = when(a.start)
        if a.merges is not None:
            try:
                merges = merged_into_main(gh, start, datetime.now(timezone.utc))
            except Budget as e:
                print(f"ci-reading: stopped, {e}.", file=sys.stderr)
                sys.exit(3)
            end = nth_merge_end(merges, start, a.merges)
            if end is None:
                print(f"ci-reading: the window is not complete: {sum(1 for t, _ in merges if t > start)} of {a.merges} "
                      f"pull requests have merged into main after {iso(start)}.", file=sys.stderr)
                sys.exit(4)
        else:
            end = when(a.end)
        if end <= start:
            ap.error("the window's end must be after its start")
        a.window = (f"{a.merges} merges into main from {iso(start)}" if a.merges is not None
                    else f"from --start {iso(start)}")
    else:
        end = when(a.end)
        start = end - timedelta(days=a.days)
        a.window = f"{a.days} days"
    unknown = []
    try:
        body, head = reading(gh, a, start, end, unknown)
    except Budget as e:
        print(f"ci-reading: stopped, {e}. {gh.rest_calls} REST calls made and {gh.gql_calls} GraphQL queries; "
              f"run it again after the reset{' (the cache keeps every answer read)' if a.cache_dir else ''}.",
              file=sys.stderr)
        sys.exit(3)
    print("\n".join(head(gh) + body).rstrip("\n"))


def reading(gh, a, start, end, unknown):
    log = lambda m: print(f"ci-reading: {m}", file=sys.stderr, flush=True)
    gh.rate_limit()
    log(f"window {iso(start)}..{iso(end)}; core budget {gh.remaining}")
    runs = list_runs(gh, start, end)
    log(f"{len(runs)} runs listed")
    # Cohorts: replayed exactly from --runs-file, or selected afresh from the listing (then they hold at read time).
    cohorts = json.load(open(a.runs_file)) if a.runs_file else None
    if cohorts:
        need = ({int(i) for ids in cohorts["merge_group"].values() for i in ids} | set(cohorts["pull_request_feedback_sample"])
                | {i for s in cohorts["runner_minutes_sample"].values() for i in s["sample"]})
        missing = sorted(need - set(runs))
        runs.update(zip(missing, pmap(lambda i: slim_run(gh.rest(f"{R}/runs/{i}")), missing)))
        mg = {int(i): runs[int(i)]._replace(conclusion=None if c in RUNNING else c,
                                            status=c if c in RUNNING else "completed")
              for c, ids in cohorts["merge_group"].items() for i in ids}
    else:
        mg = {i: r for i, r in runs.items() if r.event == "merge_group"}
    lookback = {i: r for i, r in list_mg_lookback(gh, start).items() if r.created < start.timestamp()}
    numbers = pr_numbers(gh, start) | set(a.extra_pr)
    prs = read_prs(gh, numbers, unknown)
    first_ready(gh, prs, [n for n, p in prs.items() if p["merged"] and start.timestamp() <= p["merged"] < end.timestamp()])
    log(f"{len(prs)} pull requests read")

    # Pull-request feedback sample: the first ci.yaml pull_request run on each head, successful at attempt 1.
    first = {}
    for r in runs.values():
        if r.path.endswith("/ci.yaml") and r.event == "pull_request":
            if r.head_sha not in first or (r.created, r.id) < (first[r.head_sha].created, first[r.head_sha].id):
                first[r.head_sha] = r
    if cohorts:
        pop = [None] * cohorts["pull_request_feedback_population"]   # only its size is printed
        pr_sample = [runs[i] for i in cohorts["pull_request_feedback_sample"]]
        green_mg = cohorts["merge_group_green"]
    else:
        pop = sorted((r for r in first.values() if r.conclusion == "success" and r.attempt == 1), key=lambda r: r.id)
        pr_sample = random.Random(a.seed).sample(pop, min(a.sample_pr_runs, len(pop)))
        green_mg = sorted(i for i, r in mg.items() if r.conclusion == "success" and r.attempt == 1)
    gset = set(green_mg)
    graphs = workflow_graphs(gh, [mg[i].head_sha for i in green_mg] + [r.head_sha for r in pr_sample])
    log(f"workflow files read for {sum(1 for v in graphs.values() if v)} of {len(graphs)} heads")

    # The jobs of every merge-group run: detail for the successful attempt-1 runs, failing and cancelled jobs for all.
    mg_sum = dict(zip(mg, pmap(lambda i: summarize(gh, mg[i], unknown, i in gset, True, graphs.get(mg[i].head_sha)),
                               list(mg))))
    log(f"jobs of {len(mg_sum)} merge-group runs read")
    # Runs created before the window: the merging runs of early merges, and the groups behind early removals.
    rem_rows = removals(prs, runs, {**lookback, **mg}, start, end)
    merge_shas = {e[4] for p in prs.values() for e in p["events"] if e[1] == "MergedEvent" and e[4]
                  and p["merged"] and start.timestamp() <= p["merged"] < end.timestamp()}
    early = [r for r in lookback.values() if r.head_sha in merge_shas or
             any(x["group"] is r and x["reason"] == "failed_checks" for x in rem_rows)]
    mg_sum.update(zip((r.id for r in early), pmap(lambda r: summarize(gh, r, unknown, False, True), early)))
    mg_sum = {k: v for k, v in mg_sum.items() if v is not None}

    pr_sum = {r.id: s for r, s in zip(pr_sample, pmap(lambda r: summarize(gh, r, unknown, True, False,
                                                                          graphs.get(r.head_sha)), pr_sample)) if s}
    log(f"jobs of {len(pr_sum)} sampled pull-request runs read")

    # Runner-minutes of the other runs: a seeded sample per stratum.
    def as_recorded(r, c):   # a replayed run keeps the state it had when its cohort was selected
        return r._replace(conclusion=None if c in RUNNING or c == "None" else c,
                          status=c if c in RUNNING else "completed")
    plan = ({tuple(k.split("|", 2)): (v["runs"], [as_recorded(runs[i], k.split("|", 2)[2]) for i in v["sample"]])
             for k, v in cohorts["runner_minutes_sample"].items()} if cohorts
            else minutes_strata(runs, a.sample_minutes_runs, a.seed))
    if a.runs_out:
        with open(a.runs_out, "w") as fh:
            json.dump({"window": [iso(start), iso(end)], "seed": a.seed,
                       "listed": cohorts["listed"] if cohorts else gh.read_time("listing"),
                       "merge_group": {c: sorted(i for i, r in mg.items() if (r.conclusion or r.status) == c)
                                       for c in sorted({r.conclusion or r.status for r in mg.values()})},
                       "merge_group_green": green_mg, "pull_request_feedback_population": len(pop),
                       "pull_request_feedback_sample": [r.id for r in pr_sample],
                       "runner_minutes_sample": {"|".join(map(str, k)): {"runs": n, "sample": [r.id for r in smp]}
                                                 for k, (n, smp) in plan.items()}}, fh, indent=1)
    todo = [r for _, smp in plan.values() for r in smp]
    got = dict(zip((r.id for r in todo), pmap(lambda r: summarize(gh, r, unknown, False), todo)))
    log(f"jobs of {sum(1 for v in got.values() if v)} runs read for runner-minutes")

    # failed_checks: the deciding job of each removal's group, and its cause.
    fc_rows = [x for x in rem_rows if x["reason"] == "failed_checks"]
    for x in fc_rows:
        g = x["group"]
        x["job"] = deciding_job((mg_sum.get(g.id) or {}).get("fails") or [], x["t"]) if g else None
    mg_fails = [(int(m.group(1)) if (m := re.match(r"gh-readonly-queue/main/pr-(\d+)-", mg[i].head_branch)) else None,
                 s.get("fails") or [], mg[i]) for i, s in mg_sum.items() if i in mg and mg[i].conclusion == "failure"]
    graphs.update(workflow_graphs(gh, [x["group"].head_sha for x in fc_rows if x["group"]
                                       and x["group"].head_sha not in graphs]))
    ci_by_sha = collections.defaultdict(list)
    for x in runs.values():
        if x.event == "pull_request" and x.path.endswith("/ci.yaml"):
            ci_by_sha[x.head_sha].append(x)
    ctx = {"prs": prs, "hist": head_history(prs, runs), "ci_by_sha": ci_by_sha, "by_pr": mg_by_pr({**lookback, **mg}),
           "by_head": {x.head_sha: x for x in {**lookback, **mg}.values()}, "mg_sum": mg_sum, "end": end.timestamp()}
    n_logs, n_read = classify_failed_checks(gh, a.log_dir, a.skip_logs, fc_rows, mg_fails, unknown, graphs, ctx)
    log(f"failed_checks classified; {n_read} of {n_logs} logs read")

    merged, elsewhere, parts, totals, times, ready_not_final = merged_split(prs, {**lookback, **mg}, mg_sum, start,
                                                                            end, unknown)
    out = []

    # Merged pull requests
    n_merged = len(merged)
    out += ["## Merged pull requests", "",
            f"**{n_merged:,} pull requests merged into `main`** in the window ({len(elsewhere)} more merged into other "
            f"branches and are left out: {', '.join(f'#{n}' for n in elsewhere) or 'none'}). {len(totals):,} of the "
            f"{n_merged:,} have every point of the split; the others are UNKNOWN below, with the reason. Each point "
            "is clamped to be no earlier than the one before it, so the parts add up to last push -> merge.", ""]
    S = sum(totals) or 1
    rows = [[k, p50_90(v), f"{100 * sum(v) / S:.1f}%"] for k, v in parts.items()]
    rows.append(["**last push -> merge**", p50_90(totals), "100%"])
    out += table(["Part", "p50 / p90 (min)", "Share of summed time"], rows) + [""]
    out += [f"Mean last push -> merge: {m1(sum(totals) / len(totals) / 60) if totals else 'n/a'} min.", ""]
    out += table(["Time to merge", "p50 / p90 (min)", "PRs"], [[k, p50_90(v), len(v)] for k, v in times.items()]) + [""]
    out += ["First enqueue (any head): the PR's first `AddedToMergeQueueEvent`, with no reset at a removal. First "
            "ready head: of every head the PR had, the earliest one with an approving review on it and green `ci-ok` "
            "and `pr-title` (the two required checks) on it; the time starts at the latest of those three. "
            f"PRs with no such head are left out of that row. **{ready_not_final} of the "
            f"{len(times['first ready head -> merge'])} PRs had a first ready head that was not their final head.**", ""]

    # Pull-request feedback
    fb = [s["ciok"] - r.created for r in pr_sample if (s := pr_sum.get(r.id)) and s["ciok"]]
    out += ["## Pull-request feedback", "",
            f"First `ci.yaml` pull_request run on a head, created -> its `ci-ok` completed: **{p50_90(fb)} min** "
            f"(p50 / p90; n={len(fb)}, a seeded sample of {len(pr_sample)} of the {len(pop):,} successful "
            "attempt-1 runs that were the first run on their head).", ""]

    # Merge-group runs and time to the first verdict
    conc = collections.Counter(r.conclusion or r.status for r in mg.values())
    mgt = [s["ciok"] - mg[i].created for i in green_mg if (s := mg_sum.get(i)) and s["ciok"]]
    out += ["## Merge-group runs", "",
            f"{len(mg):,} `merge_group` runs ({cohorts['listed'] if cohorts else gh.read_time('listing')}, as GitHub "
            "listed their states): "
            + ", ".join(f"{k} {v:,}" for k, v in conc.most_common()) + ". "
            f"Created -> `ci-ok` completed, over the {len(green_mg):,} successful attempt-1 runs: **{p50_90(mgt)} min** "
            f"(n={len(mgt)}).", ""]
    verdict_rows = []
    for label, pool in (("merge group, success", [(mg[i], mg_sum.get(i)) for i in green_mg]),
                        ("merge group, failure", [(r, mg_sum.get(i)) for i, r in mg.items()
                                                  if r.conclusion == "failure" and r.attempt == 1]),
                        ("pull request, success (feedback sample)", [(r, pr_sum.get(r.id)) for r in pr_sample]),
                        ("pull request, failure (ci.yaml runs of the runner-minutes sample)",
                         [(r, got.get(r.id)) for r in todo if r.path.endswith("/ci.yaml") and r.event == "pull_request"
                          and r.conclusion == "failure" and r.attempt == 1])):
        v = [s["verdict"] - r.created for r, s in pool if s and s["verdict"]]
        verdict_rows.append([label, f"{len(v)} of {len(pool)}", p50_90(v)])
    out += ["Run created -> its first `ci-ok` result (success or failure), attempt-1 runs:", ""]
    out += table(["Runs", "Read", "p50 / p90 (min)"], verdict_rows) + [""]
    fg = [x["t"] - x["group"].created for x in fc_rows if x["group"]]
    out += [f"A failing group's run created -> its entry's `failed_checks` removal: **{p50_90(fg)} min** "
            f"(n={len(fg)} of {len(fc_rows)} removals; the group is the PR's last merge-group run created before it).", ""]

    # Critical path and jobs started
    out += ["## Critical path and jobs started", "",
            "From each run's own jobs: `ci-ok` back to the latest-ending job that ended before it, then each job back "
            "to the latest-ending job that ended within 0.1 min before it was created. Jobs in series count every job "
            "on that chain, `ci-ok` included. Runner-wait share: the summed job created -> started time on the path "
            "over run created -> `ci-ok` completed; `ci-ok`'s own wait counts from the end of the last job it judges. "
            "Verdict tail: that last job completed -> `ci-ok` completed. Verdict wait: that last job completed -> "
            "`ci-ok` started. Jobs started: jobs that got a runner.", ""]
    rows, medians, long_chains = [], [], []
    for label, ids, src, read_of in (("merge group", green_mg, mg_sum,
                                      f"all {len(green_mg):,} successful attempt-1 runs"),
                                     ("pull request", [r.id for r in pr_sample], pr_sum,
                                      f"the feedback sample, {len(pr_sample)} of {len(pop):,}")):
        cps = [(i, src[i]["cp"]) for i in ids if i in src and src[i].get("cp")]
        for i in ids:
            if i in src and not src[i].get("cp"):
                unknown.append((f"run {i}", f"no `{VERDICT}` job that ran after another: no critical path"))
        n_ser = [len(c["chain"]) for _, c in cps]
        share = [c["wait"] / c["total"] for _, c in cps if c["total"] > 0]
        smax = max(((len(c["chain"]), i) for i, c in cps), default=(None, None))
        st = [(src[i]["started"], i) for i in ids if i in src]
        mx = max(st) if st else (None, None)
        rows.append([label, read_of, f"{len(cps):,}",
                     f"{pct(n_ser, .5)} / {pct(n_ser, .9)} / {smax[0]} (run {smax[1]})",
                     f"{100 * pct(share, .5):.0f}% / {100 * pct(share, .9):.0f}%" if share else "n/a",
                     f"{100 * sum(c['wait'] for _, c in cps) / (sum(c['total'] for _, c in cps) or 1):.0f}%",
                     p50_90([c["tail"] for _, c in cps]), m1(pct([c["vwait"] for _, c in cps], .9) / 60) if cps else "n/a",
                     f"{len(late := [i for i, c in cps if c['late']])} of {len(cps)} (runs {', '.join(map(str, late[:10]))})",
                     f"{pct([x for x, _ in st], .5)} / {pct([x for x, _ in st], .9)} / {mx[0]} (run {mx[1]})"])
        dist = collections.Counter(n_ser)
        by_total = sorted(cps, key=lambda ic: ic[1]["total"])
        med = by_total[(len(by_total) - 1) // 2] if by_total else None
        medians.append(f"- {label}: jobs in series " + ", ".join(f"{k}: {v}" for k, v in sorted(dist.items())) + "." +
                       (f" Median run by total time, {med[0]} ({m1(med[1]['total'] / 60)} min): " +
                        " -> ".join(f"`{nm}` (wait {m1(w / 60)}, run {m1(r / 60)})" for nm, w, r in med[1]["chain"]) + "."
                        if med else ""))
        by_chain = collections.defaultdict(list)
        for i, c in cps:
            if len(c["chain"]) > 3:
                by_chain[tuple(nm for nm, _, _ in c["chain"])].append(i)
        long_chains.append(f"- {label}, {sum(map(len, by_chain.values()))} runs:")
        long_chains += [f"  - " + " -> ".join(f"`{nm}`" for nm in ch) + f": {len(rs)} runs: " + ", ".join(map(str, rs))
                        for ch, rs in sorted(by_chain.items(), key=lambda kv: -len(kv[1]))]
    out += table(["Event", "Population", "Runs with a path", "Jobs in series p50 / p90 / max",
                  "Runner-wait share p50 / p90", "Summed share", "Verdict tail p50 / p90 (min)",
                  "Verdict wait p90 (min)", "Verdict started after its last judged job ended",
                  "Jobs started p50 / p90 / max"], rows) + [""] + medians + [""]
    out += ["Runs with more than 3 jobs in series, by chain:", ""] + long_chains + [""]
    ctl = (mg_sum.get(CONTROL_RUN) or {}).get("cp")
    out += [f"Control: merge-group run {CONTROL_RUN} (head {mg[CONTROL_RUN].head_sha[:8] if CONTROL_RUN in mg else '?'}), "
            "whose `dispatch-browser / shard (2)` needs only `binaries` at its head, so `binaries` must come before "
            "the shard on its path: " + (" -> ".join(f"`{nm}`" for nm, _, _ in ctl["chain"]) + "." if ctl else
                                         "not read."), ""]
    guessed = sum(1 for i in green_mg if ((mg_sum.get(i) or {}).get("cp") or {}).get("guessed"))
    out += [f"Merge-group runs whose path took at least one hop by timestamps (a job the workflow files could not "
            f"place): {guessed} of {len(green_mg)}.", ""]

    # Jobs of merge-group runs cancelled on their own
    # Lost runners: a job that concluded failure with no failing step whose log holds the runner's shutdown signal
    # (INFRA-7800's lost-runner signature) counts as cancelled; its log is read from the cache, else fetched.
    cand = [j for i, s in mg_sum.items() if i in mg for j in s.get("fails") or []
            if j.conclusion == "failure" and not any(st[3] == "failure" for st in j.bad_steps)]

    def runner_lost(j):
        try:
            raw = gh.job_log(a.log_dir, j.id)
        except ApiError:
            raw = None
        return raw is not None and "infra:runner-lost" in log_signatures(raw)[1]
    lost = set() if a.skip_logs else {j.id for j, yes in zip(cand, pmap(runner_lost, cand)) if yes}
    log(f"{len(lost)} lost runners among {len(cand)} failed jobs with no failing step")
    out += cancelled_jobs(mg, mg_sum, prs, runs, graphs,
                          {(x["pr"], x["t"]): x["job"].id for x in fc_rows if x["job"]}, lost, push_times(prs, runs))

    # Runner wait per job
    rows = []
    for label, src, pop_text in (("merge group", {i: mg_sum[i] for i in mg if i in mg_sum},
                                  f"every job that got a runner in the {sum(1 for i in mg if i in mg_sum):,} "
                                  "merge-group runs read (all conclusions)"),
                                 ("pull request", pr_sum, f"every job that got a runner in the {len(pr_sum)} "
                                  "runs of the feedback sample")):
        w = [x for s in src.values() for x in s["waits"]]
        rows.append([label, pop_text, f"{len(w):,}", m1(sum(w) / len(w) / 60) if w else "n/a", p50_90(w)])
    out += ["## Runner wait per job", "", "Job created -> job started, in minutes.", ""]
    out += table(["Event", "Population", "Jobs", "Mean", "p50 / p90"], rows) + [""]

    # Merge-group suites
    fam = collections.defaultdict(list)
    for i in green_mg:
        for c, v in ((mg_sum.get(i) or {}).get("families") or {}).items():
            fam[c].append(v)
    nread = sum(1 for i in green_mg if i in mg_sum)
    rows = sorted(([c, f"{100 * len(v) / (nread or 1):.0f}% ({len(v)})", p50_90([w for w, _ in v]),
                    pct([m for _, m in v], .5)] for c, v in fam.items()),
                  key=lambda r: (-(pct([w for w, _ in fam[r[0]]], .5) or 0), r[0]))
    out += ["## Merge-group suites", "",
            f"Per caller (a called workflow such as envoy-go, or a top-level job), over the {nread:,} successful "
            "attempt-1 merge-group runs read. Work path: the longest chain of job started -> last step's end through "
            "the caller's own jobs, a job following each job of its caller that ended before it was created; runner "
            "waits left out. Selected: runs where at least one of its jobs ran. Runner-minutes: over the runs that "
            "selected it.", ""]
    out += table(["Suite", "Selected", "Work path p50 / p90 (min)", "Runner-minutes p50"], rows) + [""]

    # Runner-minutes
    agg = collections.defaultdict(lambda: [0, 0, 0.0])   # runs, runs read, minutes
    for i, r in mg.items():
        g = agg["merge_group"]
        g[0] += 1
        if i in mg_sum:
            g[1] += 1
            g[2] += mg_sum[i]["minutes"]
    other_events = collections.Counter()
    for (ev, path, c), (N, smp) in plan.items():
        read = [got[r.id]["minutes"] for r in smp if got.get(r.id)]
        g = agg[event_class(ev)]
        g[0] += N
        g[1] += len(read)
        if read:
            g[2] += N * sum(read) / len(read)
        if event_class(ev) == "other":
            other_events[ev] += N
    rows = [[ev, f"{agg[ev][0]:,}", f"{agg[ev][1]:,}", f"{agg[ev][2]:,.0f}",
             m1(agg[ev][2] / n_merged) if n_merged else "n/a"] for ev in EVENT_CLASSES]
    tot = sum(g[2] for g in agg.values())
    rows.append(["**all**", f"{sum(g[0] for g in agg.values()):,}", f"{sum(g[1] for g in agg.values()):,}",
                 f"{tot:,.0f}", m1(tot / n_merged) if n_merged else "n/a"])
    out += ["## Runner-minutes per merged change", "",
            "Each job's run time rounded up to a whole minute, re-run copies dropped, every workflow of the "
            f"repository. Merge groups: every job list. The rest: a seeded sample of {len(todo):,} runs in "
            f"{len(plan)} strata (event, workflow, conclusion), each stratum's mean scaled up to its run count. "
            f"Divided by the {n_merged:,} pull requests merged into `main`.", ""]
    out += table(["Event", "Runs", "Runs read", "Runner-minutes", "Per merged PR"], rows) + [""]
    out += ["`other` holds: " + ", ".join(f"{k} {v:,}" for k, v in other_events.most_common()) + ".", ""]

    # Queue removals
    by = collections.Counter((x["reason"], x["actor"]) for x in rem_rows)
    out += ["## Queue removals", "",
            f"{len(rem_rows):,} `RemovedFromMergeQueueEvent` in the window.", "",
            f"Pull requests read: {len(prs):,}, every one updated since the window start (at read time: the search "
            "runs up to the read).", ""]
    out += table(["Reason", "Actor", "Removals"], [[k[0], k[1], v] for k, v in by.most_common()]) + [""]
    cls = collections.defaultdict(lambda: [0, 0, 0, 0])
    for x in rem_rows:
        c = cls[x["reason"]]
        c[0] += 1
        c[1] += x["jump"]
        c[2] += x["readd_same_head"]
        c[3] += x["app_unchanged"]
    out += ["Classes (queue-churn/report.md sections 4 and 6). Jump: enqueued again within 10 min and the PR's own "
            "group created within 3 min of that. Re-entered at the same head: enqueued again with no push between. "
            "Legion App, unchanged head: a `manual` removal by a `legion-*` App with no push from 3 min before to "
            "2 min after it, whose head entered again or merged unchanged (so it did not conflict). A push is the "
            "first pull-request run of a new head on the branch; pushes after the window end other than the final "
            "head's are not seen.", ""]
    out += table(["Reason", "Removals", "Jumps", "Re-entered at the same head", "Legion App, unchanged head"],
                 [[k, *v] for k, v in sorted(cls.items(), key=lambda kv: -kv[1][0])]) + [""]
    fc = collections.Counter(("merged later at the same head" if x["same_head"] else "merged after a new push"
                              if x["merged"] else "not merged since") for x in fc_rows)
    out += [f"`failed_checks` ({len(fc_rows)}): " + ", ".join(f"{k} {v}" for k, v in fc.most_common()) +
            f" ({gh.read_time('timelines')}). Same head: the final head's first pull-request run was created before "
            "the removal.", ""]
    causes = collections.defaultdict(lambda: [0, 0])
    for x in fc_rows:
        causes[x["cause"]][0] += 1
        causes[x["cause"]][1] += x["same_head"]
    out += [("Cause of each `failed_checks` removal, from the log of its deciding job (the first failing leaf job of "
             f"the PR's last group before the removal; {n_read} of {n_logs} failing-job logs read), by "
             "queue-churn/classify_fc.py's rules without its 25 hand-read overrides:" if not a.skip_logs else
             "Cause of each `failed_checks` removal (`--skip-logs`: no log read, so only the same-head test):"), ""]
    out += table(["Cause", "Removals", "Merged later at the same head"],
                 [[k, *v] for k, v in sorted(causes.items(), key=lambda kv: -kv[1][0])]) + [""]
    out += ["Each `failed_checks` removal by cause: PR, removal time, the group's run and the deciding job.", ""]
    for cause, _ in sorted(causes.items(), key=lambda kv: -kv[1][0]):
        out += [f"- {cause}:"] + [f"  - #{x['pr']} {iso(x['t'])}, run {x['group'].id if x['group'] else 'none'}, "
                                  + (f"job {x['job'].id} (`{x['job'].name}`)" if x["job"] else "no failing job")
                                  + (f", {x['limit']}" if x.get("limit") else "")
                                  + (f", {x['evidence']}" if x.get("evidence") else "")
                                  + (", merged later at the same head" if x["same_head"] else "")
                                  for x in sorted(fc_rows, key=lambda x: x["t"]) if x["cause"] == cause]
    out += [""]
    own = {x["job"].id: x for x in fc_rows if x["job"]}
    out += ["Controls that must read the entry's own fault (dispatch://INFRA-7852/comment/"
            "bb854fa9-f684-4e17-980e-ec81e9f727f1):", ""]
    out += [f"- job {c}: " + (f"#{own[c]['pr']}, {own[c]['cause']}" + (f", {own[c]['evidence']}" if own[c].get("evidence")
                                                                       else "")
                              + ("" if own[c]["cause"].startswith("the entry's own fault") else " (DOES NOT HOLD)")
                              if c in own else "not a deciding job in the window (DOES NOT HOLD)") for c in CONTROL_OWN]
    out += [""]

    # Queue at the window's end
    q = queued_at_end(prs, end)
    out += ["## Queue at the window's end", "",
            f"{len(q)} entries queued at {iso(end)} (last queue event before it an enqueue; {gh.read_time('timelines')}). "
            "Age since that enqueue: "
            f"**{p50_90([x for x, _ in q], 3600)} h** (p50 / p90), oldest {m1(q[0][0] / 3600) if q else 'n/a'} h.", "",
            "Entries, oldest first: " + ", ".join(f"#{n} {m1(age / 3600)} h" for age, n in q) + ".", ""]

    # UNKNOWN
    out += ["## UNKNOWN", "", f"Items that could not be read or measured: {len(set(unknown))}, each named here.", ""]
    out += [f"- UNKNOWN {k}: {why}" for k, why in sorted(set(unknown))] + [""]

    def head(gh):
        return [f"# CI and merge-path reading of {REPO}, {iso(start)} to {iso(end)}", "",
                f"- Window: {a.window}, runs created and pull requests merged in [{iso(start)}, {iso(end)}).",
                f"- This read (at read time): {iso(datetime.now(timezone.utc))}.",
                f"- Seed {a.seed}. Samples: pull-request feedback, {len(pr_sample)} of {len(pop):,} runs; runner-minutes, "
                f"{len(todo):,} of {sum(N for N, _ in plan.values()):,} runs other than merge groups. Merge groups: all "
                f"{len(mg):,} runs.",
                "- Cohorts (at read time): " + (
                    f"replayed from `{os.path.basename(a.runs_file)}`, selected from the run listing "
                    f"({cohorts.get('listed', 'read time not recorded')})." if a.runs_file else
                    f"selected afresh from the run listing ({gh.read_time('listing')})."),
                f"- API calls and budget (at read time): REST {gh.rest_calls:,} made and {gh.rest_cached:,} answered from the cache "
                f"(core budget left {gh.remaining}, floor {a.floor}); GraphQL {gh.gql_calls:,} queries made "
                f"({gh.gql_points:,} points) and {gh.gql_cached:,} answered from the cache.",
                f"- UNKNOWN: {len(set(unknown))} (pull requests {sum(1 for k, _ in set(unknown) if k.startswith('PR'))}, "
                f"runs {sum(1 for k, _ in set(unknown) if k.startswith('run'))}), listed at the end.",
                f"- Extra pull requests asked for: {', '.join(map(str, a.extra_pr)) or 'none'}.",
                "- Counts that can still change are marked \"at read time\": run states as GitHub listed them "
                f"({gh.read_time('listing')}) and pull-request timelines ({gh.read_time('timelines')}). A cached answer's "
                "read time is the time its cache file was written.", ""]
    return out, head


if __name__ == "__main__":
    main()
