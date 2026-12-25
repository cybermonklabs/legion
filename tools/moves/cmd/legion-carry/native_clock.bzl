"""The pinned inputs of the native clock proof (tools/moves/README.md, "Native clock proof").

native_clock_inputs holds what the action //tools/moves/cmd/legion-carry:native_clock_carried
needs to carry the whole tree of cybermonklabs/legion#6877's head and to check it with that tree's
own Bazel, which reads no network in the action's sandbox, each file held to a digest the fixture
pins:

- fixture.tar: a bare git repository with the fixture commit alone, fetched at depth 1 and held to
  its tree, which the action fetches from as from any remote;
- repository-cache/ and its listing, repository-cache.txt: the fixture's repository cache
  (//tools/moves/internal/sealedbazel:repository_cache.bzl); go-sdk.txt names the SDK of the
  fixture's go.work among its files;
- modules/ and its listing, modules.txt: the module tree of the go.sum and go.work.sum files of the
  fixture's workspace and of the modules the root-module map folds, and of the go.sum of the
  Gazelle module its lock selects, which the nested Bazel's go_repository rules and the carry's go
  mod tidy read (//tools/moves/internal/sealedbazel:repository_cache.bzl, go_module_tree).

native_clock_carried_tree holds the pinned output of that carry, whose packages main's graph builds.
"""

load("//tools/moves/internal/sealedbazel:repository_cache.bzl", "go_module_tree", "list_repository_cache", "repository_cache")

_WHAT = "native clock inputs"
_URL = "https://github.com/cybermonklabs/legion.git"
_COMMIT = "e1d913cca477f8dc94e99aa99fec09691b0d4e78"
_TREE = "c087f3433b31a19255e02bfdd625106ca2c80292"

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

def _buildozer_archive(rctx, lock):
    """The buildozer binary that `bazel mod tidy` downloads for this machine, from the pins of the buildozer module the lock selects."""
    modules = sorted([
        (tuple([int(part) for part in url.split("/")[-2].split(".")]), url)
        for url in lock["registryFileHashes"]
        if url.startswith("https://bcr.bazel.build/modules/buildozer/") and url.endswith("/MODULE.bazel")
    ])
    if not modules:
        fail("%s: the lock names no buildozer module" % _WHAT)
    url = modules[-1][1]
    rctx.download(url = url, sha256 = lock["registryFileHashes"][url], output = "buildozer.MODULE.bazel")
    pins = rctx.read("buildozer.MODULE.bazel").partition("buildozer_binary.buildozer(")[2]
    rctx.delete("buildozer.MODULE.bazel")
    arch = {"aarch64": "arm64", "amd64": "amd64", "arm64": "arm64", "x86_64": "amd64"}[rctx.os.arch]
    sha256 = pins.partition('"linux-%s": "' % arch)[2].partition('"')[0]
    version = pins.partition('version = "')[2].partition('"')[0]
    if not sha256 or not version:
        fail("%s: %s pins no linux-%s buildozer binary" % (_WHAT, url, arch))
    return ("https://github.com/bazelbuild/buildtools/releases/download/v%s/buildozer-linux-%s" % (version, arch), sha256)

def _native_clock_inputs_impl(rctx):
    git = rctx.which("git")
    if not git:
        fail("%s: no git on PATH to fetch the fixture commit" % _WHAT)
    rctx.execute([git, "init", "-q", "--bare", "--template=", "fixture.git"])
    _git(rctx, git, "fetch", "-q", "--depth=1", "--no-tags", _URL, "%s:refs/heads/main" % _COMMIT)
    tree = _git(rctx, git, "rev-parse", _COMMIT + "^{tree}").strip()
    if tree != _TREE:
        fail("%s: commit %s has tree %s, not %s" % (_WHAT, _COMMIT, tree, _TREE))

    lock = json.decode(_blob(rctx, git, "MODULE.bazel.lock"))
    cache = repository_cache(
        rctx,
        _WHAT,
        lock = lock,
        go_work = _blob(rctx, git, "go.work"),
        bazelversion = _blob(rctx, git, ".bazelversion"),
        ci_tools = _blob(rctx, git, ".github/ci-tools.yaml"),
        archives = [_buildozer_archive(rctx, lock)],
    )
    rctx.file("go-sdk.txt", cache.go_sdk + "\n", executable = False)
    list_repository_cache(rctx, _WHAT)
    for path in _SUMS:
        rctx.file("sums/fixture/" + path, _blob(rctx, git, path), executable = False)
    patch = rctx.read(Label("//tools/moves/cmd/legion-carry:native_clock_compatibility.diff"))
    if patch:
        rctx.file("compatibility.diff", patch, executable = False)
        result = rctx.execute([git, "apply", "--directory=sums/fixture"] + ["--include=sums/fixture/" + path for path in _SUMS] + ["compatibility.diff"], environment = {"GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1"})
        if result.return_code != 0:
            fail("%s: git apply the compatibility patch to the sums: %s" % (_WHAT, result.stderr))
        rctx.delete("compatibility.diff")
    rctx.file("sums/gazelle/go.sum", cache.gazelle_sum, executable = False)
    go_module_tree(rctx, _WHAT, cache.go_sdk, "sums")
    rctx.delete("sums")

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
    "modules.txt",
    "repository-cache.txt",
])

