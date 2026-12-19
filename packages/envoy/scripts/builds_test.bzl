"""Tests that the Dispatch build action receives the host tool identity."""

load("@bazel_skylib//lib:unittest.bzl", "analysistest", "asserts")

def _with_identity_impl(ctx):
    env = analysistest.begin(ctx)
    actions = [action for action in analysistest.target_actions(env) if action.mnemonic == "DispatchBuild"]
    asserts.equals(env, 1, len(actions))
    if actions:
        asserts.equals(env, "fixture-host-identity", actions[0].env.get("LEGION_DISPATCH_BUILD_TOOLS"))
    return analysistest.end(env)

dispatch_build_identity_test = analysistest.make(
    _with_identity_impl,
    config_settings = {"//command_line_option:action_env": ["LEGION_DISPATCH_BUILD_TOOLS=fixture-host-identity"]},
)
