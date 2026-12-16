#!/usr/bin/env python3
"""One reading of cybermonklabs/legion's CI and merge path over a window, printed as one markdown report.

Usage:
  ci-reading.py [--end 2026-12-04T05:00:00Z] [--days 7] [--seed 6469] [--sample-pr-runs 400]
  ci-reading.py --start 2026-12-07T04:00:00Z --merges 100 [...]   (a window counted in merges, ACME-6469 R1)
                [--sample-minutes-runs 600] [--cache-dir DIR] [--log-dir DIR] [--skip-logs]
                [--floor 2500] [--graphql-floor 1000] [--extra-pr N ...] [--workers 4] > reading.md

It reads GitHub only: REST through `gh api`, GraphQL through `gh api graphql`, never more than --workers calls at
once (default 4). --workers bounds concurrency alone: it changes no cohort, sample or measure.
It stops with exit 3 when the core budget (X-RateLimit-Remaining) or the GraphQL budget falls below its floor.
With --cache-dir, every REST answer is kept as <sha1(path)>.json, which is the layout of the ACME-6469 review's
`ghc` cache, and every GraphQL batch as <sha1(query and variables)>.json. A second run reads the cache and
makes no call. Answers never expire, so a fresh reading of a recent window needs an empty directory.
Job logs are kept gzipped as <log-dir>/<job id>.log.gz (default <cache-dir>/logs), the layout of the review's
queue-churn/logs.

Methods (from the ACME-6469 review's scripts; the report states each one where it prints it):
- The window holds runs created, pull requests merged and queue removals made in [start, end). By default
  start = end - days. With --start, the window starts there; with --merges N as well, it ends one second after
  the merge of the Nth pull request merged into main strictly after start (a pull request merged at start, the
  change's own, is in the window but not counted) (ACME-6469 spec v45, R1), and the
  reading refuses (exit 4) while fewer than N have merged. A window whose end has not passed yet is refused
  (exit 2): it would read part of itself, and --cache-dir would keep those answers.
- The run listing is the review's runner-capacity listing: `actions/runs?created=a..b`, cut into 3-hour
  slices and halved while a slice holds more than the 1,000 runs that GitHub lists.
- Merge-group runs (the root spec v55's "a merge-group or train group run"): every `merge_group` run, and every
  train group run, a `workflow_dispatch` run of ci.yaml on a force-march/<group> or automation/merge-bot/<group>
  branch (ACME-8297's merge train, through which merges go since 2026-12-08T15:08:03Z). The day before the window,
  for the merges early in it, is listed for both: ci.yaml's `merge_group` runs and its `workflow_dispatch` runs, one
  call each per 3-hour slice and page, the latter kept only on those two prefixes (GitHub filters a branch by its
  whole name). A train group run's branch names no pull request, so a branch maps it to none (its head's chain
  names its pull requests, see "Merge train"). Each run counts once: a train group run as a merge-group run, never
  as a pull-request or other run. A `workflow_dispatch` run on a gh-readonly-queue/ branch stays a replacement run
  ([citation 1] R2), not a merge-group run. The report counts the runs of each event and branch prefix
  apart, and --runs-out keeps train group runs in its merge_group cohort.
- Jobs: `runs/<id>/jobs?filter=latest` for attempt-1 runs and `filter=all` for later attempts. Re-run copies
  (the same name, start and end) are dropped. A job's runner-minutes are its seconds rounded up to a whole minute.
- Last push = the first `pull_request` workflow run on the PR's final head commit; green = the first
  successful `ci-ok` check run of a CI pull-request run on that commit; merge = `MergedEvent`; GitHub's queue's
  merging merge-group run is the `merge_group` run whose head is the merge commit. Percentiles are nearest-rank.
- Merge train (ACME-8297): a train group run's head is a first-parent chain of merges titled `Merge #<pr> at <sha>
  into merge group <label>`, each with the pull request's head as its second parent. Walking first parents from each
  train group head, one step of every chain at a time, down to the chain's base, the first commit that is no such
  merge (a rebuilt group starts from main), whatever its age, gives the run's chain; a chain still on train merges
  after TRAIN_CAP links, or stopped by a commit that could not be read, is UNKNOWN with its run. Each step's commits
  are read in GraphQL queries of at most 100 `object(oid:)`, and each commit is kept in the cache by its SHA, so groups
  stacked on others' heads share their reads. The run holds each pull request of its chain that had not merged when
  the run was created. The train's lines are the first lines of the comments on [citation 2], read once with
  `dispatch api` and kept in the cache: `READY #<pr> <full head SHA> <key>` or `STACKED #<pr> <full head SHA>` (an
  entry), `WITHDRAW #<pr>` in its spellings (TRAIN_WITHDRAW); the newest line for a pull request wins, and the
  header counts the lines that begin with one of those words and name no pull request or no full head. A merged pull
  request is split by the route that merged it: the train when a train group run created before its merge holds it
  and no `merge_group` run's head is its merge commit, else GitHub's queue as above. The train's entry in the split is
  the first READY or STACKED line naming the final head, and its queue time runs from the first line of any head,
  with no reset at a removal; its landing run is, of the green train group runs holding the final head that completed
  before the merge, the one with the fewest chain links above the pull request's own (ties to the latest
  completion); its removals are each pull request not yet merged that a failed or cancelled train group run held, and
  each WITHDRAW line that ended an open entry; its entries waiting at the window's end have a newest line READY or
  STACKED, no merge by then and were not closed unmerged before it (their state and closedAt read in GraphQL queries
  of at most 100 pull requests). When Dispatch cannot be read, a train-merged pull request enters at its first train
  group run, and the report names each such pull request.
- Critical path, from the `needs:` of the workflow files at each run's head (ci.yaml and each workflow it
  calls): from the verdict job back to the latest-ending job it judges, then to the latest-ending
  declared predecessor, until a job declares none that ran. The verdict job is `ci-ok`, or `ci-ok (dispatch)`, its
  name on a workflow_dispatch run off main, which every train group run is; a run's ci-ok is that job's success.
- Every line whose figures depend on when the reading ran carries the words "at read time", so a replay of the
  same cohorts (`--runs-file`) compares equal on every other line.

Controller input (ACME-8112's fork route; optional, and without it every byte this reading prints is the same):
  --controller-census FILE  [--controller-journals DIR] [--controller-wake-interval 3600]
  [--background-terms-out TERMS | --background-out OUT --background-terms-ref <dispatch://…/artifact/<slug>>@<version>]
The controller's requests are read from its published journals (`legion gh-journal`, docs/deployment.md) and given
as `bounded` background callers of contract v9 ([citation 3],
"Background manifest" and "Observation coverage"): one per budget owner (`review`, the App installation of the
read lease, whose requests the `legion gh` relay records with client `gh`; `implement`, the App installation behind
GITHUB_WRITE, whose requests `legion gh-journal curl` records with client `curl`), per rate_resource and per UTC
hour of the window, named controller/fork-route/<review|implement>/<rate_resource>/<hour start>. The callers go to
OUT as JSON, a document of exactly contract v9's keys (schema_version, source_digest, producer_revision, callers), in
the wire form v9's owner confirmed ([citation 4]): `bound` and
`content_creating_units` are null unless load_relation is bounded, and content_creating_units is then an integer from
0 to bound.value; intervals are half-open, [start, end), in UTC RFC 3339; and every file an evidence_ref names is a
Dispatch artifact at a fixed version with its sha256 digest. A caller's evidence_ref names the day files of its hour,
the census, and the terms its justification points to (the classes and sources of C_turn and C_event, the units, the
installations' use, the findings), so the callers are written in two steps
([citation 5]):
  1. --background-terms-out TERMS writes only the terms, to TERMS. The operator uploads TERMS as a Dispatch artifact.
  2. The same inputs and window with --background-out OUT --background-terms-ref <artifact>@<version> (a positive
     integer; @v<version> reads the same) write the callers to OUT and the terms again beside it to OUT.terms.json,
     byte for byte step 1's, and each caller's evidence_ref names the artifact at that version with the sha256 of
     those bytes. A consumer checks the artifact's bytes against that digest.
  --background-out without --background-terms-ref, or with a ref that has no positive integer version, is refused
  (exit 2): the terms would have no fixed version, so nothing is read and no file is written. A section after the
  reading's last line sums the callers up.
- DIR holds the day files the controller publishes on its report issue (fork-route-journal-<YYYY-MM-DD>.jsonl: each
  unit's registration line at its open, the rest of its journal after its close), fetched by the reader, and
  manifest.json, which the reader writes from what it fetched:
    {"schema_version": 1, "repository": "cybermonklabs/legion",
     "files": [{"path": "<file in DIR>", "day": "<YYYY-MM-DD>", "artifact": "<dispatch:// artifact>",
                "version": <artifact version, a positive integer>, "digest": "sha256:<hex of the file's bytes>"}],
     "registrations": [{"unit_id": "<unit>", "path": "<file in DIR>", "day": "<YYYY-MM-DD>",
                        "artifact": "<dispatch:// artifact>", "version": 1, "digest": "sha256:<hex of the file's bytes>",
                        "published_at": "<version 1's created_at, as Dispatch gives it, RFC 3339>"}]}
  A file whose bytes do not match its digest, or that is missing, is not read, and no hour of its day is complete; with
  no calendar day, no hour of the window is.
  An entry with no artifact, no fixed version or no sha256 digest is refused.
  The registrations are the independent inventory of the units: each unit's registration artifact
  (fork-route-unit-<unit>.jsonl), which the controller uploads after `legion gh-journal open` and before the unit's
  first request, holding only the unit's unit_open record, at version 1, published at published_at. They are read
  apart from the day files, and each names its unit even when the day files hold none of its lines. A registration
  that is missing, does not match its digest, is not version 1, has no published_at or calendar day, holds anything but
  its unit's one unit_open record, or that another entry for its unit contradicts, cannot be used: its unit is unknown,
  and when the day files hold none of the unit's lines, so is every hour from the registration's day (with no calendar
  day, the window's start) to the window's end. A unit is also unknown when its registration differs from the journal's
  unit_open record or was published after the unit's first request, and when no registration names it. A manifest with
  no registrations, as an older reader wrote it, is read, and none of its units is complete. A caller's evidence_ref
  names its units' registrations beside the day files.
  A day file may also hold the controller's list findings, one line each: a repository list past its page cap (open,
  closed), a runs, jobs, reviews, by-name check-runs or base's-rules list past one page (runs, jobs, reviews, checks,
  rules), a head with more ci-fork.yaml runs that are not held than ci_fork_jobs_runs_per_head (ci_fork_runs:
  total_count those runs, cap that input, pages the jobs pages the unit read), or a run search at one head that
  returned GitHub's 1,000 results and that `legion fork-runs` split into `created` slices (run_slices: total_count the
  runs after duplicates are removed, cap 1, pages the search's pages, its first and each slice's):
    {"list_finding": {"unit": "<unit>", "list": "open|closed|runs|jobs|reviews|checks|rules|ci_fork_runs|run_slices",
                      "total_count": "<n>", "cap": "<n>", "pages": "<n>"}}
- FILE holds the bound's inputs: the census numbers ([citation 6]) and the
  deployment's, each number a JSON integer, and the census artifact at a fixed version (a positive integer) with its
  sha256 digest, which every caller's evidence_ref names; a census with no artifact, version or digest is refused, and
  so is one that is no JSON object, whose budget_owners or an owner's entry is no JSON object, or that lacks
  repository_id, the repository's numeric id (`gh api repos/<repository> --jq .id`, its read time in basis):
    {"schema_version": 1, "census": {"ref": "<dispatch:// artifact>", "version": <n>, "digest": "sha256:<hex>"},
     "repository_id": <n>,
     "budget_owners": {"review": {"budget_owner_kind": "app_installation", "budget_owner_id": "<id>"},
                       "implement": {"budget_owner_kind": "app_installation", "budget_owner_id": "<id>"}},
     "open_list_page_cap": 48, "closed_list_page_cap": 56, "open_fork_population": 17, "fork_closes_in_25h": 0,
     "busiest_hour_events": 7, "held_runs_per_change": 9, "ci_fork_runs_per_head": 1, "jobs_pages_per_run": 1,
     "ci_fork_jobs_runs_per_head": 6, "required_checks": 2, "check_runs_pages_per_check": 1, "reviews_pages_per_pr": 1,
     "retries_per_request": 0, "activation": null or {"at": "<RFC 3339>", "open_fork_prs": <F_a>,
     "frozen_closed_before": <n>, "ref": "<the activation record>"}, "basis": {"<number's key>": "<its source>"}}
- Coverage (contract v9): a unit is complete only when it is registered and closed, holds every request its close
  counts and no request or response numbered past it, the close's observation_digest equals the digest recomputed here
  (RFC 8785, observation_id order), and its registration is usable, equal to the journal's unit_open record and
  published no later than its first request. Otherwise it is partial, with its gaps listed, or unknown; a time no unit
  covers is unknown, never zero. A request whose start is recorded and whose response is not leaves its unit partial,
  with that gap, whatever its close counts. A record whose observation_id is not the one the recorder gives its kind and
  request_seq, that lacks a time its kind carries, or whose time is no calendar time, makes its unit unknown. A unit
  not complete with no close (whether the day files lost its last lines or all of them), with no timed record, or with
  a close counting a response that is not there or a request no record times (a close has no time), is never complete
  from its start (its registration's when the journal lacks one; with neither, its day's) to the window's end: nothing
  shows that its requests stopped before then.
- Destination and route: a request counts for an installation only when its record names api_host api.github.com. A
  request to any other host (a local stub's, as `legion fork-runs` built with e2e_forkruns_stub sends) is listed as a
  local observation of its unit, in no caller and in no installation's use. A route /repositories/<id>/… (GitHub's
  Link to a list's next page) is the repository's own route only when <id> is the census's repository_id; with any
  other id the request is in no class of the bound, and a finding.
- The exit status is 5, and nothing is read from GitHub and no file written, when the controller input is refused: a
  line, or a string of its JSON once decoded, holds a token or a body, the census, a day file or a registration names
  no Dispatch artifact at a fixed version with its sha256 digest, or a file of it cannot be read as the formats above.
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
# Printed controls of the entry's own fault ([citation 7]): the
# deciding jobs of 10 failed_checks removals whose named failing test was right to fail on the entry's own change.
CONTROL_OWN = (141930077019, 142378006153, 140968436076, 140985736518, 142524175984, 144290698039, 144130830539,
               143095061705, 141652473534, 141411149000)
EVENT_CLASSES = ("pull_request", "merge_group", "push", "schedule", "other")   # `merge_group`: every merge-group run
TRAIN_PREFIXES = ("force-march/", "automation/merge-bot/")   # ACME-8297's merge train: a group's ci.yaml branch
# The routes counted apart, (event, branch prefix): GitHub's merge queue, its `merge_group` runs and the replacement
# runs dispatched on its branches ([citation 1] R2), and the merge train's two branch prefixes.
ROUTES = (("merge_group", "gh-readonly-queue/"), ("workflow_dispatch", "gh-readonly-queue/"),
          ("workflow_dispatch", "force-march/"), ("workflow_dispatch", "automation/merge-bot/"))
RUNNING = ("queued", "in_progress", "waiting", "pending", "requested")   # run states with no conclusion yet
WORKERS = 4   # threads of pmap and concurrent `gh`/`dispatch` calls; --workers sets it
Run = collections.namedtuple("Run", "id path event status conclusion created updated started attempt head_sha head_branch "
                                    "title")
Job = collections.namedtuple("Job", "id name conclusion created started completed stepend runner bad_steps attempt")


def is_verdict(name):
    """Whether an Actions job is the verdict job: `ci-ok`, or `ci-ok (<...>)`, as ci.yaml names it on a
    workflow_dispatch run off main (`ci-ok (dispatch)`), which every train group run is."""
    return name == VERDICT or name.startswith(VERDICT + " (")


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
        self.sem = threading.Semaphore(WORKERS)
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
        with self.sem:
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
    with ThreadPoolExecutor(WORKERS) as ex:
        return list(ex.map(fn, items))


# ---------------------------------------------------------------------------------------------- runs and jobs
def slim_run(r):
    return Run(r["id"], sys.intern(r.get("path") or ""), sys.intern(r["event"]), r["status"], r["conclusion"],
               ts(r["created_at"]), ts(r["updated_at"]), ts(r.get("run_started_at")), r["run_attempt"],
               r["head_sha"], r.get("head_branch") or "", r.get("display_title") or "")


def train_group(r):
    """Whether a run is a train group run of ACME-8297's merge train: a `workflow_dispatch` run of ci.yaml on a
    branch under one of TRAIN_PREFIXES."""
    return r.event == "workflow_dispatch" and r.path.endswith("/ci.yaml") and r.head_branch.startswith(TRAIN_PREFIXES)


def merge_group_run(r):
    """Whether a run is a merge-group run: a `merge_group` run, or a train group run."""
    return r.event == "merge_group" or train_group(r)


def queue_pr(r):
    """The pull request a merge-group run's branch names (gh-readonly-queue/main/pr-<n>-<sha>), or None: a train group
    run's branch names none."""
    m = re.match(r"gh-readonly-queue/main/pr-(\d+)-", r.head_branch or "")
    return int(m.group(1)) if m else None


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
    """ci.yaml merge-group runs created in the day before the window (critical-path/list_runs.py's paths): each slice
    and page lists its `merge_group` runs, and its `workflow_dispatch` runs, of which only train group runs are kept
    (GitHub's branch filter takes a whole name, not a prefix)."""
    def walk(a, event):
        b = a + SLICE - timedelta(seconds=1)
        out, n = [], 1
        while True:
            d = gh.rest(f"{R}/workflows/ci.yaml/runs?event={event}&created={iso(a)}..{iso(b)}&per_page=100&page={n}")
            out += [slim_run(r) for r in d["workflow_runs"]]
            if len(d["workflow_runs"]) < 100 or n * 100 >= d["total_count"]:
                return out
            n += 1
    slices = [(start - LOOKBACK + i * SLICE, event) for i in range(int(LOOKBACK / SLICE))
              for event in ("merge_group", "workflow_dispatch")]
    return {r.id: r for part in pmap(lambda s: walk(*s), slices) for r in part if merge_group_run(r)}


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
    """The run's critical path, or None without a verdict job that ran. From the verdict (is_verdict) to the
    latest-ending job it judges (every job but those CI_OK_EXEMPT names, a missing list naming none) that ended
    before it, whenever the verdict was created; from there to the latest-ending declared predecessor, until a job
    declares none that ran. A job the graph cannot place goes to the latest-ending job that ended within 0.1 min
    before it was created, and the hop is counted. Returns the chain (first job first) and, in seconds: runner wait
    on the path, run created -> verdict completed, verdict tail and verdict wait."""
    exempt = graph.exempt if graph else EXEMPT_6FE28D84
    v = next((j for j in ran if is_verdict(j["name"])), None)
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
        if is_verdict(j.name) and j.completed and j.conclusion in ("success", "failure"):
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
    cand = [j for j in fails if j.completed and not is_verdict(j.name) and not (j.bad_steps and all(s[0] in AGG for s in j.bad_steps))]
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
    # Every failing leaf job of every failed merge-group run feeds the recurrence count, a count of PRs, except a train
    # group run's: it maps to no PR, and would count as one PR that is none. Its logs are not read for it.
    for pr, fails, run in mg_fails:
        if train_group(run):
            continue
        for j in fails:
            if j.conclusion in ("failure", "timed_out") and not is_verdict(j.name) and not (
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
            if failed_again or not same_suite(y) or is_verdict(y.name):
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


# ---------------------------------------------------------------------------------------------- merge train
# ACME-8297's merge train (the docstring's "Merge train"): a group's ci.yaml run tests a first-parent chain of merges,
# one a pull request, and the train's intake is the first line of each comment on its issue.
TRAIN_ISSUE = "ACME-8297"
TRAIN_MERGE = re.compile(r"Merge #(\d+) at ([0-9a-f]{7,40}) into merge group (\S+)")
TRAIN_ENTRY = re.compile(r"(READY|STACKED)\s+#?(\d+)\s+([0-9a-f]{40})\b")
# A WITHDRAW line names its PR by the number right after the word, else by the first #<n> of the line: `WITHDRAW #7184`,
# `WITHDRAW 7792 <sha>`, `WITHDRAWN READY #8149`, `WITHDRAW PORT #6972`, `WITHDRAWN: [pull request #8302](<url>)`.
TRAIN_WITHDRAW = re.compile(r"WITHDRAWN?\b:?\s*(?:(\d+)\b|[^#\n]*?#(\d+))")
TRAIN_WORD = re.compile(r"\s*(READY|STACKED|WITHDRAW)")


def train_line(body):
    """(kind, PR, head) of a comment whose first line is one of the train's lines: READY or STACKED with the PR and its
    full head SHA (`READY #<pr> <full head SHA> <issue key>`, [citation 8]), or WITHDRAW with the PR and
    head None (TRAIN_WITHDRAW's spellings); None for any other comment."""
    first = (body or "").split("\n", 1)[0].strip()
    if m := TRAIN_ENTRY.match(first):
        return m.group(1), int(m.group(2)), m.group(3)
    if m := TRAIN_WITHDRAW.match(first):
        return "WITHDRAW", int(m.group(1) or m.group(2)), None
    return None


def train_lines(gh):
    """The train's lines, from one `dispatch api` read of its issue's comments, kept in the cache as a REST answer is:
    {lines: [(time, kind, PR, head)] oldest first, a reply's first line counting as a top-level comment's; no_pr: how
    many comments begin READY, STACKED or WITHDRAW and name no PR; no_head: how many begin READY or STACKED and name a
    PR but no full head SHA; error: None}. lines is None, and error names why, when Dispatch cannot be read."""
    path = f"/api/v1/issues/{TRAIN_ISSUE}/comments"
    f = gh._file("dispatch\n" + path)
    d = gh._load(f)
    if d is None:
        try:
            with gh.sem:
                p = gh.run(["dispatch", "api", "--path", path], capture_output=True)
        except OSError as e:
            return {"lines": None, "no_pr": 0, "no_head": 0, "error": f"`dispatch` did not start: {e}"}
        if p.returncode != 0:
            said = ((p.stderr or b"") + (p.stdout or b""))[:200].decode(errors="replace").strip()
            return {"lines": None, "no_pr": 0, "no_head": 0, "error": f"`dispatch api --path {path}` failed: {said}"}
        try:
            d = json.loads(p.stdout)
        except ValueError:
            d = None
        if not isinstance(d, list):
            return {"lines": None, "no_pr": 0, "no_head": 0,
                    "error": f"`dispatch api --path {path}` gave no list of comments"}
        gh._store(f, p.stdout.decode())
    gh.stamp("lines", "dispatch\n" + path)
    lines, no_pr, no_head = [], 0, 0
    for c in d:
        body = c.get("body") or ""
        if got := train_line(body):
            lines.append((ts(c.get("created_at")), *got))
        elif TRAIN_WORD.match(body):
            if re.match(r"\s*(READY|STACKED)\s+#?\d+", body):
                no_head += 1
            else:
                no_pr += 1
    return {"lines": sorted(lines, key=lambda x: x[0] or 0), "no_pr": no_pr, "no_head": no_head, "error": None}


TRAIN_CAP = 500   # links walked at most a chain: one still on train merges there is UNKNOWN, never cut silently


def train_chains(gh, train_runs, unknown, cap=TRAIN_CAP):
    """Head -> its chain, [(PR, the PR's head)] head first, for each train group run's head: the merges `Merge #<pr> at
    <sha> into merge group <label>` met walking first parents from the head, each with its second parent (the PR's
    head, which the message's SHA begins). The walk stops at the chain's base, the first commit that is no such merge
    (a rebuilt group starts from main), whatever its age, and walks at most cap links: a chain still on train merges
    there, or one that stops at a commit that could not be read, is UNKNOWN for each run at its head, and the PRs past
    that point are left out. It walks one step of every chain at a time and reads that step's commits in GraphQL
    queries of at most 100 `object(oid:)` each, so the groups that stack on others' heads share their reads; each
    commit is kept in the cache by its SHA, as its git commits read (`repos/.../git/commits/<sha>`) would be. Returns
    the chains and {commits walked, queries made, REST calls made, commits taken from the cache, chains cut}."""
    path = lambda oid: f"repos/{REPO}/git/commits/{oid}"
    heads, rest_before, queries, cached = {r.head_sha for r in train_runs.values()}, gh.rest_calls, [], 0

    def batch(oids):
        q = 'query{repository(owner:"cybermonklabs",name:"legion"){' + " ".join(
            f'c{o}:object(oid:"{o}"){{... on Commit{{message committedDate parents(first:2){{nodes{{oid}}}}}}}}'
            for o in oids) + "} rateLimit{remaining cost}}"
        queries.append(len(oids))
        try:
            repo = gh.graphql(q, cache=False)["data"].get("repository") or {}
        except ApiError as e:
            unknown.extend((f"commit {o[:12]}", f"a train group's chain stops at it: it could not be read ({e})")
                           for o in oids)
            return {}
        got = {}
        for o in oids:
            c = repo.get(f"c{o}")
            if not c:
                unknown.append((f"commit {o[:12]}", "a train group's chain stops at it: GitHub has no such commit"))
                continue
            got[o] = {"message": c.get("message"), "parents": [{"sha": x["oid"]} for x in c["parents"]["nodes"]],
                      "committer": {"date": c.get("committedDate")}}
            gh._store(gh._file(path(o)), json.dumps(got[o]))
        return got

    def fact(c):
        if c is None:
            return None
        m, parents = TRAIN_MERGE.match(c.get("message") or ""), [x["sha"] for x in c.get("parents") or []]
        link = (int(m.group(1)), parents[1]) if m and len(parents) == 2 and parents[1].startswith(m.group(2)) else None
        return link, parents[0] if parents else None
    facts, frontier, step = {}, set(heads), 0
    while frontier and step <= cap:   # step s reads the commits s links below a head: each chain's first cap + 1 commits
        got = {o: gh._load(gh._file(path(o))) for o in sorted(frontier)}
        cached += sum(1 for c in got.values() if c is not None)
        need = [o for o, c in got.items() if c is None]
        for part in pmap(batch, [need[i:i + 100] for i in range(0, len(need), 100)]):
            got.update(part)
        facts.update({o: fact(c) for o, c in got.items()})
        frontier = {facts[o][1] for o in got if facts[o] and facts[o][0] and facts[o][1]} - set(facts)
        step += 1
    chains, cut = {}, 0
    for h in sorted(heads):
        out, o, seen = [], h, set()
        while facts.get(o) and facts[o][0] and o not in seen and len(out) < cap:
            seen.add(o)
            out.append(facts[o][0])
            o = facts[o][1]
        chains[h] = out
        if facts.get(o) is None or facts[o][0] is not None:   # no base reached: past the cap, or not read
            cut += 1
            why = f"past the cap of {cap} links" if facts.get(o) else "which could not be read"
            unknown += [(f"run {i}", f"its train chain stops after {len(out)} links at commit {o[:12]}, {why}: the "
                         "pull requests beyond it are left out of the train's figures")
                        for i, r in sorted(train_runs.items()) if r.head_sha == h]
    return chains, {"commits": len(facts), "queries": len(queries), "rest": gh.rest_calls - rest_before,
                    "cached": cached, "cut": cut}


def train_holds(train_runs, chains, prs):
    """Run id -> {PR: (its head in the run's chain, how many links of the chain sit above its own)} for each train
    group run: the PRs its chain holds that had not merged when the run was created. A group stacked on earlier
    groups' heads holds their merges too, and a PR of theirs that landed before the run was created is not its. A PR
    that was not read is held by none."""
    out = {}
    for i, r in train_runs.items():
        held = {}
        for above, (n, head) in enumerate(chains.get(r.head_sha, [])):
            p = prs.get(n)
            if p is not None and (p["merged"] is None or p["merged"] > r.created):
                held.setdefault(n, (head, above))
        out[i] = held
    return out


def train_removals(train_runs, holds, mg_sum, lines, prs, start, end):
    """The train's removals in [start, end): each PR a train group run held when the run concluded failure (with its
    failing job, deciding_job's pick at the run's last update) or cancelled, dated at that update, unless the PR had
    merged by then (an upstream group's PR that a stacked run held); and each WITHDRAW line that ended an entry: the
    lines are replayed from the first, a READY or STACKED line opens an entry of a PR not merged by then and a WITHDRAW
    line closes an open one, so a second WITHDRAW with no entry between, or one after the merge, counts once at most.
    Rows {pr, t, reason, run, job}, by time."""
    def merged_by(n, t):
        p = prs.get(n)
        return p is not None and p["merged"] is not None and p["merged"] <= t
    rows = []
    for i, r in sorted(train_runs.items()):
        if r.status != "completed" or r.conclusion == "success" or not start.timestamp() <= r.updated < end.timestamp():
            continue
        reason = {"failure": "failed run", "timed_out": "failed run", "cancelled": "cancelled run"}.get(
            r.conclusion, f"run concluded {r.conclusion}")
        job = deciding_job((mg_sum.get(i) or {}).get("fails") or [], r.updated) if reason == "failed run" else None
        rows += [dict(pr=n, t=r.updated, reason=reason, run=r, job=job) for n in sorted(holds.get(i) or {})
                 if not merged_by(n, r.updated)]
    open_entry = set()
    for t, kind, n, _ in lines or []:
        if t is None or merged_by(n, t):
            continue
        if kind != "WITHDRAW":
            open_entry.add(n)
        elif n in open_entry:
            open_entry.discard(n)
            if start.timestamp() <= t < end.timestamp():
                rows.append(dict(pr=n, t=t, reason="withdraw line", run=None, job=None))
    return sorted(rows, key=lambda x: (x["t"], x["pr"]))


def train_waiting(gh, lines, prs, end):
    """The train's entries waiting at end: each PR whose newest line before end is READY or STACKED (not WITHDRAW),
    that had not merged by end and was not closed unmerged before end, as (age since that line, PR), oldest first.
    The state and closedAt of each PR that would be listed are read in GraphQL queries of at most 100 pull requests,
    scalar fields only. Also returns the PRs left out because they were not read, those left out as closed, and those
    whose state could not be read, which stay listed."""
    newest = {}
    for t, kind, n, _ in lines:
        if t is not None and t < end.timestamp():
            newest[n] = (t, kind)
    out, unread, closed, unstated = [], [], set(), []
    for n, (t, kind) in newest.items():
        p = prs.get(n)
        if kind == "WITHDRAW" or (p is not None and p["merged"] is not None and p["merged"] < end.timestamp()):
            continue
        if p is None:
            unread.append(n)
        else:
            out.append((end.timestamp() - t, n))
    nums = sorted(n for _, n in out)
    for part in (nums[i:i + 100] for i in range(0, len(nums), 100)):
        q = 'query{repository(owner:"cybermonklabs",name:"legion"){' + " ".join(
            f"p{n}:pullRequest(number:{n}){{number state closedAt mergedAt}}" for n in part) + "} rateLimit{remaining cost}}"
        try:
            repo = gh.graphql(q)["data"].get("repository") or {}
        except ApiError:
            repo = {}
        for n in part:
            s = repo.get(f"p{n}")
            if not s:
                unstated.append(n)
            elif s.get("state") == "CLOSED" and s.get("closedAt") and ts(s["closedAt"]) < end.timestamp():
                closed.add(n)
    return (sorted((x for x in out if x[1] not in closed), reverse=True), sorted(unread), sorted(closed),
            sorted(unstated))


# ---------------------------------------------------------------------------------------------- measures
def mg_by_pr(mg_runs):
    by = collections.defaultdict(list)
    for r in mg_runs.values():
        if (n := queue_pr(r)) is not None:
            by[n].append(r)
    return by


SPLIT = {"queue": ("own CI: last push -> first green ci-ok", "green -> first enqueue at the final head",
                   "wait for a build slot: last enqueue -> first merge-group run of that entry",
                   "earlier queue rounds and rebuilds", "the merge-group run that merged", "ci-ok -> merged"),
         "train": ("own CI: last push -> first green ci-ok", "green -> first READY or STACKED line at the final head",
                   "wait for a build slot: that line -> first train group run holding the pull request",
                   "earlier train rounds", "the train group run that landed it", "ci-ok -> merged")}
TO_MERGE = {"queue": ("last enqueue -> merge", "first enqueue (any head) -> merge", "first ready head -> merge"),
            "train": ("last READY or STACKED line -> merge", "first READY or STACKED line (any head) -> merge",
                      "first ready head -> merge")}


def merged_split(prs, mg_runs, mg_sum, start, end, unknown, train):
    """Last push -> merge of each PR merged into main in the window, by the route that merged it, cut at monotone
    points (a later point never precedes an earlier one, so the parts add up to the total). PRs merged into other
    branches are only counted.
    The train merged a PR when a train group run created before its merge holds it (train["holds"]) and no
    `merge_group` run's head is its merge commit. Every other PR is read as GitHub's queue merged it, as v22 reads it:
    the merging run is the `merge_group` run whose head is the merge commit, and a PR with none (neither route) is
    UNKNOWN. For the train, the split's entry is the PR's first READY or STACKED line naming its final head; "first
    line (any head) -> merge" starts at its first line of any head, with no reset at a removal or a WITHDRAW. The
    landing run is, of the green train group runs holding its final head that completed (their last update) before the
    merge, the one with the fewest chain links above the PR's own link, ties to the latest completion: a group stacked
    on the PR's group and created before the PR merged holds it too, from further up. Every other run holding it is an
    earlier round. Fallback, {PR: why}: a PR with no line before its merge ("none"), or every PR when the lines were not
    read ("unread", train["lines"] None), has its line rows start at its first train group run's creation; that PR, and
    one whose lines name no final head ("head"), has its split's entry at the first train group run holding its final
    head.
    Returns the merged PRs, the PRs merged elsewhere, {route: {prs, parts, totals, times}, the train's also landed:
    {PR: landing run id}}, how many first ready heads were not the final head, the fallback PRs, the earlier rounds by
    conclusion, and how many PRs neither route merged."""
    queue_runs = {i: r for i, r in mg_runs.items() if not train_group(r)}
    by_pr, by_sha = mg_by_pr(queue_runs), {r.head_sha: r for r in queue_runs.values()}
    held_by, lines_of = collections.defaultdict(list), collections.defaultdict(list)
    for i, held in train["holds"].items():
        for n in held:
            held_by[n].append(train["runs"][i])
    for t, kind, n, sha in train["lines"] or []:
        if kind != "WITHDRAW" and t is not None:
            lines_of[n].append((t, sha))
    split = {k: {"prs": [], "parts": {x: [] for x in SPLIT[k]}, "totals": [], "times": {x: [] for x in TO_MERGE[k]}}
             for k in SPLIT}
    split["train"]["landed"] = {}
    merged, elsewhere, ready_not_final, fallback, rounds, neither = [], [], 0, {}, collections.Counter(), 0
    for n, p in sorted(prs.items()):
        if p["merged"] is None or not start.timestamp() <= p["merged"] < end.timestamp():
            continue
        if p["base"] != "main":
            elsewhere.append(n)
            continue
        merged.append(n)
        me = next((e for e in p["events"] if e[1] == "MergedEvent"), None)
        t_merge = me[0] if me else p["merged"]
        run = by_sha.get(me[4]) if me and me[4] else None
        held = sorted((r for r in held_by.get(n, []) if r.created < t_merge), key=lambda r: (r.created, r.id))
        s = split["train" if held and run is None else "queue"]
        s["prs"].append(n)
        times = s["times"]
        if p.get("ready"):
            times["first ready head -> merge"].append(max(0, t_merge - p["ready"][0]))
            ready_not_final += p["ready"][1] != p["head"]
        why = None
        if s is split["queue"]:
            neither += run is None
            enq = [e[0] for e in p["events"] if e[1] == "AddedToMergeQueueEvent" and e[0] <= t_merge]
            if enq:
                times["last enqueue -> merge"].append(t_merge - enq[-1])
                times["first enqueue (any head) -> merge"].append(t_merge - enq[0])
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
        else:
            intake = [(t, sha) for t, sha in lines_of.get(n, []) if t <= t_merge]
            if not intake:
                fallback[n] = "none" if train["lines"] is not None else "unread"
            first_in, last_in = (intake[0][0], intake[-1][0]) if intake else (held[0].created, held[0].created)
            times[TO_MERGE["train"][0]].append(t_merge - last_in)
            times[TO_MERGE["train"][1]].append(t_merge - first_in)
            land = min((r for r in held if r.conclusion == "success" and r.updated < t_merge
                        and train["holds"][r.id][n][0] == p["head"]),
                       key=lambda r: (train["holds"][r.id][n][1], -r.updated, -r.id), default=None)
            if land is not None:
                split["train"]["landed"][n] = land.id
            rounds.update(r.conclusion or r.status for r in held if r is not land)
            if p["push"] is None:
                why = "no pull_request run on its final head"
            elif p["green"] is None:
                why = "no green ci-ok on its final head"
            elif land is None:
                why = "no green train group run holding its final head completed before its merge"
            elif (mg_sum.get(land.id) or {}).get("ciok") is None:
                why = f"the ci-ok of its landing run {land.id} was not read"
            if why:
                unknown.append((f"PR {n}", f"merged by the train, left out of the split: {why}"))
                continue
            entry = next((t for t, sha in intake if sha == p["head"]), None)
            if entry is None:
                fallback.setdefault(n, "head")
                entry = min(r.created for r in held if train["holds"][r.id][n][0] == p["head"])
            first_run = min((r.created for r in held if r.created >= entry), default=land.created)
            pts = [p["push"], p["green"], entry, entry, first_run, land.created, mg_sum[land.id]["ciok"], t_merge]
        for i in range(1, len(pts)):
            pts[i] = max(pts[i], pts[i - 1])
        d = [pts[i + 1] - pts[i] for i in range(7)]
        for k, v in zip(s["parts"], (d[0], d[1], d[3], d[2] + d[4], d[5], d[6])):
            s["parts"][k].append(v)
        s["totals"].append(pts[-1] - pts[0])
    return merged, elsewhere, split, ready_not_final, fallback, rounds, neither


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
    run name (ci.yaml's run-name, [citation 1] R2) names `replaces-run` = that run and `job` = the job's
    ci.yaml id, its caller's, or `changes`; and the entry's next removal, if any. A train group run's job has neither:
    its branch names no PR and is no gh-readonly-queue/ branch. The two exceptions the root's R2 names, a lost runner
    of the verdict job `ci-ok` and a cancelled `pr-title`, are printed again with their removal and the count of
    same-head re-entries after it (an enqueue with no push between)."""
    exceptions, by_pr = [], mg_by_pr(mg)
    dispatches = collections.defaultdict(list)
    for r in runs.values():
        if r.event == "workflow_dispatch" and r.path.endswith("/ci.yaml") and r.head_branch.startswith("gh-readonly-queue/"):
            dispatches[(r.head_branch, r.head_sha)].append(r)
    rows, gaps, whole, other, inf = [], [], 0, 0, float("inf")
    for i, r in sorted(mg.items()):
        if i not in mg_sum:
            continue
        n = queue_pr(r)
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
            kind = ("lost runner of the verdict job" if is_verdict(j.name) and j.id in lost and decided else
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
            rows.append([r.id, f"#{n}" if n is not None else "none", f"`{j.name}` ({j.id})", iso(j.completed),
                         r.conclusion or r.status,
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
            "([citation 1] R2); a train group run's job has none, and no PR, since its branch is no "
            f"`gh-readonly-queue/` branch. Job end -> replacement created: p50 / p90 {m1(pct(gaps, .5))} / "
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
    """Seeded sample of the runs other than merge groups (`merge_group` and train group runs, whose jobs are all read),
    by stratum (event, workflow, conclusion). Each stratum gets runs in proportion to its summed run wall time (at
    least one), so the big strata are read most."""
    strata = collections.defaultdict(list)
    for r in runs.values():
        if not merge_group_run(r):
            strata[(r.event, r.path, r.conclusion or r.status)].append(r)
    wall = {k: sum(max(0, (r.updated or 0) - (r.started or r.updated or 0)) for r in v) for k, v in strata.items()}
    W = sum(wall.values()) or 1
    plan = {}
    for k, v in sorted(strata.items(), key=lambda kv: tuple(map(str, kv[0]))):
        n = min(len(v), max(1, round(total * wall[k] / W)))
        plan[k] = (len(v), random.Random(f"{seed}|{k[0]}|{k[1]}|{k[2]}").sample(sorted(v, key=lambda r: r.id), n))
    return plan


def minutes_by_event(mg, mg_sum, plan, got):
    """Runs, runs read and runner-minutes of each event class: every merge-group run, read whole, under `merge_group`
    (train group runs among them, which minutes_strata leaves out), and each stratum's sampled mean scaled up to its run
    count under its event's class. Returns those and the run count of each event `other` holds."""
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
    return agg, other_events


def route_counts(mg, runs):
    """Run count of each route of ROUTES, in every state (a cancelled run counts): the merge-group runs (mg) by event
    and branch prefix, and the replacement runs, the `workflow_dispatch` runs of ci.yaml on gh-readonly-queue/ among
    runs, which are no merge-group runs. Each run counts once."""
    seen = {i: r for i, r in runs.items() if r.event == "workflow_dispatch" and r.path.endswith("/ci.yaml")
            and r.head_branch.startswith("gh-readonly-queue/")} | mg
    out = collections.Counter(dict.fromkeys(ROUTES, 0))
    for r in seen.values():
        for k in ROUTES:
            if r.event == k[0] and r.head_branch.startswith(k[1]):
                out[k] += 1
                break
    return out


def routes_text(counts, keys):
    """'`<event>` on `<prefix>` <n>, ...' for each route of keys."""
    return ", ".join(f"`{ev}` on `{p}` {counts[(ev, p)]:,}" for ev, p in keys)


# ---------------------------------------------------------------------------------------------- report
def table(head, rows):
    out = ["| " + " | ".join(head) + " |", "| " + " | ".join("---" for _ in head) + " |"]
    return out + ["| " + " | ".join(str(c) for c in r) + " |" for r in rows]


def suites_section(green_mg, mg, mg_sum):
    """The `## Merge-group suites` section: per caller, over the successful attempt-1 merge-group runs read
    (`merge_group` and train group runs), the runs that selected it, its work path and its runner-minutes."""
    fam = collections.defaultdict(list)
    for i in green_mg:
        for c, v in ((mg_sum.get(i) or {}).get("families") or {}).items():
            fam[c].append(v)
    nread = sum(1 for i in green_mg if i in mg_sum)
    rows = sorted(([c, f"{100 * len(v) / (nread or 1):.0f}% ({len(v)})", p50_90([w for w, _ in v]),
                    pct([m for _, m in v], .5)] for c, v in fam.items()),
                  key=lambda r: (-(pct([w for w, _ in fam[r[0]]], .5) or 0), r[0]))
    by_route = route_counts({i: mg[i] for i in green_mg if i in mg_sum}, {})
    return ["## Merge-group suites", "",
            f"Per caller (a called workflow such as envoy-go, or a top-level job), over the {nread:,} successful "
            f"attempt-1 merge-group runs read ({routes_text(by_route, ROUTES[:1] + ROUTES[2:])}). Work path: the "
            "longest chain of job started -> last step's end through the caller's own jobs, a job following each job "
            "of its caller that ended before it was created; runner waits left out. Selected: runs where at least one "
            "of its jobs ran. Runner-minutes: over the runs that selected it.", ""] + \
        table(["Suite", "Selected", "Work path p50 / p90 (min)", "Runner-minutes p50"], rows) + [""]


def merged_section(merged, elsewhere, split, ready_not_final, fallback, rounds, neither, info):
    """The `## Merged pull requests` section from merged_split: the pull requests of each route, each route's split
    of last push -> merge and its times to merge, and how the train's points are read."""
    q, t = split["queue"], split["train"]
    out = ["## Merged pull requests", "",
           f"**{len(merged):,} pull requests merged into `main`** in the window ({len(elsewhere)} more merged into other "
           f"branches and are left out: {', '.join(f'#{n}' for n in elsewhere) or 'none'}). By the route that merged "
           f"them: ACME-8297's merge train {len(t['prs']):,}, GitHub's merge queue {len(q['prs']) - neither:,}, "
           f"neither {neither:,}. {len(q['totals']) + len(t['totals']):,} of the {len(merged):,} have every point of the "
           "split; the others are UNKNOWN below, with the reason. Each point is clamped to be no earlier than the one "
           "before it, so the parts add up to last push -> merge.", "",
           "The train merged a pull request when a train group run created before its merge holds it and no "
           "`merge_group` run's head is its merge commit; GitHub's queue merged it when a `merge_group` run's head is "
           "its merge commit. A pull request that neither route merged is read as GitHub's queue is, so it is UNKNOWN.",
           ""]
    for route, title in (("queue", "GitHub's merge queue"), ("train", "ACME-8297's merge train")):
        s = split[route]
        S = sum(s["totals"]) or 1
        rows = [[k, p50_90(v), f"{100 * sum(v) / S:.1f}%"] for k, v in s["parts"].items()]
        rows.append(["**last push -> merge**", p50_90(s["totals"]), "100%"])
        out += [f"{title}: {len(s['totals']):,} of its {len(s['prs']):,} pull requests have every point of the split"
                + (f" (the {neither:,} that neither route merged are among them)" if route == "queue" else "") + ".", ""]
        out += table(["Part", "p50 / p90 (min)", "Share of summed time"], rows) + [""]
        out += [f"Mean last push -> merge: {m1(sum(s['totals']) / len(s['totals']) / 60) if s['totals'] else 'n/a'} "
                "min.", ""]
        out += table(["Time to merge", "p50 / p90 (min)", "PRs"], [[k, p50_90(v), len(v)] for k, v in s["times"].items()])
        out += [""]
    whys = {"unread": f"Dispatch's lines were not read ({info['error']})",
            "none": "no READY or STACKED line named it before its merge",
            "head": "its lines before its merge named no final head"}
    by_why = collections.defaultdict(list)
    for n, k in sorted(fallback.items()):
        by_why[k].append(f"#{n}")
    out += ["The train's points: the entry is the pull request's first READY or STACKED line on [citation 2] "
            "(a comment's first line) that names its final head; the wait for a build slot runs from it to the first "
            "train group run that holds the pull request; earlier train rounds run from that run to the landing run, "
            "which is, of the green train group runs holding its final head that completed before the merge, the one "
            "with the fewest chain links above the pull request's own (ties to the latest completion), so a group "
            "stacked on its group does not take its landing; then come the landing run's `ci-ok` and the merge. The "
            "runs that held a train-merged pull request and did not land it, by conclusion: "
            + (", ".join(f"{k} {v:,}" for k, v in rounds.most_common()) or "none") + ". "
            f"Entry fallback, at the first train group run holding the final head (and, for a pull request with no line, "
            f"the start of its two line rows above at its first train group run): {len(fallback):,} pull requests"
            + "".join(f"; {len(ns):,} because {whys[k]}: {', '.join(ns)}" for k, ns in by_why.items()) + ".", ""]
    n_ready = sum(len(s["times"]["first ready head -> merge"]) for s in split.values())
    out += ["First enqueue (any head): the PR's first `AddedToMergeQueueEvent`, with no reset at a removal. First READY "
            "or STACKED line (any head): the PR's first such line, with no reset at a failed or cancelled round or a "
            "WITHDRAW line. First ready head: of every head the PR had, the earliest one with an approving review on "
            "it and green `ci-ok` and `pr-title` (the two required checks) on it; the time starts at the latest of "
            f"those three. PRs with no such head are left out of that row. **{ready_not_final} of the {n_ready} PRs "
            "had a first ready head that was not their final head.**", ""]
    return out


def train_removal_section(rows, info):
    """The merge train's part of `## Queue removals`: its removals in the window by reason, and each failed run with
    its failing job and the pull requests it held."""
    by, failed = collections.defaultdict(lambda: [0, set()]), {}
    for x in rows:
        by[x["reason"]][0] += 1
        by[x["reason"]][1].add(x["pr"])
        if x["reason"] == "failed run":
            failed.setdefault(x["run"].id, (x["run"], x["job"], []))[2].append(x["pr"])
    out = ["### ACME-8297's merge train", "",
           f"{len(rows):,} removals in the window. A removal is each pull request a train group run held when the run "
           "concluded failure (with the run's failing job: the first failing leaf job to complete, as for "
           "`failed_checks`) or cancelled, dated at the run's last update, or a WITHDRAW line"
           + (f" (no WITHDRAW line is counted: Dispatch's lines were not read, {info['error']})" if info["lines"] is None
              else "") + ". GitHub's queue removals above are apart.", ""]
    out += table(["Reason", "Removals", "Pull requests"],
                 [[k, v[0], len(v[1])] for k, v in sorted(by.items(), key=lambda kv: (-kv[1][0], kv[0]))]) + [""]
    out += ["Failed runs, each with its failing job and the pull requests it held: " + ("none." if not failed else ""),
            ""] + [f"- run {r.id} (`{r.head_branch}`, {iso(r.updated)}): "
                   + (f"`{j.name}` (job {j.id})" if j else "no failing job read") + "; "
                   + ", ".join(f"#{n}" for n in ns) + "." for r, j, ns in failed.values()]
    return out + [""]


def self_test():
    """Fixtures: a merge-group run whose verdict job `ci-ok` lost its runner, then a failed_checks removal 10 s later,
    then 0, 1 or 2 enqueues with no push between (a push after the removal ends the same head): exactly one passes;
    a push between two enqueues leaves one same-head re-entry, which passes. A cancelled `pr-title` followed by a
    failed_checks removal within 15 min gets a row; one followed by a merge_conflict removal gets none. ACME-8297's
    merge train: a train group run on force-march/ and one on automation/merge-bot/ are merge-group runs, listed for
    the day before the window and in the `## Merge-group suites` rows; each run counts once, and a train group run
    never as a pull-request run, an other run or a PR's run. The train's route, from fixture chains and pull requests
    (a fake GraphQL) and fixture comments (a fake `dispatch`): the chain walk reads one GraphQL query a step and no
    REST call; a PR in a two-group stack belongs to its own group alone; its own group's green run lands it though a
    green run stacked above it also held it; a failed round then a landing round gives one removal and keeps the first
    entry; a failed Dispatch read names the fallback entry; a READY line with no merge or WITHDRAW is still waiting,
    unless its PR closed unmerged before the end. A train group run's verdict job is `ci-ok (dispatch)`, ci.yaml's
    name for it on a workflow_dispatch run off main: summarize records its success as the run's ci-ok and
    critical_path finds the path back from it, with and without the workflow files, so the train's split reads the
    landing run; a failed one is the run's verdict and no failing job of it. Returns the exit code."""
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
    # The entry's own fault, tight form ([citation 7], tightened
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
    # Job logs under gh 2.98 ([citation 9]): a gh that takes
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
    # ACME-8297's merge train. A window's listing: a `merge_group` run, a train group run on each prefix, a
    # pull-request run, a replacement run on gh-readonly-queue/ and a `workflow_dispatch` run on main; GitHub lists the
    # same ci.yaml runs in the first slice of the day before. Each train group run is in the merge-group cohort, the
    # day-before listing and the suites' rows ((a) force-march/, (b) automation/merge-bot/); each run counts once,
    # and a train group run as no pull-request run, other run or PR's run (c).
    ci, sha = ".github/workflows/ci.yaml", lambda i: f"{i:040x}"
    mkr = lambda i, ev, br, c="success": Run(i, ci, ev, "completed", c, 5000.0 + i, 5600.0 + i, 5000.0 + i, 1, sha(i),
                                             br, "")
    queue = mkr(101, "merge_group", "gh-readonly-queue/main/pr-7-" + sha(1))
    march = mkr(102, "workflow_dispatch", "force-march/gM11")
    bot = mkr(103, "workflow_dispatch", "automation/merge-bot/gM12")
    listing = {r.id: r for r in (queue, march, bot, mkr(104, "pull_request", "feature/x"),
                                 mkr(105, "workflow_dispatch", queue.head_branch, "cancelled"),
                                 mkr(106, "workflow_dispatch", "main"))}
    as_json = lambda r: {"id": r.id, "path": r.path, "event": r.event, "status": r.status, "conclusion": r.conclusion,
                         "created_at": iso(r.created), "updated_at": iso(r.updated), "run_started_at": iso(r.started),
                         "run_attempt": r.attempt, "head_sha": r.head_sha, "head_branch": r.head_branch,
                         "display_title": r.title}
    start, paths = datetime(2026, 12, 9, tzinfo=timezone.utc), []

    class Listing:   # GitHub's list of ci.yaml runs of one event: the fixtures in the day's first slice, none after
        @staticmethod
        def rest(path):
            paths.append(path)
            ev = re.search(r"event=(\w+)", path).group(1)
            got = [as_json(r) for r in listing.values() if r.event == ev and f"={iso(start - LOOKBACK)}.." in path]
            return {"total_count": len(got), "workflow_runs": got}
    lb = list_mg_lookback(Listing, start)
    mg = {i: r for i, r in listing.items() if merge_group_run(r)}   # reading()'s cohort of a fresh listing
    green = sorted(i for i, r in mg.items() if r.conclusion == "success" and r.attempt == 1)
    mg_sum = {101: {"minutes": 30, "families": {"envoy-go": (600.0, 10)}},
              102: {"minutes": 40, "families": {"envoy-go": (1200.0, 20), "march-suite": (300.0, 5)}},
              103: {"minutes": 50, "families": {"envoy-go": (900.0, 15), "bot-suite": (240.0, 4)}}}
    suites = suites_section(green, mg, mg_sum)
    for label, r, suite, row, route in (("(a) force-march/", march, "march-suite", "(1) | 5.0 / 5.0 | 5 |", ROUTES[2]),
                                        ("(b) automation/merge-bot/", bot, "bot-suite", "(1) | 4.0 / 4.0 | 4 |",
                                         ROUTES[3])):
        miss = [name for name, ok in (
            ("merge-group cohort", r.id in mg), ("day-before listing", r.id in lb),
            ("suites' rows", any(l.startswith(f"| {suite} | ") and l.endswith(row) for l in suites)),
            ("suites' route count", f"`{route[0]}` on `{route[1]}` 1" in suites[2])) if not ok]
        got = "in" if not miss else "left out of the " + ", ".join(miss)
        bad += got != "in"
        print(f"self-test train group run {label}, in the merge-group rows: {got} (expected in)")
    plan = minutes_strata(listing, 10, 6469)
    sampled = {r.id: {"minutes": 7} for _, smp in plan.values() for r in smp}
    agg, other_events = minutes_by_event(mg, mg_sum, plan, sampled)
    rc = route_counts(mg, listing)
    stop = Job(31, "envoy-go / build", "cancelled", 5102.0, 5110.0, 5200.0, 5200.0, "runner", (), 1)
    row = next((l for l in cancelled_jobs({102: march}, {102: {"fails": [stop], "last_ok": 5500.0}},
                                          {7: {"events": []}}, listing, {}, {}, set(), {}) if l.startswith("| 102 | ")),
               "")
    fail = Job(41, "envoy-go / test", "failure", 5100.0, 5110.0, 5300.0, 5300.0, "runner",
               (("Run tests", 5110.0, 5300.0, "failure"),), 1)
    n_logs, _ = classify_failed_checks(None, None, True, [], [(queue_pr(r), [fail._replace(id=fail.id + r.id)], r)
                                                               for r in (queue, march, bot)], [], {})
    twice = [name for name, ok in (
        ("runner-minutes rows", [agg[e][0] for e in ("merge_group", "pull_request", "other")] == [3, 1, 2]
         and sum(g[0] for g in agg.values()) == len(listing) and other_events == {"workflow_dispatch": 2}),
        ("route counts", [rc[k] for k in ROUTES] == [1, 1, 1, 1] and sum(rc.values()) == 4),
        ("suites' runs", any(l.startswith("| envoy-go | 100% (3) | 15.0 / 20.0 | 15 |") for l in suites)),
        ("PR of its branch", queue_pr(queue) == 7 and queue_pr(march) is None and queue_pr(bot) is None
         and queue_pr(march._replace(head_branch="force-march/pr-8-" + sha(2))) is None
         and mg_by_pr(mg) == {7: [queue]}),
        ("PR of its cancelled job's row", row.split(" | ")[1:2] == ["none"]),
        ("PRs failing with a signature", n_logs == 1)) if not ok]
    got = "once" if not twice else "wrong in the " + ", ".join(twice)
    bad += got != "once"
    print(f"self-test train group run counted once, never as a pull-request run: {got} (expected once)")
    events = sorted(re.search(r"event=(\w+)", p).group(1) for p in paths)
    got = f"{events.count('merge_group')} merge_group and {events.count('workflow_dispatch')} workflow_dispatch calls"
    want = f"{int(LOOKBACK / SLICE)} merge_group and {int(LOOKBACK / SLICE)} workflow_dispatch calls"
    bad += got != want
    print(f"self-test day-before listing, one call per event, slice and page: {got} (expected {want})")
    # ACME-8297's merge train. Groups 1 (#1) and 2 (#2, stacked on group 1's head) on main, group 2 run early (2s,
    # green, and 2f, failed after #1 merged) and late (failed); group 3 (#3 at one head) run twice: failed, then green;
    # group 4 (#9) green; group 5 (#14) stacked on group 0 (#7), whose merge commit is far older than the lookback. #3
    # posts READY twice (again after the failed round), #4 READY, #5 READY then WITHDRAW twice, #6 STACKED, #8 READY then
    # closed unmerged, #9 READY at an old head after its last push and then at its final head, #12 READY then WITHDRAWN
    # in the `[pull request #12](<url>)` spelling. #1 merges between the runs of groups 1 and 2, #6 before the end.
    hx = lambda c: c * 40
    commits = {hx("a"): ("Merge #1 at 111111111111 into merge group 1", [hx("0"), hx("1")], 900),
               hx("b"): ("Merge #2 at 222222222222 into merge group 2", [hx("a"), hx("2")], 2900),
               "ab" * 20: ("Merge #2 at 222222222222 into merge group 2s", [hx("a"), hx("2")], 1550),
               "ac" * 20: ("Merge #2 at 222222222222 into merge group 2f", [hx("a"), hx("2")], 1650),
               hx("c"): ("Merge #3 at 333333333333 into merge group 3", [hx("0"), hx("3")], 950),
               hx("d"): ("Merge #3 at 333333333333 into merge group 3b", [hx("0"), hx("3")], 1950),
               "4a" * 20: ("Merge #9 at 9a9a9a9a9a9a into merge group 4", [hx("0"), "9a" * 20], 950),
               "7b" * 20: ("Merge #7 at 7a7a7a7a7a7a into merge group 0", [hx("0"), "7a" * 20], -100000),
               "7c" * 20: ("Merge #14 at 7d7d7d7d7d7d into merge group 5", ["7b" * 20, "7d" * 20], 2050),
               hx("0"): ("Fix the build (#99)", [hx("9")], 100)}
    states = {4: ("OPEN", None), 8: ("CLOSED", 2600)}

    def graphql(q, cache=True, **variables):   # GitHub's GraphQL for the fixtures: commits by oid, PRs by number
        repo = {}
        for o in re.findall(r"c([0-9a-f]{40}):object", q):
            c = commits.get(o)
            repo["c" + o] = c and {"message": c[0], "committedDate": iso(c[2]),
                                   "parents": {"nodes": [{"oid": x} for x in c[1]]}}
        for n in map(int, re.findall(r"p(\d+):pullRequest", q)):
            state, closed_at = states.get(n, ("OPEN", None))
            repo[f"p{n}"] = {"number": n, "state": state, "closedAt": closed_at and iso(closed_at), "mergedAt": None}
        return {"data": {"repository": repo}}
    comments = [{"created_at": iso(t), "body": b} for t, b in (
        (830, f"READY #9 {'9b' * 20} ACME-5"), (900, f"READY #3 {hx('3')} ACME-1"),
        (930, f"READY #9 {'9a' * 20} ACME-5"), (950, f"READY #1 {hx('1')} ACME-1"), (1100, f"STACKED #6 {hx('6')}"),
        (1200, f"READY #4 {hx('4')} ACME-2"), (1250, f"READY #8 {hx('8')} ACME-4"),
        (1300, f"READY #5 {hx('5')} ACME-3"), (1400, "WITHDRAWN #5 the head moved"), (1450, "WITHDRAW #5"),
        (1500, f"READY #3 {hx('3')} ACME-1\n\nAgain, after the failed round."), (1600, "Not a line of the train."),
        (1660, "WITHDRAWN as discussed"), (1670, "READY #15 (cybermonklabs/legion#15)"),
        (1700, f"READY #12 {'12' * 20} ACME-6"),
        (1800, "WITHDRAWN: [pull request #12](https://github.com/cybermonklabs/legion/pull/12) the head moved"))]
    tg = GitHub(None, 0, 0)
    tg.graphql, tg.run = graphql, lambda args, capture_output=True: Done(0, json.dumps(comments).encode(), b"")
    mkt = lambda i, head, br, c, made, done: Run(i, ci, "workflow_dispatch", "completed", c, made, done, made, 1, head,
                                                 br, "")
    tr = {301: mkt(301, hx("a"), "force-march/g1", "success", 1000.0, 1500.0),
          302: mkt(302, hx("b"), "force-march/g2", "failure", 3000.0, 3500.0),
          303: mkt(303, hx("c"), "force-march/g3", "failure", 1000.0, 1400.0),
          304: mkt(304, hx("d"), "force-march/g3b", "success", 2000.0, 2500.0),
          305: mkt(305, "ab" * 20, "force-march/g2s", "success", 1600.0, 1900.0),
          306: mkt(306, "ac" * 20, "force-march/g2f", "failure", 1700.0, 2200.0),
          307: mkt(307, "7c" * 20, "force-march/g5", "success", 2100.0, 2600.0),
          308: mkt(308, "4a" * 20, "force-march/g4", "success", 1000.0, 1500.0)}
    tp = lambda merged, head, mc=None: {"merged": merged, "base": "main", "head": head, "push": 500.0, "green": 800.0,
                                        "events": [(merged, "MergedEvent", None, None, mc)] if merged else []}
    tprs = {1: tp(2000.0, hx("1"), hx("e")), 2: tp(None, hx("2")), 3: tp(3000.0, hx("3"), hx("f")),
            4: tp(None, hx("4")), 5: tp(None, hx("5")), 6: tp(1500.0, hx("6"), hx("7")), 7: tp(None, "7a" * 20),
            8: tp(None, hx("8")), 9: tp(2000.0, "9a" * 20, "9c" * 20), 12: tp(None, "12" * 20), 14: tp(None, "7d" * 20)}
    fail3 = Job(51, "envoy-go / test", "failure", 1100.0, 1110.0, 1300.0, 1300.0, "runner",
                (("Run tests", 1110.0, 1300.0, "failure"),), 1)
    tsum = {301: {"ciok": 1400.0, "fails": []}, 302: {"ciok": None, "fails": [fail3._replace(id=52, completed=3300.0)]},
            303: {"ciok": None, "fails": [fail3]}, 304: {"ciok": 2600.0, "fails": []},
            305: {"ciok": 1850.0, "fails": []}, 306: {"ciok": None, "fails": [fail3._replace(id=53, completed=2100.0)]},
            307: {"ciok": 2550.0, "fails": []}, 308: {"ciok": 1400.0, "fails": []}}
    t0, t1 = datetime.fromtimestamp(0, timezone.utc), datetime.fromtimestamp(5000, timezone.utc)
    walk_unknown = []
    chains, walk = train_chains(tg, tr, walk_unknown)
    info = train_lines(tg)
    holds = train_holds(tr, chains, tprs)
    rem = train_removals(tr, holds, tsum, info["lines"], tprs, t0, t1)
    waiting, _, closed, _ = train_waiting(tg, info["lines"], tprs, t1)
    removed = lambda run_id: [x["pr"] for x in rem if x["run"] and x["run"].id == run_id]
    withdrawn = lambda n: sum(1 for x in rem if x["reason"] == "withdraw line" and x["pr"] == n)
    got = f"{walk['commits']} commits, {walk['queries']} GraphQL queries, {walk['rest']} REST calls"
    bad += got != "10 commits, 2 GraphQL queries, 0 REST calls"
    print(f"self-test train, chain walk, one query a step: {got} (expected 10 commits, 2 GraphQL queries, 0 REST calls)")
    ok = holds[301] == {1: (hx("1"), 0)} and holds[302] == {2: (hx("2"), 0)} and \
        chains[hx("b")] == [(2, hx("2")), (1, hx("1"))]
    got = "only its own group" if ok and removed(302) == [2] else \
        f"run 302 holds {sorted(holds[302])} and removes {removed(302)}"
    bad += got != "only its own group"
    print(f"self-test train, a pull request in a two-group stack: {got} (expected only its own group)")
    ms = merged_split({1: tprs[1]}, {}, tsum, t0, t1, [], {"runs": tr, "holds": holds, "lines": info["lines"]})
    s = ms[2]["train"]
    got = f"run {s['landed'].get(1)}, split " + (" / ".join(m1(v[0] / 60) for v in s["parts"].values())
                                                 if s["totals"] else "UNKNOWN") + " min"
    want = "run 301, split 5.0 / 2.5 / 0.8 / 0.0 / 6.7 / 10.0 min"
    bad += got != want
    print(f"self-test train, landing run under a green stacked run: {got} (expected {want}, its own group's run)")
    ms = merged_split({3: tprs[3]}, {}, tsum, t0, t1, [], {"runs": tr, "holds": holds, "lines": info["lines"]})
    s, rem3 = ms[2]["train"], [x for x in rem if x["pr"] == 3]
    first = s["times"]["first READY or STACKED line (any head) -> merge"]
    why = ", ".join(x["reason"] + ", " + (x["job"].name if x["job"] else "no job") for x in rem3)
    got = (f"{len(rem3)} removal ({why}), first line -> merge {m1(first[0] / 60) if first else 'n/a'} min, split "
           + (" / ".join(m1(v[0] / 60) for v in s["parts"].values()) if s["totals"] else "UNKNOWN") + " min")
    want = "1 removal (failed run, envoy-go / test), first line -> merge 35.0 min, split 5.0 / 1.7 / 1.7 / 16.7 / 10.0 / 6.7 min"
    bad += got != want
    print(f"self-test train, a failed round then a landing round: {got} (expected {want})")
    tg.run = lambda args, capture_output=True: Done(1, b"", b"dispatch: 503 Service Unavailable\n")
    gone = train_lines(tg)
    ms = merged_split({3: tprs[3]}, {}, tsum, t0, t1, [], {"runs": tr, "holds": holds, "lines": gone["lines"]})
    named = re.search(r"Entry fallback, [^:]*: 1 pull requests; 1 because Dispatch's lines were not read \(.*503.*\): "
                      r"#3\.", " ".join(merged_section(*ms, gone)))
    got = "fallback named, entry at run 303" if gone["lines"] is None and ms[4] == {3: "unread"} and named and \
        ms[2]["train"]["parts"][SPLIT["train"][2]] == [0.0] else f"fallback {ms[4]}, named {bool(named)}"
    bad += got != "fallback named, entry at run 303"
    print(f"self-test train, Dispatch not read: {got} (expected fallback named, entry at run 303)")
    got = ", ".join(f"#{n} {m1(age / 60)} min" for age, n in waiting) + "; withdrawn " + ", ".join(
        f"#{x['pr']}" for x in rem if x["reason"] == "withdraw line")
    bad += got != "#4 63.3 min; withdrawn #5, #12"
    print(f"self-test train, a still-waiting entry: {got} (expected #4 63.3 min; withdrawn #5, #12)")
    got = "left out: " + (", ".join(f"#{n}" for n in closed) or "none") + "; listed: " + ", ".join(
        f"#{n}" for _, n in waiting)
    bad += got != "left out: #8; listed: #4"
    print(f"self-test train, a READY line whose pull request closed unmerged before the end: {got} "
          "(expected left out: #8; listed: #4)")
    # The cross-family review's five findings on this route, one case each.
    got = (f"#12 {'waiting' if any(n == 12 for _, n in waiting) else 'not waiting'}, {withdrawn(12)} withdrawal; lines "
           f"naming no pull request {info['no_pr']}, no full head {info['no_head']}")
    want = "#12 not waiting, 1 withdrawal; lines naming no pull request 1, no full head 1"
    bad += got != want
    print(f"self-test train, `WITHDRAWN: [pull request #12](<url>)`: {got} (expected {want})")
    got = f"run 306 removes {removed(306)}"
    bad += got != "run 306 removes [2]"
    print(f"self-test train, a stacked run failing after an upstream pull request merged: {got} "
          "(expected run 306 removes [2])")
    got = f"#5 withdrawn {withdrawn(5)} time(s)"
    bad += got != "#5 withdrawn 1 time(s)"
    print(f"self-test train, a second WITHDRAW with no entry between: {got} (expected #5 withdrawn 1 time(s))")
    cap_unknown = []
    capped, _ = train_chains(tg, {302: tr[302]}, cap_unknown, cap=1)
    got = (f"run 307 holds {sorted(holds[307])}, walk UNKNOWN {len(walk_unknown)}; at a cap of 1, run 302's chain "
           f"{[n for n, _ in capped[hx('b')]]} and UNKNOWN {[k for k, _ in cap_unknown]}")
    want = "run 307 holds [7, 14], walk UNKNOWN 0; at a cap of 1, run 302's chain [2] and UNKNOWN ['run 302']"
    bad += got != want
    print(f"self-test train, a chain link older than the lookback, and the cap: {got} (expected {want})")
    ms = merged_split({9: tprs[9]}, {}, tsum, t0, t1, [], {"runs": tr, "holds": holds, "lines": info["lines"]})
    s = ms[2]["train"]
    got = (f"green -> entry {round(s['parts'][SPLIT['train'][1]][0]) if s['totals'] else 'UNKNOWN'} s, first line (any "
           f"head) -> merge {round(s['times'][TO_MERGE['train'][1]][0])} s")
    want = "green -> entry 130 s, first line (any head) -> merge 1170 s"
    bad += got != want
    print(f"self-test train, an old-head READY after the last push: {got} (expected {want})")
    # ci.yaml names its verdict job `ci-ok (dispatch)` on a workflow_dispatch run off main, which every train group run
    # is. Run 301's jobs as GitHub lists them: summarize records that job's success as the run's ci-ok, and
    # critical_path finds the path back from it, by the needs of the run's ci.yaml and, with no workflow file read, by
    # timestamps; the train's split then reads #1's landing run as the fixture's ci-ok of 1400 s does. A failed
    # `ci-ok (dispatch)` is the run's verdict and no failing job of it: the train's removal names the cancelled leg.
    class JobsOf:   # GitHub's jobs of one run, on one page
        def __init__(self, jobs):
            self.jobs = [{"id": i, "name": name, "conclusion": c, "created_at": iso(made), "started_at": iso(began),
                          "completed_at": iso(done), "runner_name": "runner", "run_attempt": 1, "steps": []}
                         for i, name, c, made, began, done in jobs]

        @staticmethod
        def _file(path):
            return None

        def rest(self, path):
            return {"total_count": len(self.jobs), "jobs": self.jobs}
    ci_text = ("jobs:\n  targets:\n    runs-on: x\n  test:\n    needs: targets\n  ci-ok:\n    name: ${{ github.event_name "
               "== 'workflow_dispatch' && github.ref != 'refs/heads/main' && 'ci-ok (dispatch)' || 'ci-ok' }}\n"
               "    needs: [targets, test]\n    env:\n      CI_OK_EXEMPT: '[\"ci-ok\"]'\n")
    graph = Graph(parse_jobs(ci_text), {}, parse_exempt(ci_text))
    landed = JobsOf([(61, "targets", "success", 1000.0, 1010.0, 1100.0), (62, "test", "success", 1102.0, 1110.0, 1300.0),
                     (63, "ci-ok (dispatch)", "success", 1301.0, 1310.0, 1400.0)])
    at = lambda t: "none" if t is None else f"at {t:.0f} s"
    path = lambda s: (" -> ".join(n for n, _, _ in s["cp"]["chain"]) + f", {s['cp']['guessed']} guessed hops"
                      if s.get("cp") else "none")
    for label, g, hops in (("by its ci.yaml's needs", graph, 0), ("by timestamps, no workflow file read", None, 2)):
        s = summarize(landed, tr[301], [], True, True, g)
        got = f"ci-ok {at(s['ciok'])}, path {path(s)}"
        want = f"ci-ok at 1400 s, path targets -> test -> ci-ok (dispatch), {hops} guessed hops"
        bad += got != want
        print(f"self-test train group run's `ci-ok (dispatch)`, read by summarize and critical_path {label}: {got} "
              f"(expected {want})")
    split_unknown = []
    ms = merged_split({1: tprs[1]}, {}, {**tsum, 301: summarize(landed, tr[301], [], True, True, graph)}, t0, t1,
                      split_unknown, {"runs": tr, "holds": holds, "lines": info["lines"]})
    s = ms[2]["train"]
    got = f"run {s['landed'].get(1)}, split " + (" / ".join(m1(v[0] / 60) for v in s["parts"].values())
                                                 if s["totals"] else "UNKNOWN") + " min" + \
        "".join(f"; {k} {why}" for k, why in split_unknown)
    want = "run 301, split 5.0 / 2.5 / 0.8 / 0.0 / 6.7 / 10.0 min"
    bad += got != want
    print(f"self-test train, a landing run whose ci-ok is its `ci-ok (dispatch)` job: {got} (expected {want})")
    failed = tr[302]._replace(id=309, head_branch="force-march/g6", created=2000.0, updated=2500.0)
    s = summarize(JobsOf([(64, "targets", "success", 2000.0, 2010.0, 2100.0),
                          (65, "test", "cancelled", 2102.0, 2110.0, 2400.0),
                          (66, "ci-ok (dispatch)", "failure", 2401.0, 2410.0, 2450.0)]), failed, [], False, True)
    rem6 = train_removals({309: failed}, {309: {2: (hx("2"), 0)}}, {309: s}, [], tprs, t0, t1)
    got = f"verdict {at(s['verdict'])}, ci-ok {at(s['ciok'])}, the removal's failing job " + ", ".join(
        f"`{x['job'].name}`" if x["job"] else "none" for x in rem6)
    want = "verdict at 2450 s, ci-ok none, the removal's failing job `test`"
    bad += got != want
    print(f"self-test train, a failed `ci-ok (dispatch)`, no first failure: {got} (expected {want})")
    print(f"self-test: {'all passed' if not bad else f'{bad} wrong'}")
    return 1 if bad else 0


# ---------------------------------------------------------------------------------------------- controller journals
# ACME-8112's fork route: the controller's journals as contract v9's bounded background callers (the docstring's
# "Controller input"). Nothing here reads GitHub, and none of it runs without the controller flags.
CTL_COLUMNS = frozenset(("schema_version", "observation_id", "kind", "unit_id", "session", "trigger", "subject",
                         "reconcile_unit", "producer_revision", "unit_started_at", "client", "request_seq", "method",
                         "api_host", "route", "request_started_at", "response_at", "status", "github_request_id",
                         "rate_limit", "rate_remaining", "rate_used", "rate_reset", "rate_resource", "summary"))
CTL_SUMMARY = {"unit_close": {"expected_request_count", "response_count", "last_request_seq", "observation_digest",
                              "unacknowledged_ids"},
               "collection_error": {"failed_observation_id", "reason"}}
CTL_OWNERS = {"gh": "review", "curl": "implement"}   # the relay of the read lease records gh; GITHUB_WRITE's curl, curl
CTL_GITHUB_HOST = "api.github.com"   # the one api_host whose requests count for an installation
CTL_RESOURCES = ("core", "graphql")
CTL_UNIT = re.compile(r"[A-Za-z0-9][A-Za-z0-9._-]{0,127}")
CTL_TEXT = re.compile(r"[^\x00-\x1f\x7f-\x9f]{1,256}")
CTL_FORMS = {"schema_version": re.compile(r"1"), "unit_id": CTL_UNIT, "session": CTL_TEXT, "producer_revision": CTL_TEXT,
             "kind": re.compile(r"unit_open|request_start|response|unit_close|collection_error"),
             "trigger": re.compile(r"startup|tick|event"), "reconcile_unit": CTL_UNIT,
             "subject": re.compile(r"[A-Za-z0-9][A-Za-z0-9_-]{0,38}/[A-Za-z0-9._-]{1,100}#[1-9][0-9]{0,9}"),
             "unit_started_at": re.compile(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{6}Z"), "client": re.compile(r"gh|curl"),
             "request_seq": re.compile(r"[1-9][0-9]{0,17}"), "method": re.compile(r"[A-Z]{1,16}"),
             "api_host": re.compile(r"[a-z0-9.-]{1,253}(:[0-9]{1,5})?"), "route": re.compile(r"/[^\s?#=]*(\?[^\s?#=]+)?"),
             "status": re.compile(r"[0-9]{1,3}"), "github_request_id": re.compile(r"[A-Za-z0-9:._-]{1,128}"),
             "rate_resource": re.compile(r"[a-z_]{1,64}")}
CTL_FORMS.update({k: CTL_FORMS["unit_started_at"] for k in ("request_started_at", "response_at")})
CTL_FORMS.update({k: re.compile(r"-?[0-9]{1,19}") for k in ("rate_limit", "rate_remaining", "rate_used", "rate_reset")})
# Token shapes (GitHub's prefixes, a JWT, a key, a header carrying a credential): a line holding one is refused.
CTL_SECRET = re.compile(r"gh[pousr]_[A-Za-z0-9]{16,}|github_pat_[A-Za-z0-9_]{20,}|\bv1\.[0-9a-f]{40}\b"
                        r"|eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}|-----BEGIN [A-Z ]*PRIVATE KEY"
                        r"|(?i:\bbearer\s+[A-Za-z0-9._~+/-]{12,}|\bauthorization\s*[:=]|\b(set-)?cookie\s*[:=]|x-access-token)")
CTL_DOCS = {
    "graphql": "GitHub's GraphQL cost: each connection's requests, divided by 100 and rounded, at least 1; `first` and "
               "`last` within 1-100 (docs.github.com/en/graphql/overview/rate-limits-and-query-limits-for-the-graphql-api)",
    "runs": "the runs at a head are read 100 a page, newest first (docs.github.com/en/rest/actions/workflow-runs), and "
            "the bound counts ci_fork_runs_per_head pages: one holds the runs the 9 fork-reachable workflows start on a "
            "fork head's events; a longer list is read whole and is a finding ([citation 10]"
            "); a search that returns 1,000 adds the created slices of legion "
            "fork-runs, each one page or more, counted above the bound ([citation 11]"
            ")",
    "jobs": "the jobs of each ci-fork.yaml run at the head that is not held, which step 9 reads, 100 a page "
            "(docs.github.com/en/rest/actions/workflow-jobs), jobs_pages_per_run pages a run and at most "
            "ci_fork_jobs_runs_per_head runs a head: the most runs one workflow on ci-fork.yaml's triggers "
            "(large-pr-label.yaml) started at one fork head in the census, base changes counted, with no ten-times "
            "factor; a longer list or a head with more runs is a finding ([citation 12]"
            ")",
    "checks": "each required check the base's rules name, read by name, check_name and 100 a page "
              "(docs.github.com/en/rest/checks/runs), check_runs_pages_per_check pages; a longer list is a finding "
              "([citation 13])",
    "reviews": "100 a page (docs.github.com/en/rest/pulls/reviews), reviews_pages_per_pr pages; no step reads one "
               "today, and a longer list is a finding",
    "rules": "the base's rules for the names of the required checks, one page of 100 (docs.github.com/en/rest/repos/"
             "rules, \"Get rules for a branch\"); a longer list is a finding",
    "rest": "each REST request counts at most 1 against the primary limit, and a 304 to a conditional request counts 0 "
            "(docs.github.com/en/rest/using-the-rest-api/best-practices-for-using-the-rest-api)",
}
HOUR_US = 3_600_000_000
EPOCH = datetime(1970, 1, 1, tzinfo=timezone.utc)


class CtlRefused(Exception):
    pass


# Contract v9's wire form ([citation 4]): every file an
# evidence_ref names is a Dispatch artifact at a fixed version with its sha256 digest; one without is refused.
CTL_UNFIXED = ("names no Dispatch artifact at a fixed version (a positive integer) with its sha256 digest, and a "
               "reference without one is mutable")


def ctl_fixed(artifact, version, digest):
    return (isinstance(artifact, str) and artifact.startswith("dispatch://") and type(version) is int and version >= 1
            and isinstance(digest, str) and re.fullmatch(r"sha256:[0-9a-f]{64}", digest) is not None)


def ctl_terms_ref(text):
    """--background-terms-ref's <dispatch://…/artifact/<slug>>@<version> (or @v<version>) -> (artifact, version), or
    None when it is not that, its version a positive integer."""
    m = re.fullmatch(r"(dispatch://[^\s@]+/artifact/[^\s@/]+)@v?([1-9][0-9]*)", text or "")
    return (m.group(1), int(m.group(2))) if m else None


def ctl_us(s):
    """RFC 3339 text (a journal time keeps its six fractional digits) -> integer microseconds since the epoch."""
    return (when(s) - EPOCH) // timedelta(microseconds=1)


CTL_RFC3339 = re.compile(r"(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?(Z|[+-]\d\d:\d\d)")


def ctl_published_us(text):
    """A publication time (RFC 3339, as Dispatch gives it, to the nanosecond at most) -> integer microseconds since the
    epoch, rounded up, so that a time within a microsecond is never read as the earlier one; None when it is not that."""
    m = CTL_RFC3339.fullmatch(text) if isinstance(text, str) else None
    if not m:
        return None
    try:
        t = datetime.fromisoformat(m.group(1) + ("+00:00" if m.group(3) == "Z" else m.group(3)))
    except ValueError:
        return None
    ns = int((m.group(2) or "").ljust(9, "0"))
    return (t - EPOCH) // timedelta(seconds=1) * 1_000_000 + -(-ns // 1000)


def ctl_when_us(s):
    """A journal time (UTC, six fractional digits, a real calendar time) -> integer microseconds since the epoch, or
    None when it is not that."""
    if not (isinstance(s, str) and CTL_FORMS["unit_started_at"].fullmatch(s)):
        return None
    try:
        return ctl_us(s)
    except ValueError:
        return None


def ctl_day_us(day):
    """A manifest's day (YYYY-MM-DD, a real calendar day) -> the microseconds of its start, or None when it is not
    that."""
    ok = isinstance(day, str) and re.fullmatch(r"\d{4}-\d\d-\d\d", day)
    return ctl_when_us(day + "T00:00:00.000000Z") if ok else None


# The times the recorder writes on each kind of record (gh_journal.go): a record without one is of no form it writes.
CTL_KIND_TIMES = {"unit_open": ("unit_started_at",), "request_start": ("request_started_at",),
                  "response": ("request_started_at", "response_at")}


def ctl_form_ok(k, v):
    """Whether a journal value has the form its column k's recorder writes: null, or a string of CTL_FORMS[k], and for
    a time a real calendar time."""
    return v is None or (isinstance(v, str) and CTL_FORMS[k].fullmatch(v) is not None
                         and (k not in ("unit_started_at", "request_started_at", "response_at")
                              or ctl_when_us(v) is not None))


def ctl_identity(uid, x):
    """Whether a record's observation_id is the one the recorder gives its kind (gh_journal.go): <unit>/open,
    <unit>/close, <unit>/<request_seq>/start or <unit>/<request_seq>/response, <unit>/error/<ns>.<pid>; so two IDs
    never hold one request's start or response."""
    kind, oid, seq = x.get("kind"), x.get("observation_id"), x.get("request_seq")
    if kind in ("request_start", "response"):
        return isinstance(seq, str) and oid == f"{uid}/{seq}/{'start' if kind == 'request_start' else 'response'}"
    if kind == "collection_error":
        return isinstance(oid, str) and re.fullmatch(re.escape(uid) + r"/error/[0-9]+\.[0-9]+", oid) is not None
    return oid == {"unit_open": f"{uid}/open", "unit_close": f"{uid}/close"}.get(kind, False)


def ctl_ts(us, frac=True):
    return (EPOCH + timedelta(microseconds=us)).strftime("%Y-%m-%dT%H:%M:%S.%fZ" if frac else "%Y-%m-%dT%H:%M:%SZ")


def ctl_jcs(v):
    """RFC 8785 of a journal value, as the recorder writes it (gh_journal.go ghJournalCanonical): null, booleans,
    strings, arrays and objects with their keys in UTF-16 order. A number has no form here: the journal holds none."""
    if v is None or v is True or v is False:
        return {None: "null", True: "true", False: "false"}[v]
    if isinstance(v, str):
        v.encode("utf-8")   # a lone surrogate is no UTF-8, which the recorder refuses
        esc = {'"': '\\"', "\\": "\\\\", "\b": "\\b", "\f": "\\f", "\n": "\\n", "\r": "\\r", "\t": "\\t"}
        return '"' + "".join(esc.get(c) or (f"\\u{ord(c):04x}" if ord(c) < 0x20 else c) for c in v) + '"'
    if isinstance(v, list):
        return "[" + ",".join(ctl_jcs(x) for x in v) + "]"
    if isinstance(v, dict):
        return "{" + ",".join(ctl_jcs(k) + ":" + ctl_jcs(v[k]) for k in sorted(v, key=lambda k: k.encode("utf-16-be"))) + "}"
    raise ValueError(f"a {type(v).__name__} has no canonical form in a journal")


def ctl_sha(data):
    return hashlib.sha256(data if isinstance(data, bytes) else data.encode("utf-8")).hexdigest()


def ctl_refuse_line(name, n, line):
    """A token or a body in any input line refuses the whole input (exit 5); the value itself is never printed."""
    if CTL_SECRET.search(line):
        raise CtlRefused(f"{name} line {n} holds a token-shaped value")
    if len(line.encode("utf-8")) >= 4095:   # the recorder writes a record and its newline in fewer than 4,096 bytes
        raise CtlRefused(f"{name} line {n} is longer than any journal record (4,096 bytes with its newline): a body?")


def ctl_refuse_decoded(name, n, v):
    """A token in a decoded JSON value, in any string or key at any depth, refuses the whole input (exit 5), as
    ctl_refuse_line refuses it in the raw line: a JSON escape (\\u0067hs_…) keeps it from the raw bytes. n is the
    line, or None for a whole file. The value itself is never printed."""
    todo = [v]
    while todo:
        x = todo.pop()
        if isinstance(x, dict):
            todo += list(x) + list(x.values())
        elif isinstance(x, list):
            todo += x
        elif isinstance(x, str) and CTL_SECRET.search(x):
            where = name if n is None else f"{name} line {n}"
            raise CtlRefused(f"{where} holds a token-shaped value once its JSON escapes are decoded")


def ctl_refuse_record(name, n, obj):
    ctl_refuse_decoded(name, n, obj)
    extra = sorted(set(obj) - CTL_COLUMNS)
    if extra:
        raise CtlRefused(f"{name} line {n} holds the key(s) {', '.join(extra)}, which no journal record has: "
                         "a record never holds a body or a header")
    s = obj.get("summary")
    if s is not None and not (isinstance(s, dict) and set(s) <= CTL_SUMMARY.get(obj.get("kind"), set())):
        raise CtlRefused(f"{name} line {n} has a summary its kind never holds: a body?")
    if "=" in str(obj.get("route") or ""):
        raise CtlRefused(f"{name} line {n} has a route with a query value, which may carry a credential")
    if any(isinstance(v, str) and len(v) > 1024 for v in obj.values()):
        raise CtlRefused(f"{name} line {n} has a value longer than any journal field: a body?")


def ctl_json_lines(path, name):
    """Each line of a file, checked for a token or a body before anything parses it."""
    with open(path, "rb") as fh:
        raw = fh.read()
    lines = raw.decode("utf-8", errors="replace").split("\n")
    for n, line in enumerate(lines, 1):
        ctl_refuse_line(name, n, line)
    return raw, lines


def ctl_load(a):
    """The controller input the flags name, read and checked, or None without it. Raises CtlRefused for a line that
    holds a token or a body, or for input that cannot be used; the reading has read nothing from GitHub by then."""
    raw, lines = ctl_json_lines(a.controller_census, os.path.basename(a.controller_census))
    try:
        c = json.loads(raw)
    except ValueError as e:
        raise CtlRefused(f"{a.controller_census} is no JSON: {e}")
    if not isinstance(c, dict):
        raise CtlRefused(f"{a.controller_census} is no JSON object")
    ctl_refuse_decoded(os.path.basename(a.controller_census), None, c)
    need = ("open_list_page_cap", "closed_list_page_cap", "open_fork_population", "fork_closes_in_25h",
            "busiest_hour_events", "held_runs_per_change", "ci_fork_runs_per_head", "jobs_pages_per_run",
            "ci_fork_jobs_runs_per_head", "required_checks", "check_runs_pages_per_check", "reviews_pages_per_pr")
    c.setdefault("retries_per_request", 0)
    bad = [k for k in need + ("retries_per_request",) if not (type(c.get(k)) is int and c[k] >= 0)]
    bad += [] if type(c.get("repository_id")) is int and c["repository_id"] >= 1 else ["repository_id"]
    owners = c.get("budget_owners")
    if owners is not None and not isinstance(owners, dict):
        raise CtlRefused(f"{a.controller_census}'s budget_owners is no JSON object")
    owners = owners or {}
    if any(not isinstance(v, dict) for v in owners.values()):
        raise CtlRefused(f"{a.controller_census}'s budget_owners has an entry that is no JSON object")
    bad += [f"budget_owners.{o}" for o in ("review", "implement") if not (isinstance(owners.get(o), dict) and
            owners[o].get("budget_owner_kind") and owners[o].get("budget_owner_id"))]
    act = c.get("activation")
    if act is not None:
        try:
            act["at_us"] = ctl_us(act["at"])
            bad += [f"activation.{k}" for k in ("open_fork_prs", "frozen_closed_before")
                    if not (type(act.get(k)) is int and act[k] >= 0)]
        except (KeyError, TypeError, ValueError, AttributeError, OverflowError):   # at no RFC 3339 text, or out of range
            bad.append("activation.at")
    if bad:
        raise CtlRefused(f"{a.controller_census} lacks a usable {', '.join(bad)}")
    cref = c.get("census")
    if not (isinstance(cref, dict) and ctl_fixed(cref.get("ref"), cref.get("version"), cref.get("digest"))):
        raise CtlRefused(f"{a.controller_census}'s census (ref, version, digest) {CTL_UNFIXED}")
    ctl = {"census": c, "census_name": os.path.basename(a.controller_census), "census_sha": ctl_sha(raw),
           "dir": a.controller_journals, "files": [], "rows": collections.defaultdict(list), "list_findings": [],
           "notes": [], "manifest_sha": None, "repository": REPO, "registrations": None}
    if not a.controller_journals:
        return ctl
    mpath = os.path.join(a.controller_journals, "manifest.json")
    try:
        mraw, _ = ctl_json_lines(mpath, "manifest.json")
        m = json.loads(mraw)
        ctl_refuse_decoded("manifest.json", None, m)
        entries = list(m["files"])
    except (OSError, ValueError, KeyError, TypeError) as e:
        raise CtlRefused(f"{mpath} cannot be read as the journals' manifest: {e}")
    ctl["manifest_sha"], ctl["repository"] = ctl_sha(mraw), m.get("repository") or REPO
    for i, f in enumerate(entries):
        if not (isinstance(f, dict) and isinstance(f.get("path"), str) and "/" not in f["path"]):
            raise CtlRefused(f"manifest.json's file {i + 1} names no plain file name")
        if not ctl_fixed(f.get("artifact"), f.get("version"), f.get("digest")):
            raise CtlRefused(f"manifest.json's file {i + 1} ({f['path']}) {CTL_UNFIXED}")
        f = dict(f, ok=False, why=None)
        ctl["files"].append(f)
        path = os.path.join(a.controller_journals, f["path"])
        if not os.path.isfile(path):
            f["why"] = "missing"
            continue
        fraw, flines = ctl_json_lines(path, f["path"])
        if "sha256:" + ctl_sha(fraw) != f["digest"]:
            f["why"] = "its bytes do not match the manifest's digest"
            continue
        f["ok"] = True
        for n, line in enumerate(flines, 1):
            if not line.strip():
                continue
            try:
                obj = json.loads(line)
            except ValueError:
                ctl["notes"].append(f"{f['path']} line {n} is no JSON object and holds no record")
                continue
            if not isinstance(obj, dict) or set(obj) == {"list_finding"}:   # a record's: ctl_refuse_record
                ctl_refuse_decoded(f["path"], n, obj)
            if isinstance(obj, dict) and set(obj) == {"list_finding"}:
                lf = obj["list_finding"]
                keys = ("total_count", "cap", "pages")
                if not (isinstance(lf, dict) and set(lf) == {"unit", "list", *keys}
                        and lf["list"] in ("open", "closed", "runs", "jobs", "reviews", "checks", "rules",
                                           "ci_fork_runs", "run_slices")
                        and CTL_UNIT.fullmatch(str(lf["unit"])) and all(re.fullmatch(r"[0-9]{1,9}", str(lf[k]))
                                                                        and isinstance(lf[k], str) for k in keys)):
                    raise CtlRefused(f"{f['path']} line {n} is a list finding of another shape than the docstring's")
                ctl["list_findings"].append(dict(lf, file=f["path"], line=n, **{k: int(lf[k]) for k in keys}))
                continue
            if not isinstance(obj, dict):
                ctl["notes"].append(f"{f['path']} line {n} is no JSON object and holds no record")
                continue
            ctl_refuse_record(f["path"], n, obj)
            oid, kind = obj.get("observation_id"), obj.get("kind")
            unit = oid.split("/", 1)[0] if isinstance(oid, str) and "/" in oid else None
            if not unit or not kind or not CTL_UNIT.fullmatch(unit):   # gh_journal.go's reader skips such a line too
                ctl["notes"].append(f"{f['path']} line {n} names no unit's observation and holds no record")
                continue
            try:
                canon = ctl_jcs(obj)
            except ValueError:
                ctl["notes"].append(f"{f['path']} line {n} has a value with no canonical form and holds no record")
                continue
            ctl["rows"][unit].append({"file": f["path"], "line": n, "obj": obj, "canon": canon})
    ctl["registrations"] = ctl_registrations(a.controller_journals, m)
    return ctl


def ctl_registrations(d, m):
    """manifest.json's registrations, the independent inventory of the units, read and checked apart from the day
    files; None for a manifest without them, as an older reader wrote it. An entry that names no plain file name, or no
    Dispatch artifact at a fixed version with its sha256 digest, is refused, as a day file's is. Any other fault leaves
    the registration unusable (ok false, why naming each fault): its file missing or not matching its digest, a version
    other than 1, no unit, no publication time, anything but its unit's one unit_open record in the recorder's form, or
    another, different entry for its unit. A usable one keeps that record as a row and its publication time."""
    if "registrations" not in m:
        return None
    if not isinstance(m["registrations"], list):
        raise CtlRefused("manifest.json's registrations is no list")
    out, seen = [], set()
    for i, g in enumerate(m["registrations"]):
        if not (isinstance(g, dict) and isinstance(g.get("path"), str) and "/" not in g["path"]):
            raise CtlRefused(f"manifest.json's registration {i + 1} names no plain file name")
        if not ctl_fixed(g.get("artifact"), g.get("version"), g.get("digest")):
            raise CtlRefused(f"manifest.json's registration {i + 1} ({g['path']}) {CTL_UNFIXED}")
        key = json.dumps(g, sort_keys=True)
        if key in seen:   # the same entry twice is one registration
            continue
        seen.add(key)
        uid = g["unit_id"] if isinstance(g.get("unit_id"), str) and CTL_UNIT.fullmatch(g["unit_id"]) else None
        r = {"unit_id": uid, "path": g["path"], "day": g.get("day"), "artifact": g["artifact"], "version": g["version"],
             "digest": g["digest"], "published": ctl_published_us(g.get("published_at")), "row": None, "ok": False,
             "why": [] if uid else ["it names no unit"]}
        out.append(r)
        if g["version"] != 1:
            r["why"].append(f"it is version {g['version']}, and only version 1 is published before the unit's requests")
        if r["published"] is None:
            r["why"].append("its published_at is no RFC 3339 time")
        if ctl_day_us(g.get("day")) is None:
            r["why"].append("its day is no calendar day (YYYY-MM-DD)")
        path = os.path.join(d, g["path"])
        if not os.path.isfile(path):
            r["why"].append("its file is missing")
            continue
        fraw, flines = ctl_json_lines(path, g["path"])
        if "sha256:" + ctl_sha(fraw) != g["digest"]:
            r["why"].append("its bytes do not match the manifest's digest")
            continue
        recs = []
        for n, line in enumerate(flines, 1):
            if line.strip():
                try:
                    obj = json.loads(line)
                except ValueError:
                    obj = None
                if isinstance(obj, dict):
                    ctl_refuse_record(g["path"], n, obj)
                else:
                    ctl_refuse_decoded(g["path"], n, obj)
                recs.append((n, obj))
        n, obj = recs[0] if len(recs) == 1 else (None, None)
        try:
            canon = ctl_jcs(obj) if isinstance(obj, dict) else None
        except ValueError:
            canon = None
        if not (canon and uid and set(obj) == CTL_COLUMNS and obj["kind"] == "unit_open" and obj["unit_id"] == uid
                and ctl_identity(uid, obj) and ctl_when_us(obj["unit_started_at"]) is not None
                and all(ctl_form_ok(k, v) for k, v in obj.items() if k in CTL_FORMS)):
            r["why"].append(f"its {len(recs)} line(s) are not its unit's one unit_open record in the recorder's form")
            continue
        r["row"] = {"file": g["path"], "line": n, "obj": obj, "canon": canon}
    by_unit = collections.defaultdict(list)
    for r in out:
        if r["unit_id"]:
            by_unit[r["unit_id"]].append(r)
    for uid, rs in by_unit.items():
        if len(rs) > 1:
            for r in rs:
                r["why"].append(f"{len(rs)} different registrations name unit {uid}")
    for r in out:
        r["ok"], r["why"] = not r["why"], "; ".join(r["why"]) or None
    return out


def ctl_unit(uid, rows, registration=None, until=None):
    """One unit read as contract v9 reads a job: its registration, its close recomputed (counts, last sequence and the
    observation_digest over every observation before the close, deduplicated and ordered by observation_id), and its
    coverage: complete, partial with each gap, or unknown, never zero. registration, when given (ctl_units), is what
    the independent inventory holds for the unit: the faults that keep it from being complete (problems), and its one
    usable registration record (row) and publication time (published), which must equal the journal's unit_open record
    and come no later than the unit's first request. A unit whose day files hold none of its lines is read from that
    record alone; one whose journal lacks its unit_open, or its time, takes its start and its names from that record.
    A record without a time its kind requires (CTL_KIND_TIMES), or with one that is no calendar time, makes the unit
    unknown, and a request no record times is in no event. A request keeps its record's api_host: one to
    api.github.com is in events, and counts for an installation; one to any other host is in local, a local
    observation of the unit. A request whose start is recorded and whose response is not leaves the unit partial, with
    that gap, whatever its close counts. until, when given, is the end of the reading's last hour: a unit not complete
    is never complete before it when it has no close, no timed record, or a close (which has no time) counting a
    response that is not there or a request that no record times, since nothing shows that its requests stopped
    earlier."""
    reg = registration or {}
    journal = rows
    if not rows and reg.get("row"):   # the day files hold none of its lines: its registration alone names it
        rows = [reg["row"]]
    if not rows:   # named only by a registration that cannot be used: nothing says what it is or when it ran
        return {"unit": uid, "files": [], "trigger": None, "subject": None, "reconcile": None, "session": None,
                "registered": None, "reasons": reg.get("problems", []) + ["the day files hold none of its lines"],
                "gaps": [], "events": [], "local": [], "status": "unknown", "kind": "unknown", "span": None}
    first, conflicts = {}, []
    for r in rows:
        oid = r["obj"]["observation_id"]
        if oid in first:
            if first[oid]["canon"] != r["canon"] and oid not in conflicts:
                conflicts.append(oid)
            continue
        first[oid] = r
    opened, close = first.get(uid + "/open"), first.get(uid + "/close")
    after = set()
    if close:   # observations the close's file holds after it, and no file before it
        later = {r["obj"]["observation_id"] for r in rows if r["file"] == close["file"] and r["line"] > close["line"]}
        earlier = {r["obj"]["observation_id"] for r in rows if not (r["file"] == close["file"] and r["line"] > close["line"])}
        after = later - earlier - {uid + "/close"}
    o = opened["obj"] if opened else reg["row"]["obj"] if reg.get("row") else {}
    u = {"unit": uid, "files": sorted({r["file"] for r in rows} | ({reg["row"]["file"]} if reg.get("row") else set())),
         "trigger": o.get("trigger"), "subject": o.get("subject"),
         "reconcile": o.get("reconcile_unit"), "session": o.get("session"), "registered": None, "reasons": [],
         "gaps": [], "events": [], "local": [], "status": "complete"}
    u["kind"] = ("list" if not u["subject"] else "event" if u["trigger"] == "event" else "subject")
    malformed = [r["obj"]["observation_id"] for r in first.values()
                 if r["obj"].get("unit_id") != uid or set(r["obj"]) != CTL_COLUMNS or not ctl_identity(uid, r["obj"])
                 or not all(ctl_form_ok(k, v) for k, v in r["obj"].items() if k in CTL_FORMS)
                 or any(ctl_when_us(r["obj"].get(k)) is None for k in CTL_KIND_TIMES.get(r["obj"].get("kind"), ()))]
    u["registered"] = ctl_when_us(o.get("unit_started_at"))
    if u["registered"] is None and reg.get("row"):   # the journal's own start is missing or no time: its registration's
        u["registered"] = ctl_when_us(reg["row"]["obj"]["unit_started_at"])
    starts, answers = {}, {}
    for oid, r in first.items():
        x = r["obj"]
        if x.get("kind") in ("request_start", "response") and isinstance(x.get("request_seq"), str) \
                and x["request_seq"].isdigit():
            (starts if x["kind"] == "request_start" else answers)[int(x["request_seq"])] = x
    times = []
    for x in list(starts.values()) + list(answers.values()):
        for k in ("request_started_at", "response_at"):
            if ctl_when_us(x.get(k)) is not None:
                times.append(ctl_when_us(x[k]))
    untimed = []
    for seq in sorted(set(starts) | set(answers)):
        x, ans = starts.get(seq) or answers[seq], answers.get(seq)
        at = ctl_when_us((starts.get(seq) or {}).get("request_started_at"))
        if at is None:   # the start's time is missing or no time: the response's record of it, when that is a time
            at = ctl_when_us((ans or {}).get("request_started_at"))
        if at is None:   # no record times it: no hour's events can hold it, and its unit is not complete
            untimed.append(seq)
            continue
        route, host = x.get("route") or "", x.get("api_host") or (ans or {}).get("api_host")
        resource = (ans or {}).get("rate_resource") or ("graphql" if route.split("?")[0] == "/graphql" else "core")
        u["events" if host == CTL_GITHUB_HOST else "local"].append({
            "seq": seq, "owner": CTL_OWNERS.get(x.get("client")), "client": x.get("client"), "method": x.get("method"),
            "route": route, "resource": resource, "at": at, "host": host,
            "status": int(ans["status"]) if ans and str(ans.get("status") or "").isdigit() else None, "answer": ans})
    requests = u["events"] + u["local"]   # every request a record times, whatever its destination
    t0 = u["registered"] if u["registered"] is not None else min(times, default=None)
    last = max(times + ([t0] if t0 is not None else []), default=None)

    def fail(status, why):
        u["reasons"].append(why)
        if status == "unknown" or u["status"] == "complete":
            u["status"] = status
    present = sorted(starts)

    begun = {}
    for s in present:
        if ctl_when_us(starts[s].get("request_started_at")) is not None:
            begun[s] = ctl_when_us(starts[s]["request_started_at"])

    def around(seq):   # the times a missing request numbered seq lies between: its present neighbours' starts
        lo = max((v for s, v in begun.items() if s < seq), default=t0)
        hi = min((v for s, v in begun.items() if s > seq), default=None)
        return lo, hi
    missing, bounded = [], False   # bounded: the close's counted records all timed (set where the close is read)
    for why in reg.get("problems", ()):
        fail("unknown", why)
    if untimed:
        fail("unknown", f"no record gives request(s) {', '.join(map(str, untimed))} a start time, so no hour's events "
             "hold them")
    row, first_request = reg.get("row"), min((e["at"] for e in requests), default=None)
    if row and not journal:
        fail("unknown", f"its registration {row['file']} names it, and the day files hold none of its lines: the whole "
             "unit is missing from the journals")
    elif row and opened and opened["canon"] != row["canon"]:
        fail("unknown", f"its registration {row['file']} differs from the journal's unit_open record")
    if row and first_request is not None and reg["published"] > first_request:
        fail("unknown", f"its registration {row['file']} was published at {ctl_ts(reg['published'])}, after its first "
             f"request at {ctl_ts(first_request)}")
    if conflicts:
        fail("unknown", "two different records under " + ", ".join(conflicts) + " (contract v9: its records are invalid)")
    if malformed:
        fail("unknown", "records of a form the recorder never writes: " + ", ".join(sorted(malformed)[:5]))
    if not opened:
        fail("unknown", "no registration record")
    if opened and len(first) == 1 and not close:
        fail("unknown", "registered, and no record of its journal after the registration was supplied")
    elif not close:
        top = max(set(starts) | set(answers), default=0)
        missing = [s for s in range(1, top) if s not in starts]
        fail("partial", "the close is missing, so its last requests and its counts are not known")
    else:
        s = close["obj"].get("summary") or {}
        try:
            exp, resp, lastseq = (int(s[k]) for k in ("expected_request_count", "response_count", "last_request_seq"))
            digest, unack = str(s["observation_digest"]), list(s["unacknowledged_ids"])
        except (KeyError, TypeError, ValueError):
            exp = None
            fail("unknown", "its close has no readable counts")
        if exp is not None:
            obs = {k: v for k, v in first.items() if k != uid + "/close" and k not in after}
            again = ctl_sha("[" + ",".join(obs[k]["canon"] for k in sorted(obs, key=lambda k: k.encode("utf-8"))) + "]")
            missing = [q for q in range(1, exp + 1) if q not in starts]
            unanswered = [q for q in range(1, exp + 1) if q in starts and q not in answers]
            got = sum(1 for q in answers if 1 <= q <= exp)
            listed = {int(i.split("/")[1]) for i in unack if re.fullmatch(re.escape(uid) + r"/\d+/start", str(i))}
            lost_answers = max(0, resp - got)
            def timed(q):   # the time request q's records end at: its response's, or, none counted lost, its start's
                x = answers.get(q)
                return ctl_when_us((x or starts.get(q) or {}).get("response_at" if x else "request_started_at"))
            # The close has no time: its last requests and responses lie before the last record only when every
            # response it counts is there, and every request it counts is timed by its response or its start.
            bounded = not lost_answers and all(timed(q) is not None for q in range(1, exp + 1))
            if after:
                fail("partial", f"{len(after)} records after its close, which the close does not count")
            if exp != lastseq or got > resp or any(q > exp for q in starts) or any(q > exp for q in answers) or (
                    digest == again and (set(missing) - listed or lost_answers)):
                fail("unknown", f"its close's counts ({exp} requests, {resp} responses, last {lastseq}) do not match its "
                     f"records ({len(starts)} starts, {len(answers)} responses)" + (", whose digest the close names"
                                                                                    if digest == again else ""))
            elif digest != again and not (missing or lost_answers):
                fail("unknown", "its close's observation_digest does not match the digest of its records")
            else:
                if missing or lost_answers:
                    fail("partial", f"its records lack {len(missing)} of the requests and {lost_answers} of the "
                         "responses its close counts"
                         + ("; the close's digest does not match, as the missing records explain" if digest != again
                            else ""))
                if unack:
                    fail("partial", f"its close lists {len(unack)} unacknowledged records")
            for i in unack:   # a lost start is among the missing requests; a lost response or error has its own gap
                m = re.fullmatch(re.escape(uid) + r"/(\d+)/response", str(i))
                if m and int(m.group(1)) in begun:
                    q = int(m.group(1))
                    u["gaps"].append([begun[q], min((e["at"] for e in requests if e["seq"] > q), default=None),
                                      f"request {q}'s response was not written (unacknowledged)"])
                elif not re.fullmatch(re.escape(uid) + r"/\d+/start", str(i)):
                    u["gaps"].append([t0, None, f"{i} was not written (unacknowledged)"])
            if lost_answers:
                for q in unanswered:
                    hi = min((e["at"] for e in requests if e["seq"] > q), default=None)
                    u["gaps"].append([begun.get(q), hi,
                                      f"request {q}'s response may be the one missing"])
            # A start with no response that the close neither counts lost nor lists unacknowledged: the recorder saw
            # no answer, so what the request got is not known, whatever the close's response count says.
            unacked = {str(i) for i in unack}
            silent = [] if lost_answers else [q for q in unanswered if f"{uid}/{q}/response" not in unacked]
            if silent:
                fail("partial", f"its records give request(s) {', '.join(map(str, silent))} a start and no response")
                for q in silent:
                    hi = min((e["at"] for e in requests if e["seq"] > q), default=None)
                    u["gaps"].append([begun.get(q), hi, f"request {q} has a start and no response"])
    for q in missing:
        lo, hi = around(q)
        u["gaps"].append([lo, hi, f"request {q} is missing"])
    end = ((last // HOUR_US + 1) * HOUR_US if u["status"] != "complete" else last + 1) if last is not None else None
    if end is not None and until is not None and u["status"] != "complete" and (not close or not times or not bounded):
        end = max(end, until)   # no close, no timed record, or a close no record bounds: nothing shows they stopped
    if not close and opened and u["status"] == "partial":
        u["gaps"].append([last, end, "the close is missing: requests after the last record are not known"])
    if close and not bounded and u["status"] == "partial" and not any(g[1] is None for g in u["gaps"]):
        u["gaps"].append([last, end, "its close has no time, and not every request it counts is timed by a record: "
                          "requests or responses after the last record are not known"])
    u["gaps"] = [[g[0] if g[0] is not None else t0, g[1] if g[1] is not None else end, g[2]] for g in u["gaps"]]
    u["span"] = (t0, end) if t0 is not None else None
    return u


def ctl_units(ctl, until):
    """Every unit the day files or the independent inventory (manifest.json's registrations) name, in unit order, each
    read by ctl_unit with what the inventory holds for it, and until. A unit no usable registration names is not
    complete, nor is any unit of a manifest without registrations; a registered unit with no line in the day files
    stays named and unknown, never zero."""
    if ctl["registrations"] is None:
        old = {"problems": ["manifest.json lists no registrations, so no independent inventory shows that no whole "
                            "unit is missing"]}
        return [ctl_unit(uid, rows, old, until) for uid, rows in sorted(ctl["rows"].items())]
    named = collections.defaultdict(list)
    for g in ctl["registrations"]:
        if g["unit_id"]:
            named[g["unit_id"]].append(g)
    units = []
    for uid in sorted(set(ctl["rows"]) | set(named)):
        gs = named.get(uid, [])
        problems = ([] if gs else ["no registration in manifest.json names it"]) + [
            f"its registration {g['path']} cannot be used: {g['why']}" for g in gs if not g["ok"]]
        reg = {"problems": problems, "row": None if problems else gs[0]["row"],
               "published": None if problems else gs[0]["published"]}
        units.append(ctl_unit(uid, ctl["rows"].get(uid, []), reg, until))
    return units


# The classes of plan v44's "The bound's request classes", by the key ctl_class gives a request: a reconcile's list
# unit holds the per-turn classes, a pull request's unit the per-change classes.
CTL_TURN = {"lists": "every open pull request (FX9's query), the pull requests closed or merged down to the cutoff "
                     "(FX10's query), the frozen pull requests that closed (first day) and each owner-approved "
                     "waiting head's one query",
            "runs": "the runs at the head of each pending pull request with an accepted head",
            "checks": "the required checks of each owner-approved head that waits, by name",
            "state": "one pull request's head, state and base (registered work)",
            "rules": "the base's rules of each owner-approved head that waits",
            "lease": "the lease mint and the token renewal"}
CTL_CHANGE = {"state": "one pull request's head, state and base", "runs": "the runs at a head",
              "jobs": "the jobs of each ci-fork.yaml run at a head that is not held",
              "step14": "the owner's effective decision, the recorded verdict object (node(id:)), reviewDecision and the "
                        "merge path's state of one pull request, in one query",
              "reviews": "a reviews list that no filtered read can replace",
              "checks": "each required check at a head, by name", "approve": "approving a held run",
              "rules": "the base's rules, for the names of the required checks",
              "comment": "a comment or a COMMENT review",
              "merge": "the merge-path actions (enqueuePullRequest, dequeuePullRequest)"}


def ctl_caps(c, r=None):
    """Each class's most requests in one unit, by ctl_class's key: a reconcile's list unit (per turn) and one change's
    unit, the plan's counts times the retry factor."""
    r = 1 + c["retries_per_request"] if r is None else r
    pop, P = 10 * c["open_fork_population"], 10 * c["open_fork_population"] + 10 * c["fork_closes_in_25h"]
    checks = c["required_checks"] * c["check_runs_pages_per_check"]
    turn = {"lists": c["open_list_page_cap"] + c["closed_list_page_cap"] + 1 + pop, "runs": pop * c["ci_fork_runs_per_head"],
            "checks": pop * checks, "rules": pop, "state": P, "lease": 2}
    change = {"state": 4, "runs": c["ci_fork_runs_per_head"],
              "jobs": c["ci_fork_jobs_runs_per_head"] * c["jobs_pages_per_run"], "step14": 2,
              "reviews": c["reviews_pages_per_pr"], "checks": checks, "approve": c["held_runs_per_change"],
              "rules": 1, "comment": 3, "merge": 2}
    return ({k: v * r for k, v in turn.items()}, {k: v * r for k, v in change.items()})


def ctl_terms(c, wake):
    """The bound's terms per budget owner and resource (plan v44's "The bound's request classes"), each class with
    its count and source. Units: requests for core, points for graphql at each query's cost upper bound (1)."""
    r, pop = 1 + c["retries_per_request"], 10 * c["open_fork_population"]
    P = 10 * c["open_fork_population"] + 10 * c["fork_closes_in_25h"]
    turn_cap, change_cap = ctl_caps(c, 1)
    turn = {("review", "graphql"): [
                ("every open pull request (FX9's query)", c["open_list_page_cap"], "the census's open-list page cap; "
                 + CTL_DOCS["graphql"]),
                ("the pull requests closed or merged down to the cutoff (FX10's query)", c["closed_list_page_cap"],
                 "the census's closed-list page cap"),
                ("each owner-approved head that waits: its one query of reviewDecision, the owner's decision, the "
                 "recorded verdict object (node(id:)) and the merge path's state", pop, "10 × the open fork population"),
                ("frozen pull requests that closed (first day)", 1, "one query of at most 100 nodes")],
            ("review", "core"): [
                (CTL_TURN["runs"], turn_cap["runs"], f"10 × the open fork population × {c['ci_fork_runs_per_head']} "
                 "page (ci_fork_runs_per_head); " + CTL_DOCS["runs"]),
                (CTL_TURN["checks"], turn_cap["checks"], f"10 × the open fork population × {c['required_checks']} "
                 f"required checks × {c['check_runs_pages_per_check']} page; " + CTL_DOCS["checks"]),
                (CTL_TURN["rules"], turn_cap["rules"], "10 × the open fork population × 1 page; " + CTL_DOCS["rules"]),
                (CTL_TURN["state"], P, "one state read for each registered subject, P subjects"),
                (CTL_TURN["lease"], 2, "one mint and one renewal of the read lease")],
            ("implement", "core"): [], ("implement", "graphql"): []}
    event = {("review", "core"): [
                (CTL_CHANGE["state"], 4, "the first read and procedure steps 10, 12 and 14"),
                (CTL_CHANGE["runs"], change_cap["runs"], "ci_fork_runs_per_head; " + CTL_DOCS["runs"]),
                (CTL_CHANGE["jobs"], change_cap["jobs"], f"{c['ci_fork_jobs_runs_per_head']} runs a head "
                 f"(ci_fork_jobs_runs_per_head) × {c['jobs_pages_per_run']} page (jobs_pages_per_run); "
                 + CTL_DOCS["jobs"]),
                (CTL_CHANGE["reviews"], change_cap["reviews"], "reviews_pages_per_pr; " + CTL_DOCS["reviews"]),
                (CTL_CHANGE["checks"], change_cap["checks"], f"{c['required_checks']} required checks × "
                 f"{c['check_runs_pages_per_check']} page; " + CTL_DOCS["checks"]),
                (CTL_CHANGE["rules"], change_cap["rules"], "1 a change; " + CTL_DOCS["rules"])],
             ("review", "graphql"): [(CTL_CHANGE["step14"], 2, "procedure step 14's read and its reread, 1 point each")],
             ("implement", "core"): [(CTL_CHANGE["approve"], change_cap["approve"],
                                      "the workflows a fork's pull request starts"),
                                     (CTL_CHANGE["comment"], 3, "a closed-state comment, a review, S56's fallback")],
             ("implement", "graphql"): [(CTL_CHANGE["merge"], change_cap["merge"], "an enqueue and a dequeue per "
                                         "approved head, 1 point each; the owner's approval after a dequeue is a new "
                                         "change, with its own C_event")]}
    T = 2 * math.ceil(3600 / wake)
    t = {"T_h": T, "E_h": 10 * c["busiest_hour_events"], "P": P, "I_h": T * P, "retry_factor": r, "per": {}}
    act = c.get("activation")
    t["A_changes"] = (10 * act["open_fork_prs"] + act["frozen_closed_before"]) if act else 0
    for k in turn:
        ct, ce = r * sum(n for _, n, _ in turn[k]), r * sum(n for _, n, _ in event[k])
        cc = r * (change_cap["approve"] + 3) if k == ("implement", "core") else 0
        base = T * ct + (t["E_h"] + t["I_h"]) * ce
        t["per"][k] = {"C_turn": ct, "C_event": ce, "content_per_change": cc, "B_h": base, "A_h": t["A_changes"] * ce,
                       "content": (t["E_h"] + t["I_h"]) * cc, "A_content": t["A_changes"] * cc,
                       "turn_classes": [{"class": a, "count": n, "source": s} for a, n, s in turn[k]],
                       "change_classes": [{"class": a, "count": n, "source": s} for a, n, s in event[k]]}
    return t


def ctl_class(e, kind, repo, repo_id):
    """The key of the class a request falls in (CTL_TURN in a reconcile's list unit, CTL_CHANGE in a pull request's
    unit), by its client, method and route, or None. A route /repositories/<id>/… (GitHub's Link to a list's next
    page) is repo's own route only when <id> is repo_id, the census's repository_id; with any other id it is in no
    class."""
    path, _, keys = e["route"].partition("?")
    numeric = re.fullmatch(r"/repositories/([0-9]+)(/.*)?", path)
    if numeric:
        if repo_id is None or numeric.group(1) != str(repo_id):
            return None
        path = "/repos/" + repo + (numeric.group(2) or "")
    keys, base, m, turn = set(keys.split("&")), re.escape("/repos/" + repo), e["method"], kind == "list"
    if e["owner"] == "review":
        if m == "POST" and path == "/graphql":
            return "lists" if turn else "step14"
        if m == "POST" and re.fullmatch(r"/app/installations/\d+/access_tokens", path):
            return "lease" if turn else None
        if m != "GET":
            return None
        if re.fullmatch(base + r"/actions/runs", path) and "head_sha" in keys:
            return "runs"
        if re.fullmatch(base + r"/rules/branches/.+", path):
            return "rules"
        if re.fullmatch(base + r"/commits/[^/]+/check-runs", path) and "check_name" in keys:
            return "checks"
        for key, rx in (("state", r"/pulls/\d+"), ("reviews", r"/pulls/\d+/reviews"),
                        ("jobs", r"/actions/runs/\d+/jobs")):
            if re.fullmatch(base + rx, path) and (key in (CTL_TURN if turn else CTL_CHANGE)):
                return key
    elif e["owner"] == "implement" and m == "POST" and not turn:
        if path == "/graphql":
            return "merge"
        for key, rx in (("approve", r"/actions/runs/\d+/approve"), ("comment", r"/issues/\d+/comments"),
                        ("comment", r"/pulls/\d+/reviews")):
            if re.fullmatch(base + rx, path):
                return key
    return None


CTL_CHARGE = {"graphql": CTL_DOCS["graphql"] + "; each of the procedure's queries needs at most 101 requests, so 1 "
                         "point", "core": CTL_DOCS["rest"]}


def ctl_event(e):
    """Contract v9's observed event of one request: exactly the six fields its "Background manifest" names. The basis
    of charge_upper_bound (CTL_CHARGE) is in the caller's bound justification."""
    graphql = e["resource"] == "graphql"
    free = e["status"] == 304 and not graphql
    path = e["route"].split("?")[0]
    creates = e["owner"] == "implement" and e["method"] == "POST" and path.endswith(("/approve", "/comments", "/reviews"))
    enqueue = e["owner"] == "implement" and e["method"] == "POST" and path == "/graphql"   # the plan's: not content
    return {"at": ctl_ts(e["at"]), "request_count": 1,
            "charge_class": "unknown" if e["status"] is None else "free" if free else
            "charged_graphql" if graphql else "charged_rest",
            "charged_units": 0 if free else None, "charge_upper_bound": 0 if free else 1,
            "content_creation": True if creates else False if enqueue or e["method"] in ("GET", "HEAD") else None}


def ctl_evidence(ctl, files, extra=()):
    """An immutable evidence reference: the day files and usable registrations named, and any extra file refs (each a
    Dispatch artifact, its fixed version and sha256), with the digest of that list."""
    usable = [g for g in ctl["registrations"] or [] if g["ok"]]
    refs = [{"artifact": f.get("artifact"), "version": f.get("version"), "digest": f["digest"]}
            for f in ctl["files"] + usable if f["path"] in files] + list(extra)
    return {"digest": "sha256:" + ctl_sha(ctl_jcs([{k: None if v is None else str(v) for k, v in x.items()}
                                                   for x in refs])), "files": refs} \
        if refs else None


def ctl_json(doc):
    """The bytes --background-out and the terms file hold: indented JSON and a newline."""
    return (json.dumps(doc, indent=1, ensure_ascii=False) + "\n").encode("utf-8")


def ctl_v9_broken(cl):
    """The rules of contract v9's wire form ([citation 4]) a
    caller breaks, none for a caller this reading may write: bound and content_creating_units are null unless
    load_relation is bounded; a bounded caller's bound is an integer value over a half-open UTC RFC 3339 interval with
    its justification, and its content_creating_units an integer from 0 to that value; every file an evidence_ref
    names is a Dispatch artifact at a fixed version with its sha256 digest."""
    out, b, n = [], cl["bound"], cl["content_creating_units"]
    utc = lambda s: isinstance(s, str) and re.fullmatch(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d{1,9})?Z", s) is not None
    if cl["load_relation"] != "bounded":
        out += (["bound is not null"] if b is not None else []) + (
            ["content_creating_units is not null"] if n is not None else [])
    elif not (isinstance(b, dict) and type(b.get("value")) is int and b["value"] >= 0 and b.get("justification")
              and isinstance(b.get("interval"), dict) and utc(b["interval"].get("start"))
              and utc(b["interval"].get("end")) and ctl_us(b["interval"]["start"]) < ctl_us(b["interval"]["end"])):
        out.append("its bound is no integer value over a half-open UTC RFC 3339 interval with a justification")
    elif not (type(n) is int and 0 <= n <= b["value"]):
        out.append(f"content_creating_units {n} is no integer from 0 to bound.value {b['value']}")
    refs = [cl["evidence_ref"]] + [x["evidence_ref"] for x in cl["observation_coverage"]]
    return out + [f"its evidence_ref file {f.get('artifact')} {CTL_UNFIXED}" for r in refs if r for f in r["files"]
                  if not ctl_fixed(f.get("artifact"), f.get("version"), f.get("digest"))]


def ctl_coverage(ctl, units, h0, h1, down):
    """Contract v9's observation_coverage of the hour [h0, h1): each unit's span with its status, intervals that never
    overlap; a time no unit covers is unknown, and a time a missing or changed day file may hold is never complete."""
    near = [u for u in units if u["span"] and u["span"][1] > h0 and u["span"][0] < h1]
    cuts = sorted({h0, h1} | {x for u in near for x in u["span"] if h0 < x < h1}
                  | {x for d in down for x in d[:2] if h0 < x < h1})
    out = []
    for s, e in zip(cuts, cuts[1:]):
        cover = [u for u in near if u["span"][0] < e and u["span"][1] > s]
        sts = {u["status"] for u in cover}
        st = "unknown" if not cover or sts == {"unknown"} else "complete" if sts == {"complete"} else "partial"
        gaps = []
        for u in cover:
            if st == "partial" and u["status"] == "unknown":
                gaps.append([s, e, f"unit {u['unit']}: " + "; ".join(u["reasons"])])
            elif st == "partial":
                gaps += [[max(g[0], s), min(g[1], e), f"unit {u['unit']}: {g[2]}"] for g in u["gaps"]
                         if g[0] < e and g[1] > s]
        why = [d[2] for d in down if d[0] < e and d[1] > s]
        if why and st == "complete":
            st, gaps = "partial", [[s, e, w] for w in why]
        basis = ("no registered unit of the controller covers this time" if not cover else
                 "legion gh-journal units " + ", ".join(sorted(u["unit"] for u in cover)) + ": each registered and "
                 "closed, its counts and observation_digest recomputed equal (contract v9)" if st == "complete" else
                 "legion gh-journal units " + "; ".join(f"{u['unit']} ({u['status']}" + ("" if u["status"] == "complete"
                                                        else ": " + "; ".join(u["reasons"])) + ")"
                                                        for u in sorted(cover, key=lambda u: u["unit"])))
        seg = {"start": s, "end": e, "status": st, "basis": basis, "files": {f for u in cover for f in u["files"]},
               "gaps": gaps}
        if out and out[-1]["status"] == st and out[-1]["basis"] == basis:
            out[-1]["end"], out[-1]["gaps"], out[-1]["files"] = e, out[-1]["gaps"] + gaps, out[-1]["files"] | seg["files"]
        else:
            out.append(seg)
    return [{"start": ctl_ts(x["start"]), "end": ctl_ts(x["end"]), "status": x["status"], "basis": x["basis"],
             "evidence_ref": ctl_evidence(ctl, x["files"]) if x["status"] != "unknown" else None,
             "gaps": [{"start": ctl_ts(g[0]), "end": ctl_ts(g[1]), "reason": g[2]} for g in x["gaps"]]
             if x["status"] == "partial" else []} for x in out]


def ctl_installation_use(units, callers=None):
    """Each installation's own measured use per rate window, from the x-ratelimit headers of the controller's answers:
    the largest x-ratelimit-used before each reset. The controller's requests are a part of that use. Callers, when
    given, only name how many of it are theirs; they never add to it (AD11)."""
    use = {}
    for u in units:
        for e in u["events"]:
            x = e["answer"] or {}
            if e["owner"] and x.get("rate_used") and x.get("rate_reset") and x.get("rate_resource"):
                k = (e["owner"], x["rate_resource"], int(x["rate_reset"]))
                w = use.setdefault(k, {"owner": k[0], "rate_resource": k[1], "reset": k[2], "used": 0, "limit": None,
                                       "answers": 0, "controller_requests": None})
                w["used"], w["answers"] = max(w["used"], int(x["rate_used"])), w["answers"] + 1
                if x.get("rate_limit"):
                    w["limit"] = min(w["limit"] or int(x["rate_limit"]), int(x["rate_limit"]))
    ats = collections.defaultdict(list)
    for cl in callers or []:
        ats[(cl["_owner"], cl["rate_resource"])] += [ctl_us(ev["at"]) for ev in cl["observed_events"]]
    for w in use.values():
        if callers is not None:
            lo, hi = (w["reset"] - 3600) * 10 ** 6, w["reset"] * 10 ** 6
            w["controller_requests"] = sum(1 for at in ats[(w["owner"], w["rate_resource"])] if lo <= at < hi)
    return [use[k] for k in sorted(use)]


def ctl_reading(ctl, start, end, wake, out_name=None, terms_ref=None, terms_out=None):
    """The background manifest of the window's hours (exactly contract v9's replay-document keys and its callers), the
    terms the callers' justifications point to, and the report section's lines. terms_ref, (artifact, version), names
    the terms as uploaded from a --background-terms-out run (terms_out); a manifest is written only with it."""
    c, repo = ctl["census"], ctl["repository"]
    t = ctl_terms(c, wake)
    terms_name = f"{terms_ref[0]}@v{terms_ref[1]}" if terms_ref else "the terms file (--background-terms-out)"
    h0 = (ctl_us(iso(start)) // HOUR_US) * HOUR_US
    hours = list(range(h0, ctl_us(iso(end)), HOUR_US))
    until = hours[-1] + HOUR_US if hours else h0   # the end of the reading's last hour
    units = ctl_units(ctl, until)
    by_id = {u["unit"]: u for u in units}
    # Times a day file that was not read may hold, and those of a unit nothing places in time (named only by an
    # unusable registration, or by journal lines with no time): from its day's start, with no calendar day the window's.
    down = []
    for f in ctl["files"]:
        if not f["ok"]:
            lo = ctl_day_us(f.get("day"))
            lo, hi = (h0, until) if lo is None else (lo, lo + 24 * HOUR_US)
            down.append([lo, hi, f"the day file {f['path']} was not read: {f['why']}"])
    for u in units:
        if u["span"] is None:   # nothing shows when its requests were made
            days = [ctl_day_us(f.get("day")) for f in ctl["files"] if f["path"] in u["files"]]
            days += [ctl_day_us(g["day"]) for g in ctl["registrations"] or [] if g["unit_id"] == u["unit"]]
            lo = min((x for x in days if x is not None), default=h0)
            down.append([lo, max(lo, until), f"unit {u['unit']} has no time to place it: " + "; ".join(u["reasons"])])
    for g in ctl["registrations"] or []:
        if not g["ok"] and not g["unit_id"]:   # it names no unit, so no unit places it
            lo = ctl_day_us(g["day"])
            lo = h0 if lo is None else lo
            down.append([lo, max(lo, until), f"the registration {g['path']} cannot be used ({g['why']})"])
    act = c.get("activation")
    act_hour = (act["at_us"] // HOUR_US) * HOUR_US if act else None
    # Attempts: every unit of one subject, in order of registration. An event's unit, or a subject's first unit, is a
    # change (E_h); a later unit of the subject is an attempt again (I_h), and one past 24 hours since its change's
    # first unit is late: it counts above the bound, as a finding, never inside P.
    by_subject = collections.defaultdict(list)
    for u in units:
        if u["subject"] and u["registered"] is not None:
            by_subject[u["subject"]].append(u)
    for subj, us in by_subject.items():
        began = None
        for u in sorted(us, key=lambda u: (u["registered"], u["unit"])):
            if began is None or u["trigger"] == "event":
                u["attempt"], began = "change", u["registered"]
            else:
                u["attempt"] = "late" if u["registered"] - began > 24 * HOUR_US else "again"
    turn_caps, change_caps = ctl_caps(c, t["retry_factor"])
    findings, hour_flags = [], collections.defaultdict(list)
    flag = lambda us, why: hour_flags[(us // HOUR_US) * HOUR_US].append(why)
    upper = lambda evs: sum(ctl_event(e)["charge_upper_bound"] for e in evs)
    no_class, ev_hour, subs_of = collections.Counter(), collections.defaultdict(list), collections.defaultdict(list)
    for u in units:
        subs_of[u["reconcile"]].append(u)
        for e in u["events"]:
            ev_hour[(e["at"] // HOUR_US) * HOUR_US].append(e)
            e["class"] = ctl_class(e, u["kind"], repo, c["repository_id"]) if e["owner"] else None
            if e["class"] is None:
                no_class[(u["unit"], e["client"], e["method"], e["route"])] += 1
    for (uid, client, method, route), n in sorted(no_class.items()):
        x = by_id[uid]
        flag(x["registered"] if x["registered"] is not None else min(e["at"] for e in x["events"]),
             f"{n} request(s) of unit {uid} in no class of the bound ({client} {method} {route})")
    for u in units:
        counts = collections.Counter(e["class"] for e in u["events"])
        caps = turn_caps if u["kind"] == "list" else change_caps
        for cls, n in counts.items():
            if cls is not None and n > caps.get(cls, 0) and u["registered"] is not None:
                name = (CTL_TURN if u["kind"] == "list" else CTL_CHANGE)[cls]
                flag(u["registered"], f"unit {u['unit']} made {n} requests of \"{name}\", above its {caps.get(cls, 0)}")
        slices = sum(1 for e in u["events"] if e["class"] == "runs" and "created" in e["route"].partition("?")[2].split("&"))
        if slices and u["registered"] is not None:   # legion fork-runs past GitHub's 1,000 results: above the bound
            flag(u["registered"], f"unit {u['unit']} made {slices} created-slice requests of a run search past "
                 "GitHub's 1,000 results, which the bound counts above its first page")
        if u["kind"] == "event" and u["registered"] is not None:
            for k, p in t["per"].items():
                n = upper(e for e in u["events"] if (e["owner"], e["resource"]) == k)
                if n > p["C_event"]:
                    flag(u["registered"], f"event unit {u['unit']}: {k[0]} {k[1]} {n}, above C_event {p['C_event']}")
    for u in units:
        if u["kind"] == "list" and u["registered"] is not None:
            subs = subs_of[u["unit"]]
            for k, p in t["per"].items():
                n = upper(e for x in [u] + subs for e in x["events"] if (e["owner"], e["resource"]) == k)
                if n > p["C_turn"] + len(subs) * p["C_event"]:
                    flag(u["registered"], f"turn {u['unit']}: {k[0]} {k[1]} {n}, above C_turn + {len(subs)} × C_event = "
                         f"{p['C_turn'] + len(subs) * p['C_event']}")
    for lf in ctl["list_findings"]:
        u = by_id.get(lf["unit"])
        # The lists only a reconcile's own unit reads (open, closed), and those only a pull request's unit reads.
        reads = u and (lf["list"] in ("runs", "checks", "rules", "run_slices")
                       or (lf["list"] in ("open", "closed")) == (u["kind"] == "list"))
        if not u or u["registered"] is None or not reads:
            findings.append(f"the list finding of {lf['file']} line {lf['line']} names no registered unit that reads "
                            f"the {lf['list']} list ({lf['unit']})")
            continue
        past = max(0, lf["pages"] - lf["cap"])
        flag(u["registered"], f"unit {u['unit']} read the jobs of {lf['total_count']} ci-fork.yaml runs that are not "
             f"held at its head ({lf['pages']} pages), above ci_fork_jobs_runs_per_head {lf['cap']}"
             if lf["list"] == "ci_fork_runs" else
             f"unit {u['unit']}'s run search at one head returned 1,000 and was split into created slices: "
             f"{lf['pages']} pages, {lf['total_count']} runs after duplicates are removed"
             if lf["list"] == "run_slices" else
             f"unit {u['unit']} read {lf['pages']} pages of the {lf['list']} list, totalCount {lf['total_count']}, cap "
             f"{lf['cap']}: {past} page{'' if past == 1 else 's'} past it")
    callers, hour_rows = [], []
    for h in hours:
        hu = [u for u in units if u["registered"] is not None and h <= u["registered"] < h + HOUR_US]
        turns = sum(1 for u in hu if u["kind"] == "list")
        changes = sum(1 for u in hu if u.get("attempt") == "change")
        again = sum(1 for u in hu if u.get("attempt") == "again")
        late = [u for u in hu if u.get("attempt") == "late"]
        per_pr = collections.Counter(u["subject"] for u in hu if u["subject"])
        flags = list(hour_flags.get(h, []))
        flags += [f"{turns} reconcile turns, above T_h {t['T_h']}"] if turns > t["T_h"] else []
        flags += [f"{changes} changes, above E_h {t['E_h']}"] if changes > t["E_h"] else []
        flags += [f"{s}: {n} attempts, above T_h {t['T_h']}" for s, n in sorted(per_pr.items()) if n > t["T_h"]]
        flags += [f"{again} attempts again, above T_h × P = {t['I_h']}"] if again > t["I_h"] else []
        flags += [f"{len(late)} late attempts (past their change's 24 hours), above the bound: "
                  + ", ".join(sorted({u['subject'] for u in late}))] if late else []
        cov = ctl_coverage(ctl, units, h, h + HOUR_US, down)
        files = {f for u in units if u["span"] and u["span"][1] > h and u["span"][0] < h + HOUR_US for f in u["files"]}
        observed, hev = {}, ev_hour.get(h, [])
        for owner in ("review", "implement"):
            resources = list(CTL_RESOURCES) + sorted({e["resource"] for e in hev if e["owner"] == owner}
                                                     - set(CTL_RESOURCES))
            for res in resources:
                evs = sorted((e for e in hev if e["owner"] == owner and e["resource"] == res),
                             key=lambda e: (e["at"], e["seq"]))
                p = t["per"].get((owner, res))
                bound = None
                if p:
                    a_h = p["A_h"] if h == act_hour else 0
                    value = p["B_h"] + a_h
                    bound = {"value": value,
                             "interval": {"start": ctl_ts(h, False), "end": ctl_ts(h + HOUR_US, False)},
                             "justification": f"B_h = T_h × C_turn + (E_h + I_h) × C_event + A_h = {t['T_h']} × "
                             f"{p['C_turn']} + ({t['E_h']} + {t['I_h']}) × {p['C_event']} + {a_h} = {value} "
                             f"{'points' if res == 'graphql' else 'requests'}, the {res} resource's own units; "
                             f"T_h = 2 × ⌈3600 / {wake}⌉, E_h = 10 × {c['busiest_hour_events']}, I_h = T_h × P, "
                             f"P = 10 × {c['open_fork_population']} + 10 × {c['fork_closes_in_25h']}"
                             + (f", A_h = (10 × {act['open_fork_prs']} + {act['frozen_closed_before']}) × C_event in the "
                                "activation hour" if act else ", A_h = 0: no activation record") +
                             "; the classes of C_turn and C_event and their sources are bound_terms."
                             f"{owner}/{res} of {terms_name}; census {c['census']['ref']}@v{c['census']['version']} "
                             f"{c['census']['digest']}; each observed event counts at its charge_upper_bound: "
                             + CTL_CHARGE[res]}
                    n = upper(evs)
                    observed[(owner, res)] = (n, value)
                    if n > value:
                        flags.append(f"{owner} {res}: {n} observed, above B_h {value}")
                elif evs:
                    flags.append(f"{owner} {res}: {len(evs)} requests of a resource the bound does not cover")
                    observed[(owner, res)] = (upper(evs), None)
                callers.append({
                    "caller_id": f"controller/fork-route/{owner}/{res}/{ctl_ts(h, False)}",
                    "budget_owner_kind": c["budget_owners"][owner]["budget_owner_kind"],
                    "budget_owner_id": str(c["budget_owners"][owner]["budget_owner_id"]),
                    "rate_resource": res, "load_relation": "bounded" if p else "unknown",
                    "evidence_ref": None, "observed_events": [ctl_event(e) for e in evs],
                    "observation_coverage": cov, "bound": bound,
                    "content_creating_units": ((p["content"] + (p["A_content"] if h == act_hour else 0)) if p else None),
                    "_owner": owner, "_files": files})
        if hu or flags or any(n for n, _ in observed.values()):
            mins = collections.Counter()
            for x in cov:
                mins[x["status"]] += (ctl_us(x["end"]) - ctl_us(x["start"])) / 6e7
            hour_rows.append([ctl_ts(h, False), turns, changes, again, len(late)]
                             + [f"{observed[k][0]:,} of {observed[k][1]:,}" if observed.get(k) and observed[k][1] is not None
                                else "n/a" for k in (("review", "core"), ("review", "graphql"), ("implement", "core"),
                                                     ("implement", "graphql"))]
                             + [", ".join(f"{k} {m1(v)} min" for k, v in sorted(mins.items())),
                                "ABOVE: " + "; ".join(flags) if flags else "within"])
            if flags:
                findings.append(f"{ctl_ts(h, False)} is above the bound: " + "; ".join(flags) + ".")
    use = ctl_installation_use(units, callers)
    terms = {"window": {"start": iso(start), "end": iso(end)}, "wake_interval_seconds": wake,
             "bound_terms": {f"{k[0]}/{k[1]}": {x: v for x, v in p.items()} for k, p in t["per"].items()},
             "bound_globals": {k: t[k] for k in ("T_h", "E_h", "P", "I_h", "retry_factor", "A_changes")},
             "installation_use": use,
             "units": [{"unit": u["unit"], "kind": u["kind"], "subject": u["subject"], "reconcile": u["reconcile"],
                        "registered": ctl_ts(u["registered"]) if u["registered"] is not None else None,
                        "attempt": u.get("attempt"), "status": u["status"], "reasons": u["reasons"],
                        "gaps": [{"start": ctl_ts(g[0]), "end": ctl_ts(g[1]), "reason": g[2]} for g in u["gaps"]
                                 if g[0] is not None and g[1] is not None],
                        "requests": len(u["events"]) + len(u["local"]), "files": u["files"],
                        **({"local_observations": [{"at": ctl_ts(e["at"]), "host": e["host"], "client": e["client"],
                                                    "method": e["method"], "route": e["route"], "status": e["status"]}
                                                   for e in u["local"]]} if u["local"] else {})} for u in units],
             "findings": findings + [f"{n} requests of unit {k[0]} are in no class of the bound: {k[1]} {k[2]} {k[3]}"
                                     for k, n in sorted(no_class.items())] + ctl["notes"]}
    # Each caller's evidence names the day files of its hour, the census and the terms its justification points to,
    # each at a fixed version: the terms at --background-terms-ref's, with the sha256 of the bytes written beside it.
    tsha = ctl_sha(ctl_json(terms))
    fixed = [{"artifact": c["census"]["ref"], "version": c["census"]["version"], "digest": c["census"]["digest"]}]
    fixed += [{"artifact": terms_ref[0], "version": terms_ref[1], "digest": "sha256:" + tsha}] if terms_ref else []
    for cl in callers:
        cl["evidence_ref"] = ctl_evidence(ctl, cl["_files"], fixed)
    broken = [f"{cl['caller_id']}: {x}" for cl in callers for x in ctl_v9_broken(cl)]
    if broken:   # this reading's own fault, so nothing is written
        raise RuntimeError("callers that break contract v9's wire form: " + "; ".join(broken))
    manifest = {"schema_version": 1, "source_digest": "sha256:" + ctl_sha(ctl_jcs(
                    {"census": ctl["census_sha"], "manifest": ctl["manifest_sha"],
                     "files": [f["digest"] for f in ctl["files"]]})),
                "producer_revision": "ci-reading.py sha256:" + ctl_sha(open(__file__, "rb").read()),
                "callers": [{k: v for k, v in cl.items() if not k.startswith("_")} for cl in callers]}
    n = len(manifest["callers"])
    written = (f"Callers written: {n}, to `{os.path.basename(out_name)}`, and their terms beside it to "
               f"`{os.path.basename(out_name)}.terms.json` (sha256 {tsha[:12]}), which each caller's evidence names as "
               f"{terms_name}." if out_name else
               f"Callers written: none of {n}: --background-terms-out wrote only their terms, to "
               f"`{os.path.basename(terms_out)}` (sha256 {tsha[:12]}), to upload and name with --background-terms-ref "
               "in the run that writes the callers." if terms_out else
               f"Callers written: none of {n} (no --background-out given).")
    lines = ctl_section(ctl, t, units, hours, hour_rows, use, terms, written, wake)
    return manifest, terms, lines


def ctl_section(ctl, t, units, hours, hour_rows, use, terms, written, wake):
    c, ok = ctl["census"], [f for f in ctl["files"] if f["ok"]]
    done = sum(1 for u in units if u["status"] == "complete")
    out = ["## The controller's GitHub requests (fork route)", "",
           (f"Journals: {len(ok)} of {len(ctl['files'])} day files read from `{os.path.basename(ctl['dir'].rstrip('/'))}`"
            + (f", {sum(1 for g in ctl['registrations'] if g['ok'])} of {len(ctl['registrations'])} registrations usable"
               if ctl["registrations"] is not None else ", and no registrations, so no unit is complete")
            if ctl["dir"] else "Journals: none given, so the controller's coverage is unknown in every hour")
           + f"; {len(units)} units, {done} complete and {len(units) - done} not. Bound inputs: `{ctl['census_name']}` "
           f"(sha256 {ctl['census_sha'][:12]}). {written} The callers name the installations' use, and the "
           "installations' totals below are read from GitHub's rate headers, so the controller's requests are never "
           "added to them a second time.", "",
           f"Bound of each hour: B_h = T_h × C_turn + (E_h + I_h) × C_event + A_h, with T_h = 2 × ⌈3600 / {wake}⌉ = "
           f"{t['T_h']}, E_h = 10 × {c['busiest_hour_events']} = {t['E_h']}, P = 10 × {c['open_fork_population']} + "
           f"10 × {c['fork_closes_in_25h']} = {t['P']}, I_h = T_h × P = {t['I_h']}, and "
           + (f"A_h = (10 × {c['activation']['open_fork_prs']} + {c['activation']['frozen_closed_before']}) × C_event "
              f"= {t['A_changes']} × C_event in the hour of activation ({c['activation']['at']}), 0 in every other hour."
              if c.get("activation") else "A_h = 0 in every hour, since the bound inputs record no activation."), ""]
    out += table(["Owner", "Resource", "C_turn", "C_event", "B_h", "A_h", "Content-creating units"],
                 [[k[0], k[1], f"{p['C_turn']:,}", f"{p['C_event']:,}", f"{p['B_h']:,}", f"{p['A_h']:,}",
                   f"{p['content']:,}"] for k, p in t["per"].items()]) + [""]
    out += [f"Hours with a unit, a request or a finding: {len(hour_rows)} of {len(hours)}. Observed is each request at "
            "its charge's upper bound; coverage is the minutes the journals hold completely, partly or not at all.", ""]
    out += table(["Hour (UTC)", "Turns", "Changes", "Attempts again", "Late attempts", "review core", "review graphql",
                  "implement core", "implement graphql", "Coverage", "Bound"], hour_rows) + [""]
    bad = [u for u in units if u["status"] != "complete"]
    out += ([f"Units not complete ({len(bad)}):", ""] if bad else ["Units not complete: none."]) + [
        f"- `{u['unit']}` ({u['kind']}{', ' + u['subject'] if u['subject'] else ''}, registered "
        f"{ctl_ts(u['registered'], False) if u['registered'] is not None else 'never'}): {u['status']}, "
        + "; ".join(u["reasons"]) + "." for u in bad] + [""]
    local = [u for u in units if u["local"]]   # printed only when a unit has one, so a reading without keeps its lines
    if local:
        out += [f"Local observations ({len(local)} unit{'' if len(local) == 1 else 's'}): requests to a host other than "
                f"{CTL_GITHUB_HOST}, which count for no installation and in no bound:", ""]
        for u in local:
            seen = collections.Counter((e["host"] or "", str(e["client"]), str(e["method"]), e["route"])
                                       for e in u["local"])
            out.append(f"- `{u['unit']}` ({u['kind']}{', ' + u['subject'] if u['subject'] else ''}, registered "
                       f"{ctl_ts(u['registered'], False) if u['registered'] is not None else 'never'}): "
                       + "; ".join(f"{n} request{'' if n == 1 else 's'} to "
                                   + (f"`{h}`" if h else "no recorded host") + f", {cl} {m} {r}"
                                   for (h, cl, m, r), n in sorted(seen.items())) + ".")
        out.append("")
    out += ([f"Findings ({len(terms['findings'])}):", ""] + [f"- {x}" for x in terms["findings"]] if terms["findings"]
            else ["Findings: none."]) + [""]
    out += ["Each installation's use as GitHub's rate headers gave it, with the controller's requests inside it:", ""]
    out += table(["Owner", "Resource", "Window reset", "Used", "Limit", "Answers read", "The controller's requests"],
                 [[w["owner"], w["rate_resource"], iso(w["reset"]), f"{w['used']:,}", w["limit"], w["answers"],
                   w["controller_requests"]] for w in use])
    return out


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
    ap.add_argument("--workers", type=int, default=4,
                    help="threads, and `gh` or `dispatch` calls at once (default 4); the cohorts and numbers do not "
                         "depend on it")
    ap.add_argument("--controller-census", help="the bound's inputs of the controller's callers (see the docstring)")
    ap.add_argument("--controller-journals", help="directory of the controller's day journal files and manifest.json")
    ap.add_argument("--controller-wake-interval", type=int, help="controller_wake_interval_seconds (default 3600)")
    ap.add_argument("--background-out", help="write the controller's background callers (contract v9) here as JSON, "
                                             "and their terms beside it as <this path>.terms.json; needs "
                                             "--background-terms-ref")
    ap.add_argument("--background-terms-out", help="write only the callers' terms here, to upload as a Dispatch "
                                                   "artifact before the run with --background-out")
    ap.add_argument("--background-terms-ref", help="<dispatch://…/artifact/<slug>>@<version>: the terms uploaded from "
                                                   "--background-terms-out, which each caller's evidence_ref names")
    a = ap.parse_args()
    global WORKERS
    if a.workers < 1:
        ap.error("--workers must be at least 1")
    WORKERS = a.workers
    if a.self_test:
        sys.exit(self_test())
    ctl = None
    if (a.controller_journals or a.background_out or a.controller_wake_interval is not None or a.controller_census
            or a.background_terms_out or a.background_terms_ref):
        if not a.controller_census:
            ap.error("--controller-journals, --controller-wake-interval, --background-out, --background-terms-out and "
                     "--background-terms-ref need --controller-census")
        a.controller_wake_interval = 3600 if a.controller_wake_interval is None else a.controller_wake_interval
        if a.controller_wake_interval < 1:
            ap.error("--controller-wake-interval must be at least 1 second")
        if a.background_out and a.background_terms_out:
            ap.error("--background-terms-out writes the terms alone, for the run with --background-out: give one of them")
        if a.background_terms_ref and not a.background_out:
            ap.error("--background-terms-ref names the terms of --background-out's callers, and needs it")
        a.terms_ref = ctl_terms_ref(a.background_terms_ref) if a.background_out else None
        if a.background_out and not a.terms_ref:
            ap.error("--background-out needs --background-terms-ref <dispatch://…/artifact/<slug>>@<version>, the terms "
                     "--background-terms-out wrote, uploaded, at a fixed version (a positive integer): a reference "
                     "without one is mutable, so nothing is written")
        try:
            ctl = ctl_load(a)
        except (CtlRefused, OSError) as e:
            print(f"ci-reading: the controller input is refused: {e}.", file=sys.stderr)
            sys.exit(5)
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
    if end > datetime.now(timezone.utc):
        # A window still open reads part of itself, the report would present it as whole, and --cache-dir would
        # keep those partial answers for every later run.
        ap.error(f"the window's end {iso(end)} has not passed yet: run the reading after it")
    unknown = []
    if ctl:
        ctl_doc, ctl_terms_doc, ctl_lines = ctl_reading(ctl, start, end, a.controller_wake_interval, a.background_out,
                                                        a.terms_ref, a.background_terms_out)
    try:
        body, head = reading(gh, a, start, end, unknown)
    except Budget as e:
        print(f"ci-reading: stopped, {e}. {gh.rest_calls} REST calls made and {gh.gql_calls} GraphQL queries; "
              f"run it again after the reset{' (the cache keeps every answer read)' if a.cache_dir else ''}.",
              file=sys.stderr)
        sys.exit(3)
    print("\n".join(head(gh) + body).rstrip("\n"))
    if ctl:
        print("\n" + "\n".join(ctl_lines).rstrip("\n"))
        for path, doc in (((a.background_out, ctl_doc), (a.background_out + ".terms.json", ctl_terms_doc))
                          if a.background_out else ((a.background_terms_out, ctl_terms_doc),)
                          if a.background_terms_out else ()):
            with open(path, "wb") as fh:
                fh.write(ctl_json(doc))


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
        mg = {i: r for i, r in runs.items() if merge_group_run(r)}
    lookback = {i: r for i, r in list_mg_lookback(gh, start).items() if r.created < start.timestamp()}
    # ACME-8297's merge train: the chain of each train group run's head, and the train's lines on its issue.
    train_runs = {i: r for i, r in {**lookback, **mg}.items() if train_group(r)}
    chains, walk = train_chains(gh, train_runs, unknown)
    info = train_lines(gh)
    log(f"chains of {len(chains)} train group heads walked ({walk['commits']} commits, {walk['queries']} GraphQL "
        f"queries, {walk['rest']} REST calls); train lines: "
        + (f"{len(info['lines'])} read" if info["lines"] is not None else f"not read, {info['error']}"))
    numbers = pr_numbers(gh, start) | set(a.extra_pr)
    prs = read_prs(gh, numbers, unknown)
    first_ready(gh, prs, [n for n, p in prs.items() if p["merged"] and start.timestamp() <= p["merged"] < end.timestamp()])
    # The train alone also reads each PR a chain or a line before the end names: whether it had merged, and when.
    named = {n for c in chains.values() for n, _ in c} | {n for t, _, n, _ in info["lines"] or []
                                                         if t is not None and t < end.timestamp()}
    train_prs = {**read_prs(gh, named - set(prs), unknown), **prs}
    holds = train_holds(train_runs, chains, train_prs)
    log(f"{len(prs)} pull requests read, and {len(train_prs) - len(prs)} more for the train")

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
    merged_now = {n for n, p in prs.items() if p["merged"] and start.timestamp() <= p["merged"] < end.timestamp()}
    early = [r for r in lookback.values() if r.head_sha in merge_shas or merged_now & set(holds.get(r.id) or ()) or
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
    mg_fails = [(queue_pr(mg[i]), s.get("fails") or [], mg[i]) for i, s in mg_sum.items()
                if i in mg and mg[i].conclusion == "failure"]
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

    by_route = merged_split(prs, {**lookback, **mg}, mg_sum, start, end, unknown,
                            {"runs": train_runs, "holds": holds, "lines": info["lines"]})
    out = []

    # Merged pull requests
    n_merged = len(by_route[0])
    out += merged_section(*by_route, info)

    # Pull-request feedback
    fb = [s["ciok"] - r.created for r in pr_sample if (s := pr_sum.get(r.id)) and s["ciok"]]
    out += ["## Pull-request feedback", "",
            f"First `ci.yaml` pull_request run on a head, created -> its `ci-ok` completed: **{p50_90(fb)} min** "
            f"(p50 / p90; n={len(fb)}, a seeded sample of {len(pr_sample)} of the {len(pop):,} successful "
            "attempt-1 runs that were the first run on their head).", ""]

    # Merge-group runs and time to the first verdict
    conc = collections.Counter(r.conclusion or r.status for r in mg.values())
    mgt = [s["ciok"] - mg[i].created for i in green_mg if (s := mg_sum.get(i)) and s["ciok"]]
    rc = route_counts(mg, runs)
    seen = [name for name, keys in (("GitHub's merge queue", ROUTES[:2]), ("ACME-8297's merge train", ROUTES[2:]))
            if any(rc[k] for k in keys)]
    out += ["## Merge-group runs", "",
            f"{len(mg):,} merge-group runs, `merge_group` runs and train group runs "
            f"({cohorts['listed'] if cohorts else gh.read_time('listing')}, as GitHub listed their states): "
            + ", ".join(f"{k} {v:,}" for k, v in conc.most_common()) + ". "
            f"Created -> `ci-ok` completed, over the {len(green_mg):,} successful attempt-1 runs: **{p50_90(mgt)} min** "
            f"(n={len(mgt)}).", "",
            f"Routes seen in the window: {' and '.join(seen) or 'none'}. Runs created in it, by event and branch "
            "prefix, in every state, cancelled runs included: " + routes_text(rc, ROUTES) + ". A train group run, a "
            "`workflow_dispatch` run of `ci.yaml` on `force-march/` or `automation/merge-bot/`, is a merge-group run "
            "and maps to no pull request; a `workflow_dispatch` run on `gh-readonly-queue/` is a replacement run "
            "([citation 1] R2), not a merge-group run.", ""]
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
    # (ACME-7800's lost-runner signature) counts as cancelled; its log is read from the cache, else fetched.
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
    out += suites_section(green_mg, mg, mg_sum)

    # Runner-minutes
    agg, other_events = minutes_by_event(mg, mg_sum, plan, got)
    rows = [[ev, f"{agg[ev][0]:,}", f"{agg[ev][1]:,}", f"{agg[ev][2]:,.0f}",
             m1(agg[ev][2] / n_merged) if n_merged else "n/a"] for ev in EVENT_CLASSES]
    tot = sum(g[2] for g in agg.values())
    rows.append(["**all**", f"{sum(g[0] for g in agg.values()):,}", f"{sum(g[1] for g in agg.values()):,}",
                 f"{tot:,.0f}", m1(tot / n_merged) if n_merged else "n/a"])
    out += ["## Runner-minutes per merged change", "",
            "Each job's run time rounded up to a whole minute, re-run copies dropped, every workflow of the "
            "repository. Merge groups (the `merge_group` row: `merge_group` runs and train group runs): every job "
            f"list. The rest: a seeded sample of {len(todo):,} runs in {len(plan)} strata (event, workflow, "
            "conclusion), each stratum's mean scaled up to its run count. "
            f"Divided by the {n_merged:,} pull requests merged into `main`.", ""]
    out += table(["Event", "Runs", "Runs read", "Runner-minutes", "Per merged PR"], rows) + [""]
    out += ["`other` holds: " + ", ".join(f"{k} {v:,}" for k, v in other_events.most_common()) + ".", ""]

    # Queue removals
    by = collections.Counter((x["reason"], x["actor"]) for x in rem_rows)
    out += ["## Queue removals", "",
            f"{len(rem_rows):,} `RemovedFromMergeQueueEvent` in the window.", "",
            f"Pull requests read: {len(prs):,}, every one updated since the window start (at read time: the search "
            f"runs up to the read), and {len(train_prs) - len(prs):,} more that a train group run's chain or a train "
            "line names, read for the train alone.", ""]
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
    out += ["Controls that must read the entry's own fault ([citation 7]"
            "):", ""]
    out += [f"- job {c}: " + (f"#{own[c]['pr']}, {own[c]['cause']}" + (f", {own[c]['evidence']}" if own[c].get("evidence")
                                                                       else "")
                              + ("" if own[c]["cause"].startswith("the entry's own fault") else " (DOES NOT HOLD)")
                              if c in own else "not a deciding job in the window (DOES NOT HOLD)") for c in CONTROL_OWN]
    out += [""]
    out += train_removal_section(train_removals(train_runs, holds, mg_sum, info["lines"], train_prs, start, end), info)

    # Queue at the window's end
    q = queued_at_end(prs, end)
    out += ["## Queue at the window's end", "",
            f"{len(q)} entries queued at {iso(end)} (last queue event before it an enqueue; {gh.read_time('timelines')}). "
            "Age since that enqueue: "
            f"**{p50_90([x for x, _ in q], 3600)} h** (p50 / p90), oldest {m1(q[0][0] / 3600) if q else 'n/a'} h.", "",
            "Entries, oldest first: " + ", ".join(f"#{n} {m1(age / 3600)} h" for age, n in q) + ".", ""]
    if info["lines"] is None:
        out += [f"ACME-8297's merge train: unknown, Dispatch's lines were not read ({info['error']}).", ""]
    else:
        w, unread, closed, unstated = train_waiting(gh, info["lines"], train_prs, end)
        out += [f"ACME-8297's merge train: {len(w)} entries waiting at {iso(end)} (the newest READY, STACKED or WITHDRAW "
                "line for the pull request before it is READY or STACKED, it had not merged by then, and it was not "
                f"closed unmerged before then; lines {gh.read_time('lines')}, states at read time). Age since that line: "
                f"**{p50_90([x for x, _ in w], 3600)} h** (p50 / p90), oldest {m1(w[0][0] / 3600) if w else 'n/a'} h. "
                f"Left out as closed unmerged before the end: {len(closed)}"
                + (f" ({', '.join(f'#{n}' for n in closed)})" if closed else "") + "."
                + (f" Left out, not read: {', '.join(f'#{n}' for n in unread)}." if unread else "")
                + (f" Kept, state not read: {', '.join(f'#{n}' for n in unstated)}." if unstated else ""), "",
                "Entries, oldest first: " + ", ".join(f"#{n} {m1(age / 3600)} h" for age, n in w) + ".", ""]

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
                "- ACME-8297's merge train (at read time): " + (
                    f"{len(info['lines']):,} READY, STACKED and WITHDRAW lines read from [citation 14]'s "
                    f"comments ({gh.read_time('lines')}; of the comments whose first line begins READY, STACKED or "
                    f"WITHDRAW, {info['no_pr']:,} named no pull request and {info['no_head']:,} named one but no full "
                    "head SHA, and are left out)" if info["lines"] is not None else
                    f"its lines were not read ({info['error']})")
                + f"; the chains of {len(chains):,} train group heads, {walk['commits']:,} commits walked with "
                f"{walk['queries']:,} GraphQL queries and {walk['rest']:,} REST calls ({walk['cached']:,} commits "
                f"answered from the cache), {walk['cut']:,} chains stopped before their base (UNKNOWN; the cap is "
                f"{TRAIN_CAP} links).",
                "- Counts that can still change are marked \"at read time\": run states as GitHub listed them "
                f"({gh.read_time('listing')}), pull-request timelines ({gh.read_time('timelines')}) and the train's lines "
                f"({gh.read_time('lines')}). A cached answer's read time is the time its cache file was written.", ""]
    return out, head


if __name__ == "__main__":
    main()
