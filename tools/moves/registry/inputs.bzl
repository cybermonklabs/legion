"""The registry test's inputs.

registry_inputs holds the comparison, keyed on CI's selection, not the checkout tree.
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
    workspace = rctx.path(rctx.attr._workspace).dirname
    if not environment.get("LEGION_BASE_SHA"):
        kind = environment.get("CI_COMPARISON_KIND")
        if kind != None and kind != "none":
            fail("registry_inputs: CI_COMPARISON_KIND must be none, got %r" % kind)
        rctx.file("comparison.json", '{"state": "%s"}\n' % ("none" if kind == "none" else "unset"), executable = False)
        rctx.file("trees.pack", "", executable = False)
    else:
        if "CI_COMPARISON_KIND" in environment:
            fail("registry_inputs: a run has either LEGION_BASE_SHA or CI_COMPARISON_KIND=none")
        _project(rctx, workspace, environment)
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

def _project(rctx, workspace, environment):
    source = rctx.path(rctx.attr._source)
    rctx.watch(source)
    rctx.watch(workspace.get_child(".git"))
    goroot = rctx.path(rctx.attr._sdk_root).dirname
    go = goroot.get_child("bin").get_child("go.exe" if rctx.os.name.startswith("windows") else "go")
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
    result = rctx.execute([go, "run", source, workspace, rctx.path(".")], environment = environment, timeout = 600)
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
        "_workspace": attr.label(default = "//:MODULE.bazel", allow_single_file = True),
    },
    doc = "Registry directory facts and, for new maps, complete base/head trees, patches_base commits, ordering logs and the go.sum and go.work.sum files naming the versions their module_merge folds can read.",
)

_HEAD_BAZEL = "registry_head_bazel"

# The .github/ci-tools.yaml row of the Bazel release for each machine rctx.os.arch names.
_BAZEL_ROW = {"amd64": "bazel", "x86_64": "bazel", "aarch64": "bazel-aarch64", "arm64": "bazel-aarch64"}

# The head's files that the bazel_format fixture's tree holds, as the head has them: what the
# nested Bazel reads to resolve the head's module graph, from go.work and the go.mod of each module
# go_deps reads, and to load and run its //:gazelle. A Bazel run offline on the tree names a file
# the tree lacks; this list holds each one such runs named.
_TREE_FILES = [
    ".bazelrc",
    ".bazelversion",
    "BUILD.bazel",
    "MODULE.bazel",
    "MODULE.bazel.lock",
    "REPO.bazel",
    "bazel/bun/defs.bzl",
    "bazel/ci_tools_excerpt.bzl",
    "bazel/go/defs.bzl",
    "bazel/go/inner_archive.bzl",
    "bazel/go/services.bzl",
    "bazel/go/srcs.bzl",
    "bazel/images/tags.bzl",
    "bazel/patches/rules_itest-hold-service-ports.patch",
    "bazel/patches/rules_itest-processstate-race.patch",
    "bazel/seaweedfs/collection.bzl",
    "bazel/sh/defs.bzl",
    "bazel/tools/defs.bzl",
    "go.work",
    "go.work.sum",
    "packages/daemon/go.mod",
    "packages/daemon/go.sum",
    "packages/daemon/stockgit/go.mod",
    "packages/envoy/go.mod",
    "packages/envoy/go.sum",
    "packages/envoy/infra/go.mod",
    "packages/envoy/infra/go.sum",
    "packages/envoy/source_checks.bzl",
    "packages/test-fixtures/sleep-rule/sleep_rule.bzl",
    "patches/rules_go-action-memory.patch",
    "patches/rules_go-sdk-test-srcs.patch",
    "tools/go.mod",
    "tools/go.sum",
]

# The packages that hold a file of _TREE_FILES other than the root, which the tree marks with an
# empty BUILD.bazel: a load or a label needs the package to exist, and the nested Bazel reads no
# target of it.
_TREE_PACKAGES = [
    "bazel",
    "bazel/bun",
    "bazel/go",
    "bazel/images",
    "bazel/patches",
    "bazel/seaweedfs",
    "bazel/sh",
    "bazel/tools",
    "packages/daemon",
    "packages/daemon/stockgit",
    "packages/envoy",
    "packages/envoy/infra",
    "packages/test-fixtures/sleep-rule",
    "patches",
    "tools",
]

# The files the tree holds empty, one for each glob of the root BUILD.bazel that must match a file
# for Bazel to load the package.
_TREE_PLACEHOLDERS = [
    ".dispatch/architecture/placeholder",
    ".github/docker/placeholder",
    ".github/pgvector-textsearch/placeholder",
    ".github/tar-build/placeholder",
    ".github/workflows/placeholder",
    "deploy/kubernetes/placeholder",
    "docs/kubernetes/placeholder.md",
    "docs/rollbacks/placeholder.md",
    "docs/rollbacks/sections/placeholder.md",
    "docs/testing/placeholder.md",
]

# The archive that the module extensions of the head's graph download while the nested Bazel
# loads //:gazelle, and that MODULE.bazel.lock names by no digest: bats-core, which the
# bats_toolchains repositories of bazel_lib and aspect_bazel_lib hold (BATS_CORE_VERSIONS in their
# lib/private/bats_toolchain.bzl), since Bazel loads every registered toolchain. A raise of either
# module that changes it fails the fixture offline, naming that repository.
_EXTENSION_ARCHIVES = [
    ("https://github.com/bats-core/bats-core/archive/v1.10.0.tar.gz", "a1a9f7875aa4b6a9480ca384d5865f1ccf1b0b1faead6b47aa47d79709a5c5fd"),
]

def _registry_head_bazel_impl(rctx):
    workspace = rctx.path(rctx.attr._workspace).dirname
    head = {}
    for name in _TREE_FILES + [".github/ci-tools.yaml"]:
        path = workspace.get_child(name)
        if not path.exists:
            fail("%s: the head has no %s" % (_HEAD_BAZEL, name))
        rctx.watch(path)
        head[name] = rctx.read(path)

    tree = list(_TREE_FILES)
    for name in tree:
        rctx.file("_tree/" + name, head[name], executable = False)
    for name in [package + "/BUILD.bazel" for package in _TREE_PACKAGES] + _TREE_PLACEHOLDERS:
        tree.append(name)
        rctx.file("_tree/" + name, "", executable = False)
    result = rctx.execute(["tar", "--sort=name", "--mtime=@0", "--owner=0", "--group=0", "--numeric-owner", "-cf", "tree.tar", "-C", "_tree"] + sorted(tree))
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
        archives = _EXTENSION_ARCHIVES,
    )
    list_repository_cache(rctx, _HEAD_BAZEL)
    for name in _TREE_FILES:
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
          "tree.tar; the repository cache of each file MODULE.bazel.lock pins, and its listing, repository-cache.txt " +
          "(//tools/moves/internal/sealedbazel:repository_cache.bzl); the go.sum and go.work.sum files of go.work's modules and " +
          "the go.sum of the Gazelle module the lock selects, under sums/; and the Bazel of .bazelversion for this machine, held " +
          "to the digest of its .github/ci-tools.yaml row.",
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