filegroup(
    name = "repository_cache",
    srcs = glob(["repository-cache/**"]) + ["repository-cache.txt"],
)

filegroup(
    name = "modules",
    srcs = glob(["modules/**"]) + ["modules.txt"],
)
""", executable = False)
    return rctx.repo_metadata(reproducible = True)

native_clock_inputs = repository_rule(
    implementation = _native_clock_inputs_impl,
    doc = "The fixture commit, the nested Bazel's repository cache and the Go module tree of the sealed native clock test.",
)

def _native_clock_carry_resources(_os, _inputs):
    return {"cpu": 2, "memory": 2400}

def _native_clock_carried_impl(ctx):
    out = ctx.actions.declare_file(ctx.label.name + ".tar")
    results = ctx.actions.declare_file(ctx.label.name + ".results.json")
    env = {"NATIVE_CLOCK_CARRIED_OUT": out.path, "NATIVE_CLOCK_RESULTS_OUT": results.path}
    inputs = [ctx.attr.repository_cache.files, ctx.attr.modules.files]
    for variable, target in [
        ("LEGION_CARRY_BINARY", ctx.attr.legion_carry),
        ("LEGION_TEST_BUILDIFIER", ctx.attr.buildifier),
        ("LEGION_TEST_BUILDOZER", ctx.attr.buildozer),
        ("NATIVE_CLOCK_BAZEL", ctx.attr.bazel),
        ("NATIVE_CLOCK_COMPATIBILITY", ctx.attr.compatibility),
        ("NATIVE_CLOCK_FIXTURE", ctx.attr.fixture),
        ("NATIVE_CLOCK_GO_MODULES", ctx.attr.modules_listing),
        ("NATIVE_CLOCK_GO_SDK", ctx.attr.go_sdk),
        ("NATIVE_CLOCK_REPOSITORY_CACHE", ctx.attr.repository_cache_listing),
    ]:
        files = target.files.to_list()
        if len(files) != 1:
            fail("native_clock_carried %s: %s gives %d files, not one" % (ctx.label, target.label, len(files)))
        env[variable] = files[0].path
        inputs.append(target.files)

    ctx.actions.run_shell(
        command = 'root=$PWD; export TEST_SRCDIR=$root PATH=$root/$1:/usr/bin:/bin NATIVE_CLOCK_CARRIED_OUT=$root/$NATIVE_CLOCK_CARRIED_OUT NATIVE_CLOCK_RESULTS_OUT=$root/$NATIVE_CLOCK_RESULTS_OUT; exec "$root/$2" -test.paniconexit0 -test.run "^TestNativeClockCarry$" -test.v',
        arguments = [ctx.executable.git.dirname, ctx.executable.test.path],
        inputs = depset(transitive = inputs),
        tools = [ctx.attr.git[DefaultInfo].files_to_run, ctx.attr.test[DefaultInfo].files_to_run],
        outputs = [out, results],
        env = env,
        mnemonic = "NativeClockCarry",
        progress_message = "Carrying the native clock scenario's fixture and checking it in its own module graph for %{label}",
        resource_set = _native_clock_carry_resources,
    )
    return [
        DefaultInfo(files = depset([out, results])),
        OutputGroupInfo(carried = depset([out]), results = depset([results])),
    ]

native_clock_carried = rule(
    implementation = _native_clock_carried_impl,
    attrs = {
        "bazel": attr.label(mandatory = True, allow_single_file = True, cfg = "exec", doc = "The Bazel of the fixture's .bazelversion."),
        "buildifier": attr.label(mandatory = True, executable = True, cfg = "exec"),
        "buildozer": attr.label(mandatory = True, executable = True, cfg = "exec"),
        "compatibility": attr.label(mandatory = True, allow_single_file = True, doc = "The patch the action applies to the fixture before the carry, so that main's toolchain and dependencies still build its code."),
        "fixture": attr.label(mandatory = True, allow_single_file = True, doc = "@native_clock_inputs//:fixture.tar."),
        "git": attr.label(mandatory = True, executable = True, cfg = "exec"),
        "go_sdk": attr.label(mandatory = True, allow_single_file = True, doc = "@native_clock_inputs//:go-sdk.txt."),
        "legion_carry": attr.label(mandatory = True, executable = True, cfg = "exec"),
        "modules": attr.label(mandatory = True, doc = "@native_clock_inputs//:modules."),
        "modules_listing": attr.label(mandatory = True, allow_single_file = True, doc = "@native_clock_inputs//:modules.txt."),
        "repository_cache": attr.label(mandatory = True, doc = "@native_clock_inputs//:repository_cache."),
        "repository_cache_listing": attr.label(mandatory = True, allow_single_file = True, doc = "@native_clock_inputs//:repository-cache.txt."),
        "test": attr.label(mandatory = True, executable = True, cfg = "exec", doc = "The Go test binary that holds TestNativeClockCarry."),
    },
    doc = "NativeClockCarry: TestNativeClockCarry run as one build action. In the fixture's own module graph, it applies the scenario's maps with the built legion-carry, writes the trees it makes (.tar) and the results of the checks it runs there (.results.json), which the small tests of nativeclock_test.go read.",
)

_MEASURE_SALT = ""
_MEASURE_LEAVE_OUT = ["//packages/envoy/cmd/cipher:cipher_alone_test", "//packages/envoy/cmd/cipher:cipher_backend_count_test", "//packages/envoy/cmd/dispatch:dispatch_alone_test", "//packages/envoy/cmd/listener:listener_group1_test", "//packages/envoy/internal/bus:bus_norace_test", "//packages/envoy/internal/cipher/api:api_backend_count_test", "//packages/envoy/internal/cipher/natscallout:natscallout_alone_test", "//packages/envoy/internal/cipher/secretstore/gcp:gcp_alone_test", "//packages/envoy/internal/cistore:cistore_alone_test", "//packages/envoy/internal/dispatch/api:api_alone_test", "//packages/envoy/internal/dispatch/api:api_claim_model_test", "//packages/envoy/internal/dispatch/api:api_group1_test", "//packages/envoy/internal/dispatch/api:api_group2_test", "//packages/envoy/internal/dispatch/api:api_norace_test", "//packages/envoy/internal/dispatch/api:api_pg_stat_test", "//packages/envoy/internal/dispatch/api:api_repository_walk_test", "//packages/envoy/internal/dispatch/api:api_source_guards_test", "//packages/envoy/internal/dispatch/architecture:architecture_alone_test", "//packages/envoy/internal/dispatch/delivery:delivery_alone_test", "//packages/envoy/internal/dispatch/docs:docs_alone_test", "//packages/envoy/internal/dispatch/docs:docs_group1_test", "//packages/envoy/internal/dispatch/docs:docs_group2_test", "//packages/envoy/internal/dispatch/docs:docs_norace_test", "//packages/envoy/internal/dispatch/duty:duty_alone_test", "//packages/envoy/internal/dispatch/embedqueue:embedqueue_alone_test", "//packages/envoy/internal/dispatch/outbox:outbox_alone_test", "//packages/envoy/internal/dispatch/pmdoc:pmdoc_tables_noinline_test", "//packages/envoy/internal/dispatch/pmdoc:pmdoc_web_fixture_test", "//packages/envoy/internal/dispatch/store/storetest:storetest_alone_test", "//packages/envoy/internal/dispatch/store:store_group1_test", "//packages/envoy/internal/dispatch/textversions:textversions_alone_test", "//packages/envoy/internal/legionagents:legionagents_alone_test", "//packages/envoy/internal/pglisten:pglisten_alone_test", "//packages/envoy/loadtest:loadtest_alone_test"]

_CARRIED_COMMIT = "06f89965696d51632c898aab68b27afde1503cd6"
_CARRIED_TREE = "5a89685e78dc3b0c2e44ab9eeca4b18075ef4d27"
_CARRIED_BASE_TREE = "08584a351dd2aedb6dcf90b0a0d10b9a31056664"
_CARRIED_SHA256 = "ce13f2b069e61200aeeffc5ae1dec698666beb7fff8fc481b1408eb12c29343e"

def _git_env():
    return {"GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1", "GIT_TERMINAL_PROMPT": "0"}

def _native_clock_carried_tree_impl(rctx):
    what = "native clock carried tree"
    rctx.download_and_extract(
        url = "https://github.com/cybermonklabs/legion/archive/%s.tar.gz" % _CARRIED_COMMIT,
        sha256 = _CARRIED_SHA256,
        stripPrefix = "legion-" + _CARRIED_COMMIT,
    )
    git = rctx.which("git")
    if not git:
        fail("%s: no git on PATH to check the tree of %s" % (what, _CARRIED_COMMIT))
    check = [git, "--git-dir=.native-clock-pin.git", "--work-tree=.", "-c", "core.autocrlf=false"]
    listing = ""
    for args in [["init", "-q"], ["add", "-A", "-f", "--", ".", ":(exclude).native-clock-pin.git"], ["write-tree"], ["ls-files", "-s"]]:
        result = rctx.execute(check + args, environment = _git_env(), timeout = 1800)
        if result.return_code != 0:
            fail("%s: git %s: %s" % (what, " ".join(args), result.stderr))
        if args[0] == "write-tree" and result.stdout.strip() != _CARRIED_TREE:
            fail("%s: the archive of %s holds tree %s, not %s" % (what, _CARRIED_COMMIT, result.stdout.strip(), _CARRIED_TREE))
        listing = result.stdout
    rctx.delete(".native-clock-pin.git")
    rctx.file(".native-clock-pin/files.txt", listing, executable = False)
    rctx.file(".native-clock-pin/pin.txt", "commit %s\nbase_tree %s\nhead_tree %s\n" % (_CARRIED_COMMIT, _CARRIED_BASE_TREE, _CARRIED_TREE), executable = False)
    rctx.file(".native-clock-pin/BUILD.bazel", 'exports_files(["files.txt", "pin.txt"], visibility = ["//visibility:public"])\n', executable = False)

    by_package = {}
    for label in rctx.read(Label("//tools/moves/cmd/legion-carry:native_clock_targets.bzl")).split('"'):
        if label.startswith("@native_clock_carried//"):
            package, _, name = label.removeprefix("@native_clock_carried//").partition(":")
            if "//%s:%s" % (package, name) not in _MEASURE_LEAVE_OUT:
                by_package.setdefault(package, []).append(name)
    for package, names in by_package.items():
        build = rctx.path(package + "/BUILD.bazel" if package else "BUILD.bazel")
        if not build.exists:
            fail("%s: the derived targets name package //%s, which has no BUILD.bazel" % (what, package))
        srcs = "".join(['        ":%s",\n' % name for name in sorted(names)])
        rctx.file(build, rctx.read(build) + '\nfilegroup(\n    name = "%s",\n    testonly = True,\n    srcs = [\n%s    ],\n    output_group = "compilation_outputs",\n    visibility = ["//visibility:public"],\n)\n' % (NATIVE_CLOCK_BUILD, srcs), executable = False)
    if _MEASURE_SALT:
        result = rctx.execute(["find", ".", "-name", "*.go", "-type", "f", "-exec", "sed", "-i", "$a // measurement " + _MEASURE_SALT, "{}", "+"], timeout = 1800)
        if result.return_code != 0:
            fail("%s: salting the Go files: %s" % (what, result.stderr))
    return rctx.repo_metadata(reproducible = True)

NATIVE_CLOCK_BUILD = "native_clock_build"

native_clock_carried_tree = repository_rule(
    implementation = _native_clock_carried_tree_impl,
    doc = "The pinned carried tree: the clock move's output commit of tag fixtures/native-clock-carried-<n> (tools/moves/cmd/legion-carry/native-clock-pin.sh), fetched as GitHub's archive of that commit, held to its SHA-256 and its tree. Its packages are main's graph's: main's toolchain and dependencies build them. .native-clock-pin/ holds the pins and each file's mode and blob.",
)
