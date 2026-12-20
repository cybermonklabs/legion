"""Tests the cache rule of the Dispatch build action.

The host-tool identity reaches dispatch_build as --define=legion_dispatch_build_tools, which a
Starlark transition cannot set, so no analysis test here can give it; the pull request's aquery
comparison shows the define keys the release build and no other action.
"""

load("@bazel_skylib//lib:unittest.bzl", "asserts", "unittest")
load(":builds.bzl", "dispatch_build_requirements")

def _requirements_impl(ctx):
    env = unittest.begin(ctx)
    asserts.equals(env, {"no-cache": "1", "requires-network": "1"}, dispatch_build_requirements(""))
    asserts.equals(env, {"requires-network": "1"}, dispatch_build_requirements("v1:sha256:" + "a" * 64))
    return unittest.end(env)

# With no identity the build runs every time and is never served from a cache; with one it may be.
dispatch_build_requirements_test = unittest.make(_requirements_impl)
