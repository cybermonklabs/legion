load("//bazel/images:tags.bzl", "IMAGE_TAGS")
load("//bazel/sh:defs.bzl", "deadline_test", "docker_images_check")
load("//bazel/tools:defs.bzl", "image_attributes", "merge_data", "tool_attributes")

_IMAGE = "//bazel/images:ci_pgvector_textsearch"
_LAUNCHER = "//scripts:e2e/daemon-dispatch-skew-live.sh"
_SKEW_POSTGRES = "//packages/envoy/internal/skewpostgres/cmd/skew-postgres"
_WITH_TOOLS = "//bazel/tools:with-tools.sh"
_PACKS = {
    "DAEMON": "daemon-pack",
    "DISPATCH": "dispatch-pack",
}
_BUILDS = {
    "DAEMON": "daemon-build",
    "DISPATCH": "dispatch-build",
}

def _pack_files(pack):
    native.filegroup(
        name = pack + "-pack",
        srcs = [":" + pack],
        output_group = "pack",
    )
    return {"": ":%s-pack" % pack}

def _build_files(build):
    for group in ["binary", "record"]:
        native.filegroup(
            name = "%s-%s" % (build, group),
            srcs = [":" + build],
            output_group = group,
        )
    return {
        "_BINARY": ":%s-binary" % build,
        "_RECORD": ":%s-record" % build,
    }

def daemon_dispatch_skew_live_test(name):
    tags = ["requires-docker"]
    pack_labels = {}
    for variable, pack in _PACKS.items():
        for suffix, label in _pack_files(pack).items():
            pack_labels["SKEW_%s%s" % (variable, suffix)] = label
    for variable, build in _BUILDS.items():
        for suffix, label in _build_files(build).items():
            pack_labels["SKEW_%s%s" % (variable, suffix)] = label
    images = image_attributes([_IMAGE])

    # go_sdk, not go: the go tool brings @go_module_proxy, which no build here reads.
    tools = tool_attributes(["git", "go_sdk", "jj", "jq", "omp", "postgresql"] + images.tools)
    env = {
        "LEGION_WRAPPED_TEST": "$(rlocationpath %s)" % _LAUNCHER,
        "SKEW_PG_TAG": IMAGE_TAGS[_IMAGE],
        "SKEW_POSTGRES_BINARY": "$(rlocationpath %s)" % _SKEW_POSTGRES,
        "SKEW_WITH_TOOLS": "$(rlocationpath %s)" % _WITH_TOOLS,
    } | {variable: "$(rlocationpath %s)" % label for variable, label in pack_labels.items()}
    data = merge_data([
        _LAUNCHER,
        _SKEW_POSTGRES,
        _WITH_TOOLS,
        "//scripts:e2e/daemon-dispatch-skew-event.jq",
        "//scripts:e2e/daemon-dispatch-skew-go-failures.sh",
        "//scripts:e2e/daemon-dispatch-skew-live-go.sh",
        "//scripts:e2e/daemon-dispatch-skew.sh",
        "//scripts:e2e/import-daemon-dispatch-skew-pack.sh",
    ] + pack_labels.values(), images.data + tools.data)
    for arm, target in [("pass", name), ("failure", name.removesuffix("_test") + "_failure_test")]:
        arm_env = env | {"SKEW_LIVE_ARM": arm}
        docker_images_check(target, tags, [_IMAGE], arm_env)
        deadline_test(
            name = target,
            src = _LAUNCHER,
            data = data,
            deadline = 60,
            env = arm_env | images.env | tools.env,
            env_inherit = images.env_inherit,
            size = "small",
            tags = tags + images.tags,
            target_compatible_with = [
                "@platforms//cpu:x86_64",
                "@platforms//os:linux",
            ],
        )
