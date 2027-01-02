#!/usr/bin/env python3
"""Print each bazel Go row of tests/census/infra-3570/*.tsv whose target does not run its test.

usage (from the root of a checkout of the map):
    python3 -I tests/census/infra-3570-work/check_targets.py [--fix] [--bazel PATH]

It asks Bazel, at this checkout, for every test target of the packages the rows name, with its own
-test.run and -test.skip, the source files and build tags of its Go test binary, and the
wrapper's --tagged filter (wrapper.sh runs only the tests of files with that tag). A row passes when
its target runs its test with those args. A sharded test counts as one: wrapper.sh does not shard
when the caller selects tests by name, so any shard of it runs the test. A live test that no
target of the default configuration runs takes a target scripts/proof-selection.tsv names for it.
A row with subtests passes when proof-selection.tsv, or case-targets.tsv beside this script (TEST/SUBTEST,
then a target whose script arguments run that case), names its target for TEST/SUBTEST of each one.

Output: one tab-separated line per row that fails:
    check  test  subtests  target  suggested_target  kind
kind is WRONG_TARGET (another target runs the test: suggested_target), ONE_OF_SEVERAL (several
targets run it: the first one whose -test.run names it), or NO_TARGET (no target runs it at this
checkout). A summary goes to stderr. Exit 0 when no row fails, 1 when a row fails, 2 when it could
not read the targets. --fix writes suggested_target into the target column and changes nothing
else.
"""
import argparse, ast, collections, hashlib, os, re, shutil, subprocess, sys, tempfile

CASE_TARGETS = os.path.join(os.path.dirname(os.path.abspath(__file__)), "case-targets.tsv")

MAP = "tests/census/infra-3570"


def lit(v):
    return ast.literal_eval(v.rstrip().rstrip(","))


def flat(x):
    for a in x:
        if isinstance(a, (list, tuple)):
            yield from flat(a)
        else:
            yield a


def bazel_query(bazel, text):
    with tempfile.NamedTemporaryFile("w", suffix=".query") as q:
        q.write(text)
        q.flush()
        p = subprocess.run([bazel, "query", "--keep_going", "--output=build", f"--query_file={q.name}"],
                           capture_output=True, text=True)
    if p.returncode not in (0, 3) or not p.stdout.strip():
        sys.exit(f"check_targets: UNKNOWN: bazel query exited {p.returncode}: {p.stderr.strip()[-600:]}")
    return p.stdout


def rules_of(text, root):
    """Each rule of `bazel query --output=build`: label, package, name, kind and attribute texts."""
    out = []
    for m in re.finditer(r"^# (\S+?)/BUILD(?:\.bazel)?:\d+:\d+\n(\w+)\(\n(.*?)\n\)\n", text, re.S | re.M):
        path, kind, body = m.groups()
        pkg = os.path.relpath(os.path.realpath(path), root)
        pkg = "" if pkg == "." else pkg
        attrs = {am.group(1): am.group(2) for am in re.finditer(r"^  (\w+) = (.*)$", body, re.M)}
        name = lit(attrs["name"])
        out.append({"label": f"//{pkg}:{name}", "pkg": pkg, "name": name, "kind": kind, "attrs": attrs})
    return out


def split_top(p, sep):
    parts, depth, cur, i = [], 0, "", 0
    while i < len(p):
        c = p[i]
        if c == "\\" and i + 1 < len(p):
            cur += p[i:i + 2]
            i += 2
            continue
        if c in "([":
            depth += 1
        elif c in ")]":
            depth -= 1
        if c == sep and depth == 0:
            parts.append(cur)
            cur = ""
        else:
            cur += c
        i += 1
    parts.append(cur)
    return parts


def flags(args):
    run = skip = None
    i = 0
    while i < len(args):
        a = args[i]
        for f in ("run", "skip"):
            if a == f"-test.{f}" and i + 1 < len(args):
                v = args[i + 1]
                i += 1
            elif a.startswith(f"-test.{f}="):
                v = a.split("=", 1)[1]
            else:
                continue
            v = v.replace("$$", "$")
            if f == "run":
                run = v
            else:
                skip = v
        i += 1
    return run, skip


def runs(name, run, skip):
    """Whether Go's -test.run and -test.skip let the top-level test `name` run."""
    if run is not None and not any(re.search(split_top(a, "/")[0], name) for a in split_top(run, "|")):
        return False
    if skip:
        for a in split_top(skip, "|"):
            parts = split_top(a, "/")
            if len(parts) == 1 and re.search(parts[0], name):
                return False
    return True


