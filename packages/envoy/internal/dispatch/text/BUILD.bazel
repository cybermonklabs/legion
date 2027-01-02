load("//bazel/go:defs.bzl", "go_library", "go_test")

# gazelle:build_tags testhooks

go_library(
    name = "text",
    srcs = [
        "anchored_diff.go",
        "bytes.go",
        "code.go",
        "code_spans.go",
        "dashboard_pages.go",
        "diff.go",
        "digit_byte.go",
        "directive.go",
        "doc.go",
        "drop_fences.go",
        "head_runes.go",
        "html_block.go",
        "nohooks.go",
        "origins.go",
        "party_escape.go",
        "reference_images.go",
        "refs.go",
        "refs_address.go",
        "refs_extract.go",
        "refs_page.go",
        "storable_text.go",
        "table_rows.go",
        "testhooks.go",
        "units16.go",
        "word_rune.go",
        "words.go",
        "written_keys.go",
    ],
    embedsrcs = ["dashboard-pages.json"],
    importpath = "github.com/sjawhar/envoy/internal/dispatch/text",
    visibility = ["//packages/envoy:__subpackages__"],
    deps = [
        "//packages/envoy/internal/contracts/keyshape",
        "//packages/envoy/internal/weborigin",
        "@com_github_pmezard_go_difflib//difflib",
    ],
)

go_test(
    name = "text_test",
    srcs = [
        "bytes_test.go",
        "code_test.go",
        "dashboard_pages_test.go",
        "diff_test.go",
        "drop_fences_test.go",
        "fence_cases_test.go",
        "head_runes_test.go",
        "key_cases_test.go",
        "origins_test.go",
        "party_escape_test.go",
        "refs_hooks_test.go",
        "refs_href_test.go",
        "refs_test.go",
        "small_text_cases_test.go",
        "storable_text_test.go",
        "units16_test.go",
        "whitespace_fixture_test.go",
    ],
    case_caps = "//bazel/casecap/fragments:packages/envoy/internal/dispatch/text/text_test.tsv",
    data = glob(["testdata/**"]) + [
        "//packages/contracts:fixtures/go-unicode-isspace.json",  # keep
        "//packages/envoy/internal/dispatch/pmdoc:files_testdata_corpus_any_md",  # keep
    ],
    embed = [":text"],
    deps = [
        "//packages/envoy/internal/dispatch/text/fencecases",
        "//packages/envoy/internal/dispatch/text/smalltextcases",
        "//packages/envoy/internal/dispatch/text/units16cases",
        "@com_github_pmezard_go_difflib//difflib",
    ],
)

# Files the tests of other packages read, each named in the data of that test.
# keep
exports_files(
    [
        "testdata/cases/fences.json",
        "testdata/cases/keys.json",
        "testdata/cases/small-texts.json",
        "testdata/dispatch-href-references.json",
        "testdata/dispatch-text-references.json",
        "testdata/cases/units16.json",
        "testdata/head-refs.json",
    ],
    visibility = [
        "//packages/daemon/internal/record:__pkg__",
        "//packages/envoy/cmd/dispatch:__pkg__",
        "//packages/envoy/internal/dispatch/api:__subpackages__",
        "//packages/envoy/internal/dispatch/delivery:__pkg__",
        "//packages/envoy/internal/dispatch/doctext:__pkg__",
        "//packages/envoy/internal/dispatch/doctext/compare:__pkg__",
        "//packages/envoy/internal/dispatch/itemblocks:__pkg__",
        "//packages/envoy/internal/dispatch/model:__pkg__",
        "//packages/envoy/internal/dispatch/pmdoc:__pkg__",
        "//packages/envoy/internal/dispatch/refs:__pkg__",
        "//packages/envoy/internal/dispatch/specform:__pkg__",
        "//packages/envoy/internal/dispatch/store:__pkg__",
        "//packages/envoy/internal/dispatch/text/mentions:__pkg__",
        "//packages/envoy/loadtest:__pkg__",
    ],
)

exports_files(
    ["testdata/cases/body-parties.json"],
    visibility = [
        "//packages/daemon/internal/daemon:__pkg__",
        "//packages/daemon/internal/record:__pkg__",
        "//packages/envoy/internal/dispatch/pmdoc:__pkg__",
    ],
)

# The files the Bun tests of //packages/contracts read by relative path, and gen-go.ts --check
# compares with its renders, named in their data.
# keep
filegroup(
    name = "reads_contracts",
    srcs = [
        "dashboard-pages.json",
        "testdata/dispatch-block-id-encodings.json",
        "testdata/dispatch-code-ranges.json",
        "testdata/dispatch-href-references.json",
        "testdata/dispatch-text-references.json",
    ],
    visibility = ["//packages/contracts:__pkg__"],
)

# The head table web/src/features/refs/head-refs.test.ts of //packages/dispatch reads.
# keep
filegroup(
    name = "reads_dispatch",
    srcs = ["testdata/head-refs.json"],
    visibility = ["//packages/dispatch:__pkg__"],
)

# keep
filegroup(
    name = "reads_proof_editor",
    srcs = [
        "testdata/cases/fences.json",
        "testdata/cases/small-texts.json",
        "testdata/dispatch-code-ranges.json",
    ],
    visibility = ["//packages/proof-editor:__pkg__"],
)

# The reference-form fixtures, the text/testdata of this tree's own build in the layout
# packages/envoy/scripts/build-dispatch-build.sh gives an earlier build, which the cacheable
# two-build targets hold (//packages/envoy/cmd/dispatch:dispatch_current_build).
# keep
filegroup(
    name = "files_testdata_any",
    srcs = glob(["testdata/*"]),
    visibility = ["//packages/envoy/cmd/dispatch:__pkg__"],
)
