"""Live rank proofs that need real Dispatch and its consumers."""

load("//bazel/tools:defs.bzl", "with_tools_test")

_DRIVER = "//packages/daemon/internal/daemon:rig_binary"
_DISPATCH = "//packages/envoy/cmd/dispatchd:dispatch_test_plain"
_LEGION = "//packages/daemon/cmd/legion:legion"
_CODEX = "//packages/claude-envoy:built"
_CLIENT_DRIVER = "//packages/claude-envoy:delivery_rank_clients_bundle"
_CLIENT_CLI = "//plugins/pi-dispatch:dispatch_cli_bundle"

_STEPS = {
    "admission": "c-one-order-admission",
    "cross_project": "c-dependencies-other-project",
    "clients": "c-clients",
}

def _runfile(label):
    return "$(rlocationpath %s)" % label

def delivery_rank_tests():
    for part, step in _STEPS.items():
        data = [_DRIVER, _DISPATCH, "//:go_work", "//scripts/e2e/lib:reads_delivery_rank"]
        env = {
            "LEGION_E2E_DRIVER": _runfile(_DRIVER),
            "LEGION_TEST_BUILD_BAZEL": "1",
            "LEGION_TEST_BUILD_DISPATCH": _runfile(_DISPATCH),
        }
        if part == "clients":
            data += [_CODEX, _CLIENT_DRIVER, _CLIENT_CLI]
            env.update({
                "DELIVERY_RANK_CLIENT_DRIVER": _runfile(_CLIENT_DRIVER) + "/delivery-rank-clients.js",
                "DELIVERY_RANK_CLI": _runfile(_CLIENT_CLI) + "/dispatch.js",
                "DELIVERY_RANK_CODEX_ARCHIVE": _runfile(_CODEX) + "/claude-envoy-built.tar",
            })
            tools = ["bun", "git", "jj", "tar"]
        else:
            tools = ["git", "jj", "tmux"]
            if part == "admission":
                data.append(_LEGION)
                env["DELIVERY_RANK_LEGION"] = _runfile(_LEGION)
        with_tools_test(
            name = "delivery_rank_" + part + "_test",
            size = "small",
            args = [step],
            command_case = True,
            data = data,
            deadline = 60,
            env = env,
            services = ["postgres", "nats_jetstream"],
            test = ":e2e/delivery-rank.sh",
            tools = tools + ["loopback_libpq"],
        )

    native.test_suite(
        name = "delivery_rank_test",
        tests = [":delivery_rank_" + part + "_test" for part in _STEPS],
    )
