"""The pinned inputs of the sealed native clock test, //tools/moves/cmd/legion-carry:native_clock_*_test.

The scenario carries the whole tree of cybermonklabs/legion#6877's head and builds it with that
tree's own Bazel, which reads no network in the test's sandbox. This repository holds what that
Bazel would otherwise fetch, each file held to a digest the fixture pins:

- fixture.tar: a bare git repository with the fixture commit alone, fetched at depth 1 and held to
  its tree, which the test fetches from as from any remote;
- repository-cache/ and its listing, repository-cache.txt: the fixture's repository cache
  (//tools/moves/internal/sealedbazel:repository_cache.bzl); go-sdk.txt names the SDK of the
  fixture's go.work among its files;
- sums/: the go.sum and go.work.sum files of the fixture's workspace and of the modules the
  root-module map folds, and the go.sum of the Gazelle module its lock selects, whose module
  versions go_module_proxy's sums mode downloads for the nested Bazel's go_repository rules and the
  carry's go mod tidy.
"""

load("//tools/moves/internal/sealedbazel:repository_cache.bzl", "list_repository_cache", "repository_cache")

_WHAT = "native clock inputs"
_URL = "https://github.com/cybermonklabs/legion.git"
_COMMIT = "e1d913cca477f8dc94e99aa99fec09691b0d4e78"
_TREE = "c087f3433b31a19255e02bfdd625106ca2c80292"

# The fixture's sums files: its workspace's and those of each module the root-module map folds
# (rootModuleMap in bazelformat_test.go).
_SUMS = [
    "go.work.sum",
    "packages/daemon/go.sum",
    "packages/envoy/go.sum",
    "packages/envoy/infra/go.sum",
    "scripts/nats-census/go.sum",
    "tools/go.sum",
]

def _git(rctx, git, *args):
    result = rctx.execute(
        [git, "-C", "fixture.git"] + list(args),
        environment = {"GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1", "GIT_TERMINAL_PROMPT": "0"},
        timeout = 1800,
    )
    if result.return_code != 0:
        fail("%s: git %s: %s" % (_WHAT, " ".join(args), result.stderr))
    return result.stdout

def _blob(rctx, git, path):
    return _git(rctx, git, "cat-file", "blob", "%s:%s" % (_COMMIT, path))

