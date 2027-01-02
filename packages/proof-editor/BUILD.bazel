load("//bazel/bun:defs.bzl", "bun_script_test", "bun_test")
load("//bazel/go:defs.bzl", "all_files")  # keep
load("//bazel/go:workspace_sources.bzl", "workspace_sources")  # keep
load("//bazel/tools:defs.bzl", "with_tools_test")
load(":parts.bzl", "bun_test_parts")

_HARD_BREAK_TEST = "tests/hard-break-before-html.test.ts"

_HARD_BREAK_GRID_TESTS = [
    "tests/hard-break-before-html-grid-1.test.ts",
    "tests/hard-break-before-html-grid-2.test.ts",
    "tests/hard-break-before-html-grid-3.test.ts",
    "tests/hard-break-before-html-grid-4.test.ts",
    "tests/hard-break-before-html-grid-5.test.ts",
    "tests/hard-break-before-html-grid-6.test.ts",
]

_HARD_BREAK_GRID = "tests/hard-break-before-html-grid.ts"

_LIVE_TABLE_TESTS = glob(["tests/table-*.test.ts"]) + [
    "tests/cell-line-widths.test.ts",
    "tests/copy-selected-cells.test.ts",
]

_LIVE_EDITING_TESTS = [
    "tests/empty-list-paragraph.test.ts",
    "tests/file-insertion.test.ts",
    "tests/insert-menu-items.test.ts",
    "tests/insert-menu.test.ts",
    "tests/whole-text-input-composition.test.ts",
    "tests/whole-text-input.test.ts",
]

_LIVE_COLLABORATION_TESTS = [
    "tests/outliner-generated.test.ts",
    "tests/outliner.test.ts",
    "tests/progressive-build-host.test.ts",
    "tests/progressive-build.test.ts",
    "tests/shared-undo.test.ts",
]

_LONG_MARKDOWN_TESTS = [
    "tests/heavy-bodies.test.ts",
    "tests/nested-directive.test.ts",
]

_MARKDOWN_TESTS = [
    "tests/live-headless-parity.test.ts",
]

_PARSER_TESTS = [
    "tests/parse-order.test.ts",
    "tests/parser-patches-cost.test.ts",
    "tests/typed-block-parity.test.ts",
]

_MARKDOWN_PASTE_TESTS = [
    "tests/paste-matrix.test.ts",
    "tests/task-form-paste.test.ts",
]

_EDITOR_TEST_DATA = glob(
    ["src/**"],
    exclude = [
        "**/*.test.ts",
        "src/tests/**",
    ],
) + [
    "//packages/contracts:srcs",
    "//packages/design:srcs",
    "//packages/envoy/internal/dispatch/pmdoc:reads_proof_editor",
    "//packages/test-fixtures:srcs",
]

_MARKS_EDITOR_TEST_DATA = [
    "tests/block-schema-fixture.ts",
    "tests/dom-window.ts",
    "tests/marks-editor.ts",
    "tests/paste.ts",
]

_MARKDOWN_ONLY_HELPERS = [
    "tests/live-paste.ts",
    "tests/paste-matrix-cases.ts",
]

_MAIN_TESTS = glob(
    ["**/*.test.ts"],
    exclude = [_HARD_BREAK_TEST] + _HARD_BREAK_GRID_TESTS + _LIVE_EDITING_TESTS + _LIVE_TABLE_TESTS + _LIVE_COLLABORATION_TESTS + _LONG_MARKDOWN_TESTS + _MARKDOWN_TESTS + _PARSER_TESTS + _MARKDOWN_PASTE_TESTS,
)

bun_test_parts(
    name = "bun_test_main",
    size = "small",
    srcs = _MAIN_TESTS,
    data = _EDITOR_TEST_DATA + glob(
        ["tests/**/*.ts"],
        exclude = [
            "**/*.test.ts",
            _HARD_BREAK_GRID,
            "tests/whole-text-input-fixture.ts",
        ] + _MARKDOWN_ONLY_HELPERS,
    ) + [
        "scripts/build-engine-bundle.ts",
        "scripts/display-cases.ts",
        "scripts/markdown-texts.ts",
        "src/tests/harness.ts",
        "tests/fixtures/receipt-pairing.json",
        ":sdk_tarballs",
        "//packages/contracts:fixtures/minutes-attribute-values.json",
        "//packages/dispatch:web/src/features/refs/__fixtures__/display-trees.json",
        "//packages/envoy/cmd/dispatch:reads_proof_editor",
        "//packages/envoy/going:reads_proof_editor",
        "//packages/envoy/internal/dispatch/doctext:reads_proof_editor",
        "//packages/envoy/internal/dispatch/text:reads_proof_editor",
    ],
    parts = [
        [path for path in _MAIN_TESTS if path.startswith("tests/") and path[6] < "c"],
        [path for path in _MAIN_TESTS if path.startswith("tests/") and "c" <= path[6] and path[6] < "e"],
        [path for path in _MAIN_TESTS if path.startswith("tests/") and "e" <= path[6] and path[6] < "m"],
        [path for path in _MAIN_TESTS if path.startswith("tests/") and "m" <= path[6] and path[6] < "t"],
        [path for path in _MAIN_TESTS if path.startswith("tests/task-")],
        [path for path in _MAIN_TESTS if (not path.startswith("tests/") or "t" <= path[6]) and not path.startswith("tests/task-")],
    ],
    tags = ["resources:memory:1200"],
    tools = ["tar"],
)

