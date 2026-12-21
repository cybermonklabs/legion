"""registry_history: the git history TestRegistryMoves reads, as a repository keyed by the commits
its run names.

A run names its mode and range in REGISTRY_MODE, REGISTRY_BASE_SHA and REGISTRY_HEAD_SHA, which
.github/scripts/ci-leg.sh exports to every Bazel command of a test leg, beside CI_COMPARISON_KIND
where the run has no base. The rule reads them, and GITHUB_ACTIONS, from Bazel's client
environment, so Bazel fetches the repository again whenever one of them changes, and the test's
environment holds none of them: a developer names a range the same way,
`REGISTRY_MODE=head REGISTRY_BASE_SHA=<commit> REGISTRY_HEAD_SHA=<commit> bazel test <target>`
(or --repo_env). A run with no mode outside GitHub Actions reads HEAD and origin/main, and the
repository is fetched again when the files git keeps them in change, and, where a colocated jj
workspace's @- is not git's HEAD, when jj next writes its working copy.

history.sh, beside this file, decides the state from those values and writes the repository:
  facts.json  the state (history, none, unset or unread), the reason for unset, the mode, the
              base and the head;
  repo/       under history, a git directory of the commits the check reads (history.sh says
              which), which the test copies and opens in place of the checkout;
and one target, :history, whose file is facts.json and whose runfiles hold repo/. The fetch never
fails on a state: a test that reads unset fails, naming the reason. Bazel keeps an unset as it
keeps any fetch, until one of the inputs above changes, so the reason of an unset whose cause is
in the checkout (a git read that failed, a commit or file the checkout lacks and cannot fetch)
ends with `bazel fetch --force --repo=@registry_history`, which reads the history again.
"""

_BUILD = """\
filegroup(
    name = "history",
    srcs = ["facts.json"],
    data = glob(["repo/**"], allow_empty = True),
    visibility = ["//visibility:public"],
)
"""

_INPUTS = ["REGISTRY_MODE", "REGISTRY_BASE_SHA", "REGISTRY_HEAD_SHA", "CI_COMPARISON_KIND", "GITHUB_ACTIONS"]

def _registry_history_impl(rctx):
    reader = rctx.path(rctx.attr._reader)
    rctx.watch(reader)
    arguments = ["bash", reader, rctx.path(rctx.attr._workspace).dirname, rctx.path(".")]
    for name in _INPUTS:
        value = rctx.getenv(name, None)
        if value != None:
            arguments.append("%s=%s" % (name, value))
    result = rctx.execute(arguments, timeout = 900)
    if result.return_code != 0:
        fail("registry_history: history.sh exited %d: %s" % (result.return_code, result.stderr.strip()))
    for line in result.stdout.splitlines():
        if line.startswith("watch "):
            rctx.watch(line[len("watch "):])
    rctx.file("BUILD.bazel", _BUILD, executable = False)

registry_history = repository_rule(
    implementation = _registry_history_impl,
    attrs = {
        "_reader": attr.label(default = "//tools/moves/registry:history.sh", allow_single_file = True),
        "_workspace": attr.label(default = "//:MODULE.bazel", allow_single_file = True),
    },
    doc = "The git history of the range REGISTRY_MODE, REGISTRY_BASE_SHA and REGISTRY_HEAD_SHA name, as the target :history.",
)
