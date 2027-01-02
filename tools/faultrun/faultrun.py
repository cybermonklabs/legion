#!/usr/bin/env python3
"""Replay faults against Go tests and record whether each fault is shown by a failed assertion.

usage: python3 -I faultrun.py <checkout> <manifest.jsonl> [--rows a,b] [--jobs N] [--out DIR]
                              [--timeout SECONDS] [--keep-worktrees]

The manifest has one JSON object per line, one fault per line:
  check       the check id
  checks      the check ids that share the fault (a check and its twins); optional
  faults      the fault numbers that the row covers
  kind        mutant | existing_case | historical
  patch       mutant only: a unified diff, path relative to the manifest's directory
  at          historical only: the commit where the fault was live
  dir         the Go module directory inside the checkout, for example packages/daemon
  package     the package inside the module, for example ./internal/daemon
  tags        Go build tags, comma separated (optional)
  run         the -run regular expression
  cases       every named case that must appear; subtests as Go prints them (Parent/child_name)
  fail_cases  the cases that must fail with the fault (not for existing_case)
  fail_line   a regular expression that the first failing line must match (not for existing_case)
  why         existing_case only: the input in the named case that plants the fault
  id          optional row id; default the 1-based line number

Each row gets a git worktree of its own at the checkout's HEAD (resolved once, at start); the
checkout's own files are never changed. The baseline runs once for each distinct
(dir, package, tags, run) and is shared by the rows that have that key. The variant applies the
patch (mutant) or checks out the commit (historical), compiles the test binary with
`go test -c` and runs it through `go tool test2json`.

Verdicts:
  SHOWN         the baseline passes every case (none skipped or absent), and with the fault exactly
                fail_cases fail (with their parents), each by an assertion, and the first failing
                line matches fail_line. existing_case: the baseline passes every case and `why` is given.
  BASELINE_RED  the baseline does not compile, or a case fails or is skipped at the baseline.
  ABSENT        a named case does not run (at the baseline, or in the variant).
  NOT_APPLIED   the patch does not apply, the commit is unknown, or an existing_case has no `why`.
  NO_COMPILE    the variant's test binary does not compile.
  CRASH         the variant panics, times out, or ends by a signal.
  STAYS_GREEN   no test fails with the fault.
  WRONG_CASE    tests fail, but not exactly fail_cases (and their parents).
  WRONG_LINE    the right cases fail, but the first failing line is no assertion line or does not
                match fail_line.

Output in --out (default <manifest dir>/faultrun-out): results.jsonl (one object per row), a
summary line per verdict on stdout, logs/ (test2json event logs and build output) and
baselines/ (the shared baseline results). A row already in results.jsonl is not run again, so an
interrupted run continues where it stopped.

Plain Python 3 standard library; needs git and go on PATH.
"""
import argparse
import concurrent.futures
import datetime
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
import threading

VERDICTS = ["SHOWN", "BASELINE_RED", "ABSENT", "NOT_APPLIED", "NO_COMPILE", "CRASH", "STAYS_GREEN", "WRONG_CASE", "WRONG_LINE"]
# An assertion line as the testing package prints it: "    file_test.go:123: message".
ASSERTION = re.compile(r"^\s+([\w.\-]+\.go:\d+: .*)$")
CRASH_LINE = re.compile(r"^(panic: |fatal error: |\s*panic: |.*test timed out after |SIGSEGV|signal: )")


def now():
    return datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def run(cmd, cwd=None, timeout=None, env=None):
    try:
        p = subprocess.run(cmd, cwd=cwd, capture_output=True, text=True, timeout=timeout, env=env)
        return p.returncode, p.stdout, p.stderr
    except subprocess.TimeoutExpired as e:
        out = e.stdout.decode(errors="replace") if isinstance(e.stdout, bytes) else (e.stdout or "")
        err = e.stderr.decode(errors="replace") if isinstance(e.stderr, bytes) else (e.stderr or "")
        return None, out, err


def git(repo, *args, timeout=600):
    code, out, err = run(["git", "-C", repo] + list(args), timeout=timeout)
    if code != 0:
        raise RuntimeError(f"git {' '.join(args)}: exit {code}: {err.strip()[:400]}")
    return out.strip()


def ancestors(name):
    parts = name.split("/")
    return {"/".join(parts[:i]) for i in range(1, len(parts))}


def first_hunk(patch_text):
    """(file, line) of the first changed line of the patch's first hunk, as a line of the new file."""
    path, line_no = None, None
    for line in patch_text.splitlines():
        if line.startswith("+++ "):
            p = line[4:].strip().split("\t")[0]
            path = p[2:] if p.startswith("b/") else p
            continue
        m = re.match(r"^@@ -\d+(?:,\d+)? \+(\d+)", line)
        if m and path:
            line_no = int(m.group(1))
            continue
        if line_no is not None:
            if line.startswith(("+", "-")):
                return path, line_no
            line_no += 1
    return path, line_no


