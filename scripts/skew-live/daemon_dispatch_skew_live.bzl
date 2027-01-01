load("//bazel/go:module_proxy.bzl", "extract_go_module_proxy")
load("//bazel/images:tags.bzl", "IMAGE_TAGS")
load("//bazel/sh:defs.bzl", "deadline_test", "docker_images_check")
load("//bazel/tools:defs.bzl", "image_attributes", "merge_data", "tool_attributes")

_IMAGE = "//bazel/images:ci_pgvector_textsearch"
_LAUNCHER = "//scripts:e2e/daemon-dispatch-skew-live.sh"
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
    for group in ["archive", "commit", "pack"]:
        native.filegroup(
            name = "%s-%s" % (pack, group),
            srcs = [":" + pack],
            output_group = group,
        )
    extract_go_module_proxy(
        name = pack + "-modules",
        archive = ":%s-archive" % pack,
    )
    return {
        "": ":%s-pack" % pack,
        "_MODULES": ":%s-modules" % pack,
        "_MODULES_COMMIT": ":%s-commit" % pack,
    }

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
    tools = tool_attributes(["cc", "git", "go_sdk", "jj", "jq", "omp", "postgresql"] + images.tools)
    env = {
        "LEGION_WRAPPED_TEST": "$(rlocationpath %s)" % _LAUNCHER,
        "SKEW_PG_TAG": IMAGE_TAGS[_IMAGE],
        "SKEW_WITH_TOOLS": "$(rlocationpath %s)" % _WITH_TOOLS,
    } | {variable: "$(rlocationpath %s)" % label for variable, label in pack_labels.items()}
    docker_images_check(name, tags, [_IMAGE], env)
    deadline_test(
        name = name,
        src = _LAUNCHER,
        data = merge_data([
            _LAUNCHER,
            _WITH_TOOLS,
            "//scripts:e2e/daemon-dispatch-skew-docker.sh",
            "//scripts:e2e/daemon-dispatch-skew-event.jq",
            "//scripts:e2e/daemon-dispatch-skew-go-failures.sh",
            "//scripts:e2e/daemon-dispatch-skew-live-go.sh",
            "//scripts:e2e/daemon-dispatch-skew.sh",
            "//scripts:e2e/import-daemon-dispatch-skew-pack.sh",
        ] + pack_labels.values(), images.data + tools.data),
        deadline = 2700,
        env = env | images.env | tools.env,
        env_inherit = images.env_inherit,
        size = "large",
        tags = tags + images.tags,
        target_compatible_with = [
            "@platforms//cpu:x86_64",
            "@platforms//os:linux",
        ],
    )
