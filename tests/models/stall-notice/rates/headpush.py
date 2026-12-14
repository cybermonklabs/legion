#!/usr/bin/env python3
"""Head pushes per merged legion/* pull request on cybermonklabs/legion.

The merged cohort uses the half-open window 2026-11-22T10:29:26Z..2026-11-29T10:29:26Z.
Read-only: GET, GraphQL queries and a git clone/fetch into OUTDIR; nothing is written to GitHub.
An empty or partly unread cohort exits unsuccessfully. Pushes after merge are reported separately
from the pushed-head count, which ends at merge.

A pushed head of PR N is a commit that carries a check suite whose head_branch is N's head branch.
Candidates are the PR's commits plus the before/after commit of each HeadRefForcePushedEvent.
GraphQL lists at most 250 commits of a PR; a longer PR's commits come from `git rev-list
refs/pull/N/head --not <base>` in a treeless scratch clone (base: main, or the baseRefOid of a PR
stacked on another branch), checked against GitHub's totalCount.
The branch of a suite is read from REST (head_branch), because GraphQL's CheckSuite.branch is null
once the branch is deleted, which it is for merged PRs.

Extra column (not the stated method): the `before` of each head-branch suite names the branch's
previous tip. A `before` that is not a found head is a head the method missed; it is fetched and
followed (chain walk) until it is a found head, 0000..., or a commit with no head-branch suite.

Usage: headpush.py OUTDIR [control PR number ...]
"""
import json
import math
import os
import statistics
import subprocess
import sys
import threading
import time
from concurrent.futures import ThreadPoolExecutor

OWNER, REPO = "cybermonklabs", "legion"
WINDOW = "2026-11-22T10:29:26Z..2026-11-29T10:29:26Z"
ZERO = "0" * 40
WORKERS = 3  # leaves one of the four shared API slots for the other rate capture
KEEP = 5000  # leave at least this many calls of the hour (REST and GraphQL each) to other sessions

OUT = sys.argv[1]
CACHE = f"{OUT}/cache"  # one file per commit's suites; a rerun reads it before fetching
CONTROLS = [int(x) for x in sys.argv[2:]]
LEFT = {}  # X-RateLimit-Resource -> (remaining, reset epoch), read from our own responses
CALLS = {"core": 0, "graphql": 0, "cache_hits": 0}


class ReadError(Exception):
    pass


class BudgetStop(ReadError):
    pass


def gh(args, tries=4):
    """`gh api -i ARGS`: parse status and rate-limit headers; any non-200 is an error, never data."""
    last = ""
    for i in range(tries):
        for res, (rem, reset) in list(LEFT.items()):
            if rem < KEEP and time.time() < reset:
                raise BudgetStop(f"{res} budget: {rem} left < {KEEP} until {time.strftime('%H:%M:%SZ', time.gmtime(reset))}")
        r = subprocess.run([os.environ.get("GH_BIN", "gh"), "api", "-i", *args], capture_output=True, text=True)
        head, _, body = r.stdout.partition("\r\n\r\n") if "\r\n\r\n" in r.stdout else r.stdout.partition("\n\n")
        lines = head.splitlines()
        status = lines[0].split()[1] if lines and lines[0].startswith("HTTP/") else "?"
        h = {k.strip().lower(): v.strip() for k, _, v in (ln.partition(":") for ln in lines[1:])}
        if "x-ratelimit-remaining" in h:
            res = h.get("x-ratelimit-resource", "?")
            LEFT[res] = (int(h["x-ratelimit-remaining"]), int(h.get("x-ratelimit-reset", "0")))
            CALLS[res] = CALLS.get(res, 0) + 1
        if r.returncode == 0 and status == "200":
            try:
                return json.loads(body)
            except json.JSONDecodeError as e:
                last = f"HTTP 200, bad JSON: {e}"
        else:
            last = f"HTTP {status}: " + ((r.stderr.strip().splitlines() or ["?"])[-1]) + " " + body[-200:]
            if status in ("403", "429"):
                raise BudgetStop(last)
        time.sleep(2 * (i + 1))
    raise ReadError(f"gh api {' '.join(args[:3])[:120]}: {last}")


