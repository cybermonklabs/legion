"""The crossing comparison's Git facts and objects, read with Git alone; map programs never run here.

inputs_test.py runs this file as Python, so it holds no load() and only syntax both languages read.
"""

_LISTS = [
    "packages/envoy/cmd/dispatch-modules/crossing.txt",
    "packages/envoy/cmd/dispatch-modules/shared-kits.txt",
]
_REGISTRY = "tools/moves/registry/"
_ENV = {
    "BASH_ENV": None,
    "ENV": None,
    "GIT_ALTERNATE_OBJECT_DIRECTORIES": None,
    "GIT_ATTR_NOSYSTEM": "1",
    "GIT_CEILING_DIRECTORIES": None,
    "GIT_COMMON_DIR": None,
    "GIT_CONFIG_COUNT": None,
    "GIT_CONFIG_GLOBAL": "/dev/null",
    "GIT_CONFIG_NOSYSTEM": "1",
    "GIT_CONFIG_PARAMETERS": None,
    "GIT_DIR": None,
    "GIT_EXEC_PATH": None,
    "GIT_INDEX_FILE": None,
    "GIT_NAMESPACE": None,
    "GIT_NO_LAZY_FETCH": "1",
    "GIT_NO_REPLACE_OBJECTS": "1",
    "GIT_OBJECT_DIRECTORY": None,
    "GIT_TERMINAL_PROMPT": "0",
    "GIT_WORK_TREE": None,
    "LC_ALL": "C",
}
_PACK = 'exec "$1" -C "$2" -c core.attributesFile=/dev/null pack-objects --stdout --threads=1 --no-reuse-object --no-reuse-delta < "$3" > "$4"'
_ORDER_LOG = ["log", "--first-parent", "--diff-merges=first-parent", "--reverse", "--no-renames", "--diff-filter=A", "--name-only", "-z", "--format=%x00%H %P"]

def _oid(value):
    return hasattr(value, "strip") and len(value) in (40, 64) and not value.strip("0123456789abcdef")

def _run(rctx, args, fetch):
    environment = dict(_ENV)
    if fetch:
        environment["GIT_NO_LAZY_FETCH"] = "0"
    return rctx.execute(args, environment = environment, timeout = 600)

def _git(rctx, git, args, fetch = False):
    result = _run(rctx, [git, "-C", rctx.workspace_root, "-c", "core.attributesFile=/dev/null"] + args, fetch)
    if result.return_code != 0:
        fail("crossing_inputs: git %s: %s" % (" ".join(args), result.stderr.strip()))
    return result.stdout

def _tree(rctx, git, rev, paths = []):
    entries = {}
    for raw in _git(rctx, git, ["ls-tree", "-r", "-z", "--full-tree", rev, "--"] + paths).split("\0"):
        if raw:
            metadata, name = raw.split("\t", 1)
            entries[name] = metadata.split(" ")
    return entries

def _manifests(entries):
    return [name for name in entries if name.startswith(_REGISTRY) and name.endswith("/manifest.json") and name[len(_REGISTRY):].count("/") == 1]

def _blob(rctx, git, entry):
    if entry and entry[0] in ("100644", "100755") and entry[1] == "blob":
        return _git(rctx, git, ["cat-file", "blob", entry[2]], fetch = True)
    return None

def _read(rctx, git, rev, path):
    return _blob(rctx, git, _tree(rctx, git, rev, [path]).get(path))

def _registry_ids(rctx, git, rev):
    names = _git(rctx, git, ["ls-tree", "-d", "-z", "--full-name", "--name-only", rev, "--", _REGISTRY]).split("\0")
    return [name[len(_REGISTRY):] for name in names if name.startswith(_REGISTRY) and name != _REGISTRY]

def _ordering_walks(rctx, git, tip, stop, wanted, merges):
    walks = [(tip, stop)]
    queued = {tip + " " + stop: True}
    for index in range(merges + 2):
        if index == len(walks):
            return walks
        tip, stop = walks[index]
        commits = []
        seen = {}
        for field in _git(rctx, git, _ORDER_LOG + [tip, "^" + stop, "--", _REGISTRY]).split("\0"):
            field = field.lstrip("\n")
            if not field:
                continue
            if "/" not in field:
                commits.append((field.split(" ")[1:], []))
                continue
            if not field.startswith(_REGISTRY) or not commits:
                continue
            name = field[len(_REGISTRY):].split("/")[0]
            if name not in seen and name in wanted:
                seen[name] = True
                commits[-1][1].append(name)
        for parents, adds in commits:
            if len(adds) > 1 and len(parents) == 2 and parents[1] + " " + parents[0] not in queued:
                queued[parents[1] + " " + parents[0]] = True
                walks.append((parents[1], parents[0]))
    fail("crossing_inputs: map ordering walks from %s exceed the %d merges HEAD reaches" % (tip, merges))

