import argparse
import collections
import functools
import hashlib
import json
import re
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent
INPUT = ROOT.parent / 'rebound-c18'
PRIOR = ROOT.parent / 'final-c21-b49'
WORKSPACE = '/legion/workspaces/cybermonklabs/legion/infra-4113'
H21 = '6ba758133c28d956ad42af2a792aa0411f063d90'
H = '4d76fddc5d589b3f763b508db52242142f0d3952'
TREE = '85c2d1309e8aebea6455061417d0bfe3e7b3ed47'
H19 = 'fc13ea2cf0de1f00d512c2d8379143e084207074'
H18 = 'f345da7e9c6c8eb832414e7f1620e8a30be33010'
B47 = '47db61791228a58a99b917bcb3a630bedf5d3ede'
B = '49c6a355c8d3758573cd917e23fd7599fdb0198b'
BTREE = '6022ff5e8221fac8c2905d1600348173e249105f'
PREFIX = 'packages/daemon/internal/'
CITATION = re.compile(r'\b(?P<side>[BH]):(?P<path>(?:[A-Za-z0-9_.-]+/)+[A-Za-z0-9_.-]+\.(?:go|sql|bzl|ts|jsonl)):(?P<ranges>\d+(?:-\d+)?(?:,\d+(?:-\d+)?)*)')
HISTORY = ('historical_captures', 'historical_citation_rebinding', 'historical_semantic_review',
           'historical_semantic_review_status', 'binding_history', 'input_documents',
           'task153_correction_sources', 'task153_capture_refresh', 'task153_citation_line_changes', 'task153_source_delta')


def digest(data):
    return hashlib.sha256(data).hexdigest()


def raw_field(text, key):
    matches = list(re.finditer(r'^([ \t]*)' + re.escape(json.dumps(key)) + r':\s*', text, re.M))
    match = min(matches, key=lambda candidate: len(candidate.group(1)))
    _, end = json.JSONDecoder().raw_decode(text, match.end())
    return text[match.end():end].encode()


def numbers(text):
    result = []
    for part in text.split(','):
        first, _, last = part.partition('-')
        result.extend(range(int(first), int(last or first) + 1))
    return result


def refs(value):
    if isinstance(value, dict):
        if {'revision', 'path', 'line', 'source'} <= value.keys():
            yield value
        for child in value.values():
            yield from refs(child)
    elif isinstance(value, list):
        for child in value:
            yield from refs(child)


