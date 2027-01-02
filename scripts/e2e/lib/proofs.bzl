"""The live proofs of scripts/e2e as Bazel tests on their declared inputs.

daemon_proof_test makes one entry script that ends in lib/live-daemon-proof.sh's live_daemon_proof
a test: //bazel/sh:harness.sh runs the script from a copy of the target's runfiles, under
with-tools.sh (tool_harness_test). Run by hand, such a script builds the daemon package's
`-tags e2e` test binary, a nats-server and loopbackhost with the host go, and reads the PostgreSQL
LEGION_TEST_PG_DSN names. The target hands it each of those instead:

- the driver, //packages/daemon/internal/daemon:rig_binary, in LEGION_E2E_DRIVER;
- nats-server 2.15.4, the release packages/envoy pins and the lib builds, in LEGION_E2E_NATS_BIN;
- loopbackhost, which claims the broker's loopback address, in LEGION_E2E_LOOPBACKHOST;
- the Envoy commands the proof declares, built by Bazel and named in its LEGION_TEST_BUILD_* runfiles;
- a PostgreSQL server of the target's own, which sets LEGION_TEST_PG_DSN: the postgres service, or
  postgres_dispatch_daemon, which also holds Dispatch's migrated template and the daemon's, so a
  scratch Dispatch of this build starts on a copy of the one and the driver clones the other, and
  the run migrates neither;
- the pinned jj, which the daemon's boot requires, and libpq for the loopback guard.

So the run builds nothing and reaches no network, and Bazel reuses a pass until an input changes.
The script still makes its own checks and prints its own PASS or FAIL line, as it does by hand.

fixture_proof_test makes an entry script that judges committed fixtures a test, or, given
partitions, one test per part and a test suite of the parts: it runs a judge (consumer-lag-judge.sh,
trees-in-flight-judge.sh) over scripts/e2e/testdata and needs jq alone.

live_proofs also makes pane-environment-tmux.sh, the one pane proof that needs no root, a test
(pane_environment_tmux_test). Run by hand, it builds legion, legiond and a nats-server with the
host go and reads the PostgreSQL LEGION_E2E_PG_DSN names. The target hands it Bazel's legion and
legiond in LEGION_TEST_BUILD_LEGION and LEGION_TEST_BUILD_LEGIOND, nats-server 2.15.4 in
LEGION_E2E_NATS_BIN, the postgres service's server in LEGION_TEST_PG_DSN, and the pinned jq, psql
and tmux, plus libpq for the loopback guard, so it too builds nothing and reaches no network.
"""

load("//bazel:dispatch_release_recipe.bzl", "dispatch_release_recipe")
load("//bazel/tools:defs.bzl", "tool_harness_test", "with_tools_test")
load("//packages/envoy/scripts:defs.bzl", "dispatch_release_member")
load(":composed-readers.bzl", "composed_readers")
load(":composed-upgrade.bzl", "UPGRADE_WRITERS", "composed_upgrade")

_DRIVER = "//packages/daemon/internal/daemon:rig_binary"
_NATS_SERVER = "//bazel/tools:nats_server_2_15_4"
_LOOPBACKHOST = "//packages/envoy/internal/testnats/cmd/loopbackhost"
_LEGION = "//packages/daemon/cmd/legion"
_LEGIOND = "//packages/daemon/cmd/legiond"

_ENVOY_COMMANDS = {
    "LEGION_TEST_BUILD_DISPATCH": "//packages/envoy/cmd/dispatch:dispatch_test_plain",
    "LEGION_TEST_BUILD_FIXTUREBUCKETS": "//packages/envoy/internal/testnats/cmd/fixturebuckets:fixturebuckets_test_plain",
    "LEGION_TEST_BUILD_LISTENER": "//packages/envoy/cmd/listener:listener_test_plain",
}

_DAEMON_PROOF_ENVOY = {
    "task-copies.sh": ["LEGION_TEST_BUILD_DISPATCH"],
}

def _runfile(label):
    return "$(rlocationpath %s)" % label