def _watch(rctx, git):
    names = ["HEAD", "packed-refs", "shallow"]
    ref = _git(rctx, git, ["rev-parse", "--symbolic-full-name", "HEAD"]).strip()
    if ref.startswith("refs/"):
        names.append(ref)
    for name in names:
        rctx.watch(rctx.path(_git(rctx, git, ["rev-parse", "--path-format=absolute", "--git-path", name]).strip()))

def _objects(rctx, git, revisions, filtered):
    args = ["rev-list", "--objects", "--no-walk", "--no-object-names", "--missing=print"]
    if filtered:
        args.append("--filter=blob:none")
    return [value.lstrip("?") for value in _git(rctx, git, args + revisions).splitlines() if value]

def _layer_inputs(rctx, git, layer, programs, sums):
    before, after, added = layer
    for name in added:
        raw = _read(rctx, git, after, _REGISTRY + name + "/manifest.json")
        manifest = json.decode(raw, default = None) if raw != None else None
        if not hasattr(manifest, "get"):
            continue
        patches = manifest.get("patches_base", "")
        if not _oid(patches) or _run(rctx, [git, "-C", rctx.workspace_root, "cat-file", "-e", patches + "^{commit}"], False).return_code != 0:
            patches = ""
        if patches:
            programs[patches] = True
        if manifest.get("kind") != "module_merge":
            continue
        reads = [(after, "go.sum"), (before, "go.work.sum")]
        if patches:
            reads.append((patches, "go.work.sum"))
        sources = manifest.get("sources", [])
        for source in sources if hasattr(sources, "append") else []:
            if hasattr(source, "endswith"):
                reads.append((before, source + "/go.sum"))
                if patches:
                    reads.append((patches, source + "/go.sum"))
        for rev, path in reads:
            content = _read(rctx, git, rev, path)
            if content:
                sums[content.rstrip("\n") + "\n"] = True

def _pack(rctx, git, base, head, mode, layers):
    programs = {base: True}
    trees = {head: True}
    if mode == "merged-range":
        for commit in _git(rctx, git, ["rev-list", "--first-parent", base + ".." + head]).splitlines():
            programs[commit] = True
    sums = {}
    for layer in layers:
        _layer_inputs(rctx, git, layer, programs, sums)
    history = _git(rctx, git, ["rev-list", head] + [commit for commit in programs if commit != base]).splitlines()
    merges = len(_git(rctx, git, ["rev-list", "--min-parents=2", head]).splitlines())
    for before, after, added in layers:
        if not added:
            continue
        for tip, stop in _ordering_walks(rctx, git, after, before, added, merges):
            boundary = tip
            for line in _git(rctx, git, ["rev-list", "--first-parent", "--parents", tip, "^" + stop]).splitlines():
                commits = line.split(" ")
                for commit in commits[:2]:
                    trees[commit] = True
                boundary = commits[1] if len(commits) > 1 else ""
            if boundary and boundary != stop:
                for commit in _git(rctx, git, ["rev-list", "--first-parent", boundary]).splitlines():
                    trees[commit] = True
    objects = {value: True for value in history}
    for value in _objects(rctx, git, sorted(trees.keys()), True) + _objects(rctx, git, sorted(programs.keys()), False):
        objects[value] = True
    for index, content in enumerate(sorted(sums.keys())):
        rctx.file("modules/%d/go.sum" % index, content, executable = False)
    rctx.file("objects", "".join([value + "\n" for value in sorted(objects.keys())]), executable = False)
    result = _run(rctx, ["/bin/sh", "-c", _PACK, "crossing-pack", git, rctx.workspace_root, rctx.path("objects"), rctx.path("trees.pack")], True)
    if result.return_code != 0:
        fail("crossing_inputs: git pack-objects: %s" % result.stderr.strip())
    rctx.delete("objects")

