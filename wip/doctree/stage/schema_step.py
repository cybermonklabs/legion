import pathlib, re, shutil, sys
base, out = pathlib.Path(sys.argv[1]), pathlib.Path(sys.argv[2])
P = 'packages/envoy/internal/dispatch/pmdoc'
OLD, NEW = f'//{P}:schema/blocks.json', f'//{P}/schema:blocks.json'
changed = {}
def read(p): return changed.get(p) or (base / p).read_text()
def put(p, old, new, n=1):
    t = read(p); assert t.count(old) == n, (p, old, t.count(old)); changed[p] = t.replace(old, new)
def sort_labels(p):
    pass
changed[f'{P}/schema/schema.go'] = '''// Package schema holds the two files of the document schema as bytes.
package schema

import _ "embed"

// Blocks is blocks.json, the block schema manifest this build declares.
//
//go:embed blocks.json
var Blocks []byte

// BlockNodeTypes is block-node-types.json, the names of the Proof schema's block nodes.
//
//go:embed block-node-types.json
var BlockNodeTypes []byte
'''
changed[f'{P}/schema/BUILD.bazel'] = f'''load("//bazel/go:defs.bzl", "go_library")

go_library(
    name = "schema",
    srcs = ["schema.go"],
    embedsrcs = [
        "block-node-types.json",
        "blocks.json",
    ],
    importpath = "github.com/sjawhar/envoy/internal/dispatch/pmdoc/schema",
    visibility = ["//packages/envoy:__subpackages__"],
)

# keep
exports_files(
    [
        "block-node-types.json",
        "blocks.json",
        "schema.go",
    ],
    visibility = [
        "//packages/dispatch:__pkg__",
        "//packages/envoy/cmd/dispatch:__pkg__",
        "//packages/envoy/internal/dispatch/pmdoc:__subpackages__",
        "//packages/pi-legion:__pkg__",
    ],
)
'''
put(f'{P}/schema.go', '	_ "embed"\n', '')
put(f'{P}/schema.go', '	"github.com/sjawhar/envoy/internal/dispatch/blockwire"\n', '	"github.com/sjawhar/envoy/internal/dispatch/blockwire"\n	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schema"\n')
put(f'{P}/schema.go', '//go:embed schema/blocks.json\nvar blockSchemaJSON []byte\n', 'var blockSchemaJSON = schema.Blocks\n')
put(f'{P}/node.go', '	_ "embed"\n', '')
put(f'{P}/node.go', '	"strings"\n)\n', '	"strings"\n\n	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schema"\n)\n')
put(f'{P}/node.go', '//go:embed schema/block-node-types.json\nvar blockNodeTypesJSON []byte\n', 'var blockNodeTypesJSON = schema.BlockNodeTypes\n')
b = f'{P}/BUILD.bazel'
put(b, '''    embedsrcs = [
        "schema/block-node-types.json",
        "schema/blocks.json",
    ],
''', '')
put(b, '''        "//packages/envoy/internal/dispatch/memorybudget",
        "//packages/envoy/internal/dispatch/text",
        "@com_github_google_uuid//:uuid",
''', f'''        "//packages/envoy/internal/dispatch/memorybudget",
        "//{P}/schema",
        "//packages/envoy/internal/dispatch/text",
        "@com_github_google_uuid//:uuid",
''')
put(b, '''    ]) + [
        "schema/blocks.json",
        "testdata/browser-attributes.json",
        "testdata/engine-answers.json",
        "testdata/fixtures.json",
        "testdata/plan-with-pull-request.json",
        "testdata/plan-with-pull-request.md",
        "testdata/splices.json",
        "testdata/task-form-live.json",
        "testdata/task-form-live-main.json",
        "testdata/task-form-near.json",
        "testdata/task-form-paste.json",
        "testdata/typed-fence-lines.json",
    ],
''', f'''    ]) + [
        "testdata/browser-attributes.json",
        "testdata/engine-answers.json",
        "testdata/fixtures.json",
        "testdata/plan-with-pull-request.json",
        "testdata/plan-with-pull-request.md",
        "testdata/splices.json",
        "testdata/task-form-live.json",
        "testdata/task-form-live-main.json",
        "testdata/task-form-near.json",
        "testdata/task-form-paste.json",
        "testdata/typed-fence-lines.json",
        "{NEW}",
    ],
''')
put(b, '''# keep
exports_files(
    [
        "schema/blocks.json",
    ],
    visibility = [
        "//packages/dispatch:__pkg__",
        "//packages/envoy/cmd/dispatch:__pkg__",
        "//packages/envoy/internal/dispatch/pmdoc/genviews:__pkg__",
        "//packages/pi-legion:__pkg__",
    ],
)

''', '')
put(b, '''        "block_views_generated.go",
        "schema/blocks.json",
        "schema_generated.go",
        "testdata/ask-block-scanner.json",
        "testdata/block-pointer-values.json",
        "testdata/typed-block-id-spellings.json",
''', f'''        "block_views_generated.go",
        "schema_generated.go",
        "testdata/ask-block-scanner.json",
        "testdata/block-pointer-values.json",
        "testdata/typed-block-id-spellings.json",
        "{NEW}",
''')
TYPES = f'//{P}/schema:block-node-types.json'
put(b, '''    srcs = glob(["schema/**"]) + [
        "testdata/block-id-corpus.json",''', '''    srcs = [
        "testdata/block-id-corpus.json",''')