def _native_clock_inputs_impl(rctx):
    git = rctx.which("git")
    if not git:
        fail("%s: no git on PATH to fetch the fixture commit" % _WHAT)
    rctx.execute([git, "init", "-q", "--bare", "--template=", "fixture.git"])
    _git(rctx, git, "fetch", "-q", "--depth=1", "--no-tags", _URL, "%s:refs/heads/main" % _COMMIT)
    tree = _git(rctx, git, "rev-parse", _COMMIT + "^{tree}").strip()
    if tree != _TREE:
        fail("%s: commit %s has tree %s, not %s" % (_WHAT, _COMMIT, tree, _TREE))

    cache = repository_cache(
        rctx,
        _WHAT,
        lock = json.decode(_blob(rctx, git, "MODULE.bazel.lock")),
        go_work = _blob(rctx, git, "go.work"),
        bazelversion = _blob(rctx, git, ".bazelversion"),
        ci_tools = _blob(rctx, git, ".github/ci-tools.yaml"),
    )
    rctx.file("go-sdk.txt", cache.go_sdk + "\n", executable = False)
    list_repository_cache(rctx, _WHAT)
    for path in _SUMS:
        rctx.file("sums/fixture/" + path, _blob(rctx, git, path), executable = False)
    rctx.file("sums/gazelle/go.sum", cache.gazelle_sum, executable = False)

    # The test's action key holds fixture.tar's bytes, so its pack is made again from the objects
    # alone, on one thread with no bitmap: a fetch's own pack differs from one fetch to the next.
    _git(rctx, git, "-c", "pack.threads=1", "-c", "repack.writeBitmaps=false", "repack", "-a", "-d", "-f", "-q")
    result = rctx.execute(["tar", "--sort=name", "--mtime=@0", "--owner=0", "--group=0", "--numeric-owner", "-cf", "fixture.tar", "fixture.git"])
    if result.return_code != 0:
        fail("%s: tar: %s" % (_WHAT, result.stderr))
    rctx.delete("fixture.git")
    rctx.file("BUILD.bazel", """\
package(default_visibility = ["//visibility:public"])

exports_files([
    "fixture.tar",
    "go-sdk.txt",
    "repository-cache.txt",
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
    return rctx.repo_metadata(reproducible = True)

native_clock_inputs = repository_rule(
    implementation = _native_clock_inputs_impl,
    doc = "The fixture commit, the nested Bazel's repository cache and the Go sums of the sealed native clock test.",
)

def _native_clock_carry_resources(_os, _inputs):
    # The runner's whole memory in use while the action ran in sizing runs 51283349030 and
    # 51293273822 on an arm64 CI runner, 3,872 MB at most (the nested Bazel server leaves the
    # action's process tree), and a tenth more; and the four CPUs that the carry's nested build,
    # Gazelle and go commands use.
    return {"cpu": 4, "memory": 4259}

def _native_clock_carried_impl(ctx):
    out = ctx.actions.declare_file(ctx.label.name + ".tar")
    env = {"NATIVE_CLOCK_CARRIED_OUT": out.path}
    inputs = [ctx.attr.repository_cache.files]
    for variable, target in [
        ("LEGION_CARRY_BINARY", ctx.attr.legion_carry),
        ("LEGION_TEST_BUILDIFIER", ctx.attr.buildifier),
        ("LEGION_TEST_BUILDOZER", ctx.attr.buildozer),
        ("NATIVE_CLOCK_BAZEL", ctx.attr.bazel),
        ("NATIVE_CLOCK_FIXTURE", ctx.attr.fixture),
        ("NATIVE_CLOCK_GO_MODULES", ctx.attr.modules),
        ("NATIVE_CLOCK_GO_SDK", ctx.attr.go_sdk),
        ("NATIVE_CLOCK_REPOSITORY_CACHE", ctx.attr.repository_cache_listing),
    ]:
        files = target.files.to_list()
        if len(files) != 1:
            fail("native_clock_carried %s: %s gives %d files, not one" % (ctx.label, target.label, len(files)))
        env[variable] = files[0].path
        inputs.append(target.files)

    # The test runs programs from directories of its own, and Go runs no program that PATH finds
    # by a relative path, so it gets every path as one under the execution root.
    ctx.actions.run_shell(
        command = 'root=$PWD; export TEST_SRCDIR=$root PATH=$root/$1:/usr/bin:/bin NATIVE_CLOCK_CARRIED_OUT=$root/$NATIVE_CLOCK_CARRIED_OUT; exec "$root/$2" -test.paniconexit0 -test.run "^TestNativeClockBuild$" -test.v',
        arguments = [ctx.executable.git.dirname, ctx.executable.test.path],
        inputs = depset(transitive = inputs),
        tools = [ctx.attr.git[DefaultInfo].files_to_run, ctx.attr.test[DefaultInfo].files_to_run],
        outputs = [out],
        env = env,
        mnemonic = "NativeClockCarry",
        progress_message = "Applying the native clock scenario's maps to its fixture for %{label}",
        resource_set = _native_clock_carry_resources,
    )
    return [DefaultInfo(files = depset([out]))]

native_clock_carried = rule(
    implementation = _native_clock_carried_impl,
    attrs = {
        "bazel": attr.label(mandatory = True, allow_single_file = True, cfg = "exec", doc = "The Bazel of the fixture's .bazelversion."),
        "buildifier": attr.label(mandatory = True, executable = True, cfg = "exec"),
        "buildozer": attr.label(mandatory = True, executable = True, cfg = "exec"),
        "fixture": attr.label(mandatory = True, allow_single_file = True, doc = "@native_clock_inputs//:fixture.tar."),
        "git": attr.label(mandatory = True, executable = True, cfg = "exec"),
        "go_sdk": attr.label(mandatory = True, allow_single_file = True, doc = "@native_clock_inputs//:go-sdk.txt."),
        "legion_carry": attr.label(mandatory = True, executable = True, cfg = "exec"),
        "modules": attr.label(mandatory = True, doc = "The fixture's Go module tree (go_module_proxy, mode sums)."),
        "repository_cache": attr.label(mandatory = True, doc = "@native_clock_inputs//:repository_cache."),
        "repository_cache_listing": attr.label(mandatory = True, allow_single_file = True, doc = "@native_clock_inputs//:repository-cache.txt."),
        "test": attr.label(mandatory = True, executable = True, cfg = "exec", doc = "The Go test binary that holds TestNativeClockBuild."),
    },
    doc = "The carried fixture (nativeClockWriteCarried): TestNativeClockBuild run as one build action, which applies the scenario's maps to the fixture with the same sealed inputs as the native clock tests and writes the trees it makes.",
)
