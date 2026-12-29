"""The sealed nested Bazel of the head's module graph, for the registry's bazel_format maps.

registry_head_bazel holds the Bazel that such a map runs, made from the checkout's own pins, and the
tree of the head's files that the bazel_format fixture runs it in.

registry_head_digest holds one value that follows the files the other is made from.

This file loads the head's package list, so Bazel fetches @registry_head_bazel again when a package
is added or removed. Neither rule has a label attribute, and each refuses one: bazel-diff would have
every repository that can name the rule's repository, @bun among them, depend on a target that such
an attribute names, and with it on this list (inputs.bzl).
"""

load("@legion_workspace_packages//:packages.bzl", "PACKAGES")
load("//tools/moves/internal/sealedbazel:repository_cache.bzl", "ci_tools_row", "list_repository_cache", "repository_cache")

_HEAD_BAZEL = "registry_head_bazel"

_BAZEL_ROW = {"amd64": "bazel", "x86_64": "bazel", "aarch64": "bazel-aarch64", "arm64": "bazel-aarch64"}

_TREE_ROOTS = [
    ".bazelrc",
    ".bazelversion",
    "BUILD.bazel",
    "MODULE.bazel",
    "MODULE.bazel.lock",
    "REPO.bazel",
]

_EXTENSION_ARCHIVES = [
    ("https://github.com/bats-core/bats-core/archive/v1.10.0.tar.gz", "a1a9f7875aa4b6a9480ca384d5865f1ccf1b0b1faead6b47aa47d79709a5c5fd"),
]

_ZIG_PLATFORM = {
    "aarch64": ("linux-aarch64", "aarch64-linux"),
    "amd64": ("linux-x86_64", "x86_64-linux"),
    "arm64": ("linux-aarch64", "aarch64-linux"),
    "x86_64": ("linux-x86_64", "x86_64-linux"),
}

def _zig_archive(rctx):
    """The zig SDK archive that hermetic_cc_toolchain's zig_config downloads for this machine, from that module's own pins."""
    pins = rctx.read(Label("@hermetic_cc_toolchain//toolchain/private:zig_sdk.bzl"))
    version = pins.split('VERSION = "', 1)[1].split('"', 1)[0]
    key, platform = _ZIG_PLATFORM[rctx.os.arch]
    sha256 = pins.split('"%s": "' % key, 1)[1].split('"', 1)[0]
    return ("https://ziglang.org/download/{version}/zig-{platform}-{version}.tar.xz".format(version = version, platform = platform), sha256)

def _label(name, label):
    """The repository path of the file label names in the file name, or None for another repository's."""
    if label.startswith("//"):
        package, _, file = label[2:].partition(":")
    elif label.startswith(":"):
        package, file = name.rpartition("/")[0], label[1:]
    else:
        return None
    return package + "/" + file if package else file

def _go_work_modules(go_work):
    """The go.mod and go.sum paths of each module a go.work uses."""
    dirs, block = [], False
    for line in go_work.splitlines():
        line = line.split("//")[0].strip()
        if block:
            if line == ")":
                block = False
            elif line:
                dirs.append(line)
        elif line == "use (":
            block = True
        elif line.startswith("use "):
            dirs.append(line.removeprefix("use ").strip())
    paths = []
    for directory in dirs:
        directory = directory.strip('"').removeprefix("./")
        for file in ["go.mod", "go.sum"]:
            paths.append(file if directory in ["", "."] else directory + "/" + file)
    return paths

def _bazelrc_files(text):
    """The paths under the workspace that an option value or an import of a .bazelrc can name."""
    paths = []
    for line in text.splitlines():
        words = [word for word in line.split("#")[0].replace("\t", " ").split(" ") if word]
        if not words:
            continue
        if words[0] in ["import", "try-import"]:
            values = words[1:]
        else:
            values = [word.partition("=")[2] for word in words[1:] if word.startswith("--")]
        for path in values:
            path = path.removeprefix("%workspace%/")
            if path and not path.startswith(("/", "@", "-")):
                paths.append(path)
    return paths

def patch_build_files(text):
    """The BUILD.bazel of each package of this repository that a line the patch adds names by a label with @@// or @//."""
    paths = []
    for line in text.splitlines():
        if line.startswith("+"):
            for label in line.split("@//")[1:]:
                for end in [":", '"', "'", ",", ")", " "]:
                    label = label.partition(end)[0]
                paths.append(label + "/BUILD.bazel" if label else "BUILD.bazel")
    return paths

def registry_head_files(read):
    """The files of the fixture's tree, each path with its text.

    They are _TREE_ROOTS; go.work and go.work.sum with the go.mod and go.sum of each module go.work
    uses, or the root go.mod and go.sum of a head that has no go.work; each file that MODULE.bazel or
    a file it includes names by a label, such as an include, a patch or the .bzl of a use_repo_rule;
    the BUILD.bazel of each package that a patch among them names; each file that a load of a
    BUILD.bazel or .bzl file among them names; and each file that an option or an import of .bazelrc
    names by its path, such as a downloader config. So a label or a path the head adds reaches the
    tree with no edit here.

    Args:
      read: a function of a path that returns the text of the head's file, or None where it has none.
    """
    go = ["go.work", "go.work.sum"] if read("go.work") != None else ["go.mod"]
    files, queue = {}, _TREE_ROOTS + go
    for name in queue:
        if read(name) == None:
            fail("%s: the head has no %s" % (_HEAD_BAZEL, name))
    for _ in range(10000):
        if not queue:
            break
        name = queue.pop(0)
        text = None if name in files else read(name)
        if text == None:
            continue
        files[name] = text
        if name == "go.work":
            queue += _go_work_modules(text)
        elif name == "go.mod":
            queue.append("go.sum")
        elif name == "MODULE.bazel" or name.endswith(".MODULE.bazel"):
            queue += [_label(name, s) for s in text.split('"')[1::2] if s.startswith("//")]
        elif name.endswith(".bzl") or name.endswith("BUILD.bazel"):
            for part in text.split("load(")[1:]:
                part = part.lstrip()
                if part.startswith('"'):
                    path = _label(name, part[1:].split('"', 1)[0])
                    if path:
                        queue.append(path)
        elif name.endswith(".patch"):
            queue += patch_build_files(text)
        elif name.endswith("bazelrc"):
            queue += _bazelrc_files(text)
    if queue:
        fail("%s: the tree's files do not end" % _HEAD_BAZEL)
    return files

