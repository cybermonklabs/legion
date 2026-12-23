"""The registry test's comparison inputs, keyed on CI's selection, not the checkout tree."""

load("@go_host_compatible_sdk_label//:defs.bzl", "HOST_COMPATIBLE_SDK")
load("//tools/moves/internal/sealedbazel:repository_cache.bzl", "ci_tools_row", "list_repository_cache", "repository_cache")

_VARIABLES = ["LEGION_BASE_SHA", "CI_COMPARISON_KIND", "REGISTRY_MODE", "REGISTRY_HEAD_SHA"]

_WHAT = "registry_inputs"

# The .github/ci-tools.yaml row of the Bazel release for each machine rctx.os.arch names.
_BAZEL_ROW = {"amd64": "bazel", "x86_64": "bazel", "aarch64": "bazel-aarch64", "arm64": "bazel-aarch64"}

# The sealed nested Bazel's inputs, which only a comparison that adds a bazel_format map has.
_SEALED = ["bazel", "bazel_modules", "repository_cache", "repository_cache_listing"]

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

    proxied = False
    if rctx.path("modules").exists:
        proxied = True
        build.append('go_module_proxy(name = "modules", srcs = glob(["modules/*/go.sum"]), mode = "sums", visibility = ["//visibility:public"])')
    else:
        build.append('alias(name = "modules", actual = ":unused", visibility = ["//visibility:public"])')
    if rctx.path("bazel_format").exists:
        proxied = True
        _sealed_bazel(rctx)
        build.append("""\
alias(name = "bazel", actual = ":bin/bazel", visibility = ["//visibility:public"])
go_module_proxy(
    name = "bazel_modules",
    srcs = glob(["bazel_format/**/go.sum", "bazel_format/**/go.work.sum", "gazelle/*/go.sum"]),
    mode = "sums",
    visibility = ["//visibility:public"],
)
filegroup(name = "repository_cache", srcs = glob(["repository-cache/**"]) + ["repository-cache.txt"], visibility = ["//visibility:public"])
alias(name = "repository_cache_listing", actual = ":repository-cache.txt", visibility = ["//visibility:public"])""")
    else:
        for name in _SEALED:
            build.append('alias(name = "%s", actual = ":unused", visibility = ["//visibility:public"])' % name)
    if proxied:
        build.insert(0, 'load("@@//bazel/go:module_proxy.bzl", "go_module_proxy")')
    rctx.file("BUILD.bazel", "\n".join(build), executable = False)

def _sealed_bazel(rctx):
    """Makes the inputs of a nested Bazel that runs in each tree under bazel_format/ with no network.

    The projector writes there each head tree a bazel_format map runs Bazel in, with the files
    those inputs are made from. Into one repository cache and its listing go each tree's pinned
    files (repository_cache.bzl); gazelle/<tree>/go.sum is the go.sum of the Gazelle module the
    tree's lock selects, whose module versions, with those of the tree's sums files, :bazel_modules
    downloads; and bin/bazel is the Bazel of the trees' .bazelversion for this machine, held to the
    digest of its row of their .github/ci-tools.yaml.
    """
    rows = {}
    for tree in rctx.path("bazel_format").readdir():
        bazelversion = _tree_file(rctx, tree, ".bazelversion").strip()
        ci_tools = _tree_file(rctx, tree, ".github/ci-tools.yaml")

        # go.work's go line names the tree's Go SDK, as the root go.mod's does where it has none.
        cache = repository_cache(
            rctx,
            _WHAT,
            lock = json.decode(_tree_file(rctx, tree, "MODULE.bazel.lock")),
            go_work = _tree_file(rctx, tree, "go.work" if tree.get_child("go.work").exists else "go.mod"),
            bazelversion = bazelversion,
            ci_tools = ci_tools,
        )
        rctx.file("gazelle/%s/go.sum" % tree.basename, cache.gazelle_sum, executable = False)
        row = ci_tools_row(_WHAT, ci_tools, _BAZEL_ROW[rctx.os.arch])
        if row["version"] != bazelversion:
            fail("%s: the %s row of a head tree's .github/ci-tools.yaml is Bazel %s, and its .bazelversion is %s" % (_WHAT, _BAZEL_ROW[rctx.os.arch], row["version"], bazelversion))
        rows[row["digest"]] = row["primary"]
    if len(rows) != 1:
        fail("%s: the head trees of the bazel_format maps pin %d Bazel releases, and a comparison runs one: %s" % (_WHAT, len(rows), ", ".join(rows.values())))
    digest, url = rows.items()[0]
    rctx.download(url = url, output = "bin/bazel", sha256 = digest, executable = True)
    list_repository_cache(rctx, _WHAT)

def _tree_file(rctx, tree, name):
    path = tree.get_child(name)
    if not path.exists:
        fail("%s: a bazel_format map's head tree has no %s, which its nested Bazel reads" % (_WHAT, name))
    return rctx.read(path)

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
    doc = "Registry directory facts and, for new maps, complete base/head trees, patches_base commits, ordering logs, the go.sum and go.work.sum files naming the versions their module_merge folds can read, and the sealed nested Bazel each bazel_format map's head tree pins.",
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
