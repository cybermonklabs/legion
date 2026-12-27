"""The registry test's inputs.

registry_inputs holds the comparison, projected from the selected Git commits with pinned Git on
Linux and keyed on CI's selection, not the checkout tree.
registry_head_bazel holds the sealed nested Bazel that a bazel_format map runs, made from the
checkout's own pins, and the tree of the head's files that the bazel_format fixture runs it in.
"""

load("@go_host_compatible_sdk_label//:defs.bzl", "HOST_COMPATIBLE_SDK")
load("//tools/moves/internal/sealedbazel:repository_cache.bzl", "ci_tools_row", "list_repository_cache", "repository_cache")

_VARIABLES = ["LEGION_BASE_SHA", "CI_COMPARISON_KIND", "REGISTRY_MODE", "REGISTRY_HEAD_SHA"]

_BUILD = """\
exports_files(["comparison.json", "trees.pack", "unused"])
"""

def _registry_inputs_impl(rctx):
    environment = {}
    for name in _VARIABLES:
        value = rctx.getenv(name, None)
        if value != None:
            environment[name] = value
    if not environment.get("LEGION_BASE_SHA"):
        kind = environment.get("CI_COMPARISON_KIND")
        if kind != None and kind != "none":
            fail("registry_inputs: CI_COMPARISON_KIND must be none, got %r" % kind)
        rctx.file("comparison.json", '{"state": "%s"}\n' % ("none" if kind == "none" else "unset"), executable = False)
        rctx.file("trees.pack", "", executable = False)
    else:
        if "CI_COMPARISON_KIND" in environment:
            fail("registry_inputs: a run has either LEGION_BASE_SHA or CI_COMPARISON_KIND=none")
        _project(rctx, environment)
    build = [_BUILD]
    has_moves = "object_format" in json.decode(rctx.read("comparison.json"))
    rctx.file("unused", "", executable = False)
    for name, tool in {
        "bun": rctx.attr._bun,
        "typescript": rctx.attr._typescript,
    }.items():
        build.append('alias(name = "%s", actual = "%s", visibility = ["//visibility:public"])' % (name, str(tool) if has_moves else ":unused"))

    if rctx.path("modules").exists:
        build.insert(0, 'load("@@//bazel/go:module_proxy.bzl", "go_module_proxy")')
        build.append('go_module_proxy(name = "modules", srcs = glob(["modules/*/go.sum"]), mode = "sums", visibility = ["//visibility:public"])')
    else:
        build.append('alias(name = "modules", actual = ":unused", visibility = ["//visibility:public"])')
    rctx.file("BUILD.bazel", "\n".join(build), executable = False)

def _project(rctx, environment):
    source = rctx.path(rctx.attr._source)
    rctx.watch(source)
    goroot = rctx.path(rctx.attr._sdk_root).dirname
    go = goroot.get_child("bin").get_child("go.exe" if rctx.os.name.startswith("windows") else "go")
    if rctx.os.name == "linux":
        arch = {
            "aarch64": "arm64",
            "amd64": "amd64",
            "arm64": "arm64",
            "x86_64": "amd64",
        }.get(rctx.os.arch)
        if arch:
            git = rctx.path(Label("@alpine_tools_linux_%s//:bin/git" % arch))
            rctx.watch(git)
            rctx.watch(Label("//bazel/tools:alpine-tools.lock.json"))
            environment["LEGION_REGISTRY_GIT"] = str(git)
    environment.update({
        "CGO_ENABLED": "0",
        "GOARCH": "",
        "GOENV": "off",
        "GOEXPERIMENT": "",
        "GOFLAGS": "",
        "GOOS": "",
        "GOPROXY": "off",
        "GOROOT": str(goroot),
        "GOSUMDB": "off",
        "GOTOOLCHAIN": "local",
        "GOWORK": "off",
    })
    result = rctx.execute([go, "run", source, rctx.workspace_root, rctx.path(".")], environment = environment, timeout = 600)
    if result.return_code != 0:
        fail("registry_inputs: %s" % result.stderr.strip())
    for path in result.stdout.splitlines():
        rctx.watch(rctx.path(path))

registry_inputs = repository_rule(
    implementation = _registry_inputs_impl,
    attrs = {
        "_bun": attr.label(default = "@bun//:bun"),
        "_sdk_root": attr.label(default = HOST_COMPATIBLE_SDK.same_package_label("ROOT"), allow_single_file = True),
        "_source": attr.label(default = "//tools/moves/internal/registryinputs:main.go", allow_single_file = True),
        "_typescript": attr.label(default = "//bazel/bun:typescript"),
    },
    doc = "Registry directory facts and, for new maps, complete base/head trees, patches_base commits, ordering logs and the go.sum and go.work.sum files naming the versions their module_merge folds can read.",
)

