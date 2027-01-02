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
- a PostgreSQL server of the target's own (the postgres service, which sets LEGION_TEST_PG_DSN);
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
load("//bazel/bun:defs.bzl", "bun_script_test")
load("//bazel/tools:defs.bzl", "tool_harness_test", "with_tools_test")
load("//packages/envoy/scripts:defs.bzl", "dispatch_release_member")
load(":composed-readers.bzl", "composed_readers")
load(":composed-upgrade.bzl", "UPGRADE_WRITERS", "composed_upgrade")
load(":two-releases-earlier-server.bzl", "two_releases_earlier_server")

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

def daemon_proof_test(script, size = "large", deadline = 840, envoy = [], tools = [], data = [], env = {}, cli = False, part = None, args = [], cached_cli = False, services = ["postgres"], **kwargs):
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
      cli: run the checkout's Dispatch CLI with the declared Bun install.
      part: one part of the script, handed to it as its first argument. A proof without cli runs
        that part directly from the read-only runfiles.
      args: the entry script's further arguments, for a proof that uses the checkout's CLI.
      cached_cli: supply a cached Bun install and a pre-migrated Dispatch database.
      services: the servers of bazel/go/services.bzl the run starts, for a proof without
        cached_cli; postgres_dispatch gives Dispatch its migrated template.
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
    if cached_cli:
        script_path = "e2e/" + script
        runfile_env = ["LEGION_E2E_DRIVER", "LEGION_E2E_LOOPBACKHOST", "LEGION_E2E_NATS_BIN"] + envoy
        if "LEGION_E2E_PREVIOUS_CLIENT" in given:
            runfile_env.append("LEGION_E2E_PREVIOUS_CLIENT")
        bun_script_test(
            name = name,
            command = ["bash", "scripts/" + script_path] + ([part] if part else []) + args,
            directory = ".",
            size = size,
            deadline = deadline,
            data = [
                script_path,
                "//:bazel_pins",
                "//packages/dispatch-client:dispatch_cli",
                "//packages/envoy-client:srcs",
            ] + declared,
            env = given | {"BUN_RUNNER_RUNFILE_ONLY_" + key: given[key] for key in runfile_env},
            services = ["postgres_dispatch"],
            tools = tools,
            **kwargs
        )
        return
    if cli:
        script_path = "e2e/" + script
        with_tools_test(
            name = name,
            test = "//bazel/sh:checkout.sh",
            args = ["scripts/" + script_path] + ([part] if part else []) + args,
            size = size,
            deadline = deadline,
            data = [
                script_path,
                "//:bazel_pins",
                "//packages/dispatch-client:dispatch_cli",
                "//packages/envoy-client:srcs",
            ] + declared,
            env = given,
            services = services,
            tools = ["bun", "bun_checkout", "source_tree"] + tools,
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

def _owner_client_tree_impl(ctx):
    source = ctx.file.source
    install = ctx.file.install
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        command = """set -euo pipefail
mkdir -p "$1"
tar -xf "$2" -C "$1"
tar -xf "$3" -C "$1"
""",
        arguments = [output.path, source.path, install.path],
        inputs = [source, install],
        outputs = [output],
        mnemonic = "OwnerClientTree",
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

_owner_client_tree = rule(
    implementation = _owner_client_tree_impl,
    attrs = {
        "source": attr.label(mandatory = True, allow_single_file = True),
        "install": attr.label(mandatory = True, allow_single_file = True),
    },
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

OWNER_STEPS_CLIENT_PARTS = [
    "planned",
    "cancelled",
    "hosts",
    "older",
]

TWO_RELEASES_PARTS = [
    "a",
    "b",
    "events",
    "imported",
    "imported-steps",
    "roles",
    "routes",
]

_TWO_RELEASES_DAEMON_A = "@legion_two_releases_daemon_a_linux_amd64//:legiond"

_TWO_RELEASES_DAEMON_A_CLI = "@legion_two_releases_daemon_a_linux_amd64//:legion"

_OMP_STANDIN = "//packages/daemon/internal/runtime/tmux:omp_standin"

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
    owner_checkout = ":owner_previous_client"
    _owner_client_tree(
        name = owner_checkout[1:],
        source = ":owner_source_archive",
        install = ":owner_node_modules_archive",
    )
    two_releases_recipe = dispatch_release_recipe("dispatch_two_releases_source")
    dispatch_release_member(
        name = "two_releases_source_archive",
        member = "source.tar",
        recipe = two_releases_recipe,
        source = "@dispatch_two_releases_source//:release",
        visibility = ["//packages:__subpackages__"],
    )
    dispatch_release_member(
        name = "two_releases_node_modules_archive",
        member = "node_modules.tar",
        recipe = two_releases_recipe,
        source = "@dispatch_two_releases_source//:release",
        visibility = ["//packages:__subpackages__"],
    )
    for part in OWNER_STEPS_CLIENT_PARTS:
        data = []
        env = {"OWNER_STEPS_CLIENT_DECLARED_PARTS": " ".join(OWNER_STEPS_CLIENT_PARTS)}
        if part == "older":
            data = [owner_checkout]
            env["LEGION_E2E_PREVIOUS_CLIENT"] = _runfile(owner_checkout)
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
            cached_cli = True,
        )
    two_releases_earlier_server(
        name = "two_releases_earlier_server",
        commit = "a6bfe1c402ae4e3474a984d247d9d17bb4d236e4",
        ref = "legion-v40.10.15",
        repository = "dispatch_two_releases_source",
    )
    two_releases_archives = [":two_releases_source_archive", ":two_releases_node_modules_archive"]
    for part in TWO_RELEASES_PARTS:
        data = list(two_releases_archives)
        env = {
            "LEGION_E2E_TWO_RELEASES_ARCHIVE": _runfile(":two_releases_source_archive"),
            "LEGION_E2E_TWO_RELEASES_INSTALL": _runfile(":two_releases_node_modules_archive"),
            "TWO_RELEASES_DECLARED_PARTS": " ".join(TWO_RELEASES_PARTS),
        }
        envoy = ["LEGION_TEST_BUILD_DISPATCH"]
        tools = ["bun", "gh", "git", "jq", "tmux"]
        if part == "a":
            data += [_TWO_RELEASES_DAEMON_A, _TWO_RELEASES_DAEMON_A_CLI, _OMP_STANDIN]
            env["LEGION_E2E_TWO_RELEASES_LEGIOND"] = _runfile(_TWO_RELEASES_DAEMON_A)
            env["LEGION_E2E_TWO_RELEASES_STANDIN"] = _runfile(_OMP_STANDIN)
        if part == "events":
            data.append("e2e/two-releases-events.ts")
            envoy = envoy + ["LEGION_TEST_BUILD_FIXTUREBUCKETS", "LEGION_TEST_BUILD_LISTENER"]
        if part == "roles":
            data.append(":two_releases_earlier_server")
            env["LEGION_E2E_TWO_RELEASES_EARLIER_SERVER"] = _runfile(":two_releases_earlier_server")
        daemon_proof_test(
            script = "two-releases.sh",
            size = "small",
            deadline = 60,
            envoy = envoy,
            tools = tools,
            data = data + [
                "e2e/two-releases-earlier-refusals.sh",
                "//packages/contracts:daemon_api_fixtures",
                "//packages/daemon/internal/daemon:testdata/two-releases/inventory.tsv",
                "//packages/pi-shared:srcs",
            ],
            env = env,
            part = part,
            services = ["postgres_dispatch"],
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
