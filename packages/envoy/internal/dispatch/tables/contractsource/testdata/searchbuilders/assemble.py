#!/usr/bin/env python3
import hashlib
import json
from pathlib import Path

ROOT = Path('/legion/scratch/tmp/rules-resume-20261226/checkout')
HERE = Path(__file__).resolve().parent
PIN = Path('/legion/scratch/tmp/rules-resume-20261226/command-proof/baseline')
PREFIX = 'packages/envoy/'
manifest = {
    'revision': '54daa9fd62ace608e9a5be99c2cc6408e5ed9a6f',
    'module': 'github.com/sjawhar/envoy',
    'package': 'github.com/sjawhar/envoy/internal/dispatch/api',
    'pattern': './internal/dispatch/api',
    'source_state': 'Original search declaration closure from the working copy; source-only extraction, no historical builder execution.',
    'sources': {}, 'declarations': [], 'assemblies': [], 'opaque_callbacks': [],
    'opaque_types': [], 'pins': [], 'files': {},
    'input_domain': {
        'kinds': {'first': 0, 'last': 31},
        'missing': {'first': 0, 'last': 2047, 'irrelevant_bits': 'Bits 11 through 31 are not tested by the original SearchIndexSet.Has.'},
        'bm25_paths': [0, 1],
        'entrypoint_normalization': 'kinds & 31 and missing & 2047; every equivalence class is retained, including missing == 0 and the no-kinds candidate reset.',
    },
    'assembly_limits': [
        'Only declared original source spans and original import specifications are assembled.',
        'Loader callbacks have no bodies. Search builders only compare their stored values with nil and never invoke them.',
        'Actor and resolvedNode are opaque type-only shapes; no builder inspects their fields.',
        'No builder is executed, no SQL output is precomputed, and no driver implementation is copied or replaced.',
        'Entrypoints use actual pgx/v5 v5.13.0; independent public compiler and artifact APIs supply all dependency evidence.',
        'The fixture is not a runnable Dispatch server or a linkable loader application.',
    ],
}


def digest(data):
    return hashlib.sha256(data).hexdigest()


def original(path):
    path = PREFIX + path
    data = (ROOT / path).read_bytes()
    manifest['sources'][path] = digest(data)
    return path, data


def extract(path, first, last):
    path, data = original(path)
    lines = data.splitlines(keepends=True)
    span = b''.join(lines[first - 1:last])
    if len(lines[first - 1:last]) != last - first + 1 or not span.endswith(b'\n'):
        raise ValueError(f'invalid source span {path}:{first}-{last}')
    name = 'spans/' + path.replace('/', '__') + f'.{first}-{last}.txt'
    dest = HERE / name
    dest.parent.mkdir(parents=True, exist_ok=True)
    dest.write_bytes(span)
    return span, {'source': path, 'first': first, 'last': last, 'sha256': digest(span), 'span': name}


def assembly(source, imports, ranges, package=None, output=None):
    path, data = original(source)
    package_line = data.splitlines()[0].decode() if package is None else 'package ' + package
    if not package_line.startswith('package '):
        raise ValueError(f'no package clause in {path}')
    prefix = package_line + '\n\n'
    if imports:
        prefix += 'import (\n'
        for spec in imports:
            encoded = ('\t' + spec + '\n').encode()
            if encoded not in data and ('import ' + spec + '\n').encode() not in data:
                raise ValueError(f'non-original import {spec} in {path}')
            prefix += encoded.decode()
        prefix += ')\n\n'
    output = output or source
    fixture = 'baseline/' + output + '.txt'
    built = prefix.encode()
    start = len(built.splitlines()) + 1
    declaration_ids = []
    for first, last in ranges:
        span, entry = extract(source, first, last)
        entry.update({'fixture': fixture, 'fixture_first': start, 'fixture_last': start + last - first})
        declaration_ids.append(len(manifest['declarations']))
        manifest['declarations'].append(entry)
        built += span + b'\n'
        start += last - first + 2
    destination = HERE / fixture
    destination.parent.mkdir(parents=True, exist_ok=True)
    destination.write_bytes(built)
    manifest['assemblies'].append({'file': fixture, 'install': output, 'prefix': prefix, 'declarations': declaration_ids})