_HEAD_BAZEL = "registry_head_bazel"

_BAZEL_ROW = {"amd64": "bazel", "x86_64": "bazel", "aarch64": "bazel-aarch64", "arm64": "bazel-aarch64"}

_TREE_ROOTS = [
    ".bazelrc",
    ".bazelversion",
    "BUILD.bazel",
    "MODULE.bazel",
    "MODULE.bazel.lock",
    "REPO.bazel",
    "go.work",
    "go.work.sum",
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

def _read_head(rctx, workspace, head, name):
    path = workspace.get_child(name)
    if not path.exists:
        fail("%s: the head has no %s" % (_HEAD_BAZEL, name))
    rctx.watch(path)
    head[name] = rctx.read(path)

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

def _glob_placeholders(build):
    """A file that each glob pattern of the root BUILD.bazel matches, so that no glob of the tree is empty."""
    placeholders = []
    for part in build.split("glob(")[1:]:
        for pattern in part.split("]")[0].split('"')[1::2]:
            directory, _, last = pattern.rpartition("/")
            if not directory or "*" in directory:
                continue
            if last == "**":
                placeholders.append(directory + "/placeholder")
            elif "*" in last and "?" not in last and "[" not in last:
                placeholders.append(directory + "/" + ("placeholder" + last if last.startswith("*") else last).replace("*", ""))
    return placeholders

def _bazelrc_files(workspace, text):
    """The workspace files that an option value or an import of a .bazelrc names by its path."""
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
            if path and not path.startswith(("/", "@", "-")) and workspace.get_child(path).exists and not workspace.get_child(path).is_dir:
                paths.append(path)
    return paths

def _registry_head_tree(rctx, workspace, head):
    """Reads into head, and returns, the paths of the fixture's tree.

    They are _TREE_ROOTS, the go.mod and go.sum of each module go.work uses, each file that
    MODULE.bazel or a file it includes names by a label, such as an include, a patch or the .bzl
    of a use_repo_rule, each file that a load of a BUILD.bazel or .bzl file among them names, and
    each file that an option or an import of .bazelrc names by its path, such as a downloader
    config, so a label or a path the head adds reaches the tree with no edit here.
    """
    tree, queue = [], list(_TREE_ROOTS)
    for _ in range(10000):
        if not queue:
            break
        name = queue.pop(0)
        if name in tree:
            continue
        _read_head(rctx, workspace, head, name)
        tree.append(name)
        text = head[name]
        found = []
        if name == "go.work":
            found = _go_work_modules(text)
        elif name == "MODULE.bazel" or name.endswith(".MODULE.bazel"):
            found = [_label(name, s) for s in text.split('"')[1::2] if s.startswith("//")]
        elif name.endswith(".bzl") or name.endswith("BUILD.bazel"):
            for part in text.split("load(")[1:]:
                part = part.lstrip()
                if part.startswith('"'):
                    found.append(_label(name, part[1:].split('"', 1)[0]))
        elif name.endswith("bazelrc"):
            queue.extend([path for path in _bazelrc_files(workspace, text) if path not in tree and path not in queue])
        for path in found:
            if path and path not in tree and path not in queue and workspace.get_child(path).exists and not workspace.get_child(path).is_dir:
                queue.append(path)
    if queue:
        fail("%s: the tree's files do not end" % _HEAD_BAZEL)
    return tree

def _head_packages(rctx):
    """The head's packages, as @legion_workspace_packages lists them to the head's own BUILD files.

    The tree holds a BUILD file at each and at no other directory, so a macro of the root package
    that reads that list, such as private_name_tests, sees the head's packages in the tree, and a
    glob of a package stops at the head's package boundaries.
    """
    text = rctx.read(Label("@legion_workspace_packages//:packages.bzl"))
    fields = text.split('"')
    if not text.startswith("PACKAGES = [") or "\\" in text or len(fields) % 4 != 1:
        fail("%s: @legion_workspace_packages//:packages.bzl is not a list of (package, module) pairs of plain strings" % _HEAD_BAZEL)
    return fields[1::4]

def _registry_head_bazel_impl(rctx):
    workspace = rctx.path(rctx.attr._workspace).dirname
    head = {}
    _read_head(rctx, workspace, head, ".github/ci-tools.yaml")
    tree = _registry_head_tree(rctx, workspace, head)
    for name in tree:
        rctx.file("_tree/" + name, head[name], executable = False)

    markers = [package + "/BUILD.bazel" for package in _head_packages(rctx) if package and package + "/BUILD.bazel" not in tree]
    placeholders = sorted({name: True for name in _glob_placeholders(head["BUILD.bazel"]) if name not in tree})
    for name in markers + placeholders:
        rctx.file("_tree/" + name, "", executable = False)
    result = rctx.execute(["tar", "--sort=name", "--mtime=@0", "--owner=0", "--group=0", "--numeric-owner", "-cf", "tree.tar", "-C", "_tree"] + sorted(tree + markers + placeholders))
    if result.return_code != 0:
        fail("%s: tar: %s" % (_HEAD_BAZEL, result.stderr))
    rctx.delete("_tree")

    bazelversion = head[".bazelversion"].strip()
    ci_tools = head[".github/ci-tools.yaml"]
    cache = repository_cache(
        rctx,
        _HEAD_BAZEL,
        lock = json.decode(head["MODULE.bazel.lock"]),
        go_work = head["go.work"],
        bazelversion = bazelversion,
        ci_tools = ci_tools,
        archives = _EXTENSION_ARCHIVES + [_zig_archive(rctx)],
    )
    list_repository_cache(rctx, _HEAD_BAZEL)
    for name in tree:
        if name.endswith("go.sum") or name.endswith("go.work.sum"):
            rctx.file("sums/head/" + name, head[name], executable = False)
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
    attrs = {
        "_workspace": attr.label(default = "//:MODULE.bazel", allow_single_file = True),
    },
    doc = "The sealed nested Bazel of the checkout's module graph, and the tree of the head's files the bazel_format fixture runs it in: " +
          "tree.tar, with an empty BUILD.bazel at each package of the head that @legion_workspace_packages lists and the tree lacks; " +
          "the repository cache of each file MODULE.bazel.lock pins, and its listing, repository-cache.txt " +
          "(//tools/moves/internal/sealedbazel:repository_cache.bzl); the go.sum and go.work.sum files of go.work's modules and " +
          "the go.sum of the Gazelle module the lock selects, under sums/; and the Bazel of .bazelversion for this machine, held " +
          "to the digest of its .github/ci-tools.yaml row.",
)