class Runner:
    def __init__(self, args):
        self.checkout = os.path.abspath(args.checkout)
        self.manifest = os.path.abspath(args.manifest)
        self.out = os.path.abspath(args.out or os.path.join(os.path.dirname(self.manifest), "faultrun-out"))
        self.timeout = args.timeout
        self.keep = args.keep_worktrees
        for d in ("logs", "baselines", "worktrees", "bin"):
            os.makedirs(os.path.join(self.out, d), exist_ok=True)
        self.head = git(self.checkout, "rev-parse", "HEAD")
        self.head_tree = git(self.checkout, "rev-parse", "HEAD^{tree}")
        code, gv, _ = run(["go", "env", "GOVERSION"])
        self.go_version = gv.strip() if code == 0 else None
        if not self.go_version:
            sys.exit("faultrun: `go env GOVERSION` fails; put go on PATH")
        for var in ("GOTMPDIR", "GOCACHE"):  # a missing directory would turn every build red
            code, val, _ = run(["go", "env", var])
            if code == 0 and val.strip() and val.strip() != "off" and not os.path.isdir(val.strip()):
                if var == "GOCACHE":
                    os.makedirs(val.strip(), exist_ok=True)
                else:
                    sys.exit(f"faultrun: {var}={val.strip()} is not a directory")
        self.image = {k: v for k, v in os.environ.items() if re.search(r"IMAGE(_DIGEST|_REF)?$|IMAGE_DIGEST", k)}
        self.lock = threading.Lock()
        self.base_locks = {}
        self.results_path = os.path.join(self.out, "results.jsonl")

    # ---- worktrees -------------------------------------------------------------------
    def worktree(self, name, commit):
        path = os.path.join(self.out, "worktrees", name)
        if os.path.exists(path):
            run(["git", "-C", self.checkout, "worktree", "remove", "--force", path])
            shutil.rmtree(path, ignore_errors=True)
        with self.lock:  # git's worktree registry takes one writer at a time
            git(self.checkout, "worktree", "add", "--detach", path, commit, timeout=1800)
        return path

    def drop(self, path):
        if self.keep or not path:
            return
        with self.lock:
            run(["git", "-C", self.checkout, "worktree", "remove", "--force", path], timeout=600)
        shutil.rmtree(path, ignore_errors=True)

    # ---- one Go test run ---------------------------------------------------------------
    def go_run(self, tree, row, tag):
        """Compile and run the row's package in the tree; return a result dict."""
        mod = os.path.join(tree, row["dir"])
        binp = os.path.join(self.out, "bin", tag + ".test")
        build = ["go", "test", "-c", "-vet=off", "-o", binp]
        if row.get("tags"):
            build += ["-tags", row["tags"]]
        build.append(row["package"])
        res = {"build_command": f"cd {row['dir']} && " + " ".join(build), "build_log": os.path.join(self.out, "logs", tag + ".build.log")}
        code, out, err = run(build, cwd=mod, timeout=self.timeout)
        open(res["build_log"], "w").write(out + err)
        if code != 0 or not os.path.exists(binp):
            res.update(compiled=False, build_error=(err or out).strip().splitlines()[:5])
            return res
        res["compiled"] = True
        pkgdir = os.path.normpath(os.path.join(mod, row["package"]))
        cmd = ["go", "tool", "test2json", "-t", "-p", row["package"], binp, "-test.v=test2json",
               "-test.run", row["run"], "-test.count=1", f"-test.timeout={int(self.timeout)}s"]
        res["command"] = f"cd {os.path.relpath(pkgdir, tree)} && " + " ".join(cmd)
        res["log"] = os.path.join(self.out, "logs", tag + ".json")
        code, out, err = run(cmd, cwd=pkgdir, timeout=self.timeout + 120)
        open(res["log"], "w").write(out)
        if err:
            open(res["log"] + ".stderr", "w").write(err)
        try:
            os.remove(binp)
        except OSError:
            pass
        res["exit"] = code
        res.update(self.parse(out, err, code))
        return res

    @staticmethod
    def parse(out, err, code):
        status, output, crash = {}, {}, []
        for line in out.splitlines():
            try:
                ev = json.loads(line)
            except ValueError:
                continue
            t, a = ev.get("Test"), ev.get("Action")
            if a == "output":
                text = ev.get("Output", "")
                output.setdefault(t or "", []).append(text)
                for l in text.splitlines():
                    if CRASH_LINE.match(l):
                        crash.append(l.strip()[:300])
            elif t and a in ("run", "pass", "fail", "skip"):
                if a == "run":
                    status.setdefault(t, "run")
                else:
                    status[t] = a
        for l in (err or "").splitlines():
            if CRASH_LINE.match(l):
                crash.append(l.strip()[:300])
        if code is None:
            crash.append("the run passed its time limit and was stopped")
        elif code < 0:
            crash.append(f"the test binary ended by signal {-code}")
        return {"status": status, "output": {k: "".join(v) for k, v in output.items()}, "crash": crash}

    # ---- the shared baseline -------------------------------------------------------------
    def baseline(self, row):
        key = json.dumps([row["dir"], row["package"], row.get("tags", ""), row["run"]])
        h = hashlib.sha256((self.head + key).encode()).hexdigest()[:16]
        path = os.path.join(self.out, "baselines", h + ".json")
        with self.lock:
            lk = self.base_locks.setdefault(h, threading.Lock())
        with lk:
            if os.path.exists(path):
                return json.load(open(path))
            tree = self.worktree("base-" + h, self.head)
            try:
                res = self.go_run(tree, row, "base-" + h)
            finally:
                self.drop(tree)
            res.update(key=key, commit=self.head, tree=self.head_tree, start=res.get("start"))
            json.dump(res, open(path, "w"))
            return res

    # ---- one row ---------------------------------------------------------------------------
    def row(self, rid, row):
        rec = {"id": rid, "check": row.get("check"), "checks": row.get("checks") or [row.get("check")], "faults": row.get("faults"),
               "kind": row.get("kind"), "why": row.get("why"), "head_commit": self.head, "head_tree": self.head_tree,
               "go_version": self.go_version, "image": self.image or None, "start": now()}
        cases = list(row.get("cases") or [])
        fail_cases = list(row.get("fail_cases") or [])
        expected_fail = set(fail_cases) | {a for c in fail_cases for a in ancestors(c)}
        rec["expected"] = {"cases": cases, "fail_cases": fail_cases, "fail_line": row.get("fail_line")}

        def finish(verdict, reason):
            rec.update(verdict=verdict, reason=reason, end=now())
            return rec

        base = self.baseline(row)
        rec["baseline"] = self.summary(base, cases)
        if not base.get("compiled"):
            return finish("BASELINE_RED", "the baseline does not compile: " + " | ".join(base.get("build_error", []))[:300])
        if base["crash"]:
            return finish("BASELINE_RED", "the baseline crashes: " + base["crash"][0])
        bs = base["status"]
        absent = [c for c in cases if c not in bs]
        if absent:
            return finish("ABSENT", "not run at the baseline: " + ", ".join(absent))
        bad = [f"{c} {bs[c]}" for c in cases if bs[c] != "pass"]
        failed_any = [t for t, s in bs.items() if s == "fail"]
        if bad or failed_any:
            return finish("BASELINE_RED", "at the baseline: " + ", ".join(bad or [t + " fail" for t in failed_any]))

        kind = row.get("kind")
        if kind == "existing_case":
            if not (row.get("why") or "").strip():
                return finish("NOT_APPLIED", "an existing_case row must say in `why` which input plants the fault")
            return finish("SHOWN", "the named cases pass at HEAD; the fault is planted by: " + row["why"])

        tag = f"row-{rid}"
        tree = None
        try:
            if kind == "mutant":
                patch = os.path.join(os.path.dirname(self.manifest), row.get("patch") or "")
                if not row.get("patch") or not os.path.isfile(patch):
                    return finish("NOT_APPLIED", f"no patch file {row.get('patch')!r}")
                text = open(patch).read()
                rec["patch"] = row["patch"]
                rec["product_file"], rec["product_line"] = first_hunk(text)
                tree = self.worktree(tag, self.head)
                code, out, err = run(["git", "-C", tree, "apply", "--whitespace=nowarn", patch])
                if code != 0:
                    return finish("NOT_APPLIED", "git apply: " + (err or out).strip()[:300])
                git(tree, "add", "-A")
                rec["variant_tree"] = git(tree, "write-tree")
                if rec["variant_tree"] == self.head_tree:
                    return finish("NOT_APPLIED", "the patch changes no file")
            elif kind == "historical":
                at = row.get("at") or ""
                code, _, _ = run(["git", "-C", self.checkout, "cat-file", "-e", at + "^{commit}"])
                if not at or code != 0:
                    return finish("NOT_APPLIED", f"commit {at!r} is not in the checkout")
                tree = self.worktree(tag, at)
                rec["variant_commit"] = git(tree, "rev-parse", "HEAD")
                rec["variant_tree"] = git(tree, "rev-parse", "HEAD^{tree}")
            else:
                return finish("NOT_APPLIED", f"unknown kind {kind!r}")

            var = self.go_run(tree, row, tag)
        finally:
            self.drop(tree)
        rec["variant"] = self.summary(var, cases)
        rec["command"] = var.get("command") or var.get("build_command")
        rec["logs"] = [p for p in (base.get("log"), var.get("build_log"), var.get("log")) if p]
        if not var.get("compiled"):
            return finish("NO_COMPILE", " | ".join(var.get("build_error", []))[:400])
        if var["crash"]:
            return finish("CRASH", var["crash"][0])
        vs = var["status"]
        absent = [c for c in cases if c not in vs]
        if absent:
            return finish("ABSENT", "not run with the fault: " + ", ".join(absent))
        failed = {t for t, s in vs.items() if s == "fail"}
        if not failed:
            return finish("STAYS_GREEN", "no test fails with the fault")
        if failed != expected_fail:
            return finish("WRONG_CASE", f"failed: {sorted(failed)}; expected: {sorted(expected_fail)}")
        first = None
        for c in fail_cases:  # the first assertion line of the named failing cases, in their order
            for l in var["output"].get(c, "").splitlines():
                m = ASSERTION.match(l)
                if m:
                    first = m.group(1).strip()
                    break
            if first:
                break
        rec["first_failing_line"] = first
        if not first:
            return finish("WRONG_LINE", "the failing cases print no assertion line (file.go:N: ...)")
        if row.get("fail_line") and not re.search(row["fail_line"], first):
            return finish("WRONG_LINE", f"the first failing line does not match {row['fail_line']!r}")
        return finish("SHOWN", "exactly the named cases fail, by an assertion that matches fail_line")

    @staticmethod
    def summary(res, cases):
        st = res.get("status", {})
        names = lambda s: sorted(t for t, v in st.items() if v == s)
        return {"command": res.get("command") or res.get("build_command"), "log": res.get("log"), "compiled": res.get("compiled"),
                "exit": res.get("exit"), "counts": {"expected": len(cases), "passed": len(names("pass")), "failed": len(names("fail")),
                                                     "skipped": len(names("skip")), "absent": len([c for c in cases if c not in st])},
                "passed": names("pass"), "failed": names("fail"), "skipped": names("skip"), "absent": [c for c in cases if c not in st],
                "crash": res.get("crash", [])[:3]}


