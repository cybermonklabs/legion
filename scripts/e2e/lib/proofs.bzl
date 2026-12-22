"""The live proofs of scripts/e2e as Bazel tests, each entry script run whole on declared inputs.

daemon_proof_test makes one entry script that ends in lib/live-daemon-proof.sh's live_daemon_proof
a test: //bazel/sh:harness.sh runs the script from a copy of the target's runfiles, under
with-tools.sh (tool_harness_test). Run by hand, such a script builds the daemon package's
`-tags e2e` test binary, a nats-server and loopbackhost with the host go, and reads the PostgreSQL
LEGION_TEST_PG_DSN names. The target hands it each of those instead:

- the driver, //packages/daemon/internal/daemon:rig_binary, in LEGION_E2E_DRIVER;
- nats-server 2.15.4, the release packages/envoy pins and the lib builds, in LEGION_E2E_NATS_BIN;
- loopbackhost, which claims the broker's loopback address, in LEGION_E2E_LOOPBACKHOST;
- the Envoy commands the driver starts, Bazel's builds in testbuild's LEGION_TEST_BUILD_* runfiles;
- a PostgreSQL server of the target's own (the postgres service, which sets LEGION_TEST_PG_DSN);
- the pinned jj, which the daemon's boot requires.

So the run builds nothing and reaches no network, and Bazel reuses a pass until an input changes.
The script still makes its own checks and prints its own PASS or FAIL line, as it does by hand.
"""

load("//bazel/tools:defs.bzl", "tool_harness_test")

_DRIVER = "//packages/daemon/internal/daemon:rig_binary"
_NATS_SERVER = "//bazel/tools:nats_server_2_15_4"
_LOOPBACKHOST = "//packages/envoy/internal/testnats/cmd/loopbackhost"

# testbuild's variable for each Envoy command a driver starts (packages/daemon/internal/testbuild).
_ENVOY_COMMANDS = {
    "LEGION_TEST_BUILD_DISPATCH": "//packages/envoy/cmd/dispatch:dispatch_test_plain",
    "LEGION_TEST_BUILD_FIXTUREBUCKETS": "//packages/envoy/internal/testnats/cmd/fixturebuckets:fixturebuckets_test_plain",
    "LEGION_TEST_BUILD_LISTENER": "//packages/envoy/cmd/listener:listener_test_plain",
    "LEGION_TEST_BUILD_NATSD": "//packages/envoy/internal/testnats/cmd/natsd:natsd_test_plain",
    "LEGION_TEST_BUILD_OIDC_ISSUER": "//packages/envoy/cmd/dev-oidc-issuer:dev-oidc-issuer_test_plain",
}

def _runfile(label):
    return "$(rlocationpath %s)" % label

def daemon_proof_test(script, size = "large", deadline = 840, tools = [], data = [], env = {}, **kwargs):
    """The entry script scripts/e2e/<script> as the test <its name less .sh, - as _>_test.

    Args:
      script: the entry script's file name in scripts/e2e.
      size: the test's Bazel size.
      deadline: the hard outer deadline of the run, in seconds (deadline_test).
      tools: tools beyond jj (bazel/tools/defs.bzl's TOOLS).
      data: files the script reads beyond lib/live-daemon-proof.sh's.
      env: variables beyond those that hand the run its inputs.
      **kwargs: passed to tool_harness_test.
    """
    given = {variable: _runfile(label) for variable, label in _ENVOY_COMMANDS.items()}
    given.update({
        "LEGION_E2E_DRIVER": _runfile(_DRIVER),
        "LEGION_E2E_LOOPBACKHOST": _runfile(_LOOPBACKHOST),
        "LEGION_E2E_NATS_BIN": _runfile(_NATS_SERVER),
        "LEGION_TEST_BUILD_BAZEL": "1",
    })
    given.update(env)
    tool_harness_test(
        name = script[:-len(".sh")].replace("-", "_") + "_test",
        src = "e2e/" + script,
        size = size,
        deadline = deadline,
        data = [
            _DRIVER,
            _LOOPBACKHOST,
            _NATS_SERVER,
            "//scripts/e2e/lib:reads_live_daemon_proof",
        ] + _ENVOY_COMMANDS.values() + data,
        env = given,
        services = ["postgres"],
        tools = ["jj"] + tools,
        **kwargs
    )

# The entry scripts whose proof needs the daemon, its broker and its database alone: each runs the
# fake runtime, with GitHub and every agent the driver's own stand-ins.
DAEMON_PROOFS = [
    "behind-entry-fence.sh",
    "child-adoption.sh",
    "conflict-accepting.sh",
    "conflict-merger.sh",
    "conflict-no-takeover.sh",
    "conflict-retro.sh",
    "held-merge-close.sh",
    "left-issue-reads.sh",
    "merge-wait-readable.sh",
    "parent-waits.sh",
    "phase-entry-converge.sh",
    "production-check-look-id.sh",
    "retro-after-close.sh",
    "sub-architect.sh",
    "task-copies.sh",
]

def live_proofs():
    """Declares a test for each entry script of the lists above."""
    for script in DAEMON_PROOFS:
        daemon_proof_test(script = script)
