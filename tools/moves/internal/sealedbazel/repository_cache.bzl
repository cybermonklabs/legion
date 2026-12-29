"""The repository cache of a sealed nested Bazel, made in a repository rule from a tree's pins.

repository_cache writes repository-cache/, a Bazel repository cache laid out as Bazel lays one out
(content_addressable/sha256/<sha256>/file), with each registry file the tree's MODULE.bazel.lock
names by its SHA-256, each module archive, patch and overlay its locked source.json names by
integrity, the Go SDKs its lock's facts name for this machine, the Bun binary its
.github/ci-tools.yaml pins for this machine, which its bun_toolchain reads from the cache by that
digest, _COVERAGE_TOOLS, and each archive the caller names that the tree's module extensions
download. A Bazel of the tree's .bazelversion given that cache, with its downloads off, fetches
every repository the tree's module graph names. list_repository_cache then writes
repository-cache.txt, the listing of its files.
"""

_BCR = "https://bcr.bazel.build/"
_GO_SDK = "@@rules_go+//go:extensions.bzl%go_sdk"

_BAZEL_VERSION = "8.9.0"
_COVERAGE_TOOLS = (
    "https://mirror.bazel.build/bazel_coverage_output_generator/releases/coverage_output_generator-v2.9.zip",
    "aab349130118497d86bc79e3f735f026d3c36e7d38529063e91da1c29cc2ea47",
)

_BUN_ARCH = {"amd64": "x64", "x86_64": "x64", "aarch64": "aarch64", "arm64": "aarch64"}

def _cache(sha256):
    return "repository-cache/content_addressable/sha256/%s/file" % sha256

def _download_integrity(rctx, urls, integrity):
    """Downloads urls held to integrity into the cache, and returns the file's SHA-256."""
    result = rctx.download(url = urls, output = "_download", integrity = integrity)
    if not rctx.path(_cache(result.sha256)).exists:
        rctx.download(url = "file://" + str(rctx.path("_download")), output = _cache(result.sha256), sha256 = result.sha256)
    rctx.delete("_download")
    return result.sha256

def _go_platform(rctx, what):
    arch = {"amd64": "amd64", "x86_64": "amd64", "aarch64": "arm64", "arm64": "arm64"}.get(rctx.os.arch)
    if not arch or rctx.os.name != "linux":
        fail("%s: no Go SDK pin for %s %s; the test runs on linux amd64 and arm64" % (what, rctx.os.name, rctx.os.arch))
    return "linux_" + arch

def ci_tools_row(what, ci_tools, name):
    """The fields of the row of a .github/ci-tools.yaml named name, which must have a version and a digest."""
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
        fail("%s: .github/ci-tools.yaml has no row %s with a version and a digest" % (what, name))
    return row

