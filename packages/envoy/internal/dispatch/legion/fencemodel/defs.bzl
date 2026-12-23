"""go_inner_test: the dispatch-fence trace driver's Go test, held by the model's target alone."""

load("@rules_go//go:def.bzl", _go_test = "go_test")
load("//bazel/go:defs.bzl", "all_files")

def go_inner_test(name, **kwargs):
    """rules_go's go_test, tagged ci-inner and manual, with no args or services of its own.

    formal_model_dispatch_fence holds it in its data and runs the replay inside the models command,
    so no CI route selects it apart from that target, and the target carries every attribute of the
    run (bazel/test-inventory.sh names one left on the inner alone). It is not go_tagged_inner,
    which needs an ordinary go_test as `of`, a second test in the population, nor the inner of
    bazel/go/defs.bzl's go_test, which always passes -test.paniconexit0, which a step_test cannot
    carry. It declares the package's all_files as bazel/go/defs.bzl's rules do, and holds
    //:bazel_pins in its data as every test target does (.github/scripts/graph_inputs.py), which
    its step holds too.

    Args:
      name: the test's name, as Gazelle writes it.
      **kwargs: passed to rules_go's go_test (srcs, deps).
    """
    all_files()
    _go_test(name = name, data = ["//:bazel_pins"], tags = ["ci-inner", "manual"], **kwargs)
