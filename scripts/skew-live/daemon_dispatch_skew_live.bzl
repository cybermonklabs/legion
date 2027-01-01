load("@daemon_dispatch_skew_packs//:state.bzl", "PACKS_PRESENT")
load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/images:tags.bzl", "IMAGE_TAGS")
load("//bazel/sh:defs.bzl", "deadline_test", "docker_images_check", "test_tags")
load("//bazel/tools:defs.bzl", "image_attributes", "merge_data", "tool_attributes")

_IMAGE = "//bazel/images:ci_pgvector_textsearch"
_LAUNCHER = "//scripts:e2e/daemon-dispatch-skew-live.sh"
_WITH_TOOLS = "//bazel/tools:with-tools.sh"
_PACK_STATE = "@daemon_dispatch_skew_packs//:missing"

# Each pack's Go build reads the modules that its own commit's module files pin (bazel/skew_packs.bzl):
# the launcher makes GOPROXY these two trees and sets the rest of the Go environment itself. The target
# takes the Go SDK alone, so @go_module_proxy, the tree of main's modules, is not among its inputs.
_PACK_MODULES = {
    "SKEW_DAEMON_MODULES": "@daemon_dispatch_skew_packs//:daemon-pack-modules",
    "SKEW_DAEMON_MODULES_COMMIT": "@daemon_dispatch_skew_packs//:modules/daemon-pack/commit",
    "SKEW_DISPATCH_MODULES": "@daemon_dispatch_skew_packs//:dispatch-pack-modules",
    "SKEW_DISPATCH_MODULES_COMMIT": "@daemon_dispatch_skew_packs//:modules/dispatch-pack/commit",
}

def daemon_dispatch_skew_live_test(name):
    tags = ["manual", "requires-docker"]
    pack_env = {"SKEW_PACK_STATE": "$(rlocationpath %s)" % _PACK_STATE}
    if not PACKS_PRESENT:
        sh_test(
            name = name,
            srcs = [_LAUNCHER],
            data = [_PACK_STATE],
            env = pack_env,
            size = "small",
            tags = test_tags(tags),
        )
        return
    images = image_attributes([_IMAGE])

    # go_sdk, not go: the go tool brings @go_module_proxy, which no build here reads.
    tools = tool_attributes(["cc", "git", "go_sdk", "jj", "jq", "omp", "postgresql"] + images.tools)
    env = pack_env | {
        "LEGION_WRAPPED_TEST": "$(rlocationpath %s)" % _LAUNCHER,
        "SKEW_PG_TAG": IMAGE_TAGS[_IMAGE],
        "SKEW_WITH_TOOLS": "$(rlocationpath %s)" % _WITH_TOOLS,
    } | {variable: "$(rlocationpath %s)" % label for variable, label in _PACK_MODULES.items()}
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
            _PACK_STATE,
            "@daemon_dispatch_skew_packs//:packs",
        ] + _PACK_MODULES.values(), images.data + tools.data),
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
