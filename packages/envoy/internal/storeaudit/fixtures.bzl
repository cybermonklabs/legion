"""The programs that prove the store audit's generated builds (packages/envoy/internal/lint/storesites)."""

load("//bazel/go:defs.bzl", "go_binary")
load(":generated.bzl", "generated_library")
load(":index.bzl", "MODULE", "RECORDER")
load(":native.bzl", "observed_test_library")

_TESTDATA = "internal/lint/storesites/testdata/"

def fixture_root(program):
    """Returns the import path of the main package at testdata/program."""
    return MODULE + _TESTDATA + program

def fixture_label(program, target):
    """Returns target's label in the package testdata/program."""
    return "//packages/envoy/%s%s:%s" % (_TESTDATA, program, target)

def fixture_program(name, library, generation, gc_linkopts = []):
    """Declares the three builds of the main package of this BUILD file.

    Args:
      name: the untagged binary of the original sources. name_source is their storeaudit binary, which
        the generator reads, and name_storeaudit the storeaudit binary of the generated sources.
      library: the package's go_library.
      generation: the generated_sources that has the package among its roots.
      gc_linkopts: the link options of all three.
    """
    untagged = {
        "testonly": True,
        "gc_linkopts": gc_linkopts,
        "pure": "on",
        "race": "off",
        "visibility": ["//packages/envoy:__subpackages__"],
    }
    tagged = dict(
        untagged,
        gotags = ["storeaudit"],
        x_defs = {RECORDER + ".Root": MODULE + native.package_name().removeprefix("packages/envoy/")},
    )
    embedded = library
    if name == "callables":
        embedded = ":" + name + "_observed"
        observed_test_library(
            name = name + "_observed",
            testonly = True,
            library = library,
            tags = ["manual"],
        )
    go_binary(name = name, embed = [embedded], **untagged)
    go_binary(name = name + "_source", embed = [library], tags = ["manual"], **tagged)
    generated_library(
        name = name + "_generated",
        testonly = True,
        generation = generation,
        library = library,
        tags = ["manual"],
    )
    go_binary(name = name + "_storeaudit", embed = [":" + name + "_generated"], **tagged)