def gql(query, **vars_):
    args = ["graphql", "-f", "query=" + query]
    for k, v in vars_.items():
        if v is None:
            continue
        args += ["-F" if isinstance(v, int) else "-f", f"{k}={v}"]
    d = gh(args)
    if d.get("errors") or not d.get("data"):
        raise ReadError(json.dumps(d.get("errors"))[:500])
    return d["data"]


Q_COMMITS = """query($n:Int!,$c:String){repository(owner:"%s",name:"%s"){pullRequest(number:$n){
 number headRefName headRefOid baseRefName baseRefOid createdAt mergedAt state
 commits(first:100,after:$c){totalCount pageInfo{hasNextPage endCursor}
  nodes{commit{oid checkSuites(first:1){totalCount}}}}}}}""" % (OWNER, REPO)

Q_FORCE = """query($n:Int!,$c:String){repository(owner:"%s",name:"%s"){pullRequest(number:$n){
 timelineItems(itemTypes:[HEAD_REF_FORCE_PUSHED_EVENT],first:100,after:$c){filteredCount pageInfo{hasNextPage endCursor}
  nodes{... on HeadRefForcePushedEvent{createdAt
   beforeCommit{oid checkSuites(first:1){totalCount}} afterCommit{oid checkSuites(first:1){totalCount}}}}}}}}""" % (
    OWNER,
    REPO,
)


def read_pr(n):
    """GraphQL: PR metadata, every commit, every force push. Returns dict or raises ReadError."""
    meta, commits, cur, total = None, [], None, None
    while True:
        pr = gql(Q_COMMITS, n=n, c=cur)["repository"]["pullRequest"]
        meta = meta or {k: pr[k] for k in ("number", "headRefName", "headRefOid", "baseRefName", "baseRefOid",
                                           "createdAt", "mergedAt", "state")}
        c = pr["commits"]
        total = c["totalCount"]
        commits += [(x["commit"]["oid"], x["commit"]["checkSuites"]["totalCount"]) for x in c["nodes"]]
        if not c["pageInfo"]["hasNextPage"]:
            break
        cur = c["pageInfo"]["endCursor"]
    if len(commits) != total:
        if not (len(commits) == 250 and total > 250):
            raise ReadError(f"#{n}: read {len(commits)} of {total} commits")
        # GraphQL lists at most 250 commits of a PR
        commits = commits_by_git(n, total, "main" if meta["baseRefName"] == "main" else meta["baseRefOid"])
    forces, cur = [], None
    while True:
        t = gql(Q_FORCE, n=n, c=cur)["repository"]["pullRequest"]["timelineItems"]
        forces += t["nodes"]
        if not t["pageInfo"]["hasNextPage"]:
            break
        cur = t["pageInfo"]["endCursor"]
    # totalCount counts every timeline item; filteredCount counts the force pushes the filter keeps
    if len(forces) != t["filteredCount"]:
        raise ReadError(f"#{n}: read {len(forces)} of {t['filteredCount']} force pushes")
    meta.update(commits=commits, forces=forces)
    return meta


GIT = f"{OUT}/git/legion.git"
GIT_LOCK = threading.Lock()