def daemon_proof_test(script, size = "large", deadline = 840, envoy = [], tools = [], data = [], env = {}, cli = False, part = None, args = [], services = ["postgres"], **kwargs):
    """The entry script scripts/e2e/<script> as the test <its name less .sh, - as _>_test.

    Args:
      script: the entry script's file name in scripts/e2e.
      size: the test's Bazel size.
      deadline: the hard outer deadline of the run, in seconds (deadline_test).
      envoy: the Envoy commands its driver starts, as keys of _ENVOY_COMMANDS; testbuild refuses
        any other the driver starts.
      tools: tools beyond jj and loopback_libpq (bazel/tools/defs.bzl's TOOLS).
      data: files the script reads beyond lib/live-daemon-proof.sh's.
      env: variables beyond those that hand the run its inputs.
      cli: run the checkout's Dispatch CLI with the declared Bun install, which the run links from
        the install store a build action unpacked (bun_checkout_store) and does not unpack itself.
      part: one part of the script, handed to it as its first argument. A proof without cli runs
        that part directly from the read-only runfiles.
      args: the entry script's further arguments, for a proof that uses the checkout's CLI.
      services: the PostgreSQL service the run gets (bazel/go/services.bzl): postgres, or
        postgres_dispatch_daemon for a driver whose scratch Dispatch runs this build's Dispatch.
      **kwargs: passed to tool_harness_test.
    """
    given = {variable: _runfile(_ENVOY_COMMANDS[variable]) for variable in envoy}
    given.update({
        "LEGION_E2E_DRIVER": _runfile(_DRIVER),
        "LEGION_E2E_LOOPBACKHOST": _runfile(_LOOPBACKHOST),
        "LEGION_E2E_NATS_BIN": _runfile(_NATS_SERVER),
        "LEGION_TEST_BUILD_BAZEL": "1",
    })
    given.update(env)
    declared = [
        _DRIVER,
        _LOOPBACKHOST,
        _NATS_SERVER,
        "//:go_work",
        "//scripts/e2e/lib:reads_live_daemon_proof",
    ] + [_ENVOY_COMMANDS[variable] for variable in envoy] + data
    name = script[:-len(".sh")] + ("_" + part if part else "")
    name = name.replace("-", "_") + "_test"
    tools = ["jj", "loopback_libpq"] + tools
    if cli:
        script_path = "e2e/" + script
        with_tools_test(
            name = name,
            test = "//bazel/sh:checkout.sh",
            args = ["scripts/" + script_path] + ([part] if part else []) + args,
            size = size,
            command_case = True,
            deadline = deadline,
            data = [
                script_path,
                "//:bazel_pins",
                "//packages/dispatch-client:dispatch_cli",
                "//packages/envoy-client:srcs",
            ] + declared,
            env = given,
            services = services,
            # tar: the scripts unpack archives (owner-steps-client.sh's older client) and had it
            # on PATH from bun_checkout, which bun_checkout_store replaces.
            tools = ["bun", "bun_checkout_store", "source_tree"] + ([] if "tar" in tools else ["tar"]) + tools,
            **kwargs
        )
        return
    if args:
        fail("%s: only a proof that uses the checkout's CLI takes arguments" % name)
    tool_harness_test(
        name = name,
        args = [part] if part else [],
        src = "//scripts:e2e/" + script if part else "e2e/" + script,
        size = size,
        deadline = deadline,
        data = declared,
        env = given,
        services = services,
        tools = tools,
        **kwargs
    )

DAEMON_PROOFS = {
    "child-adoption.sh": "medium",
    "sub-architect.sh": "small",
    "task-copies.sh": "small",
}

_DEADLINES = {"large": 840, "medium": 280, "small": 60}

PARENT_WAITS_PARTS = [
    "released-and-closed",
    "no-child-input",
    "older-wire",
    "held-boot",
    "stream-orders",
    "restart-orders",
    "listing-orders",
]

# Each host (omp, claude) has a part of its own, so each part fits its 60 s on a loaded machine.
OWNER_STEPS_CLIENT_PARTS = [
    "planned",
    "cancelled",
    "hosts-omp",
    "hosts-claude",
    "older",
]