def repository_cache(rctx, what, lock, go_work, bazelversion, ci_tools, archives = []):
    """Writes the repository cache of one tree into rctx's repository/repository-cache.

    Args:
      rctx: the repository context.
      what: the caller's name, which each failure starts with.
      lock: the tree's MODULE.bazel.lock, decoded.
      go_work: the tree's go.work, or the root go.mod of a tree that has none, whose go line names the
        SDK the tree's go commands run.
      bazelversion: the tree's .bazelversion.
      ci_tools: the tree's .github/ci-tools.yaml.
      archives: (URL, SHA-256) pairs of the other files the tree's Bazel downloads, those its
        module extensions fetch by a digest the lock does not hold.

    Returns:
      A struct: go_sdk, the path under repository-cache/ of the SDK archive go_work names, and
      gazelle_sum, the go.sum of the Gazelle module the lock selects.
    """
    if bazelversion.strip() != _BAZEL_VERSION:
        fail("%s: the tree's .bazelversion is %s, and these pins are Bazel %s's" % (what, bazelversion.strip(), _BAZEL_VERSION))
    sources = []
    for url, sha256 in lock["registryFileHashes"].items():
        if sha256 == None:
            continue
        if not url.startswith(_BCR):
            fail("%s: the lock names a registry file outside %s: %s" % (what, _BCR, url))
        if not rctx.path(_cache(sha256)).exists:
            rctx.download(url = url, output = _cache(sha256), sha256 = sha256)
        if url.endswith("/source.json"):
            sources.append((url, sha256))
    gazelle = None
    for url, sha256 in sources:
        source = json.decode(rctx.read(_cache(sha256)))
        if source.get("type", "archive") != "archive":
            fail("%s: %s is a %s source, which this rule does not fetch" % (what, url, source.get("type")))
        archive = source["url"]
        urls = ["https://mirror.bazel.build/" + archive.removeprefix("https://"), archive] + source.get("mirror_urls", [])
        archive_sha256 = _download_integrity(rctx, urls, source["integrity"])
        base = url.removesuffix("/source.json")
        for kind in ["patches", "overlay"]:
            for name, integrity in source.get(kind, {}).items():
                _download_integrity(rctx, [base + "/" + kind + "/" + name], integrity)
        if url.startswith(_BCR + "modules/gazelle/"):
            gazelle = (_cache(archive_sha256), source.get("strip_prefix", ""))
    if not gazelle:
        fail("%s: the lock selects no gazelle module" % what)

    platform = _go_platform(rctx, what)
    go_version = [line.split(" ")[1] for line in go_work.splitlines() if line.startswith("go ")][0]
    sdks = lock.get("facts", {}).get(_GO_SDK, {})
    if platform not in sdks.get(go_version, {}):
        fail("%s: the lock pins no Go %s SDK for %s" % (what, go_version, platform))
    go_sdk = None
    for version, pins in sdks.items():
        if platform in pins:
            filename, sha256 = pins[platform]
            if not rctx.path(_cache(sha256)).exists:
                rctx.download(url = "https://dl.google.com/go/" + filename, output = _cache(sha256), sha256 = sha256)
            if version == go_version:
                go_sdk = _cache(sha256).removeprefix("repository-cache/")
    coverage_url, coverage_sha256 = _COVERAGE_TOOLS
    if not rctx.path(_cache(coverage_sha256)).exists:
        rctx.download(url = coverage_url, output = _cache(coverage_sha256), sha256 = coverage_sha256)
    for url, sha256 in archives:
        if not rctx.path(_cache(sha256)).exists:
            rctx.download(url = url, output = _cache(sha256), sha256 = sha256)

    bun = "bun-linux-" + _BUN_ARCH[rctx.os.arch]
    row = ci_tools_row(what, ci_tools, bun)
    if not rctx.path(_cache(row["digest"])).exists:
        rctx.download_and_extract(url = "https://github.com/oven-sh/bun/releases/download/bun-v%s/%s.zip" % (row["version"], bun), output = "_bun")
        rctx.download(url = "file://" + str(rctx.path("_bun/%s/bun" % bun)), output = _cache(row["digest"]), sha256 = row["digest"])
        rctx.delete("_bun")

    rctx.symlink(gazelle[0], "_gazelle.tar.gz")
    rctx.extract("_gazelle.tar.gz", output = "_gazelle", stripPrefix = gazelle[1])
    gazelle_sum = rctx.read("_gazelle/go.sum")
    rctx.delete("_gazelle")
    rctx.delete("_gazelle.tar.gz")
    return struct(go_sdk = go_sdk, gazelle_sum = gazelle_sum)

def list_repository_cache(rctx, what):
    """Writes repository-cache.txt, the sorted paths under repository-cache/ of its files."""
    listed = rctx.execute(["find", "content_addressable", "-type", "f"], working_directory = "repository-cache")
    if listed.return_code != 0:
        fail("%s: list the repository cache: %s" % (what, listed.stderr))
    rctx.file("repository-cache.txt", "\n".join(sorted(listed.stdout.splitlines())) + "\n", executable = False)

def go_module_tree(rctx, what, go_sdk, sums):
    """Writes modules/, a GOPROXY=file:// tree of each module version the go.sum and go.work.sum files under sums name, and its listing, modules.txt.

    bazel/go/module-proxy.sh downloads them in its sums mode with the Go SDK go_sdk names under
    repository-cache/, held to those sums, at fetch time, so that no build action of a sealed nested
    Bazel's inputs reads the network.
    """
    rctx.symlink("repository-cache/" + go_sdk, "_go-sdk.tar.gz")
    rctx.extract("_go-sdk.tar.gz", output = "_go-sdk")
    rctx.delete("_go-sdk.tar.gz")
    rctx.file("_tmp/.keep", "", executable = False)
    result = rctx.execute(
        [
            "bash",
            str(rctx.path(Label("//bazel/go:module-proxy.sh"))),
            str(rctx.path("_go-sdk/go/bin/go")),
            str(rctx.path(Label("//bazel/tools:go-module-pinned.sh"))),
            str(rctx.path(sums)),
            str(rctx.path("modules")),
            what,
            "sums",
        ],
        environment = {"PATH": "/usr/bin:/bin", "TMPDIR": str(rctx.path("_tmp"))},
        timeout = 3600,
    )
    rctx.delete("_go-sdk")
    rctx.delete("_tmp")
    if result.return_code != 0:
        fail("%s: bazel/go/module-proxy.sh in sums mode: %s" % (what, result.stderr))
    listed = rctx.execute(["find", ".", "-type", "f"], working_directory = "modules")
    if listed.return_code != 0:
        fail("%s: list the module tree: %s" % (what, listed.stderr))
    rctx.file("modules.txt", "\n".join(sorted([line.removeprefix("./") for line in listed.stdout.splitlines()])) + "\n", executable = False)