def commits_by_git(n, total, base):
    """Every commit of PR n from refs/pull/n/head --not BASE in a treeless scratch clone, with its suite count."""
    def git(*a):
        r = subprocess.run(["git", "-C", GIT, *a], capture_output=True, text=True)
        if r.returncode:
            raise ReadError(f"git {' '.join(a)[:80]}: {r.stderr.strip()[-200:]}")
        return r.stdout
    with GIT_LOCK:
        if not os.path.isdir(GIT):
            os.makedirs(os.path.dirname(GIT), exist_ok=True)
            r = subprocess.run(["git", "clone", "-q", "--bare", "--filter=tree:0", "--no-tags",
                                f"https://github.com/{OWNER}/{REPO}.git", GIT], capture_output=True, text=True)
            if r.returncode:
                raise ReadError(f"git clone: {r.stderr.strip()[-200:]}")
        git("fetch", "-q", "origin", f"+refs/pull/{n}/head:refs/pull/{n}/head", "+refs/heads/main:refs/heads/main")
        if base != "main":
            git("fetch", "-q", "origin", base)
        oids = git("rev-list", f"refs/pull/{n}/head", "--not", base).split()
    if len(oids) != total:
        raise ReadError(f"#{n}: git lists {len(oids)} commits, GitHub {total}")
    out = []
    for i in range(0, len(oids), 100):
        part = oids[i:i + 100]
        body = " ".join(f'c{j}:object(oid:"{o}"){{... on Commit{{checkSuites(first:1){{totalCount}}}}}}'
                        for j, o in enumerate(part))
        d = gql(f'query{{repository(owner:"{OWNER}",name:"{REPO}"){{{body}}}}}')["repository"]
        for j, o in enumerate(part):
            if d.get(f"c{j}") is None:
                raise ReadError(f"#{n}: GitHub has no commit {o}")
            out.append((o, d[f"c{j}"]["checkSuites"]["totalCount"]))
    return out


def suites_of(sha):
    """REST: every check suite of a commit, with head_branch, before, created_at. Cached on disk."""
    path = f"{CACHE}/{sha}.json"
    if os.path.exists(path):
        CALLS["cache_hits"] += 1
        with open(path) as fh:
            return json.load(fh)
    out, page = [], 1
    while True:
        d = gh([f"repos/{OWNER}/{REPO}/commits/{sha}/check-suites?per_page=100&page={page}"])
        out += [
            {"app": (s.get("app") or {}).get("slug"), "branch": s.get("head_branch"), "before": s.get("before"),
             "created": s.get("created_at")}
            for s in d["check_suites"]
        ]
        if len(out) >= d["total_count"] or not d["check_suites"]:
            break
        page += 1
    if len(out) != d["total_count"]:
        raise ReadError(f"{sha}: read {len(out)} of {d['total_count']} suites")
    with open(path + ".tmp", "w") as fh:
        json.dump(out, fh)
    os.replace(path + ".tmp", path)
    return out


SUITES = {}


def fetch_suites(shas):
    todo = sorted(set(shas) - set(SUITES))
    with ThreadPoolExecutor(WORKERS) as ex:
        for sha, res in zip(todo, ex.map(lambda s: _safe(suites_of, s), todo)):
            SUITES[sha] = res


def _safe(f, x):
    try:
        return f(x)
    except ReadError as e:
        return e


def nearest_rank(xs, p):
    xs = sorted(xs)
    return xs[max(0, math.ceil(p * len(xs)) - 1)]


def analyse(pr):
    """Pushed heads of one PR, from SUITES. Returns a row dict."""
    b = pr["headRefName"]
    cands = {oid for oid, n in pr["commits"] if n > 0}
    unreadable_before = 0
    for f in pr["forces"]:
        for k in ("beforeCommit", "afterCommit"):
            c = f.get(k)
            if c is None:
                unreadable_before += k == "beforeCommit"
            elif c["checkSuites"]["totalCount"] > 0:
                cands.add(c["oid"])
    errors = [SUITES[s] for s in cands if isinstance(SUITES.get(s), Exception)]
    if errors:
        return {"status": "UNKNOWN", "note": str(errors[0])[:200]}

    def heads_in(shas):
        h = {}
        for s in shas:
            ts = [x["created"] for x in SUITES[s] if x["branch"] == b]
            if ts:
                h[s] = min(ts)
        return h

    heads = heads_in(cands)
    return {"status": "OK", "cands": cands, "heads": heads, "unreadable_before": unreadable_before}