assembly('internal/dispatch/api/search.go', [
    '"fmt"', '"strconv"', '"strings"', '"sync"', '"time"',
    '"github.com/sjawhar/envoy/internal/contracts"',
    '"github.com/sjawhar/envoy/internal/dispatch/access"',
    '"github.com/sjawhar/envoy/internal/dispatch/pmdoc"',
    '"github.com/sjawhar/envoy/internal/dispatch/refs"',
    '"github.com/sjawhar/envoy/internal/dispatch/store"',
    '"github.com/sjawhar/envoy/internal/dispatch/versions"',
], [(45, 59), (65, 107), (171, 213), (233, 235), (246, 306), (342, 455),
    (461, 540), (557, 581), (600, 651), (657, 705), (728, 728), (877, 904),
    (916, 1054), (1087, 1358), (2159, 2159)])
assembly('internal/dispatch/api/search_bm25.go', [
    '"fmt"', '"strconv"', '"strings"', '"time"',
    '"github.com/sjawhar/envoy/internal/contracts"',
    '"github.com/sjawhar/envoy/internal/dispatch/refs"',
    '"github.com/sjawhar/envoy/internal/dispatch/store"',
], [(22, 232), (254, 718), (746, 802), (867, 869)])
assembly('internal/dispatch/api/search_status_comment.go', [
    '"fmt"', '"strconv"', '"strings"',
    '"github.com/sjawhar/envoy/internal/contracts"',
    '"github.com/sjawhar/envoy/internal/dispatch/access"',
    '"github.com/sjawhar/envoy/internal/dispatch/store"',
], [(13, 78), (84, 126)])
assembly('internal/dispatch/api/search_origins.go', [
    '"github.com/sjawhar/envoy/internal/dispatch/asof"',
], [(12, 25)])
assembly('internal/dispatch/api/ask_rows.go', [
    '"github.com/sjawhar/envoy/internal/dispatch/asks"',
], [(46, 72)])
assembly('internal/contracts/generated.go', [], [(206, 206), (212, 212), (221, 221), (229, 229), (234, 234)], package='contracts')
assembly('internal/contracts/dispatch_status_comment.go', [], [(10, 29)])
assembly('internal/dispatch/store/canonical_uuid.go', [], [(3, 11)])
assembly('internal/dispatch/store/quote.go', ['"strings"'], [(5, 15)])
assembly('internal/dispatch/store/search_indexes.go', ['"slices"'], [(18, 63), (289, 301)])
assembly('internal/dispatch/store/queryer.go', ['"context"', '"github.com/jackc/pgx/v5"'], [(9, 12)])
assembly('internal/dispatch/access/access.go', ['"fmt"'], [
    (45, 47), (151, 151), (156, 158), (207, 210), (294, 304), (419, 425), (581, 597),
], package='access')
assembly('internal/dispatch/access/items.go', [], [(9, 20), (56, 58)])
assembly('internal/dispatch/versions/versions.go', [], [(137, 142), (148, 152)])
assembly('internal/dispatch/pmdoc/search_origins.go', [], [(13, 13)])
assembly('internal/dispatch/asks/node_answer.go', [
    '"github.com/sjawhar/envoy/internal/dispatch/graphstore"',
], [(73, 83), (118, 125)])
assembly('internal/dispatch/asks/settle.go', [], [(21, 25)])
assembly('internal/dispatch/asof/shadows_asks.go', [], [(5, 8), (12, 12), (31, 92), (178, 178)])
assembly('internal/dispatch/asof/shadows.go', ['"strings"'], [(116, 122), (126, 128), (217, 225)])
assembly('internal/dispatch/graphstore/author.go', ['"maps"', '"slices"'], [
    (66, 69), (176, 176), (181, 184), (209, 211), (231, 233),
    (247, 249), (252, 255), (260, 266), (271, 283), (287, 290),
    (317, 317), (324, 332), (335, 337),
])
assembly('internal/dispatch/graphstore/reasoning.go', [], [(15, 40), (42, 46), (58, 61), (74, 76)])
assembly('internal/dispatch/graphstore/graphstore.go', [], [(10, 18), (27, 27)])
assembly('internal/dispatch/graphstore/objects.go', [], [(18, 23)])
assembly('internal/dispatch/graphstore/people.go', [], [(12, 26)])
assembly('internal/dispatch/graphstore/ask.go', [], [(12, 23)])
assembly('internal/dispatch/graphstore/lens_catalogue.go', [], [(18, 25)])
assembly('internal/dispatch/graphstore/lens_row.go', [], [(14, 14)])
assembly('internal/dispatch/graphstore/interaction.go', [], [(30, 34), (40, 40)])
assembly('internal/dispatch/graphstore/read.go', [], [(20, 29)])
assembly('internal/dispatch/refs/visibility.go', [
    '"context"', '"maps"', '"slices"', '"strings"', '"sync"',
    '"github.com/sjawhar/envoy/internal/dispatch/graphstore"',
    '"github.com/sjawhar/envoy/internal/dispatch/model"',
    '"github.com/sjawhar/envoy/internal/dispatch/store"',
], [(15, 15), (38, 50), (55, 57), (62, 64), (72, 74), (78, 82), (84, 90),
    (92, 92), (100, 100), (105, 105), (112, 142), (147, 159), (163, 165),
    (168, 176), (180, 193), (196, 206), (210, 222), (228, 252), (259, 261),
    (267, 272), (315, 323), (456, 459), (467, 475), (477, 484),
    (500, 502), (507, 521), (580, 587), (635, 637), (647, 650),
    (682, 689), (698, 701), (718, 721)])
