"""daemon_dispatch_skew_live_test: the two arms of the live daemon and Dispatch skew test, one target each."""

load("//bazel/images:tags.bzl", "IMAGE_TAGS")
load("//bazel/sh:defs.bzl", "deadline_test", "docker_images_check")
load("//bazel/tools:defs.bzl", "image_attributes", "merge_data", "tool_attributes")

_IMAGE = "//bazel/images:ci_pgvector_textsearch"
_LAUNCHER = "//scripts:e2e/daemon-dispatch-skew-live.sh"
_SKEW_POSTGRES = "//packages/envoy/internal/skewpostgres/cmd/skew-postgres"
_TEST2JSON = "//bazel/go:test2json"
_WITH_TOOLS = "//bazel/tools:with-tools.sh"
_REPO = "skew-repo"
_REPO_GROUPS = {
    "SKEW_DAEMON_TREE": "daemon_tree",
    "SKEW_DISPATCH_TREE": "dispatch_tree",
    "SKEW_REPO_OBJECTS": "objects",
    "SKEW_REPO_RECORD": "record",
    "SKEW_REPO_SHALLOW": "shallow",
}
_BUILDS = {
    "DAEMON": "daemon-build",
    "DISPATCH": "dispatch-build",
}

def _repo_files():
    labels = {}
    for variable, group in _REPO_GROUPS.items():
        native.filegroup(
            name = "%s-%s" % (_REPO, group.replace("_", "-")),
            srcs = [":" + _REPO],
            output_group = group,
        )
        labels[variable] = ":%s-%s" % (_REPO, group.replace("_", "-"))
    return labels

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
    """Declares the pass arm as name and the failure arm as name without _test and with _failure_test.

    Each arm is a small deadline_test of 60 s that runs scripts/e2e/daemon-dispatch-skew-live.sh with the
    pinned Postgres image, the skew-repo checkouts and the two binaries that build actions made.

    Args:
      name: the pass arm's name, which ends in _test.
    """
    tags = ["requires-docker"]
    input_labels = _repo_files()
    for variable, build in _BUILDS.items():
        for suffix, label in _build_files(build).items():
            input_labels["SKEW_%s%s" % (variable, suffix)] = label
    images = image_attributes([_IMAGE])

    # go_sdk, not go: the go tool brings @go_module_proxy, which no build here reads.
    tools = tool_attributes(["git", "go_sdk", "jj", "jq", "omp", "postgresql"] + images.tools)
    env = {
        "LEGION_WRAPPED_TEST": "$(rlocationpath %s)" % _LAUNCHER,
        "SKEW_PG_TAG": IMAGE_TAGS[_IMAGE],
        "SKEW_POSTGRES_BINARY": "$(rlocationpath %s)" % _SKEW_POSTGRES,
        "SKEW_TEST2JSON": "$(rlocationpath %s)" % _TEST2JSON,
        "SKEW_WITH_TOOLS": "$(rlocationpath %s)" % _WITH_TOOLS,
    } | {variable: "$(rlocationpath %s)" % label for variable, label in input_labels.items()}
    data = merge_data([
        _LAUNCHER,
        _SKEW_POSTGRES,
        _TEST2JSON,
        _WITH_TOOLS,
        "//bazel/images:postgres_image_owner",
        "//scripts:e2e/daemon-dispatch-skew-event.jq",
        "//scripts:e2e/daemon-dispatch-skew-go-failures.sh",
        "//scripts:e2e/daemon-dispatch-skew-live-go.sh",
        "//scripts:e2e/daemon-dispatch-skew.sh",
    ] + input_labels.values(), images.data + tools.data)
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
