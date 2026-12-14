import argparse
import hashlib
import json
import re
import shlex
from pathlib import Path

ROOT = Path(__file__).resolve().parent
PRIOR = ROOT.parent / 'final-c22-b49'
H = '4d76fddc5d589b3f763b508db52242142f0d3952'
B = '49c6a355c8d3758573cd917e23fd7599fdb0198b'
H21 = '6ba758133c28d956ad42af2a792aa0411f063d90'
C19 = 'fc13ea2cf0de1f00d512c2d8379143e084207074'
VERSIONS = {'C10': '1c517f914cf19feea59b70f664a685d57901c2d6',
    'C18': 'f345da7e9c6c8eb832414e7f1620e8a30be33010', 'C19': C19,
    'C20': '6b894803474b4a111a6d28b9261f577b47ff637c', 'C21': H21, 'H21': H21, 'C22': H, 'H22': H}
CITATION = re.compile(r'\b(?P<side>[BH]):(?P<path>(?:[A-Za-z0-9_.-]+/)+[A-Za-z0-9_.-]+\.(?:go|sql|bzl|ts|jsonl)):(?P<ranges>\d+(?:-\d+)?(?:,\d+(?:-\d+)?)*)')
VERSION_LABEL = re.compile(r'\b(?P<label>C10|C18|C19|C20|C21|C22|H21|H22)\b(?:\s+(?:binding|rebind)\s+H=|\s+adds only commit\s+|\s+commit\s+|\s+)`(?P<sha>[0-9a-f]{40})`')
ALLOWED_EVIDENCE_CHANGES = {'inventory_markdown', 'inventory_markdown_sha256', 'c22_b49_citation_expectations', 'c22_b49_adjudication'}


def digest(data):
    return hashlib.sha256(data).hexdigest()


def root_spans(text, keys):
    # Root values are located lexically so 200 MB preserved banks are compared without decoding them again.
    token = re.compile(r'"(?:[^"\\]|\\.)*"|[{}\[\],:]')
    depth = 0
    result = {}
    key = start = None
    expect_key = False

    def value_end(position):
        while text[position - 1].isspace():
            position -= 1
        return position

    for match in token.finditer(text):
        value = match.group(0)
        if value in ('{', '['):
            depth += 1
            if depth == 1:
                expect_key = True
            continue
        if value in ('}', ']'):
            depth -= 1
            if depth == 0:
                if key is not None:
                    result[key] = (start, value_end(match.start()))
                break
            continue
        if depth != 1:
            continue
        if value == ',':
            result[key] = (start, value_end(match.start()))
            key = None
            expect_key = True
        elif value == ':':
            start = match.end()
            while text[start].isspace():
                start += 1
        elif expect_key:
            key = json.loads(value)
            expect_key = False
    assert list(result) == keys
    return result