assembly('internal/dispatch/refs/reasoning_nodes.go', [
    '"maps"', '"slices"', '"github.com/sjawhar/envoy/internal/dispatch/graphstore"',
    '"github.com/sjawhar/envoy/internal/dispatch/store"',
], [(20, 22), (53, 93), (99, 115), (147, 184), (332, 334)])
assembly('internal/dispatch/refs/item_blocks.go', [], [(24, 30), (107, 109), (114, 119), (135, 137)])
assembly('internal/dispatch/refs/blocks.go', [], [(42, 45), (1154, 1154)])
assembly('internal/dispatch/refs/ask_block_nodes.go', [], [(10, 10)])
assembly('internal/dispatch/refs/catalogue_nodes.go', ['"github.com/sjawhar/envoy/internal/dispatch/graphstore"'], [(14, 14), (43, 43)])
assembly('internal/dispatch/refs/graph.go', ['"github.com/sjawhar/envoy/internal/dispatch/graphstore"'], [
    (1145, 1145), (1196, 1199), (1233, 1233), (1276, 1276), (1408, 1408),
    (1586, 1586), (1676, 1676), (1739, 1739), (1789, 1789),
])
assembly('internal/dispatch/refs/interaction_nodes.go', ['"github.com/sjawhar/envoy/internal/dispatch/graphstore"'], [(18, 18)])
assembly('internal/dispatch/refs/item_block_nodes.go', [], [(17, 17), (123, 123)])
assembly('internal/dispatch/refs/result_nodes.go', [], [(13, 13), (26, 26)])

callbacks = [
    ('ask_block_nodes.go', 12), ('catalogue_nodes.go', 16), ('catalogue_nodes.go', 45),
    ('graph.go', 1209), ('graph.go', 1239), ('graph.go', 1307), ('graph.go', 1425),
    ('graph.go', 1610), ('graph.go', 1678), ('graph.go', 1741), ('graph.go', 1797),
    ('interaction_nodes.go', 39), ('item_block_nodes.go', 19), ('item_block_nodes.go', 125),
    ('reasoning_nodes.go', 336), ('result_nodes.go', 28),
]
opaque_file = 'baseline/internal/dispatch/refs/opaque_loaders.go.txt'
opaque = ('package refs\n\nimport (\n\t"context"\n\t"github.com/sjawhar/envoy/internal/dispatch/model"\n'
          '\t"github.com/sjawhar/envoy/internal/dispatch/store"\n)\n\n').encode()
for source, line in callbacks:
    span, entry = extract('internal/dispatch/refs/' + source, line, line)
    if not span.endswith(b' {\n'):
        raise ValueError(f'non-single-line callback signature {source}:{line}')
    signature = span[:-3] + b'\n'
    start = len(opaque.splitlines()) + 1
    name = signature.decode().split('(')[0].removeprefix('func ')
    entry.update({'name': name, 'fixture': opaque_file, 'fixture_first': start, 'fixture_last': start,
                  'transformation': 'Remove only the trailing space and opening body brace; retain the original function signature without a body.',
                  'non_invocation': 'Original deriveRegistryLists compares entry.load != nil. No assembled CallExpr invokes this callback.'})
    manifest['opaque_callbacks'].append(entry)
    opaque += signature + b'\n'
