"""The pinned carried tree of the native clock proof (tools/moves/README.md, "Native clock proof").

native_clock_carried_tree holds the pinned output of the carry that
//tools/moves/cmd/legion-carry:native_clock_carried makes, whose packages main's graph builds.
native-clock-pin.sh writes the pins in this file. native_clock.bzl, whose rule makes
@native_clock_inputs, loads nothing of this file, so a new pin fetches @native_clock_carried again
and not @native_clock_inputs.

The tree resolves a Go module by the names that main's MODULE.bazel gives it. _CANONICALLY_NAMED lists, by file,
the modules that the tree imports and main no longer does: the rule writes their canonical names there, which need
no entry in MODULE.bazel.
"""

load(":native_clock_targets.bzl", "NATIVE_CLOCK_LEFT_OUT", "NATIVE_CLOCK_TARGETS")

_CARRIED_COMMIT = "06f89965696d51632c898aab68b27afde1503cd6"
_CARRIED_TREE = "5a89685e78dc3b0c2e44ab9eeca4b18075ef4d27"
_CARRIED_BASE_TREE = "08584a351dd2aedb6dcf90b0a0d10b9a31056664"
_CARRIED_SHA256 = "ce13f2b069e61200aeeffc5ae1dec698666beb7fff8fc481b1408eb12c29343e"

NATIVE_CLOCK_BUILD = "native_clock_build"

_CANONICALLY_NAMED = {"packages/envoy/internal/testnats/BUILD.bazel": ["com_github_docker_go_connections"]}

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

    go_deps = Label("@com_github_nats_io_nats_go//:nats_go").repo_name.removesuffix("com_github_nats_io_nats_go")
    for path, repos in _CANONICALLY_NAMED.items():
        content = rctx.read(path)
        for repo in repos:
            named = '"@%s//' % repo
            if named not in content:
                fail("%s: %s names no @%s" % (what, path, repo))
            content = content.replace(named, '"@@%s%s//' % (go_deps, repo))
        rctx.file(path, content, executable = False)

    by_package = {}
    for label in NATIVE_CLOCK_TARGETS:
        if label in NATIVE_CLOCK_LEFT_OUT:
            continue
        package, _, name = label.removeprefix("@native_clock_carried//").partition(":")
        by_package.setdefault(package, []).append(name)
    for package, names in by_package.items():
        build = rctx.path(package + "/BUILD.bazel" if package else "BUILD.bazel")
        if not build.exists:
            fail("%s: the derived targets name package //%s, which has no BUILD.bazel" % (what, package))
        srcs = "".join(['        ":%s",\n' % name for name in sorted(names)])
        rctx.file(build, rctx.read(build) + '\nfilegroup(\n    name = "%s",\n    testonly = True,\n    srcs = [\n%s    ],\n    output_group = "compilation_outputs",\n    visibility = ["//visibility:public"],\n)\n' % (NATIVE_CLOCK_BUILD, srcs), executable = False)
    return rctx.repo_metadata(reproducible = True)

native_clock_carried_tree = repository_rule(
    implementation = _native_clock_carried_tree_impl,
    doc = "The pinned carried tree: the clock move's output commit of tag fixtures/native-clock-carried-<n> (tools/moves/cmd/legion-carry/native-clock-pin.sh), fetched as GitHub's archive of that commit, held to its SHA-256 and its tree. Its packages are main's graph's: main's toolchain and dependencies build them. Each package of a derived target gets a native_clock_build filegroup of their compiled archives, less the parts NATIVE_CLOCK_LEFT_OUT names, which compile their base's archive again. .native-clock-pin/ holds the pins and each file's mode and blob.",
)
