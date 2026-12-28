import hashlib
import json
import re
import shlex
import sys
from collections import Counter
from pathlib import Path
from urllib.parse import parse_qs, urlsplit


artifacts = Path(sys.argv[1])
case = 'TestTask64MountedReferences'
entry_files = {
    'omp': ('omp/dist/dispatch.js', 'omp/bin/dispatch'),
    'claude': ('claude/dist/dispatch.js', 'claude/bin/dispatch', 'claude/dist/session-hook.js'),
    'codex': ('codex/dist/dispatch.js', 'codex/dist/envoy-channel.js'),
}
manifest_files = {
    'omp/package.json', 'claude/hooks/hooks.json', 'codex/.codex-plugin/plugin.json',
}


def require(condition, reason):
    if not condition:
        raise SystemExit(reason)


def jsonl(name):
    rows = [json.loads(line) for line in (artifacts / name).read_text().splitlines() if line.strip()]
    require(rows, f'{name} contained no records')
    return rows


def commands(host, mode):
    rows = jsonl(f'{case}-{host}-{mode}.jsonl')
    by_label = {row['label']: row for row in rows}
    require(len(by_label) == len(rows), f'{host}/{mode} repeated a command label')
    for label, row in by_label.items():
        run = row['run']
        observed = run['artifacts']
        for entry in entry_files[host]:
            matches = [digest for filename, digest in observed.items() if filename.endswith('/' + entry)]
            require(matches == [built[entry]], f'{host}/{mode}/{label} digest mismatch for {entry}')
        if host == 'codex':
            command = run['command']
            require('tools/call' in command and json.loads(command[-1])['arguments']['args'] == row['argv'],
                    f'{host}/{mode}/{label} lacked normal plugin RPC with the reported arguments')
            if run['code'] == 0:
                require(run['mcp_is_error'] is False, f'{host}/{mode}/{label} returned an MCP error')
        else:
            launch = run['command']
            if host == 'claude':
                require(launch[:4] == ['/bin/bash', '--noprofile', '--norc', '-c'] and
                        launch[-1].startswith('. "$CLAUDE_ENV_FILE" && exec '),
                        f'{host}/{mode}/{label} did not use the SessionStart environment')
                launch = shlex.split(launch[-1].split(' && exec ', 1)[1])
            require(launch[0].endswith(f'/{host}/bin/dispatch') and launch[1:] == row['argv'],
                    f'{host}/{mode}/{label} did not execute the plugin CLI with the reported arguments')
        if label != 'copied-stale-page':
            require(run['code'] == 0 and run['stdout'].strip(), f'{host}/{mode}/{label} failed or gave empty output')
    return by_label


def backlink_lines(text):
    require('\nReferenced by:\n' in text, 'missing backlink section in host output')
    lines = []
    for line in text.split('\nReferenced by:\n', 1)[1].splitlines():
        if not line.startswith('- '):
            break
        lines.append(line)
    return lines


def copied(text, command):
    found = re.findall(rf'\bdispatch ({command} [^\n]+)', text)
    require(len(found) == 1, f'expected one printed {command} command, found {len(found)}')
    return shlex.split(found[0].rstrip('`.'))


def read_shape(read):
    query = read['query']
    if read['path'] == '/api/v1/references':
        if query.get('to') and query.get('kind'):
            return 'filtered-in', read['status']
        if set(query) == {'from'}:
            return 'out', read['status']
        return 'unexpected-raw', read['status']
    if read['path'].endswith('/references') and query.get('graph') == ['true']:
        return 'scoped', read['status']
    return 'unexpected-path', read['status']


def wire_for(host, mode, label):
    return wire_by_command[f'{case}/{host}/{mode}', label]


def verify_shapes(rows, expected, label):
    require(Counter(map(read_shape, rows)) == Counter(expected), f'{label} unexpected route or status: {list(map(read_shape, rows))}')
    for read in rows:
        require(read['person'] == 'mounted-reader@example.invalid', f'{label} wrong reader identity')
        if read['injected']:
            require(read['status'] == 503 and json.loads(read['body'])['code'] == 'REFERENCES_TIMEOUT',
                    f'{label} incorrect injected status or code')
        else:
            require(read['status'] == 200 and read['request_role_snapshots'] > 0,
                    f'{label} lacked a real mounted request-role response')


require((artifacts / 'mounted-exit.txt').read_text().strip() == '0', 'mounted Go command failed')
go = jsonl('mounted-go.jsonl')
expected_leaves = {f'{case}/visibility_controls'} | {
    f'{case}/{host}/{mode}' for host in entry_files for mode in ('fallback', 'scoped')
}
tests = {event['Test'] for event in go if event.get('Test') and event['Action'] == 'pass'}
require(expected_leaves | {case, *(f'{case}/{host}' for host in entry_files)} == tests and
        any(event['Action'] == 'pass' and not event.get('Test') for event in go) and
        not any(event['Action'] == 'fail' or (event['Action'] == 'skip' and event.get('Test')) for event in go),
        f'expected all seven leaves, three hosts, top-level test and package pass, got {sorted(tests)}')
require(any('owner route saw 13 ordered links and tripped' in event.get('Output', '') for event in go), 'missing forbidden-row control')

built_rows = [line.split() for line in (artifacts / 'host-build-digests.txt').read_text().splitlines()]
built = {entry: digest for digest, entry in built_rows}
require(set(built) == manifest_files | {entry for entries in entry_files.values() for entry in entries} and
        len(built) == len(built_rows) and all(re.fullmatch('[0-9a-f]{64}', digest) for digest in built.values()),
        'host build digest manifest did not identify all ten files')

