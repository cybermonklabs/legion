import argparse
import collections
import functools
import hashlib
import json
import re
import subprocess
from pathlib import Path

ROOT = Path(__file__).resolve().parent
INPUT = ROOT.parent / 'rebound-c18'
TARGET = ROOT.name.removeprefix('final-')
WORKSPACE = '/legion/workspaces/cybermonklabs/legion/infra-4113'
PREFIX = 'packages/daemon/internal/'
H10 = '1c517f914cf19feea59b70f664a685d57901c2d6'
H18 = 'f345da7e9c6c8eb832414e7f1620e8a30be33010'
H19 = 'fc13ea2cf0de1f00d512c2d8379143e084207074'
H21 = '6ba758133c28d956ad42af2a792aa0411f063d90'
H, TREE, P = {
    'c18': (H18, 'b4add2bdf3b681ac479e9301c47cc0ea6ab5f340', H10),
    'c19': (H19, '50e81c305c87e0416f710d84be582db1fb5df107', H18),
    'c21': (H21, '70b8cb31860ab5619d110b21b73076fb82c3ac3d', H19),
}[TARGET]
B = '47db61791228a58a99b917bcb3a630bedf5d3ede'
CITATION = re.compile(r'\b(?P<side>[BH]):(?P<path>(?:[A-Za-z0-9_.-]+/)+[A-Za-z0-9_.-]+\.(?:go|sql|bzl|ts|jsonl)):(?P<ranges>\d+(?:-\d+)?(?:,\d+(?:-\d+)?)*)')
HISTORY = ('historical_captures', 'historical_citation_rebinding', 'historical_semantic_review',
           'historical_semantic_review_status', 'binding_history', 'input_documents',
           'task153_correction_sources', 'task153_capture_refresh', 'task153_citation_line_changes',
           'task153_source_delta')


def digest(data):
    return hashlib.sha256(data).hexdigest()


def numbers(text):
    result = []
    for part in text.split(','):
        first, _, last = part.partition('-')
        result.extend(range(int(first), int(last or first) + 1))
    return result