def active_strings(evidence, adjudications, markdown):
    result = [('Markdown', markdown), ('evidence.inventory_markdown', evidence['inventory_markdown'])]

    def walk(value, pointer):
        if isinstance(value, dict):
            for key, child in value.items():
                if key in ('source', 'lines', 'stdout', 'stderr', 'old_citation', 'historical_census') or key.startswith(('old_', 'previous_', 'historical_')):
                    continue
                walk(child, pointer + '/' + key)
        elif isinstance(value, list):
            for index, child in enumerate(value):
                walk(child, pointer + '/' + str(index))
        elif isinstance(value, str):
            result.append((pointer, value))

    for index, row in enumerate(evidence['c22_b49_citation_expectations']):
        result.append(('citation_expectations/' + str(index) + '/row_text', row['row_text']))
    walk(evidence['semantic_review'], 'semantic_review')
    for index, entry in enumerate(evidence['citation_rebinding']):
        for key in ('current_citation', 'current_row_text', 'current_disposition_c22', 'current_disposition_status'):
            if key in entry:
                result.append(('citation_rebinding/' + str(index) + '/' + key, entry[key]))
    for index, entry in enumerate(adjudications):
        if 'current_rendering' in entry:
            result.append(('adjudications/' + str(index) + '/current_rendering', entry['current_rendering']))
    return result


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--inventory', type=Path, default=ROOT / 'inventory-c22-b49.md')
    parser.add_argument('--output', type=Path, default=ROOT / 'narrative-check.txt')
    args = parser.parse_args()
    current_text = (ROOT / 'evidence.json').read_text()
    prior_text = (PRIOR / 'evidence.json').read_text()
    evidence = json.loads(current_text)
    old_keys = list(evidence)
    current_spans = root_spans(current_text, old_keys)
    prior_spans = root_spans(prior_text, old_keys)
    for key in old_keys:
        if key in ALLOWED_EVIDENCE_CHANGES:
            continue
        a, b = current_spans[key]
        c, d = prior_spans[key]
        assert current_text[a:b] == prior_text[c:d], 'Unexpected evidence field change: ' + key
    prior_summary = json.loads(prior_text[slice(*prior_spans['c22_b49_adjudication'])])
    current_summary = dict(evidence['c22_b49_adjudication'])
    correction_meta = current_summary.pop('narrative_binding_correction')
    assert current_summary == prior_summary, 'Existing adjudication/source summary changed'
    assert correction_meta == json.loads((ROOT / 'narrative-correction.json').read_text())
    assert correction_meta['prior_manifest_sha256'] == digest((PRIOR / 'SHA256SUMS').read_bytes())
    assert correction_meta['captures_rerun'] == correction_meta['census_rerun'] == correction_meta['runtime_rerun'] == 0
    prior_rows = json.loads(prior_text[slice(*prior_spans['c22_b49_citation_expectations'])])
    rows = evidence['c22_b49_citation_expectations']
    assert len(rows) == len(prior_rows) == 442
    changed_rows = []
    for index, (old, current) in enumerate(zip(prior_rows, rows)):
        assert {key: val for key, val in old.items() if key != 'row_text'} == {key: val for key, val in current.items() if key != 'row_text'}
        if old['row_text'] != current['row_text']:
            changed_rows.append(index)
    assert changed_rows == correction_meta['changed_citation_expectation_row_indexes'] == [344, 345, 346, 349, 350, 351]
    assert (ROOT / 'adjudications.json').read_bytes() == (PRIOR / 'adjudications.json').read_bytes()
    adjudications = json.loads((ROOT / 'adjudications.json').read_text())
    assert len(adjudications) == 149
    captures = {item['id']: item for item in evidence['captures']}
    assert len(captures) == len(evidence['captures'])
    assert evidence['head'] == H and evidence['base'] == B
    for revision, id in [(H, 'C22-head-object'), (B, 'B49-base-object')]:
        capture = captures[id]
        data = capture['stdout'].encode()
        assert digest(data) == capture['stdout_sha256']
        assert hashlib.sha1(b'commit ' + str(len(data)).encode() + b'\0' + data).hexdigest() == revision
    historical_c19 = [capture for capture in captures.values() if capture.get('argv') == ['cat-file', 'commit', C19]]
    assert historical_c19, 'Missing original immutable C19 object capture'
    for capture in historical_c19:
        data = capture['stdout'].encode()
        assert digest(data) == capture['stdout_sha256']
        assert hashlib.sha1(b'commit ' + str(len(data)).encode() + b'\0' + data).hexdigest() == C19
    old_base = json.loads((PRIOR / 'baseline-attribution.json').read_text())
    new_base = json.loads((ROOT / 'baseline-attribution.json').read_text())
    assert old_base.pop('mode') == 'C21_ACTUAL_MERGE_BASE_B49_SOURCE_ONLY'
    assert new_base.pop('mode') == 'C22_ACTUAL_MERGE_BASE_B49_SOURCE_ONLY'
    assert old_base == new_base, 'Baseline attribution identity/data changed beyond its active mode label'
    preserved_assets = 0
    changed_assets = {'inventory-c22-b49.md', 'evidence.json', 'baseline-attribution.json', 'verify.py'}
    for line in (PRIOR / 'SHA256SUMS').read_text().splitlines():
        expected, name = line.split('  ', 1)
        assert digest((PRIOR / name).read_bytes()) == expected, 'Prior packet changed: ' + name
        if name in changed_assets:
            continue
        destination = name
        if name == 'verify-output.txt':
            destination = 'inherited-source-verification.txt'
        elif name == 'report.txt':
            destination = 'inherited-source-report.txt'
        elif Path(name).name.startswith('negative-'):
            destination = str(Path('inherited-source-controls') / name)
        assert digest((ROOT / destination).read_bytes()) == expected, 'Inherited asset changed: ' + destination
        preserved_assets += 1

    markdown = args.inventory.read_text()
    failures = []
    if args.inventory == ROOT / 'inventory-c22-b49.md' and markdown != evidence['inventory_markdown']:
        failures.append('Current Markdown/evidence projection differs')
    if digest(evidence['inventory_markdown'].encode()) != evidence['inventory_markdown_sha256']:
        failures.append('Current Markdown hash binding differs')
    for side, revision in [('B', B), ('H', H)]:
        match = re.search(r'^- \*\*(?:Current )?' + side + r':\*\* `([0-9a-f]{40})`', markdown, re.M)
        if match is None or match[1] != revision:
            failures.append('Current ' + side + ' header identity mismatch')
    actual_citations = []
    for line_number, text in enumerate(markdown.splitlines(), 1):
        actual_citations.extend((line_number, match.group(0)) for match in CITATION.finditer(text))
    assert [(row['markdown_line'], row['citation']) for row in rows] == actual_citations
    for row in rows:
        if args.inventory == ROOT / 'inventory-c22-b49.md' and row['row_text'] != markdown.splitlines()[row['markdown_line'] - 1]:
            failures.append('Active citation-row narrative differs at line ' + str(row['markdown_line']))
    strings = active_strings(evidence, adjudications, markdown)

    def bank(revision, path):
        return (evidence['sources'].get(revision, {}).get(path) or evidence.get('rebind_sources', {}).get(revision, {}).get(path)
                or evidence.get('delta_sources', {}).get(revision, {}).get(path))

    blob_reads = {}

    def collect_blob_reads(value, pointer):
        if isinstance(value, dict):
            command = value.get('command')
            if isinstance(command, str) and command.startswith('git cat-file blob '):
                blob_reads[pointer + '/command'] = value
            for key, child in value.items():
                if not key.startswith(('old_', 'previous_', 'historical_')):
                    collect_blob_reads(child, pointer + '/' + key)
        elif isinstance(value, list):
            for index, child in enumerate(value):
                collect_blob_reads(child, pointer + '/' + str(index))

    collect_blob_reads(evidence['semantic_review'], 'semantic_review')
    blob_line_count = 0
    for pointer, value in blob_reads.items():
        expected = 'git cat-file blob ' + value.get('revision', '') + ':' + value.get('path', '')
        source = bank(value.get('revision'), value.get('path'))
        if value['command'] != expected or value.get('revision') != H or source is None or source['sha256'] != value.get('source_sha256'):
            failures.append(pointer + ': pinned current blob-read binding mismatch')
            continue
        lines = source['stdout'].splitlines()
        for item in value.get('lines', []):
            blob_line_count += 1
            if lines[item['line'] - 1] != item['source']:
                failures.append(pointer + ': pinned current blob-read line mismatch at ' + str(item['line']))
    command_count = 0
    command_ids = set()
    history_count = 0
    c19_count = 0
    current_caption_count = 0
    log = []
    old_bases = {'47db61791228a58a99b917bcb3a630bedf5d3ede', '398b70c60159342a5175dc81bf6a27d3dfde8aac', 'bbb8371b283da8d93d95f05b8c0ad2b267733e21'}
    for pointer, value in strings:
        commands = re.findall(r'^git [^\n]+', value, re.M) + re.findall(r'`(git [^`]+)`', value)
        for command in commands:
            if not re.search(r'\b[0-9a-f]{40}\b', command):
                continue
            tokens = shlex.split(command)
            id = None
            if tokens[:2] == ['git', 'grep'] and 'tree_generation' in command:
                revisions = [token for token in tokens if re.fullmatch(r'[0-9a-f]{40}', token)]
                assert len(revisions) == 1
                revision = revisions[0]
                id = 'B-trees' if revision == B or revision in old_bases else 'H-trees'
                if tokens != ['git'] + captures[id]['argv']:
                    failures.append(pointer + ': displayed current ' + id + ' command does not match captured argv')
            elif tokens[:2] == ['git', 'diff'] and 'post-H0-tests' in value:
                id = 'post-H0-tests'
                expected = ['git'] + captures[id]['argv']
                prefix = expected[:expected.index('--') + 1]
                if tokens not in (expected, prefix):
                    failures.append(pointer + ': displayed current post-H0-tests command does not match captured argv')
            elif tokens[:3] == ['git', 'cat-file', 'blob'] and pointer in blob_reads:
                id = 'pinned-current-blob-read'
            else:
                failures.append(pointer + ': literal Git command has no explicit current/historical capture binding')
            command_count += 1
            if id:
                command_ids.add(id)
                log.append(pointer + ': ' + id + ': ' + command)
        for match in VERSION_LABEL.finditer(value):
            label, sha = match['label'], match['sha']
            history_count += 1
            if sha != VERSIONS[label]:
                failures.append(pointer + ': historical ' + label + ' identity mismatch: ' + sha)
        for match in re.finditer(r'\bC19 adds only commit `([0-9a-f]{40})`', value):
            c19_count += 1
            if match[1] != C19:
                failures.append(pointer + ': historical C19 paragraph must retain ' + C19)
        for match in re.finditer(r'Current B/H source anchors are re-pointed to ([A-Za-z0-9]+/[A-Za-z0-9]+)', value):
            current_caption_count += 1
            if match[1] != 'B49/H22':
                failures.append(pointer + ': stale current anchor label ' + match[1])
        if 'remains false at C21' in value or 'C21 H still uses' in value:
            failures.append(pointer + ': stale active current-head prose label')
    assert command_ids == {'B-trees', 'H-trees', 'post-H0-tests', 'pinned-current-blob-read'}
    assert len(blob_reads) == 23 and blob_line_count > 0
    assert c19_count >= 2 and current_caption_count >= 2 and history_count >= 2
    for name in ('source-delta-review.json', 'baseline-attribution.json', 'dependency-review.json'):
        data = json.loads((ROOT / name).read_text())
        if not data['mode'].startswith('C22_'):
            failures.append(name + ': stale active current mode label')
    result = [
        'Offline packet narrative binding verification',
        'Current identities: B49=' + B + '; H22=' + H,
        'Current displayed commands bound to existing captures/source banks: ' + str(command_count) + ' representations / ' + str(len(command_ids)) + ' binding classes',
        'Pinned current H22 blob-read commands checked: ' + str(len(blob_reads)) + ' commands / ' + str(blob_line_count) + ' excerpt lines',
        'Historical version/SHA labels checked: ' + str(history_count) + '; C19 paragraph copies checked: ' + str(c19_count),
        'Current anchor caption copies checked: ' + str(current_caption_count) + '; active metadata modes checked: 3',
        'Active citation-row copies: 442 consistent; 6 stale current-head row-text copies corrected',
        'Original adjudications unchanged: 149/149; source citation references unchanged: 442/442',
        'Immutable banks preserved byte-for-byte: ' + str(len(evidence['sources'])) + ' source revision banks; ' + str(len(captures)) + ' capture records',
        'All other historical/semantic/ledger evidence values preserved byte-for-byte; inherited files checked: ' + str(preserved_assets),
        'Mismatches: ' + str(len(failures)),
        'No Git, capture, census, build, test or application-runtime command executed',
    ]
    args.output.write_text('\n'.join(log + [''] + result + failures) + '\n')
    print('\n'.join(result))
    for failure in failures:
        print('MISMATCH: ' + failure)
    print('Narrative detail output: ' + str(args.output))
    return 1 if failures else 0


if __name__ == '__main__':
    raise SystemExit(main())