def chain(pr, heads):
    """Follow each head-branch suite's `before` to heads the method missed. Returns (added, gaps, error)."""
    b = pr["headRefName"]
    known, added, gaps = dict(heads), {}, set()
    frontier = set(heads)
    while frontier:
        befores = set()
        for s in frontier:
            for x in SUITES[s]:
                if x["branch"] == b and x["before"] and x["before"] != ZERO and x["before"] not in known:
                    befores.add(x["before"])
        befores -= gaps
        if not befores:
            break
        fetch_suites(befores)
        frontier = set()
        for s in befores:
            if isinstance(SUITES[s], Exception):
                return added, gaps, SUITES[s]
            ts = [x["created"] for x in SUITES[s] if x["branch"] == b]
            if ts:
                known[s] = added[s] = min(ts)
                frontier.add(s)
            else:
                gaps.add(s)
    return added, gaps, None


def main():
    t0 = time.time()
    os.makedirs(CACHE, exist_ok=True)
    for i in range(5):  # the 1000-item search sometimes answers 504
        r = subprocess.run([os.environ.get("GH_BIN", "gh"), "pr", "list", "-R", f"{OWNER}/{REPO}", "--state", "merged", "--search",
                            f"merged:{WINDOW}", "--limit", "1000", "--json", "number,headRefName,mergedAt"],
                           capture_output=True, text=True)
        if r.returncode == 0:
            break
        print(f"PR list attempt {i + 1}: {r.stderr.strip().splitlines()[-1:]}", flush=True)
        time.sleep(10 * (i + 1))
    else:
        sys.exit("UNKNOWN: could not read the PR list")
    lst = json.loads(r.stdout)
    start, end = WINDOW.split("..")
    # Search includes both endpoints; use the same half-open cohort as measure.py.
    cohort = [pr for pr in lst if start <= pr["mergedAt"] < end]
    prs = sorted(pr["number"] for pr in cohort if pr["headRefName"].startswith("legion/"))
    print(f"merged legion/* PRs in window: {len(prs)} (of {len(cohort)} merged)", flush=True)
    if len(lst) >= 1000:
        sys.exit("UNKNOWN: the PR list hit --limit 1000; the window may hold more")
    if not prs:
        sys.exit("UNKNOWN: empty Legion PR cohort in the fixed window")
    every = prs + [c for c in CONTROLS if c not in prs]

    with ThreadPoolExecutor(WORKERS) as ex:
        reads = dict(zip(every, ex.map(lambda n: _safe(read_pr, n), every)))
    ok = {n: r for n, r in reads.items() if not isinstance(r, Exception)}
    cand = set()
    for r in ok.values():
        cand |= {oid for oid, k in r["commits"] if k > 0}
        for f in r["forces"]:
            for k in ("beforeCommit", "afterCommit"):
                if f.get(k) and f[k]["checkSuites"]["totalCount"] > 0:
                    cand.add(f[k]["oid"])
    print(f"GraphQL done in {time.time() - t0:.0f}s: {len(ok)} PRs read, {len(cand)} candidate commits", flush=True)
    fetch_suites(cand)
    print(f"REST suites done in {time.time() - t0:.0f}s: {len(SUITES)} commits", flush=True)

    rows = {}
    for n in every:
        r = reads[n]
        if isinstance(r, Exception):
            rows[n] = {"number": n, "status": "UNKNOWN", "note": str(r)[:200]}
            continue
        a = analyse(r)
        row = {"number": n, "branch": r["headRefName"], "created": r["createdAt"], "merged": r["mergedAt"] or "",
               "commits": len(r["commits"]), "force_pushes": len(r["forces"]), "status": a["status"],
               "note": a.get("note", "")}
        if a["status"] == "OK":
            end = r["mergedAt"] or WINDOW.split("..")[1]
            heads = {sha: when for sha, when in a["heads"].items() if when <= end}
            added, gaps, err = chain(r, heads)
            added = {sha: when for sha, when in added.items() if when <= end}
            row.update(
                candidates=len(a["cands"]),
                pushes=len(heads),
                pushes_while_open=sum(r["createdAt"] <= t <= end for t in heads.values()),
                pushes_after_merge=sum(t > end for t in a["heads"].values()) if r["mergedAt"] else 0,
                final_head_found=r["headRefOid"] in heads,
                unreadable_force_before=a["unreadable_before"],
                chain_added="UNKNOWN" if err else len(added),
                chain_gaps="UNKNOWN" if err else len(gaps),
                pushes_with_chain="UNKNOWN" if err else len(heads) + len(added),
                heads=sorted(heads.items(), key=lambda kv: kv[1]),
                chain_heads=sorted(added.items(), key=lambda kv: kv[1]),
            )
            if row["pushes"] == 0:
                row["status"], row["note"] = "UNKNOWN", "no pushed head found (enumerated nothing)"
        rows[n] = row

    cols = ["number", "branch", "status", "created", "merged", "commits", "force_pushes", "candidates", "pushes",
            "pushes_while_open", "pushes_after_merge", "final_head_found", "unreadable_force_before", "chain_added",
            "chain_gaps", "pushes_with_chain", "note"]
    with open(f"{OUT}/per_pr.tsv", "w") as fh:
        fh.write("\t".join(cols) + "\n")
        for n in prs:
            fh.write("\t".join(str(rows[n].get(c, "")) for c in cols) + "\n")
    with open(f"{OUT}/heads.json", "w") as fh:
        json.dump({n: {k: rows[n].get(k) for k in ("heads", "chain_heads")} for n in every}, fh, indent=1)
    with open(f"{OUT}/suites.json", "w") as fh:
        json.dump({s: (str(v) if isinstance(v, Exception) else v) for s, v in SUITES.items()}, fh)

    good = [rows[n] for n in prs if rows[n]["status"] == "OK"]
    unknown = [n for n in prs if rows[n]["status"] != "OK"]
    print(f"\nPRs: {len(prs)}; read OK: {len(good)}; UNKNOWN: {len(unknown)} {unknown}")
    for col in ("pushes", "pushes_while_open", "pushes_with_chain"):
        xs = [r[col] for r in good if isinstance(r[col], int)]
        if not xs:
            print(f"{col}: UNKNOWN (no PR read)")
            continue
        print(f"{col} (n={len(xs)}): median {statistics.median(xs)}  p90 {nearest_rank(xs, .9)}  "
              f"p99 {nearest_rank(xs, .99)}  max {max(xs)}  mean {statistics.mean(xs):.2f}  sum {sum(xs)}")
    for k in ("final_head_found", "pushes_after_merge", "unreadable_force_before", "chain_added", "chain_gaps"):
        vals = [r[k] for r in good]
        print(f"{k}: " + (f"{sum(1 for v in vals if not v)} PRs False" if k == "final_head_found"
                           else f"total {sum(v for v in vals if isinstance(v, int))}, PRs >0: "
                                f"{sum(1 for v in vals if isinstance(v, int) and v > 0)}, UNKNOWN: "
                                f"{sum(1 for v in vals if not isinstance(v, int))}"))
    for c in CONTROLS:
        r = rows[c]
        print(f"\ncontrol #{c}: " + json.dumps({k: r.get(k) for k in cols}))
    print(f"\ncalls: {CALLS}; rate left (ours, from response headers): "
          + json.dumps({k: [v[0], time.strftime('%H:%M:%SZ', time.gmtime(v[1]))] for k, v in LEFT.items()}))
    print(f"run time {time.time() - t0:.0f}s")
    return 1 if unknown else 0


if __name__ == "__main__":
    sys.exit(main())
