#!/usr/bin/env python3
"""Run each whole-program build step's own command outside Bazel, with a go that writes its action graph.

Usage: measure.py EXECROOT REPOSITORY OUT WORK [STEP...]
Each step runs alone, with the environment its rule gives it, from an empty GOCACHE. go's
-debug-actiongraph gives each package's compile and each link: the time and the CPU it took.
"""
import ast
import collections
import glob
import json
import os
import re
import shutil
import subprocess
import sys
import time

execroot, repo, out, work = sys.argv[1:5]
wanted = sys.argv[5:]
paths = dict(line.rstrip("\n").split("\t") for line in open(out + "/paths.tsv"))
at = lambda target: os.path.join(execroot, paths[target])
D, S = "//packages/envoy/cmd/dispatch", "//packages/envoy/scripts"
PROXY = at("@go_module_proxy//:proxy")
os.makedirs(work, exist_ok=True)

real_go = os.path.realpath(os.path.join(execroot, open(out + "/go.path").read().split()[0]))
sdk = os.path.join(work, "sdk")
if not os.path.isdir(sdk):
    subprocess.run(["cp", "-RL", os.path.dirname(os.path.dirname(real_go)), sdk], check=True)
    subprocess.run(["chmod", "-R", "u+w", sdk], check=True)
    os.rename(sdk + "/bin/go", sdk + "/bin/go.real")
    with open(sdk + "/bin/go", "w") as f:
        f.write("""#!/bin/bash
sdk=%s
ag=$(<"$sdk/ag_dir")
export GOFLAGS="${GOFLAGS:+$GOFLAGS }-debug-actiongraph=$ag/$$.json"
printf '%%s\\n' "$*" > "$ag/$$.args"
TIMEFORMAT='%%R %%U %%S'
{ time "$sdk/bin/go.real" "$@" 2>&3; } 3>&2 2> "$ag/$$.time"
""" % sdk)
    os.chmod(sdk + "/bin/go", 0o755)
GO = sdk + "/bin/go"
std = set(subprocess.run([sdk + "/bin/go.real", "list", "std"], env={"GOROOT": sdk, "HOME": work, "GOCACHE": work + "/listcache", "PATH": "/usr/bin:/bin", "GOTOOLCHAIN": "local", "GOWORK": "off"}, cwd=work,
                         check=True, capture_output=True, text=True).stdout.split())


def bzl_string(path, name):
    text = open(os.path.join(repo, path)).read()
    body = re.search(r"^%s = (\"\"\".*?\"\"\")" % name, text, re.S | re.M).group(1)
    return ast.literal_eval(body)


def no_trap(script):
    return "".join(line for line in script.splitlines(True) if not line.startswith("trap "))


def shell(name, script, args, cwd):
    path = os.path.join(work, name + ".sh")
    with open(path, "w") as f:
        f.write(no_trap(script))
    return dict(argv=["bash", path] + args, cwd=cwd, env={"PATH": "/usr/bin:/bin"})


def relative(path):
    return os.path.relpath(path, execroot)


def kind(package):
    if package in std or package.startswith("vendor/") or package.split("/")[0] in ("cmd", "runtime", "internal"):
        return "std"
    if package.startswith("github.com/sjawhar/"):
        return "own"
    return "third"


sets = ["0001_init.up.sql", "0001_init.up.sql,20261105070440_pull_request_heads_attribution_rule.up.sql,20261202072449_search_text_versions_spec.up.sql,20261203165018_question_map_revisions.up.sql,20261205112557_reference_excerpt_owed.up.sql"]
MIGRATIONS = "packages/envoy/internal/dispatch/store/migrations"
steps = collections.OrderedDict()


def planted(o):
    return shell("planted", bzl_string("packages/envoy/cmd/dispatch/planted_migration_builds.bzl", "_COMMAND"),
                 [GO, relative(at(D + ":dispatch_go_sources")), relative(PROXY), relative(o), MIGRATIONS,
                  "20991231235959_twobuild_blocked.up.sql", "alter table projects add column twobuild_pending int;",
                  "20991231235959_twobuild_unreadable.up.sql", "alter table projects rename column name to lane_project_name;"], execroot)


