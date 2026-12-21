"""Project Git data for TestRegistryMoves. Do not read or judge any move map here."""

import base64
import functools
import json
import os
from pathlib import Path
import re
import subprocess
import sys


REGISTRY = "tools/moves/registry/"
PREFIX = REGISTRY.encode()
OID = re.compile(r"[0-9a-f]{40}|[0-9a-f]{64}")


def collect(checkout, out):
    base = os.getenv("LEGION_BASE_SHA", "")
    kind = os.getenv("CI_COMPARISON_KIND")
    if kind is not None:
        if kind != "none" or base:
            raise ValueError("a run has either LEGION_BASE_SHA or CI_COMPARISON_KIND=none")
        return {"state": "none"}
    if not base:
        return {"state": "unset"}
    if not OID.fullmatch(base):
        raise ValueError(f"LEGION_BASE_SHA is not a full commit ID: {base!r}")

    env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
    env.update(GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull,
               GIT_ATTR_NOSYSTEM="1", GIT_NO_REPLACE_OBJECTS="1",
               GIT_NO_LAZY_FETCH="1",
               GIT_TERMINAL_PROMPT="0", LC_ALL="C")
    git_command = ["git", "-C", checkout, "-c", f"core.attributesFile={os.devnull}"]

    def git(*args):
        return subprocess.check_output(git_command + list(args), env=env)

    def line(*args):
        return git(*args).decode("ascii").strip()

    def commit(ref):
        return line("rev-parse", "--verify", f"{ref}^{{commit}}")

    mode = os.getenv("REGISTRY_MODE", "head")
    if mode not in ("head", "merged-range"):
        raise ValueError(f"REGISTRY_MODE must be head or merged-range, not {mode!r}")
    selected_head = os.getenv("REGISTRY_HEAD_SHA", "")
    if selected_head and not OID.fullmatch(selected_head):
        raise ValueError(f"REGISTRY_HEAD_SHA is not a full commit ID: {selected_head!r}")
    if not selected_head and "REGISTRY_MODE" in os.environ:
        raise ValueError(f"REGISTRY_MODE={mode} needs REGISTRY_HEAD_SHA")

    # Explicit CI SHAs key the repository. In head mode also watch the checkout's HEAD to
    # enforce the head identity check, and watch the shallow boundary in either mode.
    def watch(name):
        print(os.fsdecode(git("rev-parse", "--path-format=absolute", "--git-path", name)).rstrip("\n"))

    watch("shallow")
    if mode == "head":
        watch("HEAD")
        watch("packed-refs")
        symbolic = subprocess.run(git_command + ["symbolic-ref", "-q", "HEAD"],
                                  env=env, stdout=subprocess.PIPE, check=False)
        if symbolic.returncode == 0:
            watch(os.fsdecode(symbolic.stdout).rstrip("\n"))
        elif symbolic.returncode != 1:
            symbolic.check_returncode()
    if line("rev-parse", "--is-shallow-repository") != "false":
        raise ValueError("incomplete history: fetch the full commit history before running the registry test")
    head = commit(selected_head or "HEAD")
    base = commit(base)
    if selected_head and selected_head != head:
        raise ValueError(f"REGISTRY_HEAD_SHA {selected_head} does not name a commit")
    if mode == "head":
        checkout_head = commit("HEAD")
        if checkout_head != head:
            raise ValueError(f"the checkout's head is {checkout_head}, not REGISTRY_HEAD_SHA {head}")
        bases = line("merge-base", "--all", head, base).splitlines()
        if len(bases) != 1:
            raise ValueError(f"expected one merge base for {head} and {base}, got {bases}")
        comparisons = [(bases[0], head, base)]
    elif head == base:
        comparisons = []
    else:
        first = line("rev-list", "--first-parent", "--parents", "--reverse", f"{base}..{head}").splitlines()
        if not first or first[0].split()[1:2] != [base]:
            raise ValueError(f"registry range base {base} is not on the first-parent history of {head}")
        entries = line("rev-list", "--first-parent", "--full-history", "--reverse",
                       f"{base}..{head}", "--", REGISTRY.rstrip("/"))
        comparisons = [(parent, entry, parent) for entry in entries.splitlines()
                       for parent in [commit(f"{entry}^1")]]

    @functools.cache
    def ids(rev):
        raw = git("ls-tree", "-d", "-z", "--full-name", "--name-only", rev, "--", REGISTRY)
        return [name.removeprefix(PREFIX) for name in raw.split(b"\0") if name.startswith(PREFIX)]

    def encoded(raw):
        return base64.b64encode(raw).decode("ascii")

    def paths(names):
        # Preserve raw Git path bytes, including paths that are not valid UTF-8.
        return encoded(b"\0".join(names))

    def logs(tip, stop, candidates, result):
        key = f"{tip} {stop}"
        if key in result:
            return
        raw = git("log", "--first-parent", "--diff-merges=first-parent", "--reverse",
                  "--no-renames", "--diff-filter=A", "--name-only", "-z",
                  "--format=%x00%H %P", tip, f"^{stop}", "--", REGISTRY)
        result[key] = encoded(raw)
        parents, touched = [], set()
        for field in raw.split(b"\0") + [b"end"]:
            field = field.lstrip(b"\n")
            if field.startswith(PREFIX):
                touched.add(field[len(PREFIX):].split(b"/", 1)[0])
            elif field and b"/" not in field:
                if len(parents) == 2 and len(touched & candidates) > 1:
                    logs(parents[1], parents[0], candidates, result)
                parents, touched = field.decode("ascii").split()[1:], set()

    entries = []
    trees = set()
    for before, after, main in comparisons:
        at_base, at_head = ids(before), ids(after)
        added = set(at_head).difference(at_base)
        changed = [path for path in git("diff-tree", "-r", "-z", "--no-renames", "--name-only",
                                       before, after, "--", REGISTRY).split(b"\0") if path]
        touched = {path[len(PREFIX):].split(b"/", 1)[0] for path in changed}
        # Files directly in the registry package are not registry directories. Keep only lookup
        # facts for changed paths or new directories, not unchanged maps from earlier moves.
        at_main = ids(main) if touched else []
        relevant = touched.intersection(set(at_base) | set(at_head) | set(at_main))
        if not relevant and not added:
            continue
        entry = dict(base_ids=paths(i for i in at_base if i in relevant),
                     head_ids=paths(i for i in at_head if i in relevant or i in added),
                     main_ids=paths(i for i in at_main if i in relevant),
                     changed=paths(p for p in changed if p[len(PREFIX):].split(b"/", 1)[0] in relevant))
        # Names are diagnostic inputs only when a changed path belongs to a retained map.
        if relevant.intersection(at_main).intersection(at_head):
            entry.update(head=after, main=main)
        if added:
            entry.update(base=before, head=after, base_tree=line("rev-parse", f"{before}^{{tree}}"),
                         head_tree=line("rev-parse", f"{after}^{{tree}}"), logs={})
            logs(after, before, added, entry["logs"])
            trees.update((entry["base_tree"], entry["head_tree"]))
        entries.append(entry)

    data = {"state": "base", "mode": mode, "entries": entries}
    if trees:
        data["object_format"] = line("rev-parse", "--show-object-format")
        # Complete snapshots only for actual candidate moves. Git's pack preserves modes,
        # links, gitlinks, and bytes without archive attributes or a working-tree checkout.
        # A blobless CI checkout may fetch the blobs at this boundary, not in the test.
        with (out / "trees.pack").open("wb") as pack:
            subprocess.run(git_command + ["pack-objects", "--stdout", "--revs", "--threads=1",
                                          "--no-reuse-object", "--no-reuse-delta"],
                           env=dict(env, GIT_NO_LAZY_FETCH="0"), check=True, stdout=pack,
                           input=("\n".join(sorted(trees)) + "\n").encode("ascii"))
    return data


if __name__ == "__main__":
    try:
        output = Path(sys.argv[2])
        (output / "trees.pack").write_bytes(b"")
        (output / "comparison.json").write_text(json.dumps(collect(sys.argv[1], output)) + "\n")
    except (ValueError, subprocess.CalledProcessError) as error:
        sys.exit(str(error))
