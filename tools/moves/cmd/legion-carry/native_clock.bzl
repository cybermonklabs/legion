"""The pinned inputs of the sealed native clock test, //tools/moves/cmd/legion-carry:native_clock_*_test.

The scenario carries the whole tree of cybermonklabs/legion#6877's head and builds it with that
tree's own Bazel, which reads no network in the test's sandbox. This repository holds what that
Bazel would otherwise fetch, each file held to a digest the fixture pins:

- fixture.tar: a bare git repository with the fixture commit alone, fetched at depth 1 and held to
  its tree, which the test fetches from as from any remote;
- repository-cache/: a Bazel repository cache, laid out as Bazel lays one out
  (content_addressable/sha256/<sha256>/file), with each registry file the fixture's
  MODULE.bazel.lock names by its SHA-256, each module archive, patch and overlay its locked
  source.json names by integrity, the Go SDKs its lock's facts name for this machine, the Bun
  binary its .github/ci-tools.yaml pins for this machine, which its bun_toolchain reads from the
  cache by that digest, and _COVERAGE_TOOLS; repository-cache.txt lists its files, and go-sdk.txt
  names the SDK of the fixture's go.work among them;
- sums/: the go.sum and go.work.sum files of the fixture's workspace and of the modules the
  root-module map folds, and the go.sum of the Gazelle module its lock selects, whose module
  versions go_module_proxy's sums mode downloads for the nested Bazel's go_repository rules and the
  carry's go mod tidy.
"""

_URL = "https://github.com/cybermonklabs/legion.git"
_COMMIT = "e1d913cca477f8dc94e99aa99fec09691b0d4e78"
_TREE = "c087f3433b31a19255e02bfdd625106ca2c80292"
_BCR = "https://bcr.bazel.build/"
_GO_SDK = "@@rules_go+//go:extensions.bzl%go_sdk"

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

# The archive Bazel 8.9.0's own @remote_coverage_tools fetches (its embedded
# tools/test/extensions.bzl), which the scenario's query loads.
_COVERAGE_TOOLS = (
    "https://mirror.bazel.build/bazel_coverage_output_generator/releases/coverage_output_generator-v2.9.zip",
    "aab349130118497d86bc79e3f735f026d3c36e7d38529063e91da1c29cc2ea47",
)

# The machine names of the fixture's bun_toolchain (bazel/bun/repositories.bzl, _BUN_ARCH).
_BUN_ARCH = {"amd64": "x64", "x86_64": "x64", "aarch64": "aarch64", "arm64": "aarch64"}

def _cache(rctx, sha256):
    return "repository-cache/content_addressable/sha256/%s/file" % sha256

def _git(rctx, git, *args):
    result = rctx.execute(
        [git, "-C", "fixture.git"] + list(args),
        environment = {"GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1", "GIT_TERMINAL_PROMPT": "0"},
        timeout = 1800,
    )
    if result.return_code != 0:
        fail("native clock inputs: git %s: %s" % (" ".join(args), result.stderr))
    return result.stdout

def _download_integrity(rctx, urls, integrity):
    """Downloads urls held to integrity into the cache, and returns the file's SHA-256."""
    result = rctx.download(url = urls, output = "_download", integrity = integrity)
    if not rctx.path(_cache(rctx, result.sha256)).exists:
        rctx.download(url = "file://" + str(rctx.path("_download")), output = _cache(rctx, result.sha256), sha256 = result.sha256)
    rctx.delete("_download")
    return result.sha256

def _go_platform(rctx):
    arch = {"amd64": "amd64", "x86_64": "amd64", "aarch64": "arm64", "arm64": "arm64"}.get(rctx.os.arch)
    if not arch or rctx.os.name != "linux":
        fail("native clock inputs: no Go SDK pin for %s %s; the test runs on linux amd64 and arm64" % (rctx.os.name, rctx.os.arch))
    return "linux_" + arch

def _bun_row(ci_tools, name):
    """The version and digest of the row of the fixture's .github/ci-tools.yaml named name."""
    row, found = {}, False
    for line in ci_tools.splitlines():
        if line.startswith("  - name: "):
            if found:
                break
            found = line == "  - name: " + name
        elif found and line.startswith("    ") and ": " in line:
            key, value = line.strip().split(": ", 1)
            row[key] = value
    if not row.get("digest") or not row.get("version"):
        fail("native clock inputs: the fixture's .github/ci-tools.yaml has no row %s with a version and a digest" % name)
    return row