wire = jsonl('mounted-http.jsonl')
wire_by_command = {}
for read in wire:
    wire_by_command.setdefault((read['case'], read['command']), []).append(read)
require(sum(read['injected'] for read in wire) == 3, 'expected exactly one scoped fault per host')
controls = wire_by_command.get(('', ''), [])
owner_raw = [row for row in controls if row['person'] != 'mounted-reader@example.invalid' and read_shape(row) == ('filtered-in', 200)]
reader_raw = [row for row in controls if row['person'] == 'mounted-reader@example.invalid' and read_shape(row) == ('filtered-in', 200)]
require(len(owner_raw) == len(reader_raw) == 1 and all(r['request_role_snapshots'] > 0 for r in owner_raw + reader_raw),
        'both identities must read the same filtered route through PostgreSQL')
owner_edges, reader_edges = [json.loads(group[0]['body'])['edges'] for group in (owner_raw, reader_raw)]
owner_refs, reader_refs = [[edge['node']['ref'] for edge in edges] for edges in (owner_edges, reader_edges)]
require(len(owner_refs) == len(set(owner_refs)) == 13 and len(reader_refs) == len(set(reader_refs)) == 12 and
        owner_refs[:1] + owner_refs[2:] == reader_refs, 'owner and reader did not differ by the one intentionally denied link')
denied = owner_refs[1]
require(sum(read['status'] == 404 and read['person'] == 'mounted-reader@example.invalid' and
            read['path'] == '/api/v1/issues/' + denied.removeprefix('dispatch://') for read in controls) == 4,
        'expected the reader direct refusal before fallback and after each host revocation')

verdict = {}
for host in entry_files:
    fallback = commands(host, 'fallback')
    require(list(fallback) == ['timeout-summary', 'copied-full-filtered-read'], f'{host} lacked both fallback commands')
    timeout = fallback['timeout-summary']['run']['stdout']
    full_api = fallback['copied-full-filtered-read']
    require(len(backlink_lines(timeout)) == 10 and copied(timeout, 'api') == full_api['argv'],
            f'{host} did not print ten rows and execute the printed full API command')
    verify_shapes(wire_for(host, 'fallback', 'timeout-summary'), [('scoped', 503), ('filtered-in', 200), ('out', 200)], host)
    full_wire = wire_for(host, 'fallback', 'copied-full-filtered-read')
    verify_shapes(full_wire, [('filtered-in', 200)], host)
    require(parse_qs(urlsplit(full_api['argv'][-1]).query) == full_wire[0]['query'] == reader_raw[0]['query'],
            f'{host} full API argv, wire filter and reader control disagree')
    api_refs = [edge['node']['ref'] for edge in json.loads(full_api['run']['stdout'])['edges']]
    require(api_refs == reader_refs, f'{host} full filtered read did not return all twelve ordered permitted links')

    scoped = commands(host, 'scoped')
    full_labels = [f'full-scoped-{offset}' for offset in (0, 4, 8, 12)]
    start_labels = ['scoped-summary', 'copied-summary-continuation-10', *full_labels, 'granted-first-page', 'copied-stale-page']
    require(list(scoped)[:len(start_labels)] == start_labels, f'{host} scoped proof omitted a step')
    for label in scoped:
        verify_shapes(wire_for(host, 'scoped', label), [('scoped', 200)], f'{host}/{label}')
    summary = scoped['scoped-summary']['run']['stdout']
    continuation = scoped['copied-summary-continuation-10']
    granted = scoped['granted-first-page']['run']['stdout']
    stale = scoped['copied-stale-page']
    require(copied(summary, 'read') == continuation['argv'] and copied(granted, 'read') == stale['argv'],
            f'{host} did not execute the printed scoped commands')
    require(denied in granted and denied not in stale['run']['stdout'] + stale['run']['stderr'],
            f'{host} stale walk did not cover a real revocation')
    full = [line for label in full_labels for line in backlink_lines(scoped[label]['run']['stdout'])]
    require(len(full) == len(set(full)) == 13 and all(denied not in row for row in full) and
            full == backlink_lines(summary) + backlink_lines(continuation['run']['stdout']),
            f'{host} continuation did not match the nonempty complete 13-row ordered walk')
    restart_labels = list(scoped)[len(start_labels):]
    if stale['run']['code'] == 0:
        require(restart_labels == ['automatic-restart-4', 'automatic-restart-8', 'automatic-restart-12'], f'{host} incomplete automatic restart')
        restored = backlink_lines(stale['run']['stdout'])
    else:
        require(restart_labels == [f'copied-restart-{offset}' for offset in (0, 4, 8, 12)], f'{host} incomplete explicit restart')
        require(copied(stale['run']['stdout'] + '\n' + stale['run']['stderr'], 'read') == scoped[restart_labels[0]]['argv'],
                f'{host} did not execute the printed restart')
        restored = []
    restored.extend(line for label in restart_labels for line in backlink_lines(scoped[label]['run']['stdout']))
    require(restored == full, f'{host} restart lost or repeated a row')
    verdict[host] = {'fallback_printed': 10, 'fallback_omitted': 2, 'filtered_full': len(api_refs),
                     'scoped_printed': 10, 'scoped_omitted': 3, 'scoped_full': len(full),
                     'scoped_sha256': hashlib.sha256('\n'.join(full).encode()).hexdigest(),
                     'restart': 'automatic' if stale['run']['code'] == 0 else 'explicit',
                     'entry_digests': {entry: built[entry] for entry in entry_files[host]}}

require(len({result['scoped_sha256'] for result in verdict.values()}) == 1, 'hosts disagreed on exact ordered scoped output')
print(json.dumps({'owner_filtered': 13, 'reader_filtered': 12, 'hosts': verdict}, indent=2, sort_keys=True))