def raw_field(text, key):
    matches = list(re.finditer(r'^([ \t]*)' + re.escape(json.dumps(key)) + r':\s*', text, re.M))
    match = min(matches, key=lambda candidate: len(candidate.group(1)))
    start = match.end()
    _, end = json.JSONDecoder().raw_decode(text, start)
    return text[start:end].encode()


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
    sources = {}
    errors = []
    for revision, path in sorted(specs):
        process.stdin.write((revision + ':' + path + '\n').encode())
        process.stdin.flush()
        header = process.stdout.readline().decode().strip().split()
        if len(header) != 3 or header[1] != 'blob':
            errors.append('Pinned source read failed: ' + revision + ':' + path + ': ' + ' '.join(header))
            sources[(revision, path)] = b''
            continue
        data = process.stdout.read(int(header[2]))
        assert len(data) == int(header[2]) and process.stdout.read(1) == b'\n'
        sources[(revision, path)] = data
    process.stdin.close()
    stderr = process.stderr.read()
    assert process.wait() == 0 and not stderr, stderr
    return sources, errors


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--inventory', type=Path, default=ROOT / ('inventory-' + TARGET + '.md'))
    parser.add_argument('--output', type=Path, default=ROOT / 'citation-check.txt')
    parser.add_argument('--manifest', action='store_true')
    args = parser.parse_args()
    evidence_text = (ROOT / 'evidence.json').read_text()
    evidence = json.loads(evidence_text)
    adjudications = json.loads((ROOT / 'adjudications.json').read_text())
    report = json.loads((INPUT / 'rebind-report.json').read_text())
    plan = json.loads((INPUT / 'capture-plan.json').read_text())
    captures = {capture['id']: capture for capture in evidence['captures']}
    assert len(captures) == len(evidence['captures'])
    summary = evidence[TARGET + '_adjudication']
    assert evidence['head'] == H and evidence['head_tree'] == TREE and evidence['base'] == B
    assert summary['binding'] == {'head': H, 'base': B}
    assert evidence['rebind']['binding']['head_object']['commit'] == H
    assert evidence['rebind']['binding']['head_object']['tree'] == TREE
    pending = report['pending_adjudications']
    assert len(adjudications) == len(pending) == 149
    for index, (original, decision) in enumerate(zip(pending, adjudications), 1):
        assert all(decision[key] == value for key, value in original.items()), index
        assert decision['pending_index'] == index and decision['resolution'] and decision['evidence']
        assert isinstance(decision['reused_from_c10'], bool), index
    expected_kinds = {'ledger_line': 35, 'historical_null_not_revalidated': 8, 'disposition_review': 1,
                      'summary_citation': 2, 'summary_path_mention': 3, 'disclosure_review': 9, 'narrative_citation': 91}
    assert dict(collections.Counter(item['kind'] for item in adjudications)) == expected_kinds
    assert summary['counts_by_kind'] == expected_kinds
    assert summary['counts_by_resolution'] == dict(collections.Counter(item['resolution'] for item in adjudications))
    assert summary['resolved_count'] == 149 and summary['pending_adjudication_count'] == summary['pending_capture_count'] == 0
    previous_name = {'c18': 'final-c10', 'c19': 'final-c18', 'c21': 'final-c19'}[TARGET]
    previous = json.loads((ROOT.parent / previous_name / 'adjudications.json').read_text())
    reused = 0
    reuse_key = {'c18': 'reused_from_c10', 'c19': 'reused_from_c18', 'c21': 'reused_from_c19'}[TARGET]
    for old, decision in zip(previous, adjudications):
        keep = decision[reuse_key]
        if not keep:
            before = H19 if TARGET == 'c21' else H10
            assert any({'before', 'after', 'path', 'hunk'} <= item.keys() and item['before'] == before and item['after'] == H
                       for item in decision['evidence'] if isinstance(item, dict)), decision['pending_index']
            continue
        reused += 1
        assert old['resolution'] == decision['resolution']
        old_refs = list(refs(old['evidence']))
        new_refs = list(refs(decision['evidence']))
        assert len(old_refs) == len(new_refs)
        for a, b in zip(old_refs, new_refs):
            assert a['path'] == b['path'] and a['source'] == b['source']
            assert b['revision'] == (H if a['revision'] == P else a['revision'])
    assert reused == {'c18': 120, 'c19': 149, 'c21': 116}[TARGET]
    assert sum(item['reused_from_c10'] for item in adjudications) == 120
    executed = [item for item in plan if item['action'] == 'pending_parent_execution']
    assert len(executed) == 19
    exits = collections.Counter()
    for item in executed:
        capture = captures[item['id']]
        expected_argv = [H if arg == H18 else arg for arg in item['argv']]
        expected_command = item['command'].replace(H18, H)
        assert capture['argv'] == expected_argv and capture['command'] == expected_command
        assert capture['executed_argv'] == ['git', '-C', WORKSPACE] + expected_argv
        assert capture['cwd'] == item['cwd'] == WORKSPACE
        assert isinstance(capture['stdout'], str) and isinstance(capture['stderr'], str)
        assert digest(capture['stdout'].encode()) == capture['stdout_sha256']
        assert digest(capture['stderr'].encode()) == capture['stderr_sha256']
        assert capture['exit'] == 0 or (expected_argv[0] == 'grep' and capture['exit'] == 1 and not capture['stdout'])
        assert capture['retained_capture']
        exits[capture['exit']] += 1
    assert exits == {0: 18, 1: 1}
    print('Pending adjudications resolved: 149/149')
    if TARGET == 'c18':
        print('C10 decisions reused: 120; made anew at C18: 29')
    elif TARGET == 'c19':
        print('C18 decisions reused: 149; made anew at C19: 0 (C10 provenance: 120 reused; 29 re-decided at C18)')
    else:
        print('C19 source decisions reused: 116; made anew at C21: 33 (25 changed-source; 8 ApplyFact dependency)')
    print('Pending captures executed exactly: 19/19 (18 exit 0; 1 empty grep exit 1)')
    retained_text = (INPUT / 'retained/evidence.json').read_text()
    retained = json.loads(retained_text)
    for key in HISTORY:
        assert evidence[key] == retained[key], key
        assert raw_field(evidence_text, key) == raw_field(retained_text, key), key + ' raw bytes'
    for revision, source in retained['sources'].items():
        assert evidence['sources'][revision] == source, revision
        assert raw_field(evidence_text, revision) == raw_field(retained_text, revision), revision + ' raw bytes'
    for name, fields in [('semantic-summary.json', ('binding_history', 'task153_delta')),
                         ('correction-record.json', ('preserved_mixed_coverage', 'preserved_prior_v2'))]:
        before = (INPUT / 'retained' / name).read_bytes()
        after = (ROOT / ('retained-' + name)).read_bytes()
        assert before == after, name + ' whole-file bytes'
        for field in fields:
            assert raw_field(before.decode(), field) == raw_field(after.decode(), field)
    identity_keys = ('citation', 'canonical_line', 'path', 'row_text', 'historical_row_text',
                     'historical_row_scope', 'old_revision', 'old_command')
    assert len(evidence['citation_rebinding']) == len(retained['citation_rebinding']) == 279
    old_line_count = 0
    for old, new in zip(retained['citation_rebinding'], evidence['citation_rebinding']):
        assert all(old.get(key) == new.get(key) for key in identity_keys)
        assert len(old['lines']) == len(new['lines'])
        for a, b in zip(old['lines'], new['lines']):
            assert a['old_line'] == b['old_line'] and a['old_source'] == b['old_source']
            old_line_count += 1
    assert old_line_count == 1298
    print(f'History byte checks: {len(HISTORY)} evidence fields, {len(retained["sources"])} source revision banks, 2 retained whole documents: PASS')
    print('Historical ledger identities: 279 occurrences / 1298 original lines: PASS')

    def bank(revision, path):
        return evidence['sources'].get(revision, {}).get(path) or evidence.get('rebind_sources', {}).get(revision, {}).get(path)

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
            capture_id = value.get('capture_id')
            if capture_id:
                assert capture_id in captures, capture_id
                capture = captures[capture_id]
                if 'capture_stdout_line' in value:
                    assert capture_lines(capture_id)[value['capture_stdout_line'] - 1] == value['source'], value
                if 'deletion_hunk' in value:
                    assert value['deletion_hunk'] in capture['stdout'], value
                if 'stdout_sha256' in value:
                    assert value['stdout_sha256'] == capture['stdout_sha256'], value
            if {'revision', 'path', 'line', 'source'} <= value.keys():
                assert source_lines(value['revision'], value['path'])[value['line'] - 1] == value['source'], value
                assert value['source_sha256'] == bank(value['revision'], value['path'])['sha256'], value
            if {'before', 'after', 'path', 'hunk'} <= value.keys():
                match = re.match(r'@@ -(\d+),(\d+) \+(\d+),(\d+) @@', value['hunk'])
                assert match, value
                oldfirst, oldcount, newfirst, newcount = map(int, match.groups())
                oldlines, newlines = [], []
                for line in value['hunk'].splitlines()[1:]:
                    if line.startswith((' ', '-')):
                        oldlines.append(line[1:])
                    if line.startswith((' ', '+')):
                        newlines.append(line[1:])
                a = source_lines(value['before'], value['path'])
                b = source_lines(value['after'], value['path'])
                assert len(oldlines) == oldcount and len(newlines) == newcount, value
                assert a[oldfirst - 1:oldfirst - 1 + oldcount] == oldlines, value
                assert b[newfirst - 1:newfirst - 1 + newcount] == newlines, value
            for child in value.values():
                inspect(child)
        elif isinstance(value, list):
            for child in value:
                inspect(child)

    inspect(adjudications)
    print('Reused decision line-text checks and exact diff-hunk contents: PASS')
    if TARGET == 'c21':
        parents = ['6b894803474b4a111a6d28b9261f577b47ff637c', '49c6a355c8d3758573cd917e23fd7599fdb0198b']
        obj = subprocess.run(['git', '-C', WORKSPACE, 'cat-file', 'commit', H], capture_output=True)
        assert obj.returncode == 0 and not obj.stderr
        assert digest(obj.stdout) == captures['C21-head-object']['stdout_sha256']
        assert [line[7:] for line in obj.stdout.decode().splitlines() if line.startswith('parent ')] == parents
        assert next(line[5:] for line in obj.stdout.decode().splitlines() if line.startswith('tree ')) == TREE
        assert evidence['rebind']['binding']['head_object']['parents'] == parents
        assert evidence['semantic_review']['binding']['head_parents'] == parents
        assert 'head_parent' not in evidence['semantic_review']['binding']
        assert summary['source_rebind_only'] and summary['executed_owned_proof_source'] == H19
        review = json.loads((ROOT / 'source-delta-review.json').read_text())
        delta = (ROOT / 'source-delta.patch').read_bytes()
        assert digest(delta) == captures['C21-previous-head-delta']['stdout_sha256'] == review['complete_delta']['stdout_sha256']
        blocks = {}
        for block in re.split(r'(?=^diff --git )', delta.decode(), flags=re.M):
            if block.startswith('diff --git '):
                blocks[block.splitlines()[0].split(' b/', 1)[1]] = block
        paths = (ROOT / 'changed-paths.txt').read_text().splitlines()
        assert set(paths) == set(blocks) == {entry['path'] for entry in review['paths']}
        assert len(paths) == len(review['paths']) == review['complete_delta']['path_count'] == 1291
        assert dict(collections.Counter(entry['status'] for entry in review['paths'])) == {'M': 819, 'A': 456, 'D': 16}
        for entry in review['paths']:
            assert digest(blocks[entry['path']].encode()) == entry['diff_sha256']
        assert all(not hits for hits in review['operation_watchlist'].values())
        assert len(review['cited_changed_paths']) == 10
        assert len(review['apply_fact_redecided_ids']) == 8
        assert review['redecided_ids'] == [item['pending_index'] for item in adjudications if not item['reused_from_c19']]
        manifests = json.loads((ROOT / 'dependency-manifests.json').read_text())
        assert len(manifests) == 38
        assert {entry['path'] for entry in manifests} == {entry['path'] for entry in review['paths'] if entry['review_class'] == 'build-or-package-dependency-delta'}
        prior_text = (ROOT.parent / 'final-c19/evidence.json').read_text()
        prior_evidence = json.loads(prior_text)
        for key in HISTORY:
            assert raw_field(prior_text, key) == raw_field(evidence_text, key), key
        for revision, source in prior_evidence['sources'].items():
            assert evidence['sources'][revision] == source
            assert raw_field(prior_text, revision) == raw_field(evidence_text, revision), revision
        prior_captures = {capture['id']: capture for capture in prior_evidence['captures']}
        originals = json.loads((ROOT / 'original-pending-commands.json').read_text())
        assert len(originals) == 19 and {entry['id'] for entry in originals} == {item['id'] for item in executed}
        for entry in originals:
            old_capture = prior_captures[entry['id']]
            preserved = captures['C19-pending-' + entry['id']]
            assert all(preserved[key] == value for key, value in old_capture.items() if key != 'id')
            assert entry['qualified_c19_argv'] == old_capture['argv']
            assert entry['qualified_c19_command'] == old_capture['command']
            assert entry['candidate_argv'] == captures[entry['id']]['argv']
        print('Fixed-H source binding only: actual ordered two-parent commit verified; no runtime/pass/publication claim')
        print('Complete C19-to-C21 delta: 1291 paths (819 M; 456 A; 16 D); all diff blocks indexed')
        print('Source/dependency review: 10 changed cited paths; 38 dependency manifests; 33 re-decided items')
        print(f'Qualified C19 provenance: 10 history fields, {len(prior_evidence["sources"])} source banks and 19 original captures preserved')
        del prior_evidence, prior_text
    markdown = args.inventory.read_text()
    expected = evidence[TARGET + '_citation_expectations']
    actual = []
    for markdown_line, text in enumerate(markdown.splitlines(), 1):
        for match in CITATION.finditer(text):
            path = match['path'] if match['path'].startswith(('packages/', 'bazel/')) else PREFIX + match['path']
            actual.append((markdown_line, match.group(0), match['side'], path, numbers(match['ranges'])))
    failures = []
    if len(actual) != len(expected):
        failures.append(f'Citation occurrence count differs: document {len(actual)}, evidence {len(expected)}')
    specs = {(H if side == 'H' else B, path) for _, _, side, path, _ in actual}
    snapshots, errors = read_blobs(specs)
    failures.extend(errors)
    for (revision, path), data in snapshots.items():
        known = bank(revision, path)
        if known is None or digest(data) != known['sha256']:
            failures.append('Pinned source hash mismatch: ' + revision + ':' + path)
    snapshots = {key: value.decode().splitlines() for key, value in snapshots.items()}
    log = []
    line_count = 0
    unique = set()
    for index, (markdown_line, citation, side, path, ns) in enumerate(actual):
        revision = H if side == 'H' else B
        source = snapshots[(revision, path)]
        expectation = expected[index] if index < len(expected) else None
        log.append(f'Markdown line {markdown_line}: {citation} @ {revision}')
        if expectation is None or expectation['citation'] != citation or expectation['markdown_line'] != markdown_line:
            failures.append(f'Citation/evidence location mismatch at Markdown line {markdown_line}: {citation}')
        expected_refs = {ref['line']: ref for ref in expectation['evidence']['lines']} if expectation else {}
        for number in ns:
            line_count += 1
            unique.add((revision, path, number))
            text = source[number - 1] if 0 < number <= len(source) else '[LINE DOES NOT EXIST]'
            log.append(f'{side}:{path}:{number}: {text}')
            if number not in expected_refs or expected_refs[number]['source'] != text:
                failures.append(f'Markdown line {markdown_line}: {side}:{path}:{number}: {text!r}; expected {expected_refs.get(number, {}).get("source")!r}')
    results = [f'Citation occurrences checked: {len(actual)}', f'Cited line occurrences checked: {line_count}',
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
        assert sorted(names) == wanted, (sorted(names), wanted)
        print(f'SHA256SUMS: {len(names)} files verified (manifest excludes itself)')
    return 1 if failures else 0


if __name__ == '__main__':
    raise SystemExit(main())