def _gazelle_cache_resources(_os, _inputs):
    return {"cpu": 4, "memory": 2048}

def _registry_gazelle_cache_impl(ctx):
    disk_cache = ctx.actions.declare_directory(ctx.label.name + ".disk-cache")
    vendor = ctx.actions.declare_directory(ctx.label.name + ".vendor")
    args = ctx.actions.args()
    args.add_all([ctx.file.tree, ctx.file.bazel, ctx.file.repository_cache_listing])
    args.add_all([ctx.file.modules, disk_cache, vendor], expand_directories = False)
    ctx.actions.run(
        executable = ctx.executable._fill,
        arguments = [args],
        inputs = depset([ctx.file.tree, ctx.file.bazel, ctx.file.repository_cache_listing, ctx.file.modules], transitive = [ctx.attr.repository_cache.files]),
        outputs = [disk_cache, vendor],
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "RegistryGazelleCache",
        progress_message = "Filling the disk cache and vendor directory of the head's //:gazelle build for %{label}",
        resource_set = _gazelle_cache_resources,
    )
    return [
        DefaultInfo(files = depset([disk_cache, vendor])),
        OutputGroupInfo(disk_cache = depset([disk_cache]), vendor = depset([vendor])),
    ]

registry_gazelle_cache = rule(
    implementation = _registry_gazelle_cache_impl,
    attrs = {
        "bazel": attr.label(mandatory = True, allow_single_file = True, cfg = "exec", doc = "@registry_head_bazel//:bazel."),
        "modules": attr.label(mandatory = True, allow_single_file = True, doc = "The tree's Go module tree (go_module_proxy, mode sums)."),
        "repository_cache": attr.label(mandatory = True, doc = "@registry_head_bazel//:repository_cache."),
        "repository_cache_listing": attr.label(mandatory = True, allow_single_file = True, doc = "@registry_head_bazel//:repository-cache.txt."),
        "tree": attr.label(mandatory = True, allow_single_file = True, doc = "@registry_head_bazel//:tree.tar."),
        "_fill": attr.label(default = "//tools/moves/internal/gazellefill", executable = True, cfg = "exec"),
    },
    doc = "The disk cache of one build of //:gazelle by the sealed nested Bazel of @registry_head_bazel, on the tree of the head's files, and a vendor directory of the zig_config repository, whose fetch compiles its Zig launcher (tools/moves/internal/gazellefill), " +
          "so that registry_format_test's nested Bazel builds no Gazelle binary and compiles no Zig launcher. Output groups disk_cache and vendor hold one each. Its inputs are that Bazel, the tree, the repository cache and the module tree alone.",
)

def _registry_test_files_impl(ctx):
    return [DefaultInfo(files = depset(ctx.files.srcs))]

registry_test_files = rule(
    implementation = _registry_test_files_impl,
    attrs = {
        "registry": attr.label_list(allow_files = True, doc = "Map inputs the test selector tracks without putting working-tree maps in the runfiles."),
        "srcs": attr.label_list(allow_files = True),
    },
)