bun_test_parts(
    name = "bun_test_live_editing",
    size = "small",
    srcs = _LIVE_EDITING_TESTS,
    data = _EDITOR_TEST_DATA + _MARKS_EDITOR_TEST_DATA + [
        "tests/menu-dom.ts",
        "tests/table-actions.ts",
        "tests/two-editors.ts",
        "tests/whole-text-input-fixture.ts",
    ],
    parts = [
        [
            "tests/file-insertion.test.ts",
            "tests/insert-menu.test.ts",
        ],
        [
            "tests/insert-menu-items.test.ts",
        ],
        [
            "tests/empty-list-paragraph.test.ts",
        ],
        [
            "tests/whole-text-input.test.ts",
        ],
        [
            "tests/whole-text-input-composition.test.ts",
        ],
    ],
    tags = ["resources:memory:1200"],
)

bun_test(
    name = "bun_test_live_tables",
    size = "small",
    srcs = _LIVE_TABLE_TESTS,
    data = _EDITOR_TEST_DATA + _MARKS_EDITOR_TEST_DATA + [
        "tests/menu-dom.ts",
        "tests/table-actions.ts",
        "tests/table-alignment-room.ts",
        "tests/two-editors.ts",
        "tests/window-resize-observer.ts",
    ],
    tags = ["resources:memory:1200"],
)

bun_test_parts(
    name = "bun_test_live_collaboration",
    size = "small",
    srcs = _LIVE_COLLABORATION_TESTS,
    data = _EDITOR_TEST_DATA + _MARKS_EDITOR_TEST_DATA + [
        "tests/held-clock.ts",
        "tests/list-key-carets.ts",
        "tests/progressive-build-fixture.ts",
        "tests/table-actions.ts",
        "tests/two-editors.ts",
        "tests/window-resize-observer.ts",
    ],
    parts = [
        [
            "tests/outliner-generated.test.ts",
            "tests/progressive-build-host.test.ts",
            "tests/progressive-build.test.ts",
        ],
        [
            "tests/outliner.test.ts",
            "tests/shared-undo.test.ts",
        ],
    ],
    tags = ["resources:memory:1200"],
)

bun_test(
    name = "bun_test_hard_break_before_html",
    size = "small",
    srcs = [_HARD_BREAK_TEST],
    data = _EDITOR_TEST_DATA + _MARKS_EDITOR_TEST_DATA + [_HARD_BREAK_GRID],
    tags = ["resources:memory:1200"],
)

bun_test_parts(
    name = "bun_test_hard_break_before_html_grid",
    size = "small",
    srcs = _HARD_BREAK_GRID_TESTS,
    data = _EDITOR_TEST_DATA + _MARKS_EDITOR_TEST_DATA + [_HARD_BREAK_GRID],
    parts = [[path] for path in _HARD_BREAK_GRID_TESTS],
    tags = ["resources:memory:1200"],
)

bun_test(
    name = "bun_test_long_markdown",
    size = "small",
    srcs = _LONG_MARKDOWN_TESTS,
    data = _EDITOR_TEST_DATA + [
        "tests/block-schema-fixture.ts",
        "tests/cpu-time.ts",
    ],
    tags = ["resources:memory:1200"],
)

bun_test(
    name = "bun_test_markdown",
    size = "small",
    srcs = _MARKDOWN_TESTS,
    data = _EDITOR_TEST_DATA + _MARKS_EDITOR_TEST_DATA,
    tags = ["resources:memory:1200"],
)

bun_test(
    name = "bun_test_markdown_parsers",
    size = "small",
    srcs = _PARSER_TESTS,
    data = _EDITOR_TEST_DATA + _MARKS_EDITOR_TEST_DATA + [
        "tests/cpu-time.ts",
    ],
    tags = ["resources:memory:1200"],
)

bun_test(
    name = "bun_test_markdown_paste",
    size = "small",
    srcs = _MARKDOWN_PASTE_TESTS,
    data = _EDITOR_TEST_DATA + _MARKS_EDITOR_TEST_DATA + _MARKDOWN_ONLY_HELPERS,
    tags = ["resources:memory:1200"],
)

