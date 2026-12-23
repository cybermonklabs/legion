load("//bazel/go:defs.bzl", "anchored", "go_test", "go_test_part")
load("//bazel/unknown:things.bzl", "MYSTERY", mystery_rule = "rule_of_mystery")

UNHEARD = a_function_no_file_defines()

SKIPPED = ["TestSomethingElse"]

go_test(
    name = "api_test",
    args = [
        "-test.skip",
        anchored(SKIPPED),
    ],
    env = {"IMAGE": MYSTERY["//images:one"]},
    tags = ["resources:memory:9600"],
)

mystery_rule(
    name = "unrelated",
    value = UNHEARD + MYSTERY,
)

go_test_part(
    name = "api_other_test",
    of = "api_test",
    args = [
        "-test.run",
        anchored(["TestAnotherOne"]),
    ],
    env = {"IMAGE": MYSTERY["//images:two"]},
    tags = ["resources:memory:2500"],
)
