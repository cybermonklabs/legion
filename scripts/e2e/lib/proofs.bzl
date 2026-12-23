"""The live proofs of scripts/e2e as Bazel tests, each entry script run whole on declared inputs.

daemon_proof_test makes one entry script that ends in lib/live-daemon-proof.sh's live_daemon_proof
a test: //bazel/sh:harness.sh runs the script from a copy of the target's runfiles, under
with-tools.sh (tool_harness_test). Run by hand, such a script builds the daemon package's
`-tags e2e` test binary, a nats-server and loopbackhost with the host go, and reads the PostgreSQL
LEGION_TEST_PG_DSN names. The target hands it each of those instead:

- the driver, //packages/daemon/internal/daemon:rig_binary, in LEGION_E2E_DRIVER;
- nats-server 2.15.4, the release packages/envoy pins and the lib builds, in LEGION_E2E_NATS_BIN;
- loopbackhost, which claims the broker's loopback address, in LEGION_E2E_LOOPBACKHOST;
- the Envoy commands its driver starts (_DAEMON_PROOF_ENVOY), Bazel's builds in testbuild's
  LEGION_TEST_BUILD_* runfiles;
- a PostgreSQL server of the target's own (the postgres service, which sets LEGION_TEST_PG_DSN);
- the pinned jj, which the daemon's boot requires.

So the run builds nothing and reaches no network, and Bazel reuses a pass until an input changes.
The script still makes its own checks and prints its own PASS or FAIL line, as it does by hand.

fixture_proof_test makes one entry script that judges committed fixtures a test: it runs a judge
(consumer-lag-judge.sh, trees-in-flight-judge.sh) over scripts/e2e/testdata and needs jq alone.
"""

load("@dispatch_build_pins//:pins.bzl", "PINS")
load("//bazel/tools:defs.bzl", "tool_harness_test", "with_tools_test")
load("//packages/envoy/scripts:defs.bzl", "dispatch_release_source")
load(":composed-readers.bzl", "composed_readers")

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

def _runfile(label):
    return "$(rlocationpath %s)" % label

def daemon_proof_test(script, size = "large", deadline = 840, envoy = [], tools = [], data = [], env = {}, cli = False, driver = _DRIVER, **kwargs):
    """The entry script scripts/e2e/<script> as the test <its name less .sh, - as _>_test.

    Args:
      script: the entry script's file name in scripts/e2e.
      size: the test's Bazel size.
      deadline: the hard outer deadline of the run, in seconds (deadline_test).
      envoy: the Envoy commands its driver starts, as keys of _ENVOY_COMMANDS; testbuild refuses
        any other the driver starts.
      tools: tools beyond jj (bazel/tools/defs.bzl's TOOLS).
      data: files the script reads beyond lib/live-daemon-proof.sh's.
      env: variables beyond those that hand the run its inputs.
      cli: run the checkout's Dispatch CLI with the declared Bun install.
      driver: the Go test binary that drives the proof.
      **kwargs: passed to tool_harness_test.
    """
    given = {variable: _runfile(_ENVOY_COMMANDS[variable]) for variable in envoy}
    given.update({
        "LEGION_E2E_DRIVER": _runfile(driver),
        "LEGION_E2E_LOOPBACKHOST": _runfile(_LOOPBACKHOST),
        "LEGION_E2E_NATS_BIN": _runfile(_NATS_SERVER),
        "LEGION_TEST_BUILD_BAZEL": "1",
    })
    given.update(env)
    declared = [
        driver,
        _LOOPBACKHOST,
        _NATS_SERVER,
        "//:go.work",
        "//scripts/e2e/lib:reads_live_daemon_proof",
    ] + [_ENVOY_COMMANDS[variable] for variable in envoy] + data
    if cli:
        script_path = "e2e/" + script
        with_tools_test(
            name = script[:-len(".sh")].replace("-", "_") + "_test",
            test = "//bazel/sh:checkout.sh",
            args = ["scripts/" + script_path],
            size = size,
            deadline = deadline,
            data = [
                script_path,
                "//:bazel_pins",
                "//packages/envoy-client:dispatch_cli",
                "//packages/envoy-client:srcs",
            ] + declared,
            env = given,
            services = ["postgres"],
            tools = ["bun", "bun_checkout", "jj", "source_tree"] + tools,
            **kwargs
        )
        return
    tool_harness_test(
        name = script[:-len(".sh")].replace("-", "_") + "_test",
        src = "e2e/" + script,
        size = size,
        deadline = deadline,
        data = declared,
        env = given,
        services = ["postgres"],
        tools = ["jj"] + tools,
        **kwargs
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
    composed_readers()
    daemon_proof_test(
        script = "composed-workflows.sh",
        size = "medium",
        deadline = _DEADLINES["medium"],
        envoy = ["LEGION_TEST_BUILD_DISPATCH"],
        tools = ["gh", "git", "jq", "tmux"],
        data = [":composed_previous"],
        env = {"LEGION_E2E_COMPOSED_BUILD": _runfile(":composed_previous")},
        cli = True,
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
    dispatch_release_source(
        name = "owner_previous_source",
        commit = "4bb561fdbb395fface52f7d130aee2ffe2c73d7d",
        floor = PINS["FLOOR_COMMIT"],
        include_pi_shared = True,
        remote = "https://github.com/cybermonklabs/legion.git",
    )
    daemon_proof_test(
        script = "owner-steps-client.sh",
        size = "medium",
        deadline = _DEADLINES["medium"],
        envoy = ["LEGION_TEST_BUILD_DISPATCH"],
        driver = "//packages/daemon/internal/daemon:owner_client_binary",
        tools = ["gh", "git", "jq", "tmux"],
        data = [
            ":owner_previous_source",
            "e2e/owner-steps-client.ts",
            "//packages/claude-envoy:owner_client",
            "//packages/contracts:daemon_api_fixtures",
            "//packages/pi-legion:owner_client",
            "//packages/pi-shared:srcs",
        ],
        env = {"LEGION_E2E_PREVIOUS_CLIENT": _runfile(":owner_previous_source")},
        cli = True,
    )