(HERE / opaque_file).write_bytes(opaque)

for source, first, last, target, text in [
    ('internal/dispatch/model/model.go', 194, 205, 'internal/dispatch/model/opaque.go', 'package model\n\ntype Actor struct{}\n'),
    ('internal/dispatch/refs/graph.go', 1114, 1123, 'internal/dispatch/refs/opaque_types.go', 'package refs\n\ntype resolvedNode struct{}\n'),
]:
    _, entry = extract(source, first, last)
    entry.update({'fixture': 'baseline/' + target + '.txt', 'install': target,
                  'reason': 'Opaque data type occurs only in non-invoked loader signatures. No assembled SQL builder inspects its fields.'})
    manifest['opaque_types'].append(entry)
    (HERE / entry['fixture']).parent.mkdir(parents=True, exist_ok=True)
    (HERE / entry['fixture']).write_text(text)

for name in ('go.mod', 'go.sum'):
    data = (PIN / name).read_bytes()
    target = data
    transformation = 'verbatim copy'
    if name == 'go.mod':
        first, rest = data.split(b'\n', 1)
        target = b'module github.com/sjawhar/envoy\n' + rest
        transformation = 'Replace only the module directive to preserve Go internal import paths; keep the pinned dependency graph verbatim.'
    (HERE / name).write_bytes(target)
    manifest['pins'].append({'source': str(PIN / name), 'source_sha256': digest(data), 'fixture': name,
                             'sha256': digest(target), 'transformation': transformation})

manifest['variants'] = [
    {'name': 'baseline', 'add': '', 'replacements': []},
    {'name': 'helper_reads_unused_column', 'add': '', 'replacements': [
        {'file': 'internal/dispatch/api/search_bm25.go',
         'old': "join projects p on p.key = a.project_key\n   where b.kind = 'document'",
         'new': "join projects p on p.key = a.project_key and p.name <> ''\n   where b.kind = 'document'"},
    ]},
    {'name': 'unresolved_map_store', 'add': 'unresolved_store.go.txt', 'replacements': []},
    {'name': 'unresolved_identifier', 'add': 'unresolved_identifier.go.txt', 'replacements': [
        {'file': 'internal/dispatch/api/search_bm25.go',
         'old': 'from keyword_top b join issues i on i.key = b.id, q',
         'new': 'from keyword_top b join ` + fixtureDynamicTable + ` i on i.key = b.id, q'},
    ]},
    {'name': 'arbitrary_executor', 'add': 'executor_control.go.txt', 'replacements': []},
]
manifest['selective_column_evidence'] = {
    'table': 'projects', 'used_column': 'key', 'unused_column': 'name',
    'schema_source': 'packages/envoy/internal/dispatch/store/migrations/20261222175100_baseline.up.sql',
    'schema_lines': [6163, 6176],
    'builder_source': 'packages/envoy/internal/dispatch/api/search_bm25.go',
    'helper': 'searchBM25Legs',
    'mutation': "and p.name <> '' on the existing document arm's projects join",
}
manifest['input_domain']['evidence'] = []
for source, first, last, role in [
    ('internal/dispatch/api/search.go', 542, 555, 'Original parser returns only the low five kind bits. The fixture also retains searchNoKind, which the builder explicitly handles.'),
    ('internal/dispatch/store/search_indexes.go', 315, 319, 'Original missing-index construction starts with all eleven declared index bits.'),
]:
    _, entry = extract(source, first, last)
    entry['role'] = role
    manifest['input_domain']['evidence'].append(entry)

_, schema_entry = extract('internal/dispatch/store/migrations/20261222175100_baseline.up.sql', 6163, 6176)
manifest['selective_column_evidence']['schema_span'] = schema_entry


for path in sorted(HERE.rglob('*')):
    if path.is_file() and path.name != 'manifest.json':
        manifest['files'][str(path.relative_to(HERE))] = digest(path.read_bytes())
(HERE / 'manifest.json').write_text(json.dumps(manifest, indent=2) + '\n')
print(f'Assembled {len(manifest["assemblies"])} source files, {len(manifest["declarations"])} declaration groups and {len(callbacks)} bodyless loader signatures.')
