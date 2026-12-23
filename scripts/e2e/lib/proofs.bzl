"""The live proofs of scripts/e2e as Bazel tests, each entry script run whole on declared inputs.

daemon_proof_test makes one entry script that ends in lib/live-daemon-proof.sh's live_daemon_proof
a test: //bazel/sh:harness.sh runs the script from a copy of the target's runfiles, under
with-tools.sh (tool_harness_test); for a proof whose driver runs a program of the checkout under
bun (cli = True), //bazel/sh:checkout.sh runs it from with-tools.sh's source_tree copy of its
declared files, with the declared Bun install published in it. Run by hand, such a script builds
the daemon package's `-tags e2e` test binary, a nats-server and loopbackhost with the host go, and
reads the PostgreSQL LEGION_TEST_PG_DSN names. The target hands it each of those instead:

- the driver, //packages/daemon/internal/daemon:rig_binary, in LEGION_E2E_DRIVER;
- nats-server 2.15.4, the release packages/envoy pins and the lib builds, in LEGION_E2E_NATS_BIN;
- loopbackhost, which claims the broker's loopback address, in LEGION_E2E_LOOPBACKHOST;
- the Envoy commands its driver starts (the envoy argument), Bazel's builds in testbuild's
  LEGION_TEST_BUILD_* runfiles;
- Bazel's `legion`, in LEGION_E2E_LEGION_BINARY, for a driver that runs the operator's command
  (legion = True);
- a PostgreSQL server of the target's own (the postgres service, which sets LEGION_TEST_PG_DSN);
- the pinned jj, which the daemon's boot requires.

So the run builds nothing and reaches no network, and Bazel reuses a pass until an input changes.
The script still makes its own checks and prints its own PASS or FAIL line, as it does by hand.

fixture_proof_test makes one entry script that judges committed fixtures a test: it runs a judge
(consumer-lag-judge.sh, trees-in-flight-judge.sh) over scripts/e2e/testdata and needs jq alone.
"""

load("//bazel/tools:defs.bzl", "tool_harness_test", "with_tools_test")

_DRIVER = "//packages/daemon/internal/daemon:rig_binary"
_NATS_SERVER = "//bazel/tools:nats_server_2_15_4"
_LOOPBACKHOST = "//packages/envoy/internal/testnats/cmd/loopbackhost"

# testbuild's variable for each Envoy command a driver starts (packages/daemon/internal/testbuild).
_ENVOY_COMMANDS = {
    "LEGION_TEST_BUILD_DISPATCH": "//packages/envoy/cmd/dispatch:dispatch_test_plain",
    "LEGION_TEST_BUILD_FIXTUREBUCKETS": "//packages/envoy/internal/testnats/cmd/fixturebuckets:fixturebuckets_test_plain",
    "LEGION_TEST_BUILD_LISTENER": "//packages/envoy/cmd/listener:listener_test_plain",
}

# The Envoy commands each proof's driver starts (keys of _ENVOY_COMMANDS); a proof not listed starts none.
_DAEMON_PROOF_ENVOY = {
    "left-issue-reads.sh": ["LEGION_TEST_BUILD_DISPATCH"],
    "retro-after-close.sh": ["LEGION_TEST_BUILD_FIXTUREBUCKETS", "LEGION_TEST_BUILD_LISTENER"],
    "task-copies.sh": ["LEGION_TEST_BUILD_DISPATCH"],
}

# The `legion` a driver runs as the operator's command (buildProofLegion, LEGION_E2E_LEGION_BINARY).
_LEGION = "//packages/daemon/cmd/legion"
_PLUGINS = {
    "LEGION_E2E_PI_ENVOY": "//packages/pi-envoy:live_plugin",
    "LEGION_E2E_PI_LEGION": "//packages/pi-legion:live_plugin",
}

# What the `dispatch` command a driver runs under bun reads: its entry and the sources it imports,
# the workspace packages among them.
_DISPATCH_CLI = [
    "//packages/envoy-client:dispatch_cli",
    "//packages/envoy-client:srcs",
]

def _runfile(label):
    return "$(rlocationpath %s)" % label