put(b, '''        "testdata/typed-block-parity.json",
    ],
    visibility = ["//packages/proof-editor:__pkg__"],''', f'''        "testdata/typed-block-parity.json",
        "{TYPES}",
        "{NEW}",
    ],
    visibility = ["//packages/proof-editor:__pkg__"],''')
put(b, '''    srcs = glob([
        "schema/**",
        "testdata/corpus/**",
        "testdata/corpus-display/**",
    ]) + [''', '''    srcs = glob([
        "testdata/corpus/**",
        "testdata/corpus-display/**",
    ]) + [''')
put(b, '''        "testdata/task-form-paste.json",
    ],
    visibility = ["//packages/dispatch:__pkg__"],''', f'''        "testdata/task-form-paste.json",
        "{TYPES}",
        "{NEW}",
    ],
    visibility = ["//packages/dispatch:__pkg__"],''')
put(b, '''    srcs = glob(
        ["**"],
        exclude = ["**/*_test.go"],
    ),
    visibility = ["//packages/pi-legion:__pkg__"],''', f'''    srcs = glob(
        ["**"],
        exclude = ["**/*_test.go"],
    ) + [
        "{TYPES}",
        "{NEW}",
        "//{P}/schema:schema.go",
    ],
    visibility = ["//packages/pi-legion:__pkg__"],''')
put(b, '''    ]) + ["schema/blocks.json"],''', f'''    ]) + ["{NEW}"],''')
put(f'{P}/genviews/BUILD.bazel', OLD, NEW)
put('packages/dispatch/BUILD.bazel', f'    "{OLD}",\n    "//packages/envoy/internal/dispatch/pmdoc:testdata/fixtures.json",\n', f'    "//packages/envoy/internal/dispatch/pmdoc:testdata/fixtures.json",\n    "{NEW}",\n')
put('packages/dispatch/BUILD.bazel', OLD, NEW)
put('packages/pi-legion/BUILD.bazel', OLD, NEW, 2)
put('packages/envoy/cmd/dispatch/BUILD.bazel', OLD, NEW, 5)
put('packages/envoy/cmd/dispatch/request_role_tests.bzl', OLD, NEW)
v = 'packages/envoy/cmd/dispatch/server_variants.bzl'
put(v, 'ctx.attr.pmdoc[GoInfo].embedsrcs, "newer", "schema/blocks.json")', 'ctx.attr.schema[GoInfo].embedsrcs, "newer", "blocks.json")')
put(v, 'ctx.attr.pmdoc, embeds = {"schema/blocks.json": schema})', 'ctx.attr.schema, embeds = {"blocks.json": schema})')
put(v, f'''        "pmdoc": attr.label(default = "//{P}", providers = [GoInfo], doc = "The package that embeds the block schema manifest."),
''', f'''        "schema": attr.label(default = "//{P}/schema", providers = [GoInfo], doc = "The package that embeds the block schema manifest."),
''')
d = 'packages/envoy/checks/subject-order/depguard.yml'
t = read(d); lines = t.splitlines(True)
at = [i for i, l in enumerate(lines) if l.strip() == '- "github.com/sjawhar/envoy/internal/dispatch/pmdoc$"']
print('depguard pmdoc rows', [i + 1 for i in at])
want = [i for i in at if 2850 < i < 3040]
assert len(want) == 2, want
for i in reversed(want): lines.insert(i + 1, '            - "github.com/sjawhar/envoy/internal/dispatch/pmdoc/schema$"\n')
changed[d] = ''.join(lines)
for p, t in changed.items():
    to = out / p; to.parent.mkdir(parents=True, exist_ok=True); to.write_text(t)
(out.parent / (out.name + '.txt')).write_text('\n'.join(sorted(changed)) + '\n')
