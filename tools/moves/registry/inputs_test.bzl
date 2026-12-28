"""patch_build_files_test: which BUILD files registry_head_bazel's tree takes for a patch."""

load("@bazel_skylib//lib:unittest.bzl", "asserts", "unittest")
load(":inputs.bzl", "patch_build_files")

def _patch_build_files_test_impl(ctx):
    env = unittest.begin(ctx)
    for line, want in {
        "+    \"@@//a:flag\": Label(\"@//b/c:none\"),": ["a/BUILD.bazel", "b/c/BUILD.bazel"],
        "+load('@//d')": ["d/BUILD.bazel"],
        "+    \"@@//:root\",": ["BUILD.bazel"],
        "+    \"@other//e:flag\",": [],
        "-    \"@@//removed:flag\",": [],
        "     \"@@//context:flag\",": [],
    }.items():
        asserts.equals(env, want, patch_build_files(line), "the packages of %s" % line)
    asserts.equals(env, ["a/BUILD.bazel", "b/BUILD.bazel"], patch_build_files("--- a/x\n+++ b/x\n+@@//a:x\n @@//c:x\n+@@//b:x\n"), "each added line counts")
    return unittest.end(env)

patch_build_files_test = unittest.make(_patch_build_files_test_impl)
