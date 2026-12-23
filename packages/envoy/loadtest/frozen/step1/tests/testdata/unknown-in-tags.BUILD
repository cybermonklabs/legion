load("//bazel/go:defs.bzl", "anchored", "go_test")
load("//bazel/unknown:things.bzl", "EXTRA_TAGS")

go_test(
    name = "api_test",
    args = [
        "-test.skip",
        anchored(["TestSomethingElse"]),
    ],
    tags = EXTRA_TAGS + ["resources:memory:9600"],
)