def main():
    ap = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    ap.add_argument("checkout")
    ap.add_argument("manifest")
    ap.add_argument("--rows", help="comma-separated row ids (default: all)")
    ap.add_argument("--jobs", type=int, default=2)
    ap.add_argument("--out")
    ap.add_argument("--timeout", type=float, default=1800, help="seconds for one build or one test run")
    ap.add_argument("--keep-worktrees", action="store_true")
    args = ap.parse_args()
    r = Runner(args)
    rows = []
    for n, line in enumerate(open(r.manifest), 1):
        if line.strip():
            obj = json.loads(line)
            rows.append((str(obj.get("id", n)), obj))
    if args.rows:
        want = set(args.rows.split(","))
        rows = [x for x in rows if x[0] in want]
    done = {}
    if os.path.exists(r.results_path):
        for line in open(r.results_path):
            if line.strip():
                rec = json.loads(line)
                done[rec["id"]] = rec
    todo = [x for x in rows if x[0] not in done]
    print(f"faultrun: head {r.head}, {len(rows)} rows, {len(rows) - len(todo)} already done, {len(todo)} to run, out {r.out}", flush=True)

    def one(x):
        rid, row = x
        try:
            rec = r.row(rid, row)
        except Exception as e:  # a tool failure is recorded, never a verdict about the fault
            rec = {"id": rid, "check": row.get("check"), "faults": row.get("faults"), "kind": row.get("kind"),
                   "verdict": "ERROR", "reason": f"{type(e).__name__}: {e}"[:500], "end": now()}
        if rec["verdict"] != "ERROR":
            with r.lock:
                with open(r.results_path, "a") as f:
                    f.write(json.dumps(rec) + "\n")
        print(f"{rid}\t{rec.get('check')}\t{rec['verdict']}\t{rec.get('reason', '')[:160]}", flush=True)
        return rec

    with concurrent.futures.ThreadPoolExecutor(max_workers=max(1, args.jobs)) as pool:
        new = list(pool.map(one, todo))
    allrecs = [done[i] for i, _ in rows if i in done] + new
    counts = {}
    for rec in allrecs:
        counts.setdefault(rec["verdict"], []).append(rec["id"])
    for v in VERDICTS + ["ERROR"]:
        if v in counts:
            print(f"summary {v}: {len(counts[v])} ({', '.join(counts[v][:20])}{' ...' if len(counts[v]) > 20 else ''})")
    return 1 if "ERROR" in counts else 0


if __name__ == "__main__":
    sys.exit(main())
