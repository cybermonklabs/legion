load("//bazel/go:defs.bzl", "go_library")

go_library(
    name = "pagedread",
    srcs = ["pagedread.go"],
    importpath = "github.com/sjawhar/envoy/internal/dispatch/pagedread",
    visibility = ["//packages/envoy:__subpackages__"],
    deps = [
        "//packages/envoy/clock",
        "@com_github_jackc_pgerrcode//:pgerrcode",
        "@com_github_jackc_pgx_v5//:pgx",
        "@com_github_jackc_pgx_v5//pgconn",
    ],
)
