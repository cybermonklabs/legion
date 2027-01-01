"""The pinned carried tree of the native clock proof (tools/moves/sealed-bazel.md, "Native clock proof").

native_clock_carried_tree holds the pinned output of the carry that
//tools/moves/cmd/legion-carry:native_clock_carried makes, whose packages main's graph builds.
native-clock-pin.sh writes the pins in this file. native_clock.bzl, whose rule makes
@native_clock_inputs, loads nothing of this file, so a new pin fetches @native_clock_carried again
and not @native_clock_inputs.

The tree resolves an apparent repository name through main's MODULE.bazel, which names only the Go
modules that main's own packages import. So the rule writes the canonical name of each Go module that
the tree's MODULE.bazel names into the tree's BUILD files: go_deps makes a repository for each module
that a go.mod of main requires, whether or not MODULE.bazel names it. A module that none requires any
more gets a package that fails, naming the module and the way to pin the tree again, and a line of
.native-clock-pin/absent.txt, which //tools/moves/cmd/legion-carry:native_clock_absent_test reports.
While a module is missing, every native_clock_build filegroup is empty, so nothing that the build or
the tests ask for loads that package, and only native_clock_absent_test fails.
"""

load(":native_clock_targets.bzl", "NATIVE_CLOCK_LEFT_OUT", "NATIVE_CLOCK_TARGETS")

_CARRIED_COMMIT = "d21ffe427b552d314871b0fbbd41f17ae9b45ccd"
_CARRIED_TREE = "b0b9e9dfc7f8505ea2fdbe8772a9b5d981f997f4"
_CARRIED_BASE_TREE = "8a61d869a8779d21ac64f85f15e7445e0ff81091"
_CARRIED_SHA256 = "2adc7d4df262de27ae2b68fe3252a0da839f90afc573ab3b6fa518da945647ab"

NATIVE_CLOCK_BUILD = "native_clock_build"

_ABSENT = ".native-clock-pin/absent"

_ABSENT_MESSAGE = (
    "The native clock proof builds a pinned older tree that imports the Go module of repository @%s, and no go.mod of this repository requires that module any more. " +
    "In the same pull request, take the import out of the tree in tools/moves/cmd/legion-carry/native_clock_compatibility.diff, " +
    "then move the pin in tools/moves/cmd/legion-carry/native_clock_carried.bzl (now commit %s) with " +
    "tools/moves/cmd/legion-carry/native-clock-pin.sh fixtures/native-clock-carried-<n>, where <n> is one more than the highest n that " +
    "git ls-remote origin 'refs/tags/fixtures/native-clock-carried-*' lists (tools/moves/sealed-bazel.md, \"Native clock proof\")."
)

def go_module_repos(module_bazel):
    """The repositories that a MODULE.bazel takes from Gazelle's go_deps with use_repo, one for each Go module it names."""
    repos = []
    for call in module_bazel.split("use_repo(")[1:]:
        args = call.partition(")")[0]
        if args.lstrip().startswith("go_deps,"):
            repos += args.split('"')[1::2]
    return repos

def name_go_modules(build, repos, supplied, go_deps):
    """A BUILD.bazel of the tree, with each label of a Go module resolved in main's graph.

    Args:
      build: the file's text.
      repos: the Go module repositories that the tree's MODULE.bazel names.
      supplied: those that main's go_deps makes.
      go_deps: the prefix of the canonical name of each repository of main's go_deps.

    Returns:
      The text, where a label of a repository in supplied has its canonical name, and any other label
      of a repository in repos names the package under _ABSENT that fails for it; and the
      repositories of the second kind. Labels that differ stay different: Bazel refuses a list that
      holds one label twice before it loads the package that fails.
    """
    parts, absent = build.split('"@'), {}
    named = parts[0]
    for part in parts[1:]:
        repo, _, rest = part.partition("//")
        if repo not in repos:
            named += '"@' + part
        elif repo in supplied:
            named += '"@@' + go_deps + part
        else:
            label, _, after = rest.partition('"')
            named += '"//%s/%s:%s"' % (_ABSENT, repo, label.replace(":", "=")) + after
            absent[repo] = None
    return named, absent.keys()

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
    rctx.file(".native-clock-pin/BUILD.bazel", 'exports_files(["absent.txt", "files.txt", "pin.txt"], visibility = ["//visibility:public"])\n', executable = False)

    go_deps = Label("@gazelle//:extensions.bzl").repo_name + "+go_deps+"
    supplied = rctx.read(Label("@@%sbazel_gazelle_go_repository_config//:WORKSPACE" % go_deps)).split('"')
    repos = go_module_repos(rctx.read("MODULE.bazel"))
    missing = {}
    for path in [line.partition("\t")[2] for line in listing.splitlines()]:
        if path.rpartition("/")[2] != "BUILD.bazel":
            continue
        build = rctx.read(path)
        named, absent = name_go_modules(build, repos, supplied, go_deps)
        if named != build:
            rctx.file(path, named, executable = False)
        for repo in absent:
            missing[repo] = _ABSENT_MESSAGE % (repo, _CARRIED_COMMIT)
    for repo in sorted(missing):
        rctx.file("%s/%s/BUILD.bazel" % (_ABSENT, repo), "fail(%r)\n" % missing[repo], executable = False)
    rctx.file(".native-clock-pin/absent.txt", "".join([missing[repo] + "\n" for repo in sorted(missing)]), executable = False)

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
        srcs = "" if missing else "".join(['        ":%s",\n' % name for name in sorted(names)])
        rctx.file(build, rctx.read(build) + '\nfilegroup(\n    name = "%s",\n    testonly = True,\n    srcs = [\n%s    ],\n    output_group = "compilation_outputs",\n    visibility = ["//visibility:public"],\n)\n' % (NATIVE_CLOCK_BUILD, srcs), executable = False)
    return rctx.repo_metadata(reproducible = True)

native_clock_carried_tree = repository_rule(
    implementation = _native_clock_carried_tree_impl,
    doc = "The pinned carried tree: the clock move's output commit of tag fixtures/native-clock-carried-<n> (tools/moves/cmd/legion-carry/native-clock-pin.sh), fetched as GitHub's archive of that commit, held to its SHA-256 and its tree. Its packages are main's graph's: main's toolchain and dependencies build them. Each package of a derived target gets a native_clock_build filegroup of their compiled archives, less the parts NATIVE_CLOCK_LEFT_OUT names, which compile their base's archive again; each filegroup is empty while absent.txt names a missing module. .native-clock-pin/ holds the pins, each file's mode and blob, and absent.txt, one line for each Go module that the tree imports and no go.mod of main requires.",
)