def project(rctx, git):
    """Writes trees.pack (and modules/ for module_merge maps) and returns comparison.json's data."""
    base = rctx.getenv("LEGION_BASE_SHA", "")
    kind = rctx.getenv("CI_COMPARISON_KIND", None)
    rctx.file("trees.pack", "", executable = False)
    if kind != None and (kind != "none" or base):
        fail("crossing_inputs: a run has either LEGION_BASE_SHA or CI_COMPARISON_KIND=none")
    if not base:
        return {"version": 1, "state": "none" if kind == "none" else "unset"}
    if not _oid(base):
        fail("crossing_inputs: LEGION_BASE_SHA is not a full commit ID: %r" % base)
    mode = rctx.getenv("REGISTRY_MODE", "head")
    if mode not in ("head", "merged-range"):
        fail("crossing_inputs: REGISTRY_MODE must be head or merged-range, not %r" % mode)
    selected = rctx.getenv("REGISTRY_HEAD_SHA", "")
    if selected and not _oid(selected):
        fail("crossing_inputs: REGISTRY_HEAD_SHA is not a full commit ID: %r" % selected)
    if not selected and rctx.getenv("REGISTRY_MODE", None) != None:
        fail("crossing_inputs: REGISTRY_MODE=%s needs REGISTRY_HEAD_SHA" % mode)
    _watch(rctx, git)
    if _git(rctx, git, ["rev-parse", "--is-shallow-repository"]).strip() != "false":
        fail("crossing_inputs: incomplete history: fetch the full commit history before the crossing check")
    head = _git(rctx, git, ["rev-parse", "--verify", "HEAD^{commit}"]).strip()
    if selected and selected != head:
        fail("crossing_inputs: the checkout's head is %s, not REGISTRY_HEAD_SHA %s" % (head, selected))
    base = _git(rctx, git, ["rev-parse", "--verify", "--end-of-options", base + "^{commit}"]).strip()
    bases = _git(rctx, git, ["merge-base", "--all", head, base]).strip().splitlines()
    if bases != [base]:
        fail("crossing_inputs: LEGION_BASE_SHA %s is not the single merge base of %s and itself: %s" % (base, head, bases))
    at_base = _tree(rctx, git, base)
    at_head = _tree(rctx, git, head)
    added = [name[len(_REGISTRY):].split("/")[0] for name in _manifests(at_head) if name not in at_base]
    base_ids = {name.split("/")[-2]: True for name in at_base if name.startswith(_REGISTRY) and name.split("/")[-1] == "manifest.json"}
    head_ids = _registry_ids(rctx, git, head)
    layers = [(base, head, [name[len(_REGISTRY):].split("/")[0] for name in _manifests(at_head) if name.split("/")[-2] not in base_ids and name.split("/")[-2] in head_ids])]
    if mode == "merged-range":
        first = _git(rctx, git, ["rev-list", "--first-parent", "--parents", "--reverse", base + ".." + head]).splitlines()
        if first and first[0].split(" ")[1] != base:
            fail("crossing_inputs: registry range base %s is not on the first-parent history of %s" % (base, head))
        layers = []
        for commit in _git(rctx, git, ["rev-list", "--first-parent", "--full-history", "--reverse", base + ".." + head, "--", _REGISTRY.rstrip("/")]).splitlines():
            parent = _git(rctx, git, ["rev-parse", "--verify", commit + "^1"]).strip()
            before = _registry_ids(rctx, git, parent)
            layers.append((parent, commit, [name for name in _registry_ids(rctx, git, commit) if name not in before]))
    lists = {}
    for name in _LISTS:
        content = _blob(rctx, git, at_base.get(name))
        if content != None:
            lists[name] = content
    has_maps = any([len(layer[2]) != 0 for layer in layers])
    data = {
        "version": 1,
        "state": "base",
        "mode": mode,
        "lists": lists,
        "named": sorted([name for name in at_base if name.split("/")[-1] == "manifest.json"]),
        "added": added,
        "head_go_symlinks": sorted([name for name, entry in at_head.items() if entry[0] == "120000" and name.endswith(".go")]),
        "has_maps": has_maps,
    }
    if len(lists) == len(_LISTS) and (mode == "merged-range" or data["added"]):
        data["base"] = base
        data["head"] = head
        data["object_format"] = _git(rctx, git, ["rev-parse", "--show-object-format"]).strip()
        _pack(rctx, git, base, head, mode, layers)
    else:
        data["has_maps"] = False
    return data
