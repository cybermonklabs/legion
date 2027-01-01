load("@daemon_dispatch_skew_packs//:state.bzl", "PACKS_PRESENT")
load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/images:tags.bzl", "IMAGE_TAGS")
load("//bazel/sh:defs.bzl", "deadline_test", "docker_images_check", "test_tags")
load("//bazel/tools:defs.bzl", "image_attributes", "merge_data", "tool_attributes")

_IMAGE = "//bazel/images:ci_pgvector_textsearch"
_LAUNCHER = "//scripts:e2e/daemon-dispatch-skew-live.sh"
_WITH_TOOLS = "//bazel/tools:with-tools.sh"
_PACK_STATE = "@daemon_dispatch_skew_packs//:missing"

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
    tools = tool_attributes(["cc", "git", "go", "jj", "jq", "omp", "postgresql"] + images.tools)
    env = pack_env | {
        "LEGION_WRAPPED_TEST": "$(rlocationpath %s)" % _LAUNCHER,
        "SKEW_PG_TAG": IMAGE_TAGS[_IMAGE],
        "SKEW_WITH_TOOLS": "$(rlocationpath %s)" % _WITH_TOOLS,
    }
    docker_images_check(name, tags, [_IMAGE], env)
    deadline_test(
        name = name,
        src = _LAUNCHER,
        data = merge_data([
            _LAUNCHER,
            _WITH_TOOLS,
            "//scripts:e2e/daemon-dispatch-skew-docker.sh",
            "//scripts:e2e/daemon-dispatch-skew-event.jq",
            "//scripts:e2e/daemon-dispatch-skew.sh",
            "//scripts:e2e/import-daemon-dispatch-skew-pack.sh",
            _PACK_STATE,
            "@daemon_dispatch_skew_packs//:packs",
        ], images.data + tools.data),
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
