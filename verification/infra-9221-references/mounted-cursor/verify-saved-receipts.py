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
owner = 'alice'
reader = 'mounted-reader@example.invalid'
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
        require(read['person'] == reader, f'{label} wrong reader identity')
        if read['injected']:
            require(read['status'] == 503 and json.loads(read['body'])['code'] == 'REFERENCES_TIMEOUT',
                    f'{label} incorrect injected status or code')
        else:
            require(read['status'] == 200 and read['request_role_snapshots'] > 0,
                    f'{label} lacked a real mounted request-role response')


def filtered_controls(rows):
    filtered = [row for row in rows if read_shape(row) == ('filtered-in', 200)]
    require(Counter(row['person'] for row in filtered) == Counter({owner: 1, reader: 1}),
            f'expected exactly one filtered control from owner {owner} and one from {reader}')
    by_person = {row['person']: row for row in filtered}
    require(by_person[owner]['query'] == by_person[reader]['query'] and
            all(row['request_role_snapshots'] > 0 and not row['injected'] for row in filtered),
            'owner and reader controls lacked the same mounted request-role read')
    return by_person


def filtered_refs(answer, target, denied, expected, label):
    require(answer['node']['ref'] == target, f'{label} returned the wrong target')
    edges = answer['edges']
    refs = [edge['node']['ref'] for edge in edges]
    require(denied not in refs, f'{label} disclosed denied row {denied}')
    require(len(refs) == len(set(refs)) == expected, f'{label} did not return {expected} distinct purposeful rows')
    require(all(edge['node']['kind'] == 'issue' and edge['kind'] in ('child_of', 'blocked_by') for edge in edges),
            f'{label} returned an edge outside the seeded structural population')
    return refs


def reject_control(check, expected):
    try:
        check()
    except SystemExit as error:
        require(expected in str(error), f'control failed for a different reason: {error}')
        return str(error)
    raise SystemExit(f'control unexpectedly passed: {expected}')


def body_or_gzip_capture(read):
    body = read['body']
    # The recorder put raw gzip bytes in a Go string. JSON serialization replaced invalid UTF-8.
    if body.startswith('\x1f\ufffd\x08') and '\ufffd' in body[3:]:
        return None
    return json.loads(body)


def structural_refs(rows):
    return [match[1] for row in rows if (match := re.match(r'- (?:parent of|blocks) issue (dispatch://[^ ]+) ', row))]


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
native_controls = [event.get('Output', '') for event in go
                   if event.get('Test') == f'{case}/visibility_controls' and event['Action'] == 'output']
require(sum("owner route saw 13 ordered links and tripped the reader's forbidden-row check" in line
            for line in native_controls) == 1, 'missing native owner population and denied-row control')
require(sum('reader route saw 12 ordered purposeful links, a text link only without the filter, and the outgoing parent' in line
            for line in native_controls) == 1, 'missing native reader population and route controls')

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
filtered = filtered_controls(controls)
owner_raw, reader_raw = filtered[owner], filtered[reader]
wrong_owner = [dict(row, person='synthetic-wrong-owner') if row is owner_raw else row for row in controls]
control_results = {'wrong_owner': reject_control(lambda: filtered_controls(wrong_owner),
                                                 'expected exactly one filtered control from owner')}
owner_direct = [row for row in controls if row['person'] == owner and row['status'] == 200 and
                re.fullmatch(r'/api/v1/issues/[A-Z0-9]+-[1-9][0-9]*', row['path'])]
require(len(owner_direct) == 1 and not owner_direct[0]['injected'], 'expected the seed owner to read one denied subject directly')
denied = 'dispatch://' + owner_direct[0]['path'].rsplit('/', 1)[1]
require(sum(read['status'] == 404 and read['person'] == reader and read['path'] == owner_direct[0]['path']
            and not read['injected'] and json.loads(read['body'])['code'] == 'ISSUE_NOT_FOUND' for read in controls) == 4,
        'expected the reader direct refusal before fallback and after each host revocation')
target, = reader_raw['query']['to']
owner_answer, reader_answer = map(body_or_gzip_capture, (owner_raw, reader_raw))
if owner_answer is not None:
    allowed_plus_denied = [edge['node']['ref'] for edge in owner_answer['edges']]
    require(len(allowed_plus_denied) == len(set(allowed_plus_denied)) == 13 and allowed_plus_denied[1] == denied,
            'lossless owner body did not include the 13 ordered purposeful rows')
reader_refs = filtered_refs(reader_answer, target, denied, 12, 'reader wire body') if reader_answer is not None else None

verdict = {}
for host in entry_files:
    fallback = commands(host, 'fallback')
    require(list(fallback) == ['timeout-summary', 'copied-full-filtered-read'], f'{host} lacked both fallback commands')
    timeout = fallback['timeout-summary']['run']['stdout']
    full_api = fallback['copied-full-filtered-read']
    api_answer = json.loads(full_api['run']['stdout'])
    if 'denied_row' not in control_results:
        # Keep the population size constant so only the forbidden-row check can reject this input.
        edges = api_answer['edges']
        require(bool(edges), f'{host} yielded no row for the injection control')
        injected = dict(edges[0], node=dict(edges[0]['node'], ref=denied))
        control_results['denied_row'] = reject_control(
            lambda: filtered_refs(dict(api_answer, edges=[injected, *edges[1:]]), target, denied, 12, host),
            f'disclosed denied row {denied}')
        control_results['empty_population'] = reject_control(
            lambda: filtered_refs(dict(api_answer, edges=[]), target, denied, 12, host),
            'did not return 12 distinct purposeful rows')
    require(copied(timeout, 'api') == full_api['argv'] and
            re.search(r'(?mi)^Backlinks: 2 (?:backlinks? )?omitted\b', timeout),
            f'{host} did not report the remainder and execute the printed full API command')
    verify_shapes(wire_for(host, 'fallback', 'timeout-summary'), [('scoped', 503), ('filtered-in', 200), ('out', 200)], host)
    full_wire = wire_for(host, 'fallback', 'copied-full-filtered-read')
    verify_shapes(full_wire, [('filtered-in', 200)], host)
    require(parse_qs(urlsplit(full_api['argv'][-1]).query) == full_wire[0]['query'] == reader_raw['query'],
            f'{host} full API argv, wire filter and reader control disagree')
    api_refs = filtered_refs(api_answer, target, denied, 12, host)
    if reader_refs is None:
        reader_refs = api_refs
    require(api_refs == reader_refs, f'{host} disagreed on the twelve ordered permitted links')
    require(len(backlink_lines(timeout)) == 10 and structural_refs(backlink_lines(timeout)) == api_refs[:10],
            f'{host} fallback summary failed to print the first ten of the filtered wire population')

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
    require(structural_refs(full) == api_refs and len(backlink_lines(summary)) == 10 and
            re.search(r'(?mi)^Backlinks: 3 backlinks? omitted\b', summary),
            f'{host} scoped walk did not preserve purposeful order and include one text row')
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
print(json.dumps({
    'candidate_tree': (artifacts / 'candidate-tree.txt').read_text().strip(),
    'owner_filtered': 13,
    'owner_population_evidence': 'mounted Go checked the decoded owner body against its seeded 13 rows',
    'denied_ref': denied,
    'reader_filtered': len(reader_refs),
    'reader_population_evidence': 'mounted Go and each host full filtered CLI reply',
    'wire_response_bodies': 'compressed bytes were saved as a lossy string' if owner_answer is None or reader_answer is None else 'JSON',
    'negative_controls': control_results,
    'hosts': verdict,
}, indent=2, sort_keys=True))