def next_release(o):
    edits = o + "_edits"
    subprocess.run([at(D + "/nextrelease"), "--store", os.path.join(repo, "packages/envoy/internal/dispatch/store"), "--out", edits] + sets, check=True)
    return shell("next", bzl_string("packages/envoy/scripts/defs.bzl", "_NEXT_RELEASE_COMMAND"),
                 [GO, relative(at(D + ":dispatch_go_sources")), relative(edits), relative(PROXY), relative(o), "1" * 40, MIGRATIONS] + sets, execroot)


def checkout(o):
    tree = at(D + ":dispatch_go_sources")
    listing = os.path.join(work, "checkout.files")
    with open(listing, "w") as f:
        for path in sorted(open(out + "/checkout.files").read().split("\n")):
            if path:
                f.write(path + "\n")
    step = shell("checkout", open(os.path.join(repo, "packages/envoy/cmd/dispatch/checkout-builds.sh")).read(),
                 [GO, PROXY, at("//bazel/tools:jq"), listing, "packages/envoy/cmd/dispatch", "packages/envoy/internal/dispatch/pmdoc/schema/blocks.json", os.path.relpath(o, tree)], tree)
    step["env"].update(GOARCH="amd64", GOOS="linux")
    return step


def hooked(package, listing):
    def make(o):
        step = shell("hooked", open(os.path.join(repo, "packages/envoy/scripts/hooked-binaries.sh")).read(),
                     [GO, PROXY, at("//bazel/tools:jq"), out + "/" + listing, "packages/envoy", os.path.relpath(o, repo), package], repo)
        step["env"].update(GOARCH="amd64", GOOS="linux")
        return step
    return make


def forced(tree, module, server, packages):
    def make(o):
        return shell("forced", bzl_string("packages/envoy/scripts/forced-order.bzl", "_BUILD"),
                     [GO, at("//bazel/tools:jq"), "bazel/tools/zig-cc.sh", relative(at("//bazel/tools:zig")), relative(at(S + ":" + tree)), relative(o), relative(PROXY), module, server,
                      at("@patch//:patch")] + packages, execroot)
    return make


def counted(o):
    listing = os.path.join(work, "counted.map")
    with open(listing, "w") as f:
        for path in open(out + "/counted.files").read().split("\n"):
            if path:
                f.write("%s\t%s\n" % (path, path))
    return dict(argv=[at("//bazel/go/internal/actionrunner"), "coverage", GO, sdk, o, "packages/envoy/internal/dispatch/api", PROXY, "atomic",
                      "github.com/sjawhar/envoy/internal/dispatch/api,slices,sort,maps", "", listing],
                cwd=repo, env={"GOARCH": "amd64", "GOOS": "linux", "CGO_ENABLED": "0", "TMPDIR": work + "/tmp"})


steps["planted"] = planted
steps["next"] = next_release
steps["checkout"] = checkout
steps["hooked_listener"] = hooked("./cmd/listener/", "hooked-listener.files")
steps["forced_linked"] = forced("forced_order_linked_tree", "packages/envoy", "", ["./internal/bus", "./consumernames", "./cmd/listener", "./cmd/dispatch", "./internal/dispatch/legion"])
steps["forced_intake"] = forced("forced_order_intake_tree", "packages/daemon", "", ["./internal/intake"])
steps["counted"] = counted
steps["hooked_lastseqfault"] = hooked("./internal/lastseqfault/", "hooked.files")
steps["forced_v2_10_29"] = forced("forced_order_v2_10_29_tree", "packages/envoy", "2.10.29", ["./consumernames"])

tree = at(D + ":dispatch_go_sources")
with open(out + "/checkout.files", "w") as f:
    for base, _, names in os.walk(tree):
        for name in names:
            f.write(os.path.relpath(os.path.join(base, name), tree) + "\n")


def seconds(stamp):
    head, _, tail = stamp.partition(".")
    fraction = re.match(r"\d+", tail)
    from datetime import datetime
    return datetime.fromisoformat(head.rstrip("Z")).timestamp() + (float("0." + fraction.group(0)) if fraction else 0)


