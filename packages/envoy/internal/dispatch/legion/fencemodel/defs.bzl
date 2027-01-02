"""go_inner_test, the dispatch-fence trace driver's Go test binary with an executable for each Go
fault built from that fault's patch (//bazel:go_patch.bzl), and go_model_test, the model's target,
which runs the replay and maps each fault to its own executable."""

load("@rules_go//go:def.bzl", _go_test_binary = "go_test_binary")
load("//bazel:go_patch.bzl", "go_patched_library")
load("//bazel/go:defs.bzl", "all_files")
load("//bazel/tools:defs.bzl", "with_tools_test")
load("//packages/envoy:test_tags.bzl", "envoy_test_tags")

def _fault_executable(inner, fault):
    return "%s_%s" % (inner, fault)

def go_inner_test(name, deps = [], fault_base = None, faults = {}, **kwargs):
    """rules_go's go_test_binary, testonly and tagged ci-inner, with no args or services of its
    own, and for each of `faults` a test executable, `<name>_<fault>`, tagged manual, which links
    `fault_base` built from that fault's patch. Each compiles with the package's envoy_test_tags,
    as bazel/go/defs.bzl's go_test does.

    It is no test target, so no test run starts it apart from the model's target, which carries
    every attribute of the run (bazel/test-inventory.sh names one left on the inner alone), as the
    inner of bazel/go/defs.bzl's go_test is. It is not go_tagged_inner, which needs an ordinary
    go_test as `of`, a second test in the population, nor the inner of bazel/go/defs.bzl's go_test,
    which always passes -test.paniconexit0, which the model's target cannot carry. It declares the
    package's all_files as bazel/go/defs.bzl's rules do, and holds //:bazel_pins in its data as
    every test target does, which the model's target holds too.

    A fault's executable is a go_test_binary, testonly, with its library
    `<name>_<fault>_patched_library` (go_patched_library): Bazel builds the faulted replay the
    models command runs in place of go test of a patched tree, whose build would otherwise fall
    inside the target's deadline. It is no test, so no test run starts it alone. It is tagged
    manual, as its patched library is, so that no wildcard names either and Bazel builds both only
    as data of the model's target; and it carries no ci-inner tag, since bazel/go/go_name_lists.py
    reads the model's target as holding one ci-inner Go test.

    Args:
      name: the test's name, as Gazelle writes it.
      deps: the test's deps, as Gazelle writes them.
      fault_base: the label in deps that each fault's patch changes.
      faults: {fault name: its patch file}, as tests/models/manifest.json names them.
      **kwargs: passed to rules_go's go_test_binary (srcs).
    """
    all_files()
    gotags = envoy_test_tags(native.package_name())
    _go_test_binary(name = name, deps = deps, data = ["//:bazel_pins"], gotags = gotags, tags = ["ci-inner"], testonly = True, **kwargs)
    if faults and fault_base not in deps:
        fail("%s: fault_base %r is not one of its deps, so no fault's patch would reach the test" % (name, fault_base))
    for fault, patch in faults.items():
        executable = _fault_executable(name, fault)
        library = executable + "_patched_library"
        go_patched_library(name = library, base = fault_base, patch = patch, tags = ["manual"])
        _go_test_binary(
            name = executable,
            deps = [":" + library if dep == fault_base else dep for dep in deps],
            data = ["//:bazel_pins"],
            gotags = gotags,
            tags = ["manual"],
            testonly = True,
            **kwargs
        )

def go_model_test(name, inner, faults, command, declaration, data, size, deadline, services, tags, tools, env_inherit):
    """The model's target: with_tools_test of bazel/sh:checkout.sh, which runs `command` from the
    checkout. Its MODELS_GO_TEST_BINARY (tools/models/internal/runner/go.go) is
    `declaration` with the go_inner_test `inner` as its binary and each of `faults` mapped to that
    fault's own executable, so no fault runs the unpatched replay or another fault's.

    env_inherit names none of the job's server URLs: Bazel gives an inherited variable the client's
    value over env, so an exported DISPATCH_TEST_DATABASE_URL would replace the URL of the server
    `services` starts.

    Args:
      name: the target's name.
      inner: the name of the go_inner_test it runs.
      faults: the faults dict that go_inner_test took; its keys name the executables.
      command: the words checkout.sh runs, none with a space or a quote in it: Bazel splits args as a shell does.
      declaration: MODELS_GO_TEST_BINARY, less binary and faults.
      data: the target's data; it gains the inner test, each fault's executable and //:bazel_pins.
      size: with_tools_test's size.
      deadline: with_tools_test's deadline.
      services: with_tools_test's services.
      tags: with_tools_test's tags.
      tools: with_tools_test's tools.
      env_inherit: with_tools_test's env_inherit.
    """
    executables = {fault: ":" + _fault_executable(inner, fault) for fault in faults}
    with_tools_test(
        name = name,
        size = size,
        test = "//bazel/sh:checkout.sh",
        args = ["--"] + command,
        command_case = True,
        data = data + [":" + inner] + executables.values() + ["//:bazel_pins"],
        deadline = deadline,
        env = {"MODELS_GO_TEST_BINARY": json.encode(declaration | {
            "binary": "$(rlocationpath :%s)" % inner,
            "faults": {fault: "$(rlocationpath %s)" % executable for fault, executable in executables.items()},
        })},
        env_inherit = env_inherit,
        services = services,
        tags = tags,
        tools = tools,
    )
