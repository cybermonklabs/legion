"""abr-lists.py <commit> [<prefix>]: the test targets that the absence change reaches, as they are named at <commit>.

It evaluates the BUILD files and parts.bzl of that commit, so new shards and parts show up by
themselves. Without a prefix it prints the targets. With one it writes <prefix><n>.labels beside itself.
"""
import fnmatch
import os
import re
import subprocess
import sys
import types

HERE = os.path.dirname(os.path.abspath(__file__))
CLONE = os.path.join(HERE, "..", "..", "clones", "presence-write")
commit = sys.argv[1]
prefix = sys.argv[2] if len(sys.argv) > 2 else None
E = "packages/envoy"
T = E + "/internal/dispatch/api/tests"
API = ["access", "conversations", "delivery", "going", "issuelists", "issues", "issuestate", "legion",
       "requests", "rest", "roundtrips", "routes", "sight", "writes"]
OTHER = [E + "/envoybus", E + "/infra/gcp", E + "/infra/provider", E + "/internal/dispatch/envoy",
         E + "/internal/dispatch/acpview", E + "/internal/dispatch/api/core", E + "/internal/dispatch/api/apitest",
         E + "/internal/dispatch/api/issues", E + "/internal/dispatch/model"]


def git(*args, **kw):
    return subprocess.run(["git", "-C", CLONE, *args], check=True, capture_output=True, text=True, **kw).stdout


def show(path):
    """The file at the commit. In Starlark keys(), values() and items() give lists, in Python views."""
    return re.sub(r"([\w.]+\.(?:keys|values|items)\(\))", r"list(\1)", git("show", commit + ":" + path))


parts_source = show(T + "/parts.bzl")
files = git("ls-tree", "-r", "--name-only", commit + ":" + T).split("\n")


class Anything:
    """Stands for each rule and macro that this script has no use for."""

    def __call__(self, *a, **k):
        return self

    def __getattr__(self, name):
        return self

    def __getitem__(self, key):
        return self

    def __iter__(self):
        return iter(())

    def __add__(self, other):
        return other

    def __radd__(self, other):
        return other


class Scope(dict):
    def __missing__(self, name):
        if name in __builtins__.__dict__:
            return __builtins__.__dict__[name]
        return Anything()


def targets(package):
    """The names of the go_test shards and of the parts that the package declares, in that order."""
    found = []
    own = [f.split("/", 1)[1] for f in files if f.startswith(package.removeprefix(T + "/") + "/")]

    def glob(patterns, allow_empty=True, **_):
        return sorted(f for f in own for p in patterns
                      if f.count("/") == p.count("/") and fnmatch.fnmatchcase(f, p))

    def go_test(name, shards=None, tags=(), **_):
        found.extend(["%s_shard_%d" % (name, n) for n in range(1, shards + 1)] if shards else [name])

    def part(name, tags=(), **_):
        if "manual" not in list(tags):
            found.append(name)

    scope = Scope(
        go_test=go_test, go_test_part=part, load=lambda *a, **k: None, struct=types.SimpleNamespace,
        anchored=lambda tests: "", merge_data=lambda *a: [], glob=glob,
        native=types.SimpleNamespace(package_name=lambda: package, glob=glob,
                                     existing_rule=lambda name: {"data": []}),
        json=types.SimpleNamespace(encode=str),
        fail=lambda message: sys.exit("parts.bzl refuses: " + message))
    if package.startswith(T):
        exec(compile(parts_source, "parts.bzl", "exec"), scope)
    exec(compile(show(package + "/BUILD.bazel"), package, "exec"), scope)
    return ["//%s:%s" % (package, name) for name in found]


api = [t for p in API for t in targets(T + "/" + p)]
shards = [t for t in api if re.search(r"_shard_\d+$", t)]
parts = [t for t in api if t not in shards]
plain = [t for t in parts if re.search(r":(no_database|contracts|source_guards|openapi_\w+|route_index|term_list_walks)_test$", t)]
release = [t for t in parts if ":release_one_" in t]
walks = [t for t in parts if re.search(r":(sight_walk|limited_walk|caller_reads|route_inventory)_\d+_test$", t)]
# Left to CI: none of these drives a session's state, or they want a machine or an outside service for themselves.
left = [t for t in parts if re.search(
    r":(caller_writes|keyed_writes|held_refusals|document_refusals|answers_at_a_cut|first_commits|open_head_states|"
    r"second_addresses|failed_discovery|other_project_walk)_\d+_test$|"
    r":(alone|issue_list_scale|issue_list_stream|xid_window|board_telemetry_containers|builtin_\w+|bm25_\w+|pg_stat|route_tour)_test$", t)]
named = [t for t in parts if t not in plain + release + walks + left]
# The change gives the deployment one input. The other targets of infra/ test a NATS cluster.
others = [t for p in OTHER for t in targets(p) if "/infra/" not in p or re.search(r":(gcp|provider)_test_shard_", t)]
# Its BUILD file reads dictionaries of other files, so only the count of its shards is read, as text.
server = re.search(r'name = "dispatch_test",.*?\n    shards = (\d+),', show(E + "/cmd/dispatch/BUILD.bazel"), re.S)
command = ["//%s/cmd/dispatch:dispatch_test_shard_%d" % (E, n) for n in range(1, int(server[1]) + 1)]
fixed = ["//packages/envoy/cmd/dispatch:openapi_check", "//packages/envoy/cmd/dispatch:openapi_hooks_check",
         "//packages/envoy/cmd/dispatch:dispatch_openapi_document_test", "//packages/contracts:bun_test",
         "//packages/contracts:typecheck", "//packages/contracts:check_go", "//packages/envoy-client:typecheck",
         "//packages/envoy-client:lint", "//packages/envoy-client:bun_test_dispatch",
         "//packages/envoy-client:bun_test_dispatch_subcommands", "//docs/site:typecheck", "//docs/site:build"]
without = ["//:gazelle_test", "//:changelog_fragments_test"] + others + plain


def cut(targets, size):
    return [targets[n:n + size] for n in range(0, len(targets), size)]


lists = ([("API shards", part) for part in cut(shards, 18)] + [("API parts", part) for part in cut(named, 20)]
         + [("cmd/dispatch", part) for part in cut(command, 12)] + [("without a database", without)]
         + [("contracts, client, docs", fixed)] + [("release one of the messages", part) for part in cut(release, 20)]
         + [("walks over every route", part) for part in cut(walks, 20)])
for n, (what, part) in enumerate(lists, 1):
    print("%2d %-28s %d" % (n, what, len(part)))
    if prefix:
        with open(os.path.join(HERE, "%s%d.labels" % (prefix, n)), "w") as out:
            out.write("\n".join(part) + "\n")
    else:
        print("   " + " ".join(t.replace("//" + T + "/", "").replace("//" + E + "/", "E/") for t in part))
print("left to CI: " + " ".join(t.replace("//" + T + "/", "") for t in left))
