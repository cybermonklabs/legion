"""go_inner_test: the dispatch-fence trace driver's Go test, one more for each Go fault, built from
that fault's patch (//bazel:go_patch.bzl), and the model's target, which holds them all and maps
each fault to its own test."""

load("@rules_go//go:def.bzl", _go_test = "go_test")
load("//bazel:go_patch.bzl", "go_patched_library")
load("//bazel/go:defs.bzl", "all_files")
load("//bazel/sh:defs.bzl", "step_args")
load("//bazel/tools:defs.bzl", "with_tools_test")

def go_inner_test(name, step, deps = [], fault_base = None, faults = {}, **kwargs):
    """rules_go's go_test, tagged ci-inner and manual, with no args or services of its own; one
    such test for each of `faults`, which links `fault_base` built from that fault's patch; and the
    model's target, step, which holds them in its data and runs the replay inside the models
    command.

    Their manual tag keeps the tests out of the ci job, which tests with --test_tag_filters=-manual,
    so only the model's target runs them, and that target carries every attribute of the run
    (bazel/test-inventory.sh names one left on the inner alone). The test is not go_tagged_inner,
    which needs an ordinary go_test as `of`, a second test in the population, nor the inner of
    bazel/go/defs.bzl's go_test, which always passes -test.paniconexit0, which a step_test cannot
    carry. It declares the package's all_files as bazel/go/defs.bzl's rules do, and each test holds
    //:bazel_pins in its data as every test target does, which its step holds too.

    Each fault's test is `<name>_<fault>`, and its library `<name>_<fault>_patched_library`
    (go_patched_library), so Bazel builds the faulted replay the models command runs in place of
    go test of a patched tree, whose build would otherwise fall inside the step's deadline. The
    step's MODELS_GO_TEST_BINARY (tools/models/internal/runner/go.go) names the test as its binary
    and maps each fault to that fault's own test, from the one faults dict that builds them, so no
    fault runs the unpatched executable or another fault's. The step holds each fault's test
    through `<name>_<fault>_executable`, a filegroup of its executable alone, whose runfiles path is
    the test's: bazel/go/go_name_lists.py reads a service test as the one inner Go test its data
    holds, the test the step's command runs, and the models command runs the faults' tests
    itself.

    The step runs its command from the checkout (bazel/sh:checkout.sh, step_args), as
    tool_step_test runs one, but under with_tools_test directly: tool_step_test adds the job's
    server URLs to an external step's env_inherit, and Bazel gives an inherited variable the
    client's value over env, so an exported DISPATCH_TEST_DATABASE_URL would replace the URL of the
    server the step's services start.

    Args:
      name: the test's name, as Gazelle writes it.
      step: the model's target: with_tools_test's attributes, with `command`, the words checkout.sh
        runs, in place of test and args, and `declaration`, its MODELS_GO_TEST_BINARY less binary
        and faults, in place of env; its data gains the test, each fault's executable and
        //:bazel_pins.
      deps: the test's deps, as Gazelle writes them.
      fault_base: the label in deps that each fault's patch changes.
      faults: {fault name: its patch file}, as tests/models/manifest.json names them.
      **kwargs: passed to rules_go's go_test (srcs).
    """
    all_files()
    _go_test(name = name, deps = deps, data = ["//:bazel_pins"], tags = ["ci-inner", "manual"], **kwargs)
    if faults and fault_base not in deps:
        fail("%s: fault_base %r is not one of its deps, so no fault's patch would reach the test" % (name, fault_base))
    tests = {}
    for fault, patch in faults.items():
        tests[fault] = "%s_%s" % (name, fault)
        library = "%s_patched_library" % tests[fault]
        go_patched_library(name = library, base = fault_base, patch = patch, tags = ["manual"])
        _go_test(
            name = tests[fault],
            deps = [":" + library if dep == fault_base else dep for dep in deps],
            data = ["//:bazel_pins"],
            tags = ["ci-inner", "manual"],
            **kwargs
        )
        native.filegroup(name = tests[fault] + "_executable", srcs = [":" + tests[fault]], tags = ["manual"], testonly = True)
    step = dict(step)
    declaration = step.pop("declaration")
    with_tools_test(
        test = "//bazel/sh:checkout.sh",
        args = step_args(step.pop("command")),
        data = step.pop("data") + [":" + name] + [":%s_executable" % test for test in tests.values()] + ["//:bazel_pins"],
        env = {"MODELS_GO_TEST_BINARY": json.encode(declaration | {
            "binary": "$(rlocationpath :%s)" % name,
            "faults": {fault: "$(rlocationpath :%s_executable)" % test for fault, test in tests.items()},
        })},
        **step
    )