def daemon_proof_test(script, size, deadline, envoy = [], cli = False, legion = False, tools = [], data = [], env = {}):
    """The entry script scripts/e2e/<script> as the test <its name less .sh, - as _>_test.

    A proof whose driver runs a program of the checkout under bun (cli) runs from the tree of its
    declared files that with-tools.sh makes (the source_tree tool), into which the declared Bun
    install is published (bun_checkout), by //bazel/sh:checkout.sh; every other proof runs from
    harness.sh's copy of its runfiles. Both trees are under TEST_TMPDIR.

    Args:
      script: the entry script's file name in scripts/e2e.
      size: the test's Bazel size.
      deadline: the hard outer deadline of the run, in seconds (deadline_test).
      envoy: the Envoy commands its driver starts, as keys of _ENVOY_COMMANDS; testbuild refuses
        any other the driver starts.
      cli: its driver runs the `dispatch` command, or another program of the checkout, under bun.
      legion: its driver runs the operator's `legion`.
      tools: tools beyond jj, and beyond bun, bun_checkout and source_tree for cli.
      data: files the script reads beyond lib/live-daemon-proof.sh's, and the CLI's for cli.
      env: variables beyond those that hand the run its inputs.
    """
    name = script[:-len(".sh")].replace("-", "_") + "_test"
    given = {variable: _runfile(_ENVOY_COMMANDS[variable]) for variable in envoy}
    given.update({
        "LEGION_E2E_DRIVER": _runfile(_DRIVER),
        "LEGION_E2E_LOOPBACKHOST": _runfile(_LOOPBACKHOST),
        "LEGION_E2E_NATS_BIN": _runfile(_NATS_SERVER),
        "LEGION_TEST_BUILD_BAZEL": "1",
    })
    declared = [
        _DRIVER,
        _LOOPBACKHOST,
        _NATS_SERVER,
        # The checkout's go.work, which the driver stats to find its root.
        "//:go.work",
        "//scripts/e2e/lib:reads_live_daemon_proof",
    ] + [_ENVOY_COMMANDS[variable] for variable in envoy]
    if legion:
        given["LEGION_E2E_LEGION_BINARY"] = _runfile(_LEGION)
        declared.append(_LEGION)
    given.update(env)
    if not cli:
        tool_harness_test(
            name = name,
            src = "e2e/" + script,
            size = size,
            deadline = deadline,
            data = declared + data,
            env = given,
            services = ["postgres"],
            tags = ["x86_64"] if "omp" in tools else [],
            tools = ["jj"] + tools,
        )
        return
    with_tools_test(
        name = name,
        test = "//bazel/sh:checkout.sh",
        args = ["scripts/e2e/" + script],
        size = size,
        deadline = deadline,
        data = ["e2e/" + script, "//:bazel_pins"] + declared + _DISPATCH_CLI + data,
        env = given,
        services = ["postgres"],
        tools = ["bun", "bun_checkout", "jj", "source_tree"] + [
            name
            for name in ["gh", "git", "tmux"]
            if name not in tools
        ] + tools,
    )

# The entry scripts whose proof needs the daemon, its broker and its database alone: each runs the
# fake runtime, with GitHub and every agent the driver's own stand-ins. Each is medium, under a
# 280 s deadline, but for the four whose uncached runs on the build cluster's 7-CPU pod took over
# 120 s (retro-after-close 124 s, parent-waits 181 to 207 s, left-issue-reads 213 s,
# production-check-look-id 257 to 310 s), which are large, under an 840 s deadline.
DAEMON_PROOFS = {
    "behind-entry-fence.sh": "medium",
    "child-adoption.sh": "medium",
    "conflict-accepting.sh": "medium",
    "conflict-merger.sh": "medium",
    "conflict-no-takeover.sh": "medium",
    "conflict-retro.sh": "medium",
    "held-merge-close.sh": "medium",
    "left-issue-reads.sh": "large",
    "merge-wait-readable.sh": "medium",
    "parent-waits.sh": "large",
    "phase-entry-converge.sh": "medium",
    "production-check-look-id.sh": "large",
    "retro-after-close.sh": "large",
    "sub-architect.sh": "medium",
    "task-copies.sh": "medium",
}

# The entry scripts whose driver also runs this checkout's `dispatch` command under bun, as a
# person or a session runs it, on a scratch Dispatch it starts: what each reads beyond the CLI's
# sources, whether it runs the operator's `legion`, the Envoy commands it starts beyond that
# Dispatch (_CLI_ENVOY), and its size where it is not medium.
CLI_PROOFS = {
    "experiment.sh": struct(legion = True),
    "forward-count-control.sh": struct(data = ["//packages/pi-legion:reads_live_proofs"]),
    # completion-head.ts and issue-branch-after-merge.ts read the plugin's daemon contract, which an
    # unpacked plugin takes from the contracts' released list (packages/contracts/src/daemon-contract.ts).
    "handoff-records.sh": struct(data = [
        "e2e/completion-head.ts",
        "//packages/contracts:daemon_api_fixtures",
        "//packages/pi-legion:package.json",
        "//packages/pi-shared:srcs",
    ]),
    "issue-branch-after-merge.sh": struct(data = [
        "e2e/issue-branch-after-merge.ts",
        "//packages/contracts:daemon_api_fixtures",
        "//packages/pi-legion:package.json",
        "//packages/pi-shared:srcs",
    ]),
    # It starts the Envoy listener beside its Dispatch (startSessionsListener).
    "left-session-claims.sh": struct(envoy = ["LEGION_TEST_BUILD_FIXTUREBUCKETS", "LEGION_TEST_BUILD_LISTENER"]),
    "owner-steps.sh": struct(),
    "plan-ratings.sh": struct(data = [
        "e2e/plan-ratings-read.sh",
        "//scripts/e2e/lib:dispatch-read.sh",
    ]),
    "plan-roles.sh": struct(),
    "register-gate-basis.sh": struct(data = ["//packages/pi-legion:reads_live_proofs"]),
    # register-gate-basis.sh's run across two projects, which runs that script.
    "register-gate-basis-across-projects.sh": struct(data = [
        "e2e/register-gate-basis.sh",
        "//packages/pi-legion:reads_live_proofs",
    ]),
    "review-head-relaunch.sh": struct(),
    "review-range.sh": struct(),
    "step-records.sh": struct(),
    "tasks.sh": struct(),
}

