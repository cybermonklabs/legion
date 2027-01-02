load("//bazel/go:by_hand.bzl", "go_test_by_hand")  # keep
load("//bazel/go:defs.bzl", "go_library", "go_test")

# gazelle:build_tags editorengine

go_library(
    name = "compare",
    srcs = [
        "code.go",
        "documents.go",
        "large.go",
        "places.go",
        "report.go",
        "spellings.go",
        "texts.go",
    ],
    importpath = "github.com/sjawhar/envoy/internal/dispatch/doctext/compare",
    visibility = ["//packages/envoy:__subpackages__"],
    deps = [
        "//packages/envoy/clock",
        "//packages/envoy/internal/dispatch/doctext",
        "//packages/envoy/internal/dispatch/pmdoc",
        "//packages/envoy/internal/dispatch/text",
    ],
)

go_test(
    name = "compare_test",
    size = "small",
    timeout = "short",
    srcs = [
        "causes_test.go",
        "code_forms_test.go",
        "code_test.go",
        "documents_test.go",
        "generated_test.go",
        "large_test.go",
        "report_test.go",
        "texts_test.go",
        "under_bun_test.go",
        "under_v8_test.go",
    ],
    data = [
        "//packages/envoy/internal/dispatch/pmdoc:files_testdata_corpus_any_md",  # keep
        "//packages/envoy/internal/dispatch/text:testdata/cases/small-texts.json",  # keep
        "//packages/proof-editor:reads_doctexttest",  # keep
    ],
    shards = 1,  # keep
    tools = [
        "bun",
        "source_tree",
    ],  # keep
    deps = [
        ":compare",
        "//packages/envoy/clock/clocktest",
        "//packages/envoy/internal/dispatch/doctext",
        "//packages/envoy/internal/dispatch/doctext/doctexttest",
        "//packages/envoy/internal/dispatch/doctext/editorcode",
        "//packages/envoy/internal/dispatch/editorengine",
        "//packages/envoy/internal/dispatch/pmdoc",
        "//packages/envoy/internal/dispatch/text",
        "//packages/envoy/internal/dispatch/text/smalltextcases",
    ],
)

# keep
go_test_by_hand(
    name = "documents_v8",
    gotags = ["editorengine"],
    of = "compare_test",
    tests = ["TestBothCopiesAgreeOnGeneratedDocuments"],
)