def report(name, step, took, usage, ag, code):
    rows, gos = [], []
    for args in sorted(glob.glob(ag + "/*.args"), key=os.path.getmtime):
        stem = args[:-5]
        real, user, system = (open(stem + ".time").read().split() + ["0"] * 3)[:3] if os.path.exists(stem + ".time") else ("0", "0", "0")
        graph = []
        if os.path.exists(stem + ".json"):
            try:
                graph = json.load(open(stem + ".json")) or []
            except ValueError:
                graph = []
        first = last = None
        for action in graph:
            cpu = ((action.get("CmdUser") or 0) + (action.get("CmdSys") or 0)) / 1e9
            wall = (action.get("CmdReal") or 0) / 1e9
            if not action.get("Cmd") and not cpu:
                continue
            begin, end = seconds(action["TimeStart"]), seconds(action["TimeDone"])
            first, last = min(first or begin, begin), max(last or end, end)
            rows.append(dict(step=name, go=len(gos), mode=action.get("Mode"), package=action.get("Package") or "", kind=kind(action.get("Package") or ""), wall=wall, cpu=cpu, begin=begin, end=end))
        gos.append(dict(args=open(args).read().strip()[:200], real=float(real), user=float(user), sys=float(system), built=sum(1 for r in rows if r["go"] == len(gos)), span=(last - first) if first else 0))
    with open("%s/%s.rows.jsonl" % (out, name), "w") as f:
        for row in rows:
            f.write(json.dumps(row) + "\n")
    print("STEP %s exit %d: %.0f s, %.0f CPU s (user %.0f, sys %.0f)" % (name, code, took, usage[0] + usage[1], usage[0], usage[1]))
    for i, go in enumerate(gos):
        if go["real"] < 1 and not go["built"]:
            continue
        print("  go %d: %.0f s, %.0f CPU s, %d actions in %.0f s: %s" % (i, go["real"], go["user"] + go["sys"], go["built"], go["span"], go["args"][:110]))
        table = collections.defaultdict(lambda: [0, 0.0, 0.0])
        for row in rows:
            if row["go"] == i:
                cell = table[(row["mode"], row["kind"])]
                cell[0] += 1
                cell[1] += row["wall"]
                cell[2] += row["cpu"]
        for (mode, which), (n, wall, cpu) in sorted(table.items(), key=lambda item: -item[1][2]):
            print("    %-10s %-6s %5d  %7.1f s summed  %7.1f CPU s" % (mode, which, n, wall, cpu))
    for row in sorted(rows, key=lambda r: -r["wall"])[:12]:
        print("      %6.1f s %6.1f CPU s go %d %s %s" % (row["wall"], row["cpu"], row["go"], row["mode"], row["package"]))
    sys.stdout.flush()


for name, make in steps.items():
    if wanted and name not in wanted:
        continue
    o = os.path.join(work, "o", name)
    ag = os.path.join(work, "ag", name)
    os.makedirs(os.path.dirname(o), exist_ok=True)
    os.makedirs(ag, exist_ok=True)
    os.makedirs(work + "/tmp", exist_ok=True)
    with open(sdk + "/ag_dir", "w") as f:
        f.write(ag)
    try:
        step = make(o)
    except Exception as error:
        print("STEP %s not made: %r" % (name, error))
        continue
    env = {"TMPDIR": work + "/tmp"}
    env.update(step["env"])
    before = os.times()
    began = time.time()
    with open("%s/%s.log" % (out, name), "w") as log:
        code = subprocess.run(step["argv"], cwd=step["cwd"], env=env, stdin=subprocess.DEVNULL, stdout=log, stderr=log).returncode
    took = time.time() - began
    after = os.times()
    report(name, step, took, (after.children_user - before.children_user, after.children_system - before.children_system), ag, code)
    if code:
        print(open("%s/%s.log" % (out, name)).read()[-3000:])
    subprocess.run("du -sm %s; ls -la %s | head -20" % (o, o), shell=True)
    for leftover in glob.glob(o + ".work") + glob.glob(execroot + "/forced-order.*") + glob.glob(tree + "/checkout-builds.*") + glob.glob(repo + "/hooked-binaries.*") + glob.glob(work + "/tmp/*"):
        subprocess.run(["chmod", "-R", "u+w", leftover])
        shutil.rmtree(leftover, ignore_errors=True)
