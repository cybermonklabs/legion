load("//bazel/go:defs.bzl", "go_library", "go_test")

go_library(
    name = "stored",
    srcs = [
        "documents.go",
        "questions.go",
        "small.go",
        "stored.go",
    ],
    importpath = "github.com/sjawhar/envoy/internal/dispatch/doctext/compare/stored",
    visibility = ["//packages/envoy:__subpackages__"],
    deps = [
        "//packages/envoy/clock",
        "//packages/envoy/internal/dispatch/doctext",
        "//packages/envoy/internal/dispatch/doctext/compare",
        "//packages/envoy/internal/dispatch/itemblocks",
        "//packages/envoy/internal/dispatch/pagedread",
        "//packages/envoy/internal/dispatch/refs",
        "//packages/envoy/internal/dispatch/store",
        "//packages/envoy/internal/dispatch/text",
        "//packages/envoy/internal/dispatch/versions",
        "@com_github_jackc_pgx_v5//:pgx",
    ],
)

go_test(
    name = "stored_test",
    size = "small",
    timeout = "short",
    srcs = [
        "main_test.go",
        "pages_test.go",
        "questions_test.go",
        "stored_test.go",
    ],
    embed = [":stored"],
    services = ["postgres_dispatch"],
    shards = 1,  # keep
    deps = [
        "//packages/envoy/clock",
        "//packages/envoy/internal/dispatch/doctext",
        "//packages/envoy/internal/dispatch/doctext/compare",
        "//packages/envoy/internal/dispatch/doctext/doctexttest",
        "//packages/envoy/internal/dispatch/itemblocks",
        "//packages/envoy/internal/dispatch/pagedread",
        "//packages/envoy/internal/dispatch/pmdoc",
        "//packages/envoy/internal/dispatch/refs",
        "//packages/envoy/internal/dispatch/store",
        "//packages/envoy/internal/dispatch/store/storetest",
        "//packages/envoy/internal/dispatch/text",
        "//packages/envoy/internal/dispatch/versions",
        "@com_github_google_uuid//:uuid",
        "@com_github_jackc_pgerrcode//:pgerrcode",
        "@com_github_jackc_pgx_v5//:pgx",
        "@com_github_jackc_pgx_v5//pgconn",
    ],
)