def _native_clock_inputs_impl(rctx):
    git = rctx.which("git")
    if not git:
        fail("native clock inputs: no git on PATH to fetch the fixture commit")
    rctx.execute([git, "init", "-q", "--bare", "fixture.git"])
    _git(rctx, git, "fetch", "-q", "--depth=1", "--no-tags", _URL, "%s:refs/heads/main" % _COMMIT)
    tree = _git(rctx, git, "rev-parse", _COMMIT + "^{tree}").strip()
    if tree != _TREE:
        fail("native clock inputs: commit %s has tree %s, not %s" % (_COMMIT, tree, _TREE))

    lock = json.decode(_git(rctx, git, "cat-file", "blob", _COMMIT + ":MODULE.bazel.lock"))
    sources = []
    for url, sha256 in lock["registryFileHashes"].items():
        if sha256 == None:
            continue
        if not url.startswith(_BCR):
            fail("native clock inputs: the lock names a registry file outside %s: %s" % (_BCR, url))
        if not rctx.path(_cache(rctx, sha256)).exists:
            rctx.download(url = url, output = _cache(rctx, sha256), sha256 = sha256)
        if url.endswith("/source.json"):
            sources.append((url, sha256))
    gazelle = None
    for url, sha256 in sources:
        source = json.decode(rctx.read(_cache(rctx, sha256)))
        if source.get("type", "archive") != "archive":
            fail("native clock inputs: %s is a %s source, which this rule does not fetch" % (url, source.get("type")))
        archive = source["url"]
        urls = ["https://mirror.bazel.build/" + archive.removeprefix("https://"), archive] + source.get("mirror_urls", [])
        archive_sha256 = _download_integrity(rctx, urls, source["integrity"])
        base = url.removesuffix("/source.json")
        for kind in ["patches", "overlay"]:
            for name, integrity in source.get(kind, {}).items():
                _download_integrity(rctx, [base + "/" + kind + "/" + name], integrity)
        if url.startswith(_BCR + "modules/gazelle/"):
            gazelle = (_cache(rctx, archive_sha256), source.get("strip_prefix", ""))

    # The SDK of each Go version the facts name, for this machine; go-sdk.txt names the one of the
    # fixture's go.work, which the carry's go commands run.
    platform = _go_platform(rctx)
    go_version = [line.split(" ")[1] for line in _git(rctx, git, "cat-file", "blob", _COMMIT + ":go.work").splitlines() if line.startswith("go ")][0]
    sdks = lock.get("facts", {}).get(_GO_SDK, {})
    if platform not in sdks.get(go_version, {}):
        fail("native clock inputs: the fixture's lock pins no Go %s SDK for %s" % (go_version, platform))
    for version, pins in sdks.items():
        if platform in pins:
            filename, sha256 = pins[platform]
            if not rctx.path(_cache(rctx, sha256)).exists:
                rctx.download(url = "https://dl.google.com/go/" + filename, output = _cache(rctx, sha256), sha256 = sha256)
            if version == go_version:
                rctx.file("go-sdk.txt", _cache(rctx, sha256).removeprefix("repository-cache/") + "\n", executable = False)
    coverage_url, coverage_sha256 = _COVERAGE_TOOLS
    rctx.download(url = coverage_url, output = _cache(rctx, coverage_sha256), sha256 = coverage_sha256)

    # The Bun binary, from its release, held to the row's digest.
    bun = "bun-linux-" + _BUN_ARCH[rctx.os.arch]
    row = _bun_row(_git(rctx, git, "cat-file", "blob", _COMMIT + ":.github/ci-tools.yaml"), bun)
    rctx.download_and_extract(url = "https://github.com/oven-sh/bun/releases/download/bun-v%s/%s.zip" % (row["version"], bun), output = "_bun")
    rctx.download(url = "file://" + str(rctx.path("_bun/%s/bun" % bun)), output = _cache(rctx, row["digest"]), sha256 = row["digest"])
    rctx.delete("_bun")

    for path in _SUMS:
        rctx.file("sums/fixture/" + path, _git(rctx, git, "cat-file", "blob", "%s:%s" % (_COMMIT, path)), executable = False)
    if not gazelle:
        fail("native clock inputs: the fixture's lock selects no gazelle module")
    rctx.symlink(gazelle[0], "_gazelle.tar.gz")
    rctx.extract("_gazelle.tar.gz", output = "_gazelle", stripPrefix = gazelle[1])
    rctx.file("sums/gazelle/go.sum", rctx.read("_gazelle/go.sum"), executable = False)
    rctx.delete("_gazelle")
    rctx.delete("_gazelle.tar.gz")

    _git(rctx, git, "repack", "-a", "-d", "-q")
    result = rctx.execute(["tar", "--sort=name", "--mtime=@0", "--owner=0", "--group=0", "--numeric-owner", "-cf", "fixture.tar", "fixture.git"])
    if result.return_code != 0:
        fail("native clock inputs: tar: " + result.stderr)
    rctx.delete("fixture.git")
    listed = rctx.execute(["find", "content_addressable", "-type", "f"], working_directory = "repository-cache")
    if listed.return_code != 0:
        fail("native clock inputs: list the repository cache: " + listed.stderr)
    rctx.file("repository-cache.txt", "\n".join(sorted(listed.stdout.splitlines())) + "\n", executable = False)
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
