#!/usr/bin/env python3
"""Time a cold and a warm `zig c++` link under each Zig version, and list what the cold link built.

Usage: row317-cold-link-cost.py --work DIR [--versions 0.15.2,0.17.1] [--runs 3]
                                [--source bazel/sh/test-path-refuse.c]

Each link gets hermetic_cc_toolchain's c++ wrapper argv and environment for x86_64-linux-gnu.2.28.
A cold link starts from an empty cache, as a Bazel link action does under linux-sandbox, whose /tmp
is empty for each action; a warm link reuses the cache the cold link filled. For each cold link the
script prints its wall time, the CPU time of zig and every process it waited for, and each archive,
shared object and object the link left in the cache, with the second it was written.
"""

import argparse
import hashlib
import os
import resource
import shutil
import subprocess
import tarfile
import time
import urllib.request

ARCHIVES = {
    "0.15.2": "02aa270f183da276e5b5920b1dac44a63f1a49e55050ebde3aecc9eb82f93239",
    "0.17.1": "3581863e3cbcfd0fce0efc682ce7e9e93da96668a977791d356a26d2a7e9b17a",
}
TARGET = "x86_64-linux-gnu.2.28"


def fetch_zig(version, work):
    name = f"zig-x86_64-linux-{version}"
    root = os.path.join(work, name)
    if not os.path.exists(os.path.join(root, "zig")):
        archive = os.path.join(work, name + ".tar.xz")
        with urllib.request.urlopen(f"https://ziglang.org/download/{version}/{name}.tar.xz", timeout=300) as r, open(archive, "wb") as f:
            shutil.copyfileobj(r, f)
        digest = hashlib.sha256(open(archive, "rb").read()).hexdigest()
        if digest != ARCHIVES[version]:
            raise SystemExit(f"zig {version}: sha256 {digest}, not {ARCHIVES[version]}")
        with tarfile.open(archive, "r:xz") as t:
            t.extractall(work, filter="data")
        os.remove(archive)
    return root


def link(zig, env, cache, out, obj):
    env = dict(env, ZIG_LOCAL_CACHE_DIR=cache, ZIG_GLOBAL_CACHE_DIR=cache)
    argv = [zig, "c++", "-fno-sanitize=undefined", "-o", out, obj, "-Wl,-S", "-fno-lto",
            "-fsanitize-undefined-strip-path-components=-1", "-fno-sanitize=undefined", "-target", TARGET]
    before = resource.getrusage(resource.RUSAGE_CHILDREN)
    start_wall, start = time.time(), time.monotonic()
    r = subprocess.run(argv, env=env, capture_output=True, text=True)
    wall = time.monotonic() - start
    after = resource.getrusage(resource.RUSAGE_CHILDREN)
    cpu = (after.ru_utime - before.ru_utime) + (after.ru_stime - before.ru_stime)
    return r.returncode, wall, cpu, start_wall, r.stderr


def built(cache, start_wall):
    rows = []
    for dirpath, _, files in os.walk(os.path.join(cache, "o")):
        for f in files:
            if f.endswith((".a", ".o")) or ".so" in f:
                p = os.path.join(dirpath, f)
                st = os.stat(p)
                rows.append((st.st_mtime - start_wall, f, st.st_size))
    return sorted(rows)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--work", required=True)
    ap.add_argument("--versions", default="0.15.2,0.17.1")
    ap.add_argument("--runs", type=int, default=3)
    ap.add_argument("--source", default="bazel/sh/test-path-refuse.c")
    args = ap.parse_args()
    work = os.path.abspath(args.work)
    os.makedirs(work, exist_ok=True)
    source = os.path.abspath(args.source)
    print(f"nproc {os.cpu_count()}, affinity {len(os.sched_getaffinity(0))} CPUs")
    for version in args.versions.split(","):
        root = fetch_zig(version, work)
        zig = os.path.join(root, "zig")
        env = {"PATH": "/bin:/usr/bin:/usr/local/bin", "PWD": "/proc/self/cwd", "ZIG_LIB_DIR": os.path.join(root, "lib")}
        warm = os.path.join(work, f"warm-{version}")
        obj = os.path.join(work, f"test-{version}.o")
        subprocess.run([zig, "cc", "-fno-sanitize=undefined", "-c", source, "-o", obj, "-target", TARGET],
                       env=dict(env, ZIG_LOCAL_CACHE_DIR=warm, ZIG_GLOBAL_CACHE_DIR=warm), check=True)
        for run in range(1, args.runs + 1):
            cache = os.path.join(work, f"cache-{version}-{run}")
            shutil.rmtree(cache, ignore_errors=True)
            out = os.path.join(work, f"out-{version}-{run}")
            code, wall, cpu, start_wall, err = link(zig, env, cache, out, obj)
            rows = built(cache, start_wall)
            print(f"== zig {version} cold link {run}: exit {code}, wall {wall:.2f}s, cpu {cpu:.1f}s, "
                  f"{len(rows)} archives and objects, {sum(r[2] for r in rows) / 1e6:.1f} MB")
            if err.strip():
                print("   stderr: " + err.strip().splitlines()[0])
            if run == 1:
                for t, name, size in rows:
                    if name.endswith((".a",)) or ".so" in name or size > 1_000_000:
                        print(f"   +{t:6.2f}s {name} {size / 1e6:.2f} MB")
            code, wall, cpu, _, _ = link(zig, env, cache, out + "-warm", obj)
            print(f"   warm link: exit {code}, wall {wall:.2f}s, cpu {cpu:.1f}s")
            shutil.rmtree(cache, ignore_errors=True)


if __name__ == "__main__":
    main()