def fixture_proof_test(script, judges, fixtures, size, deadline, partitions = 1):
    """The entry script scripts/e2e/<script>, over its judges and scripts/e2e/testdata/<fixtures>.

    Args:
      script: the entry script's file name in scripts/e2e.
      judges: the scripts of scripts/e2e it runs.
      fixtures: its directory of scripts/e2e/testdata.
      size: the test's Bazel size.
      deadline: the hard outer deadline of the run, in seconds (deadline_test).
      partitions: the number of independently selected tests. The first keeps the original label.
    """
    stem = script[:-len(".sh")].replace("-", "_")
    data = ["e2e/" + judge for judge in judges] + native.glob(["e2e/testdata/%s/**" % fixtures])
    tests = []
    for part in range(1, partitions + 1):
        name = (stem if part == 1 else "%s_part_%d" % (stem, part)) + "_test"
        tool_harness_test(
            name = name,
            src = "e2e/" + script,
            size = size,
            deadline = deadline,
            data = data,
            args = [str(part), str(partitions)] if partitions > 1 else [],
            tools = ["jq"],
        )
        tests.append(":" + name)
    if partitions > 1:
        native.test_suite(name = stem + "_suite", tests = tests)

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
    for part in PARENT_WAITS_PARTS:
        daemon_proof_test(
            script = "parent-waits.sh",
            size = "small",
            deadline = 60,
            data = ["//scripts/e2e/lib:driver-junit.py"],
            env = {"PARENT_WAITS_DECLARED_PARTS": " ".join(PARENT_WAITS_PARTS)},
            part = part,
            tools = ["gh", "git", "tmux"],
        )
    composed_readers(dispatch_release_recipe("dispatch_composed_source"))
    upgrade = composed_upgrade(
        name = "composed_upgrade",
        recipes = {writer.repository: dispatch_release_recipe(writer.repository) for writer in UPGRADE_WRITERS},
    )
    daemon_proof_test(
        script = "composed-workflows.sh",
        size = "medium",
        deadline = _DEADLINES["medium"],
        envoy = ["LEGION_TEST_BUILD_DISPATCH"],
        tools = ["gh", "git", "jq", "omp", "tmux"],
        data = [
            ":composed_previous",
            "//packages/envoy/scripts:dispatch_covered_migrations",
            "//scripts/e2e/lib:bounded_docker_runner",
            "//scripts/e2e/lib:driver-junit.py",
            "//scripts/e2e/lib:target_go",
        ] + upgrade.data,
        env = {
            "LEGION_E2E_COMPOSED_BUILD": _runfile(":composed_previous"),
            "LEGION_E2E_COVERED_MIGRATIONS_DISPATCH": _runfile("//packages/envoy/scripts:dispatch_covered_migrations") + "/envoy-dispatch",
        } | upgrade.env,
        cli = True,
        args = ["--cases", "readers,upgrade"],
        tags = ["x86_64"],
    )
    owner_recipe = dispatch_release_recipe("dispatch_owner_source")
    dispatch_release_member(
        name = "owner_source_archive",
        member = "source.tar",
        recipe = owner_recipe,
        source = "@dispatch_owner_source//:release",
    )
    dispatch_release_member(
        name = "owner_node_modules_archive",
        member = "node_modules.tar",
        recipe = owner_recipe,
        source = "@dispatch_owner_source//:release",
    )
    owner_archive = ":owner_source_archive"
    owner_install = ":owner_node_modules_archive"
    for part in OWNER_STEPS_CLIENT_PARTS:
        data = []
        env = {"OWNER_STEPS_CLIENT_DECLARED_PARTS": " ".join(OWNER_STEPS_CLIENT_PARTS)}
        if part == "older":
            data = [owner_archive, owner_install]
            env.update({
                "LEGION_E2E_PREVIOUS_ARCHIVE": _runfile(owner_archive),
                "LEGION_E2E_PREVIOUS_INSTALL": _runfile(owner_install),
            })
        daemon_proof_test(
            script = "owner-steps-client.sh",
            size = "small",
            deadline = 60,
            envoy = ["LEGION_TEST_BUILD_DISPATCH"],
            tools = ["gh", "git", "jq", "tmux"],
            data = data + [
                "e2e/owner-client.ts",
                "//packages/claude-envoy:owner_client",
                "//packages/contracts:daemon_api_fixtures",
                "//packages/pi-legion:owner_client",
                "//packages/pi-shared:srcs",
            ],
            env = env,
            part = part,
            cli = True,
            # Each part's scratch Dispatch runs this build's Dispatch (LEGION_TEST_BUILD_DISPATCH),
            # so it can start on a copy of the service's migrated Dispatch template, and the driver
            # clones the service's migrated daemon template. Under postgres, each run booted
            # Dispatch to make the one (6 s idle, 13 s in a loaded CI job) and migrated the other
            # (1.6 s idle, 7.3 s under load), of the 60 s deadline.
            services = ["postgres_dispatch_daemon"],
        )
    fixture_proof_test(
        script = "consumer-lag-judge-fixtures.sh",
        judges = ["consumer-lag-judge.sh", "consumer-lag-sample.sh"],
        fixtures = "consumer-lag",
        size = "small",
        deadline = 60,
        partitions = 6,
    )
    fixture_proof_test(
        script = "trees-in-flight-judge-fixtures.sh",
        judges = ["trees-in-flight-judge.sh"],
        fixtures = "trees-in-flight",
        size = "small",
        deadline = 60,
    )
    tool_harness_test(
        name = "pane_environment_tmux_test",
        src = "e2e/pane-environment-tmux.sh",
        size = "small",
        deadline = _DEADLINES["small"],
        data = [
            _LEGION,
            _LEGIOND,
            _NATS_SERVER,
            "daemon-contract.sh",
            "//packages/contracts:daemon_api_fixtures",
            "//packages/pi-envoy:package.json",
            "//packages/pi-legion:package.json",
            "//scripts/e2e/lib:reads_pane_rig",
        ],
        env = {
            "LEGION_E2E_NATS_BIN": _runfile(_NATS_SERVER),
            "LEGION_TEST_BUILD_LEGION": _runfile(_LEGION),
            "LEGION_TEST_BUILD_LEGIOND": _runfile(_LEGIOND),
        },
        services = ["postgres"],
        tools = ["jq", "loopback_libpq", "postgresql", "tmux"],
    )