test_suite(
    name = "bun_test",
    tests = [
        ":bun_test_hard_break_before_html",
        ":bun_test_hard_break_before_html_grid",
        ":bun_test_hard_break_before_html_grid_2",
        ":bun_test_hard_break_before_html_grid_3",
        ":bun_test_hard_break_before_html_grid_4",
        ":bun_test_hard_break_before_html_grid_5",
        ":bun_test_hard_break_before_html_grid_6",
        ":bun_test_live_collaboration",
        ":bun_test_live_collaboration_2",
        ":bun_test_live_editing",
        ":bun_test_live_editing_2",
        ":bun_test_live_editing_3",
        ":bun_test_live_editing_4",
        ":bun_test_live_editing_5",
        ":bun_test_live_tables",
        ":bun_test_long_markdown",
        ":bun_test_main",
        ":bun_test_main_2",
        ":bun_test_main_3",
        ":bun_test_main_4",
        ":bun_test_main_5",
        ":bun_test_main_6",
        ":bun_test_markdown",
        ":bun_test_markdown_parsers",
        ":bun_test_markdown_paste",
    ],
)

bun_script_test(
    name = "typecheck",
    size = "small",
    data = glob([
        "scripts/**/*.ts",
        "src/**/*.mjs",
        "src/**/*.ts",
        "tests/**/*.ts",
    ]) + [
        "tsconfig.json",
        "//packages/contracts:api_documents",
        "//packages/contracts:fixtures/minutes-attribute-values.json",
        "//packages/contracts:srcs",
        "//packages/design:srcs",
        "//packages/test-fixtures:srcs",
    ],
    tools = ["node"],
)

filegroup(
    name = "design_lint_sources",
    srcs = glob(["src/**"]),
    visibility = [
        "//packages/dispatch:__pkg__",
        "//scripts:__pkg__",
    ],
)

filegroup(
    name = "srcs",
    srcs = glob(
        ["src/**"],
        exclude = ["**/*.test.ts"],
    ) + [
        "package.json",
        "tests/failing-store.ts",
        "tests/pending-fixture.ts",
        "tests/pending-raw.ts",
        "tsconfig.json",
        "//packages/contracts:srcs",
        "//packages/design:srcs",
    ],
    visibility = ["//visibility:public"],
)

with_tools_test(
    name = "proof_sdk_offline",
    size = "small",
    args = [
        "bazel/bun/proof-sdk-offline.sh",
        "$(rlocationpath @proof_sdk_offline_fetch//:fetch)",
    ],
    data = [
        "//:bazel_pins",
        "//:bun_install_inputs",
        "//bazel/bun:ci-fault-proxy.py",
        "//bazel/bun:npm-archives.ts",
        "//bazel/bun:proof-sdk-offline.sh",
        "@proof_sdk_offline_fetch//:fetch",
    ],
    test = "//bazel/sh:harness.sh",
    tools = ["bun"],
)

filegroup(
    name = "reads_doctexttest",
    srcs = [
        "scripts/compared-texts.ts",
        "scripts/edit-peer.ts",
        "scripts/markdown-forms.ts",
        "scripts/markdown-texts.ts",
    ],
    visibility = ["//packages/envoy/internal/dispatch:__subpackages__"],
)

filegroup(
    name = "reads_pmdoc_gen",
    srcs = [
        "tests/block-schema-fixture.ts",
        "tests/dom-window.ts",
        "tests/live-paste.ts",
        "tests/marks-editor.ts",
        "tests/paste.ts",
        "//packages/test-fixtures:srcs",
    ],
    visibility = ["//packages/envoy/internal/dispatch/pmdoc/gen:__pkg__"],
)

filegroup(
    name = "reads_scripts_e2e_lib",
    srcs = [
        "tests/block-schema-fixture.ts",
        ":srcs",
    ],
    visibility = ["//scripts/e2e/lib:__pkg__"],
)

exports_files(
    ["package.json"],
    visibility = ["//visibility:public"],
)

exports_files(
    [
        "scripts/build-engine-bundle.ts",
        "scripts/engine-answers.ts",
    ],
    visibility = [
        "//packages/envoy/internal/dispatch/doctext/editorcode:__pkg__",
        "//packages/envoy/internal/dispatch/editorengine:__subpackages__",
    ],
)

exports_files(
    ["LICENSE"],
    visibility = ["//packages/dispatch:__pkg__"],
)

filegroup(
    name = "sdk_tarballs",
    srcs = glob(["proof-sdk-*.tgz"]),
    visibility = ["//:__pkg__"],
)

all_files()

workspace_sources(name = "tree")