def _refuse_label_attributes(rctx):
    for name in dir(rctx.attr):
        value = getattr(rctx.attr, name)
        parts = value.keys() + value.values() if type(value) == "dict" else value if type(value) == "list" else [value]
        if "Label" in [type(part) for part in parts]:
            fail("%s has the label attribute %s: ci would select every target that uses @bun whenever a package is added or removed (the docstring of tools/moves/registry/head_bazel.bzl)" % (rctx.original_name, name))

def _head(rctx):
    """The files of the checkout that @registry_head_bazel is made from: the tree's, each path with its text, and the text of .github/ci-tools.yaml."""
    _refuse_label_attributes(rctx)
    workspace = rctx.path(Label("//:MODULE.bazel")).dirname

    def read(name):
        path = workspace.get_child(name)
        rctx.watch(path)
        return rctx.read(path) if path.exists and not path.is_dir else None

    ci_tools = read(".github/ci-tools.yaml")
    if ci_tools == None:
        fail("%s: the head has no .github/ci-tools.yaml" % _HEAD_BAZEL)
    return registry_head_files(read), ci_tools

def _registry_head_digest_impl(rctx):
    rctx.file("BUILD.bazel", "", executable = False)
    rctx.file("digest.bzl", 'HEAD_DIGEST = "%d"\n' % hash(json.encode(_head(rctx))), executable = False)

registry_head_digest = repository_rule(
    implementation = _registry_head_digest_impl,
    doc = "digest.bzl, whose HEAD_DIGEST changes with the name or the text of a file that @registry_head_bazel is made from. bazel-diff does not see the files that a repository rule reads, and it sees a value that a BUILD file loads and gives to a target. This rule downloads nothing, since every load of //tools/moves/registry fetches it.",
)

def _registry_head_bazel_impl(rctx):
    head, ci_tools = _head(rctx)
    for name, text in head.items():
        rctx.file("_tree/" + name, text, executable = False)
    rctx.file("_tree/.bazelrc", head[".bazelrc"] + "\ncommon --incompatible_disallow_empty_glob=false\n", executable = False)

    markers = [package + "/BUILD.bazel" for package, _ in PACKAGES if package and package + "/BUILD.bazel" not in head]
    for name in markers:
        rctx.file("_tree/" + name, "", executable = False)
    result = rctx.execute(["tar", "--sort=name", "--mtime=@0", "--owner=0", "--group=0", "--numeric-owner", "-cf", "tree.tar", "-C", "_tree", "--"] + sorted(head.keys() + markers))
    if result.return_code != 0:
        fail("%s: tar: %s" % (_HEAD_BAZEL, result.stderr))
    rctx.delete("_tree")

    bazelversion = head[".bazelversion"].strip()
    cache = repository_cache(
        rctx,
        _HEAD_BAZEL,
        lock = json.decode(head["MODULE.bazel.lock"]),
        go_work = head["go.work"] if "go.work" in head else head["go.mod"],
        bazelversion = bazelversion,
        ci_tools = ci_tools,
        archives = _EXTENSION_ARCHIVES + [_zig_archive(rctx)],
    )
    list_repository_cache(rctx, _HEAD_BAZEL)
    for name, text in head.items():
        if name.endswith("go.sum") or name.endswith("go.work.sum"):
            rctx.file("sums/head/" + name, text, executable = False)
    rctx.file("sums/gazelle/go.sum", cache.gazelle_sum, executable = False)

    row = ci_tools_row(_HEAD_BAZEL, ci_tools, _BAZEL_ROW[rctx.os.arch])
    if row["version"] != bazelversion:
        fail("%s: the %s row of .github/ci-tools.yaml is Bazel %s, and .bazelversion is %s" % (_HEAD_BAZEL, _BAZEL_ROW[rctx.os.arch], row["version"], bazelversion))
    rctx.download(url = row["primary"], output = "bazel", sha256 = row["digest"], executable = True)

    rctx.file("BUILD.bazel", """\
package(default_visibility = ["//visibility:public"])

exports_files([
    "bazel",
    "repository-cache.txt",
    "tree.tar",
])

filegroup(
    name = "repository_cache",
    srcs = glob(["repository-cache/**"]) + ["repository-cache.txt"],
)

filegroup(
    name = "sums",
    srcs = glob(["sums/**"]),
)
""", executable = False)

registry_head_bazel = repository_rule(
    implementation = _registry_head_bazel_impl,
    doc = "The sealed nested Bazel of the checkout's module graph, and the tree of the head's files the bazel_format fixture runs it in: " +
          "tree.tar, with an empty BUILD.bazel at each package of the head that @legion_workspace_packages lists and the tree lacks; " +
          "the repository cache of each file MODULE.bazel.lock pins, and its listing, repository-cache.txt " +
          "(//tools/moves/internal/sealedbazel:repository_cache.bzl); the head's own go.sum and go.work.sum files and " +
          "the go.sum of the Gazelle module the lock selects, under sums/; and the Bazel of .bazelversion for this machine, held " +
          "to the digest of its .github/ci-tools.yaml row.",
)
