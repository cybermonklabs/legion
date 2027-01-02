"""test_file: the test target of one file of the tests of leanplug.

As in tools/incremental/observer, the test program is a rust_binary that rustc builds with --test, and a program_test
runs it (bazel/rust/defs.bzl): the program's compile has no tag of the test, so it may run where other compiles run. Each
file has a program of its own, so that its targets come and go with the file; each program is one more link.
"""

load("@rules_rust//rust:defs.bzl", "rust_binary")
load("//bazel/rust:defs.bzl", "program_test")

CRATES = [
    "@rust_crates//:libc",
    "@rust_crates//:memchr",
    "@rust_crates//:serde",
    "@rust_crates//:serde_json",
    "@rust_crates//:sha2",
]

def test_file(name, src = None, modules = [], programs = {}, data = [], env = {}, size = "small", tags = []):
    """The program `NAME_tests` of the file and the test `NAME_test` that runs it.

    Args:
        name: the file's name without `.rs`.
        src: the file, tests/NAME.rs where it is not given.
        modules: the files of the modules that the file declares.
        programs: the programs of the package that the test starts, by their Cargo names. The test finds each as Cargo
            gives it, in CARGO_BIN_EXE_<name>: here the path from the directory where the test starts.
        data: other files that the test reads.
        env: more variables that the program is built with, as rustc_env.
        size: the test's size.
        tags: the test's tags. Each test runs on the runner (no-remote), as those of the recorder, which a build of
            leanplug starts for its native steps.
    """
    src = src or "tests/%s.rs" % name
    rustc_env = {"CARGO_BIN_EXE_" + program: "$(rootpath %s)" % label for program, label in programs.items()}
    rustc_env.update(env)
    rust_binary(
        name = name + "_tests",
        testonly = True,
        srcs = [src] + modules,
        crate_root = src,
        data = programs.values() + data,
        edition = "2024",
        rustc_env = rustc_env,
        rustc_flags = ["--test"],
        tags = [tag for tag in tags if tag == "manual"],
        deps = CRATES + [
            ":leanplug_lib",
            "//tools/incremental/engine",
        ],
    )
    program_test(
        name = name + "_test",
        size = size,
        program = ":%s_tests" % name,
        tags = ["no-remote"] + tags,
    )
