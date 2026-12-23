"""Offline release binaries for delivery-rank.sh's real upgrade and cutover cases."""

load("@bazel_skylib//rules:copy_file.bzl", "copy_file")
load("@dispatch_build_pins//:pins.bzl", "PINS")
load("//packages/envoy/scripts:defs.bzl", "DispatchReleaseSourceInfo", "dispatch_release_build", "dispatch_release_source")
load(":proofs.bzl", "daemon_proof_test")

_BUILD = """
set -euo pipefail
source=$PWD/$1
out=$PWD/$2
go=$(readlink -f "$3")
commit=$4
kind=$5
work=$out.work
trap 'chmod -R u+w "$work"; rm -rf "$work"' EXIT
mkdir -p "$work/src" "$work/home" "$work/tmp" "$out"
export GOROOT=${go%/bin/go} GOPROXY=file://$source/goproxy GOSUMDB=off GOENV=off GOTOOLCHAIN=local
export GOPATH=$work/go GOCACHE=$work/cache TMPDIR=$work/tmp HOME=$work/home GOFLAGS='-modcacherw -trimpath -p=2' CGO_ENABLED=0 GOMAXPROCS=2
tar -xf "$source/source.tar" -C "$work/src"
if [[ $kind == held ]]; then
  python3 "$6" "$work/src/packages/envoy/internal/dispatch/mergewindow/evaluator.go" "$7"
fi
cd "$work/src"
if [[ $kind != held ]]; then
  "$go" -C packages/daemon build -o "$out/legion" ./cmd/legion
  bash scripts/daemon-contract.sh >"$out/contract"
fi
if [[ $kind == held ]]; then
  "$go" -C packages/envoy build -tags testhooks -ldflags "-X main.buildCommit=$commit" -o "$out/dispatch" ./cmd/dispatch
elif [[ $kind == old ]]; then
  "$go" -C packages/envoy build -tags testhooks -o "$out/dispatch" ./cmd/dispatch
fi
"""

def _resources(_os, _inputs):
    # Four archive actions can be ready together. Each runs its own Go compiler.
    return {"cpu": 2, "memory": 4200}

def _impl(ctx):
    source = ctx.attr.source[DispatchReleaseSourceInfo]
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    out = ctx.actions.declare_directory(ctx.label.name)
    extra = [ctx.file.patch, ctx.file.hold] if ctx.attr.kind == "held" else []
    ctx.actions.run_shell(
        command = _BUILD,
        arguments = [source.dir.path, out.path, sdk.go.path, source.commit, ctx.attr.kind] + [f.path for f in extra],
        inputs = depset(
            [source.dir, sdk.go, sdk.root_file, sdk.package_list] + extra,
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        outputs = [out],
        env = {"PATH": "/usr/bin:/bin"},
        resource_set = _resources,
        progress_message = "Building the delivery-rank %s fixture at %s" % (ctx.attr.kind, source.commit),
    )
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles(files = [out]))]

_rank_build = rule(
    implementation = _impl,
    attrs = {
        "source": attr.label(providers = [DispatchReleaseSourceInfo]),
        "kind": attr.string(values = ["old", "reader", "held"]),
        "patch": attr.label(allow_single_file = True),
        "hold": attr.label(allow_single_file = True),
    },
    toolchains = ["@rules_go//go:toolchain"],
)

def delivery_rank_test():
    """Run the live rank cases with the checkout tools and pinned releases."""
    for name, commit, kind in [
        ("pre_reader", "86399f83452f623f8dd98ecfcfc7ed8787390f4c", "old"),
        ("no_revisions", "7a913c8d36643612665aa5bfd7969b87892a30bb", "old"),
        ("reader", "47a8e01774cf45e16632cd7156c2213f4b5af4bb", "reader"),
        ("held", "18d523222b3c71b95ad8f762eb41b08d54f19fa0", "held"),
    ]:
        dispatch_release_source(
            name = "rank_" + name + "_source",
            commit = commit,
            floor = PINS["FLOOR_COMMIT"],
            remote = "https://github.com/cybermonklabs/legion.git",
        )
        _rank_build(
            name = "rank_" + name,
            source = ":rank_" + name + "_source",
            kind = kind,
            patch = "e2e/delivery-rank-hold.py" if kind == "held" else None,
            hold = "//packages/daemon/internal/daemon:testdata/delivery-rank-hold.go.txt" if kind == "held" else None,
        )
    dispatch_release_build(
        name = "rank_previous_dispatch",
        source = ":rank_held_source",
        visibility = ["//packages/envoy/cmd/dispatch:__pkg__"],
    )
    releases = {
        "LEGION_TEST_BUILD_MERGE_WINDOW": "//packages/envoy/cmd/merge-window",
        "RANK_PRE_READER": ":rank_pre_reader",
        "RANK_NO_REVISIONS": ":rank_no_revisions",
        "RANK_READER": ":rank_reader",
        "RANK_HELD": ":rank_held",
        "RANK_STANDIN": "//packages/daemon/internal/runtime/tmux:omp_standin",
        "RANK_STAMPED": "//packages/envoy/cmd/dispatch:dispatch_test_current",
        "DELIVERY_RANK_EARLIER_DISPATCH_BUILD": ":rank_previous_dispatch",
    }
    # The live harness names a test after its entry file. Give both cases
    # the same script without a second manual driver or another hosted route.
    copy_file(
        name = "rank_upgrade_entry",
        src = "e2e/delivery-rank.sh",
        out = "e2e/delivery-rank-upgrade.sh",
        allow_symlink = True,
    )
    for group, entry, inputs in [
        ("current", "delivery-rank.sh", {"LEGION_TEST_BUILD_MERGE_WINDOW": releases["LEGION_TEST_BUILD_MERGE_WINDOW"]}),
        ("upgrade", "delivery-rank-upgrade.sh", releases),
    ]:
        env = {key: "$(rlocationpath %s)" % label for key, label in inputs.items()}
        env["DELIVERY_RANK_GROUP"] = group
        daemon_proof_test(
            script = entry,
            size = "large" if group == "upgrade" else "medium",
            deadline = 840 if group == "upgrade" else 280,
            envoy = ["LEGION_TEST_BUILD_DISPATCH"] + ([
                "LEGION_TEST_BUILD_FIXTUREBUCKETS",
                "LEGION_TEST_BUILD_LISTENER",
            ] if group == "upgrade" else []),
            cli = True,
            legion = True,
            tools = ["jq"],
            data = inputs.values() + ([
                "//packages/envoy/internal/dispatch/store:migrations/20261207062052_project_rank_orders_one_board_order.down.sql",
            ] if group == "upgrade" else [
                "//packages/claude-envoy:delivery_rank_clients",
            ]),
            env = env,
        )