def read_blobs(specs):
    process = subprocess.Popen(['git', '-C', WORKSPACE, 'cat-file', '--batch'], stdin=subprocess.PIPE,
        stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    snapshots, errors = {}, []
    for revision, path in sorted(specs):
        process.stdin.write((revision + ':' + path + '\n').encode())
        process.stdin.flush()
        header = process.stdout.readline().decode().split()
        if len(header) != 3 or header[1] != 'blob':
            snapshots[(revision, path)] = b''
            errors.append('Pinned source read failed: ' + revision + ':' + path + ': ' + ' '.join(header))
            continue
        data = process.stdout.read(int(header[2]))
        assert len(data) == int(header[2]) and process.stdout.read(1) == b'\n'
        snapshots[(revision, path)] = data
    process.stdin.close()
    stderr = process.stderr.read()
    assert process.wait() == 0 and not stderr
    return snapshots, errors


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--inventory', type=Path, default=ROOT / 'inventory-c22-b49.md')
    parser.add_argument('--output', type=Path, default=ROOT / 'citation-check.txt')
    parser.add_argument('--manifest', action='store_true')
    parser.add_argument('--narrative-only', action='store_true')
    parser.add_argument('--narrative-output', type=Path, default=ROOT / 'narrative-check.txt')
    args = parser.parse_args()
    narrative = subprocess.run([sys.executable, str(ROOT / 'verify-narrative.py'), '--inventory', str(args.inventory),
                                '--output', str(args.narrative_output)], capture_output=True, text=True)
    print(narrative.stdout, end='')
    if narrative.stderr:
        print(narrative.stderr, end='', file=sys.stderr)
    if narrative.returncode:
        return narrative.returncode
    if args.narrative_only:
        if args.manifest:
            names = []
            for line in (ROOT / 'SHA256SUMS').read_text().splitlines():
                sha, name = line.split('  ', 1)
                names.append(name)
                assert digest((ROOT / name).read_bytes()) == sha, 'manifest ' + name
            wanted = sorted(str(path.relative_to(ROOT)) for path in ROOT.rglob('*') if path.is_file() and path.name != 'SHA256SUMS')
            assert sorted(names) == wanted
            print(f'SHA256SUMS: {len(names)} files verified (manifest excludes itself)')
        print('Verification scope: offline packet narrative only; existing source/capture results inherited, not rerun')
        return 0
    evidence_text = (ROOT / 'evidence.json').read_text()
    evidence = json.loads(evidence_text)
    decisions = json.loads((ROOT / 'adjudications.json').read_text())
    report = json.loads((INPUT / 'rebind-report.json').read_text())
    plan = json.loads((INPUT / 'capture-plan.json').read_text())
    summary = evidence['c22_b49_adjudication']
    captures = {capture['id']: capture for capture in evidence['captures']}
    assert len(captures) == len(evidence['captures'])
    assert evidence['head'] == H and evidence['head_tree'] == TREE
    assert evidence['base'] == B and evidence['base_tree'] == BTREE
    assert summary['binding'] == {'head': H, 'base': B}
    assert summary['executed_owned_proof_source'] == H19
    parents = [H21]
    for revision, tree, expected_parents, capture_id in [(H, TREE, parents, 'C22-head-object'),
            (B, BTREE, ['e72023d91f746402305cfc907547452a2152cc9b'], 'B49-base-object')]:
        obj = subprocess.run(['git', '-C', WORKSPACE, 'cat-file', 'commit', revision], capture_output=True)
        assert obj.returncode == 0 and not obj.stderr
        assert digest(obj.stdout) == captures[capture_id]['stdout_sha256']
        header = obj.stdout.decode().split('\n\n', 1)[0]
        assert next(line[5:] for line in header.splitlines() if line.startswith('tree ')) == tree
        assert [line[7:] for line in header.splitlines() if line.startswith('parent ')] == expected_parents
    merge = subprocess.run(['git', '-C', WORKSPACE, 'merge-base', '--all', H, B], capture_output=True)
    assert merge.returncode == 0 and merge.stdout.decode().splitlines() == [B] and not merge.stderr
    assert evidence['rebind']['binding']['merge_bases'] == [B]
    assert evidence['rebind']['binding']['base_object']['commit'] == B
    assert evidence['semantic_review']['binding']['base'] == B
    assert evidence['semantic_review']['binding']['merge_bases'] == [B]
    assert evidence['semantic_review']['binding']['head_parents'] == parents
    assert 'head_parent' not in evidence['semantic_review']['binding']
    assert len(decisions) == len(report['pending_adjudications']) == 149
    for index, (original, decision) in enumerate(zip(report['pending_adjudications'], decisions), 1):
        assert all(decision[key] == value for key, value in original.items()), index
        assert decision['pending_index'] == index and decision['resolution'] and decision['evidence']
        assert decision['reused_from_c21_b49'] is True
    kinds = {'ledger_line': 35, 'historical_null_not_revalidated': 8, 'disposition_review': 1,
        'summary_citation': 2, 'summary_path_mention': 3, 'disclosure_review': 9, 'narrative_citation': 91}
    assert dict(collections.Counter(item['kind'] for item in decisions)) == kinds == summary['counts_by_kind']
    assert dict(collections.Counter(item['resolution'] for item in decisions)) == summary['counts_by_resolution']
    previous_decisions = json.loads((PRIOR / 'adjudications.json').read_text())
    for previous, current in zip(previous_decisions, decisions):
        assert current['reused_from_c21_b49'] is True
        assert current['resolution'] == previous['resolution']
        old_refs, new_refs = list(refs(previous['evidence'])), list(refs(current['evidence']))
        assert len(old_refs) == len(new_refs)
        for a, b in zip(old_refs, new_refs):
            assert a['path'] == b['path'] and a['source'] == b['source'] and a['line'] == b['line']
            assert b['revision'] == (H if a['revision'] == H21 else a['revision'])
    assert sum(item['reused_from_c21_b49'] for item in decisions) == 149
    assert summary['reused_from_c21_b49'] == 149 and summary['made_anew_at_c22'] == 0
    executed = [item for item in plan if item['action'] == 'pending_parent_execution']
    assert len(executed) == 19
    for item in executed:
        current = captures[item['id']]
        expected = [H if arg == H18 else B if arg == B47 else arg for arg in item['argv']]
        assert current['argv'] == expected
        assert current['command'] == item['command'].replace(H18, H).replace(B47, B)
        assert current['executed_argv'] == ['git', '-C', WORKSPACE] + expected
        assert current['cwd'] == WORKSPACE
        assert isinstance(current['stdout'], str) and isinstance(current['stderr'], str)
        assert digest(current['stdout'].encode()) == current['stdout_sha256']
        assert digest(current['stderr'].encode()) == current['stderr_sha256']
        assert current['exit'] == 0 or (expected[0] == 'grep' and current['exit'] == 1 and not current['stdout'])
    assert dict(collections.Counter(captures[item['id']]['exit'] for item in executed)) == {0: 18, 1: 1}
    print('Current binding: fixed H22 with sole H21 parent; B49 remains actual merge base')
    print('Original adjudication IDs resolved: 149/149')
    print('Qualified H21/B49 source decisions reused: 149; new decisions: 0')
    print('Original capture IDs executed at B49/H22: 19/19 (18 exit 0; 1 empty grep exit 1)')

    retained_text = (INPUT / 'retained/evidence.json').read_text()
    retained = json.loads(retained_text)
    for key in HISTORY:
        assert evidence[key] == retained[key]
        assert raw_field(evidence_text, key) == raw_field(retained_text, key), key
    for revision, source in retained['sources'].items():
        assert evidence['sources'][revision] == source
        assert raw_field(evidence_text, revision) == raw_field(retained_text, revision)
    for name in ('semantic-summary.json', 'correction-record.json'):
        assert (ROOT / ('retained-' + name)).read_bytes() == (INPUT / 'retained' / name).read_bytes()
    identity_keys = ('citation', 'canonical_line', 'path', 'row_text', 'historical_row_text', 'historical_row_scope', 'old_revision', 'old_command')
    assert len(evidence['citation_rebinding']) == len(retained['citation_rebinding']) == 279
    old_lines = 0
    for old, current in zip(retained['citation_rebinding'], evidence['citation_rebinding']):
        assert all(old.get(key) == current.get(key) for key in identity_keys)
        assert len(old['lines']) == len(current['lines'])
        for a, b in zip(old['lines'], current['lines']):
            assert a['old_line'] == b['old_line'] and a['old_source'] == b['old_source']
            old_lines += 1
    assert old_lines == 1298
    print('History byte checks: 10 evidence fields, 5 original source banks, 2 retained documents: PASS')
    print('Original ledger identities: 279 occurrences / 1298 original lines: PASS')
    prior_text = (PRIOR / 'evidence.json').read_text()
    prior_evidence = json.loads(prior_text)
    for key in HISTORY:
        assert raw_field(prior_text, key) == raw_field(evidence_text, key)
    for revision, source in prior_evidence['sources'].items():
        assert evidence['sources'][revision] == source
        assert raw_field(prior_text, revision) == raw_field(evidence_text, revision), revision
    for revision, source in prior_evidence.get('rebind_sources', {}).items():
        assert evidence['rebind_sources'][revision] == source, revision
    for path, source in {**prior_evidence['sources'][H21], **prior_evidence.get('rebind_sources', {}).get(H21, {})}.items():
        if path not in {'packages/daemon/internal/daemon/completion_rollback_live_test.go', 'scripts/e2e/docs/completion-rollback.md'}:
            current = evidence['sources'].get(H, {}).get(path) or evidence.get('rebind_sources', {}).get(H, {}).get(path)
            assert current['stdout'] == source['stdout'] and current['sha256'] == source['sha256'], path
    mutated_ids = {item['id'] for item in executed} | {'merge-base', 'identities', 'H-held-test-homonym'}
    for capture in prior_evidence['captures']:
        id = 'C21-B49-' + capture['id'] if capture['id'] in mutated_ids else capture['id']
        preserved = captures[id]
        assert all(preserved[key] == value for key, value in capture.items() if key != 'id'), id
    commands = json.loads((ROOT / 'original-pending-commands.json').read_text())
    prior_commands = {item['id']: item for item in json.loads((PRIOR / 'original-pending-commands.json').read_text())}
    assert len(commands) == 19
    for item in commands:
        assert item['qualified_c19_argv'] == prior_commands[item['id']]['qualified_c19_argv']
        assert item['qualified_c19_command'] == prior_commands[item['id']]['qualified_c19_command']
        assert item['current_argv'] == captures[item['id']]['argv']
        assert item['current_argv'] == [H if arg == H19 else B if arg == B47 else arg for arg in item['qualified_c19_argv']]
        assert item['superseded_c21_B47_argv'] == captures['C21-B47-' + item['id']]['argv']
        assert item['qualified_c21_B49_argv'] == prior_commands[item['id']]['current_argv']
        assert item['current_argv'] == [H if arg == H21 else arg for arg in item['qualified_c21_B49_argv']]
        old = captures['C21-B49-' + item['id']]
        current = captures[item['id']]
        assert current['stdout'].replace(H, H21) == old['stdout']
        assert current['exit'] == old['exit'] and current['stderr'] == old['stderr']
    print(f'Prior packet provenance: all {len(prior_evidence["sources"])} source banks and all {len(prior_evidence["captures"])} capture records preserved')
    del prior_evidence, prior_text

    def bank(revision, path):
        return (evidence['sources'].get(revision, {}).get(path) or evidence.get('rebind_sources', {}).get(revision, {}).get(path)
                or evidence.get('delta_sources', {}).get(revision, {}).get(path))

    @functools.lru_cache(None)
    def source_lines(revision, path):
        source = bank(revision, path)
        assert source and source['exit'] == 0, (revision, path)
        assert digest(source['stdout'].encode()) == source['sha256']
        return source['stdout'].splitlines()

    @functools.lru_cache(None)
    def capture_lines(id):
        return captures[id]['stdout'].splitlines()

    def inspect(value):
        if isinstance(value, dict):
            id = value.get('capture_id')
            if id:
                assert id in captures
                if 'capture_stdout_line' in value:
                    assert capture_lines(id)[value['capture_stdout_line'] - 1] == value['source'], value
                if 'stdout_sha256' in value:
                    assert captures[id]['stdout_sha256'] == value['stdout_sha256'], value
                if 'deletion_hunk' in value:
                    assert value['deletion_hunk'] in captures[id]['stdout'], value
            if {'revision', 'path', 'line', 'source'} <= value.keys():
                assert source_lines(value['revision'], value['path'])[value['line'] - 1] == value['source']
                assert bank(value['revision'], value['path'])['sha256'] == value['source_sha256']
            if {'before', 'after', 'path', 'hunk'} <= value.keys():
                match = re.match(r'@@ -(\d+),(\d+) \+(\d+),(\d+) @@', value['hunk'])
                assert match, value
                afirst, acount, bfirst, bcount = map(int, match.groups())
                a, b = [], []
                for line in value['hunk'].splitlines()[1:]:
                    if line.startswith((' ', '-')):
                        a.append(line[1:])
                    if line.startswith((' ', '+')):
                        b.append(line[1:])
                assert len(a) == acount and len(b) == bcount, value
                assert source_lines(value['before'], value['path'])[afirst - 1:afirst - 1 + acount] == a, value
                assert source_lines(value['after'], value['path'])[bfirst - 1:bfirst - 1 + bcount] == b, value
            for child in value.values():
                inspect(child)
        elif isinstance(value, list):
            for child in value:
                inspect(child)

    inspect(decisions)
    print('All reused source lines/declarations and exact historical deciding hunks: PASS')
    for filename, review_filename, capture_id, count, statuses in [
            ('source-delta.patch', 'source-delta-review.json', 'B49-to-C22-source-delta', 1340, {'M': 1057, 'A': 271, 'D': 12}),
            ('base-advance.patch', 'base-advance-review.json', 'B47-to-B49-source-delta', 1278, {'M': 806, 'A': 456, 'D': 16})]:
        data = (ROOT / filename).read_bytes()
        scope = json.loads((ROOT / review_filename).read_text())
        assert digest(data) == scope['delta']['stdout_sha256'] == captures[capture_id]['stdout_sha256']
        blocks = {block.splitlines()[0].split(' b/', 1)[1]: block for block in re.split(r'(?=^diff --git )', data.decode(), flags=re.M) if block.startswith('diff --git ')}
        assert len(blocks) == len(scope['paths']) == scope['delta']['path_count'] == count
        assert dict(collections.Counter(item['status'] for item in scope['paths'])) == statuses
        assert set(blocks) == {item['path'] for item in scope['paths']}
        for item in scope['paths']:
            assert digest(blocks[item['path']].encode()) == item['block_sha256']
    attribution = json.loads((ROOT / 'baseline-attribution.json').read_text())
    assert attribution['newly_redecided_ids'] == [item['pending_index'] for item in decisions if not item['reused_from_c21_b47']]
    head_delta = (ROOT / 'head-delta.patch').read_bytes()
    head_review = json.loads((ROOT / 'head-delta-review.json').read_text())
    assert digest(head_delta) == head_review['stdout_sha256'] == captures['C21-to-C22-source-delta']['stdout_sha256']
    changed = {'packages/daemon/internal/daemon/completion_rollback_live_test.go', 'scripts/e2e/docs/completion-rollback.md'}
    head_blocks = {block.splitlines()[0].split(' b/', 1)[1]: block for block in re.split(r'(?=^diff --git )', head_delta.decode(), flags=re.M) if block.startswith('diff --git ')}
    assert set(head_blocks) == changed
    assert head_review['before'] == H21 and head_review['after'] == H
    assert head_review['path_count'] == 2 and head_review['added_lines'] == 17 and head_review['removed_lines'] == 0
    for entry in head_review['paths']:
        block = head_blocks[entry['path']]
        assert digest(block.encode()) == entry['block_sha256']
        assert not [line for line in block.splitlines() if line.startswith('-') and not line.startswith('---')]
        additions = [line for line in block.splitlines() if line.startswith('+') and not line.startswith('+++')]
        assert len(additions) == (14 if entry['path'].endswith('.go') else 3)
    assert not {ref['path'] for ref in refs(decisions) if ref['revision'] == H} & changed
    assert not {ref['path'] for ref in refs(evidence['c22_b49_citation_expectations']) if ref['revision'] == H} & changed
    prior_delta = (PRIOR / 'source-delta.patch').read_text()
    current_delta = (ROOT / 'source-delta.patch').read_text()
    split_blocks = lambda text: {block.splitlines()[0].split(' b/', 1)[1]: block for block in re.split(r'(?=^diff --git )', text, flags=re.M) if block.startswith('diff --git ')}
    old_blocks, current_blocks = split_blocks(prior_delta), split_blocks(current_delta)
    assert set(old_blocks) == set(current_blocks)
    assert {path for path in old_blocks if old_blocks[path] != current_blocks[path]} == changed
    print('Complete H21-to-H22 delta: 2 paths; 17 additions; 0 deletions; no cited/deciding source reached')
    print('All 19 current capture outputs agree with H21 after head-prefix substitution')
    assert attribution['already_main_only_paths'] == 1178 and attribution['overlap_paths'] == 100
    tests = json.loads((ROOT / 'test-deletion-attribution.json').read_text())
    assert tests['base'] == B and tests['head'] == H
    assert tests['scoped_test_diff_sha256'] == captures['B-H-test-diff']['stdout_sha256'] == '6444d6d55cdb8feaf43b422a335979742d8196a5b78a8192974449854e314a80'
    pr_statuses = {item['path']: item['status'] for item in attribution['actual_PR_paths']}
    for test in tests['tests']:
        for row in test['locations']:
            assert row['attribution'] != 'already_absent_at_current_base_not_PR_deletion'
            if 'path' not in row:
                continue
            path = row['path']
            for revision, key in [(B, 'B49_lines'), (H, 'H_lines')]:
                for n in row[key]:
                    assert source_lines(revision, path)[n - 1].startswith('func ' + test['name'] + '(')
            if row['attribution'] == 'actual_B49_to_H_declaration_removal' and bank(H, path) is None:
                assert pr_statuses[path] == 'D'
    assert bank(B, 'packages/daemon/go.mod')['sha256'] == bank(H, 'packages/daemon/go.mod')['sha256']
    print('Actual PR delta: 1340 paths (1057 M; 271 A; 12 D); separate main-baseline advance: 1278 paths')
    print('Attribution: 1178 already-main-only paths excluded; named net removals checked at B49; historical-only removals labelled')

    markdown = args.inventory.read_text()
    expected = evidence['c22_b49_citation_expectations']
    failures = []
    base_label = re.search(r'^- \*\*(?:Current )?B:\*\* `([0-9a-f]{40})`', markdown, re.M)
    head_label = re.search(r'^- \*\*H:\*\* `([0-9a-f]{40})`', markdown, re.M)
    if base_label is None or base_label[1] != B:
        failures.append('Current Markdown B binding mismatch: expected actual merge base ' + B + '; found ' + (base_label[1] if base_label else '[missing]'))
    if head_label is None or head_label[1] != H:
        failures.append('Current Markdown H binding mismatch: expected ' + H)
    assert digest(evidence['inventory_markdown'].encode()) == evidence['inventory_markdown_sha256']
    if args.inventory == ROOT / 'inventory-c22-b49.md' and markdown != evidence['inventory_markdown']:
        failures.append('Current Markdown and evidence projection differ')
    actual = []
    for markdown_line, text in enumerate(markdown.splitlines(), 1):
        for match in CITATION.finditer(text):
            path = match['path'] if match['path'].startswith(('packages/', 'bazel/')) else PREFIX + match['path']
            actual.append((markdown_line, match.group(0), match['side'], path, numbers(match['ranges'])))
    if len(actual) != len(expected):
        failures.append(f'Citation occurrence count differs: document {len(actual)}, evidence {len(expected)}')
    specs = {(H if side == 'H' else B, path) for _, _, side, path, _ in actual}
    snapshots, errors = read_blobs(specs)
    failures.extend(errors)
    for (revision, path), data in snapshots.items():
        known = bank(revision, path)
        if known is None or digest(data) != known['sha256']:
            failures.append('Pinned source hash mismatch: ' + revision + ':' + path)
    snapshots = {key: data.decode().splitlines() for key, data in snapshots.items()}
    log, unique = [], set()
    count = 0
    for index, (markdown_line, citation, side, path, ns) in enumerate(actual):
        revision = H if side == 'H' else B
        source = snapshots[(revision, path)]
        expectation = expected[index] if index < len(expected) else None
        log.append(f'Markdown line {markdown_line}: {citation} @ {revision}')
        if expectation is None or expectation['citation'] != citation or expectation['markdown_line'] != markdown_line:
            failures.append(f'Citation/evidence location mismatch at Markdown line {markdown_line}: {citation}')
        wanted = {ref['line']: ref for ref in expectation['evidence']['lines']} if expectation else {}
        for n in ns:
            count += 1
            unique.add((revision, path, n))
            text = source[n - 1] if 0 < n <= len(source) else '[LINE DOES NOT EXIST]'
            log.append(f'{side}:{path}:{n}: {text}')
            if n not in wanted or wanted[n]['source'] != text:
                failures.append(f'Markdown line {markdown_line}: {side}:{path}:{n}: {text!r}; expected {wanted.get(n, {}).get("source")!r}')
    results = [f'Citation occurrences checked: {len(actual)}', f'Cited line occurrences checked: {count}',
        f'Unique source lines checked: {len(unique)}', f'Pinned SHA/path reads: {len(snapshots)}', f'Mismatches: {len(failures)}']
    args.output.write_text('\n'.join(log + [''] + results + failures) + '\n')
    print('\n'.join(results))
    for failure in failures:
        print('MISMATCH: ' + failure)
    print('Citation line output: ' + str(args.output))
    if args.manifest:
        names = []
        for line in (ROOT / 'SHA256SUMS').read_text().splitlines():
            sha, name = line.split('  ', 1)
            names.append(name)
            assert digest((ROOT / name).read_bytes()) == sha, 'manifest ' + name
        wanted = sorted(str(path.relative_to(ROOT)) for path in ROOT.rglob('*') if path.is_file() and path.name != 'SHA256SUMS')
        assert sorted(names) == wanted
        print(f'SHA256SUMS: {len(names)} files verified (manifest excludes itself)')
    print('Scope: actual-merge-base source binding only; no runtime, whole-feature, complete-check or publication verdict')
    return 1 if failures else 0


if __name__ == '__main__':
    raise SystemExit(main())