def main():
    ap = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    ap.add_argument("--fix", action="store_true")
    ap.add_argument("--bazel", default=os.environ.get("BAZEL"))
    a = ap.parse_args()
    root = os.path.realpath(subprocess.run(["git", "rev-parse", "--show-toplevel"], capture_output=True, text=True).stdout.strip() or ".")
    os.chdir(root)
    bazel = a.bazel or shutil.which("bazel") or shutil.which("bazelisk")
    if not bazel or not os.access(bazel, os.X_OK):
        sys.exit("check_targets: UNKNOWN: no runnable bazel; give --bazel PATH or BAZEL")
    files = sorted(f for f in os.listdir(MAP) if f.endswith(".tsv"))
    rows = []
    for fn in files:
        for i, line in enumerate(open(os.path.join(MAP, fn)).read().split("\n")):
            c = line.split("\t")
            if i and len(c) == 8 and c[1] == "bazel" and re.match(r"^(Test|Fuzz|Example)\w+$", c[3]) and c[2].startswith("//"):
                rows.append((fn, i, c))
    if not rows:
        sys.exit(f"check_targets: UNKNOWN: read no bazel Go row in {MAP}")

    # Top-level tests of this checkout.
    func = collections.defaultdict(list)
    out = subprocess.run(["git", "grep", "-n", "-E", r"^func (Test|Fuzz|Example)\w+\(", "--", "*_test.go"], capture_output=True, text=True).stdout
    for line in out.splitlines():
        p, _, rest = line.split(":", 2)
        m = re.match(r"func (\w+)\(", rest)
        if m:
            func[m.group(1)].append(p)
    build_expr = {}

    def constraint(path):
        if path not in build_expr:
            m = re.search(r"^//go:build (.+)$", open(path).read(4000), re.M)
            build_expr[path] = m.group(1).strip() if m else ""
        return build_expr[path]

    def compiles(path, tags):
        e = constraint(path)
        if not e:
            return True
        have = set(tags) | {"linux", "amd64", "unix", "gc", "cgo"}
        py = re.sub(r"[A-Za-z_][\w.]*", lambda m: "True" if (m.group(0) in have or m.group(0).startswith("go1.")) else "False", e)
        return bool(eval(py.replace("&&", " and ").replace("||", " or ").replace("!", " not "), {"__builtins__": {}}))

    # The public test targets of the rows' packages, and their Go test binaries.
    pkgs = sorted({c[2][2:].split(":")[0] for _, _, c in rows} | {os.path.dirname(func[c[3]][0]) for _, _, c in rows if func.get(c[3])})
    public = rules_of(bazel_query(bazel, 'kind("test rule", set(' + " ".join(f"//{p}:all" for p in pkgs) + "))\n"), root)
    for r in public:
        r["args"] = list(flat(lit(r["attrs"]["args"]))) if "args" in r["attrs"] else []
        first = next((i for i, x in enumerate(r["args"]) if x.startswith("-test.")), len(r["args"]))
        cand = [x for x in r["args"][:first] if x.startswith("$(rootpath")]
        r["inner"] = None
        if cand:
            lab = re.match(r"\$\(rootpaths? (\S+)\)", cand[-1]).group(1)
            r["inner"] = lab if lab.startswith(("//", "@")) else f"//{r['pkg']}:{lab.lstrip(':')}"
    inners = sorted({r["inner"] for r in public if r["inner"]})
    binaries = {}
    for b in rules_of(bazel_query(bazel, "set(" + " ".join(inners) + ")\n"), root):
        srcs = set()
        for s in lit(b["attrs"]["srcs"]) if "srcs" in b["attrs"] else []:
            s = s.split("//", 1)[1] if s.startswith("//") else s
            p, _, f = s.partition(":")
            srcs.add(f"{p}/{f}" if f else p)
        g = b["attrs"].get("gotags", "")
        d = re.search(r'"//conditions:default": \[([^\]]*)\]', g)
        tags = set(re.findall(r'"([^"]+)"', d.group(1))) if d else (set(lit(g)) if g.startswith("[") else set())
        if any(x.endswith("_test.go") for x in srcs):  # a Go test binary, not a service or script runner
            binaries[b["label"]] = {"srcs": srcs, "tags": tags}
    pub = []
    for r in public:
        if r["inner"] in binaries:
            run, skip = flags(r["args"])
            tagged = r["args"][r["args"].index("--tagged") + 2] if "--tagged" in r["args"] else None
            pub.append({**r, "run": run, "skip": skip, "tagged": tagged, "family": re.sub(r"_shard_\d+$", "", r["name"]), "bin": binaries[r["inner"]]})
    if not pub:
        sys.exit("check_targets: UNKNOWN: Bazel gave no Go test target with a test binary")
    go_labels = {t["label"] for t in pub}
    # A script target (no Go test binary) runs the script its args name; targets of one script run the
    # same live test with different cases.
    script_of = {}
    for r in public:
        if r["inner"] not in binaries:
            script = next((x for x in r["args"] if re.match(r"^[\w./-]+\.(sh|py|ts)$", x)), None)
            if script:
                script_of[r["label"]] = script
    by_script = collections.defaultdict(set)
    for label, script in script_of.items():
        by_script[script].add(label)
    proof, proof_named = {}, collections.defaultdict(set)
    if os.path.exists("scripts/proof-selection.tsv"):
        for line in open("scripts/proof-selection.tsv"):
            c = line.rstrip("\n").split("\t")
            if len(c) >= 3 and c[1] == "bazel" and c[2].startswith("//"):
                proof.setdefault(c[0], set()).add(c[2])
                proof_named[c[0]].add(c[2])
    case_targets = collections.defaultdict(set)
    if os.path.exists(CASE_TARGETS):
        for line in open(CASE_TARGETS):
            c = line.rstrip("\n").split("\t")
            if len(c) >= 2 and c[1].startswith("//"):
                case_targets[c[0]].add(c[1])
    for test, named in proof.items():  # each other target of a named target's script runs the test too
        proof[test] = named | {l for n in named if n in script_of for l in by_script[script_of[n]]}

    def targets_of(test, pkg_hint):
        paths = func.get(test, [])
        paths = [p for p in paths if os.path.dirname(p) == pkg_hint] or paths
        got = []
        for t in pub:
            for p in paths:
                extra = {t["tagged"]} if t["tagged"] else set()
                if (p in t["bin"]["srcs"] and compiles(p, t["bin"]["tags"] | extra) and runs(test, t["run"], t["skip"])
                        and (t["tagged"] is None or re.search(r"(?<![\w!])" + re.escape(t["tagged"]) + r"(?!\w)", constraint(p)))):
                    got.append(t)
                    break
        return got

    bad, summary, fixes = [], collections.Counter(), collections.defaultdict(dict)
    for fn, i, c in rows:
        cid, test, target = fn[:-4], c[3], c[2]
        if test not in func:
            summary["not a Go test of this checkout (skipped)" if target not in go_labels else "test not declared"] += 1
            if target in go_labels:
                bad.append((cid, test, c[4], target, "", "NOT_DECLARED"))
            continue
        got = targets_of(test, target[2:].split(":")[0])
        labels = {t["label"] for t in got}
        subs = [s for s in c[4].split(",") if s and s != "-"]
        if subs and all(target in set(proof.get(test + "/" + s, ())) | case_targets.get(test + "/" + s, set()) for s in subs):
            summary["the target runs the test"] += 1
            continue
        if target in labels or (not got and target in proof.get(test, ())):
            summary["the target runs the test"] += 1
            continue
        fams = collections.OrderedDict()
        for t in got:
            fams.setdefault(t["family"], []).append(t["label"])
        if not fams and proof.get(test):
            named = sorted(l for l in proof[test] if l in proof_named.get(test, ()))
            fams = {t: [t] for t in (named or sorted(proof[test]))}
        if not fams:
            summary["no target runs the test"] += 1
            bad.append((cid, test, c[4], target, "", "NO_TARGET"))
            continue
        kind = "WRONG_TARGET"
        if len(fams) > 1:
            old_fam = re.sub(r"_shard_\d+$", "", target.split(":")[1])
            named = [f for f in fams if any(t["run"] and t["family"] == f and re.search(r"(^|[(|^])" + re.escape(test) + r"([)|$]|$)", t["run"]) for t in got)]
            pick = old_fam if old_fam in fams else (named[0] if len(named) == 1 else None)
            if pick is None:
                pick = sorted(named)[0] if named else sorted(fams)[0]
                kind = "ONE_OF_SEVERAL"
            fams = {pick: fams[pick]}
        members = sorted(next(iter(fams.values())), key=lambda l: int(re.search(r"_shard_(\d+)$", l).group(1)) if re.search(r"_shard_(\d+)$", l) else 0)
        new = members[int(hashlib.sha256(cid.encode()).hexdigest(), 16) % len(members)] if len(members) > 1 else members[0]
        summary[kind] += 1
        bad.append((cid, test, c[4], target, new, kind))
        fixes[fn][i] = new
    for b in bad:
        print("\t".join(b))
    print(f"check_targets: {len(rows)} bazel Go rows in {len(files)} files, {len(pub)} Go test targets read: " +
          ", ".join(f"{k} {v}" for k, v in summary.most_common()), file=sys.stderr)
    if a.fix:
        for fn, at in fixes.items():
            lines = open(os.path.join(MAP, fn)).read().split("\n")
            for i, new in at.items():
                c = lines[i].split("\t")
                c[2] = new
                lines[i] = "\t".join(c)
            open(os.path.join(MAP, fn), "w").write("\n".join(lines))
        print(f"check_targets: wrote {sum(len(v) for v in fixes.values())} targets", file=sys.stderr)
    return 1 if bad else 0


if __name__ == "__main__":
    sys.exit(main())
