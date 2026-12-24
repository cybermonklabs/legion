"""go_inner_test: the dispatch-fence trace driver's Go test, held by the model's target alone,
and one more for each Go fault, built from that fault's patch (//bazel:go_patch.bzl)."""

load("@rules_go//go:def.bzl", _go_test = "go_test")
load("//bazel:go_patch.bzl", "go_patched_library")
load("//bazel/go:defs.bzl", "all_files")

def go_inner_test(name, deps = [], fault_base = None, faults = {}, **kwargs):
    """rules_go's go_test, tagged ci-inner and manual, with no args or services of its own, and
    one such test for each of `faults`, which links `fault_base` built from that fault's patch.

    formal_model_dispatch_fence holds them in its data and runs the replay inside the models
    command, so no CI route selects them apart from that target, and the target carries every
    attribute of the run (bazel/test-inventory.sh names one left on the inner alone). It is not
    go_tagged_inner, which needs an ordinary go_test as `of`, a second test in the population, nor
    the inner of bazel/go/defs.bzl's go_test, which always passes -test.paniconexit0, which a
    step_test cannot carry. It declares the package's all_files as bazel/go/defs.bzl's rules do,
    and each test holds //:bazel_pins in its data as every test target does
    (.github/scripts/graph_inputs.py), which its step holds too.

    Each fault's test is `<name>_<fault>`, and its library `<name>_<fault>_patched_library`
    (go_patched_library), so Bazel builds the faulted replay the models command runs in place of
    go test of a patched tree (the `faults` of the leg's MODELS_GO_TEST_BINARY), whose build would
    otherwise fall inside the step's deadline.

    Args:
      name: the test's name, as Gazelle writes it.
      deps: the test's deps, as Gazelle writes them.
      fault_base: the label in deps that each fault's patch changes.
      faults: {fault name: its patch file}, as tests/models/manifest.json names them.
      **kwargs: passed to rules_go's go_test (srcs).
    """
    all_files()
    _go_test(name = name, deps = deps, data = ["//:bazel_pins"], tags = ["ci-inner", "manual"], **kwargs)
    if faults and fault_base not in deps:
        fail("%s: fault_base %r is not one of its deps, so no fault's patch would reach the test" % (name, fault_base))
    for fault, patch in faults.items():
        library = "%s_%s_patched_library" % (name, fault)
        go_patched_library(name = library, base = fault_base, patch = patch, tags = ["manual"])
        _go_test(
            name = "%s_%s" % (name, fault),
            deps = [":" + library if dep == fault_base else dep for dep in deps],
            data = ["//:bazel_pins"],
            tags = ["ci-inner", "manual"],
            **kwargs
        )