# The Envoy command every proof of CLI_PROOFS starts: its scratch Dispatch.
_CLI_ENVOY = ["LEGION_TEST_BUILD_DISPATCH"]

# The hard deadline of each size a proof takes, within its Bazel timeout.
_DEADLINES = {"large": 840, "medium": 280}

def fixture_proof_test(script, judges, fixtures, size, deadline):
    """The entry script scripts/e2e/<script>, over its judges and scripts/e2e/testdata/<fixtures>.

    Args:
      script: the entry script's file name in scripts/e2e.
      judges: the scripts of scripts/e2e it runs.
      fixtures: its directory of scripts/e2e/testdata.
      size: the test's Bazel size.
      deadline: the hard outer deadline of the run, in seconds (deadline_test).
    """
    tool_harness_test(
        name = script[:-len(".sh")].replace("-", "_") + "_test",
        src = "e2e/" + script,
        size = size,
        deadline = deadline,
        data = ["e2e/" + judge for judge in judges] + native.glob(["e2e/testdata/%s/**" % fixtures]),
        tools = ["jq"],
    )

def live_proofs():
    """Declares a test for each entry script of the lists above, and the two fixture judges."""
    for script, size in DAEMON_PROOFS.items():
        daemon_proof_test(
            script = script,
            size = size,
            deadline = _DEADLINES[size],
            envoy = _DAEMON_PROOF_ENVOY.get(script, []),
            tools = ["gh", "git", "tmux"],
        )
    for script, proof in CLI_PROOFS.items():
        size = getattr(proof, "size", "medium")
        daemon_proof_test(
            script = script,
            size = size,
            deadline = _DEADLINES[size],
            envoy = _CLI_ENVOY + getattr(proof, "envoy", []),
            cli = True,
            legion = getattr(proof, "legion", False),
            data = getattr(proof, "data", []),
        )
    for script in ["claim-compaction.sh", "late-completion.sh", "provider-error-retry.sh", "role-prompt-rule.sh"]:
        daemon_proof_test(
            script = script,
            size = "large",
            deadline = _DEADLINES["large"],
            envoy = _CLI_ENVOY if script == "late-completion.sh" else [],
            legion = True,
            tools = ["bun", "gh", "omp", "tmux"],
            data = _PLUGINS.values(),
            env = {key: _runfile(label) for key, label in _PLUGINS.items()},
        )
    daemon_proof_test(
        script = "plan-guidance.sh",
        size = "medium",
        deadline = _DEADLINES["medium"],
        envoy = _CLI_ENVOY,
        legion = True,
        tools = ["gh", "omp", "tmux"],
        data = ["//scripts/e2e/lib:process-tree.sh"],
    )
    for script in [
        "first-message-completion.sh",
        "first-message-failed-keep.sh",
        "first-message-lifecycle.sh",
        "first-message-phase.sh",
        "first-message-receipt.sh",
        "first-message-removed.sh",
        "first-message-revalidate.sh",
        "first-message-reviewer-wait.sh",
        "first-message-scope.sh",
        "first-message-stopped.sh",
        "first-message-suspension.sh",
        "first-message-unkept.sh",
        "live-rig-smoke.sh",
        "message-refused-rig.sh",
    ]:
        files = dict(_PLUGINS)
        files["LEGION_E2E_RIG_GRANTS"] = "//scripts:e2e/testdata/live-rig-grants.json"
        commands = [] if script == "message-refused-rig.sh" else ["LEGION_TEST_BUILD_DISPATCH"]
        if script.startswith("first-message-"):
            # startFirstMessageRig uses the checkout listener to authenticate Dispatch.
            commands.extend(["LEGION_TEST_BUILD_LISTENER", "LEGION_TEST_BUILD_FIXTUREBUCKETS"])
        else:
            files["LEGION_E2E_RELEASE_LISTENER"] = "@live_rig_listener_amd64//:envoy-listener"
        helpers = ["//scripts/e2e/lib:live-rig.sh", "//scripts/e2e/lib:process-tree.sh"]
        if script == "live-rig-smoke.sh":
            helpers.append("//scripts/e2e/lib:subreaper")
        daemon_proof_test(
            script = script,
            size = "large",
            deadline = _DEADLINES["large"],
            envoy = commands,
            legion = True,
            tools = ["bun", "gh", "omp", "tmux"],
            data = files.values() + helpers,
            env = {key: _runfile(label) for key, label in files.items()},
        )
    fixture_proof_test(
        script = "consumer-lag-judge-fixtures.sh",
        judges = ["consumer-lag-judge.sh", "consumer-lag-sample.sh"],
        fixtures = "consumer-lag",
        size = "small",
        deadline = 60,
    )
    fixture_proof_test(
        script = "trees-in-flight-judge-fixtures.sh",
        judges = ["trees-in-flight-judge.sh"],
        fixtures = "trees-in-flight",
        size = "small",
        deadline = 60,
    )
