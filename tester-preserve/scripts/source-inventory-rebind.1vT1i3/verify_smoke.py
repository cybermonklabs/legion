#!/usr/bin/env python3
"""Validate helper smoke artifacts, not repository behavior or final-H evidence.

Usage: python3 verify_smoke.py INPUT_INVENTORY_DIR SMOKE_OUT_DIR
Only reads scratch artifacts and calls the helper's in-memory source mapper.
"""
import hashlib
import json
from pathlib import Path
import runpy
import sys


def check(condition, message):
    if not condition:
        raise AssertionError(message)


def load(path):
    return json.loads(path.read_bytes())


def main():
    source, output = [Path(argument).resolve() for argument in sys.argv[1:]]
    helper = runpy.run_path(str(Path(__file__).with_name('rebind_inventory.py')))
    old = load(source / 'evidence.json')
    new = load(output / 'evidence.json')
    summary = load(output / 'semantic-summary.json')
    correction = load(output / 'correction-record.json')
    report = load(output / 'rebind-report.json')
    plan = load(output / 'capture-plan.json')
    check(report['mode'] == 'TOOLING_SMOKE_ONLY_NOT_FINAL_H_EVIDENCE', 'Not a tooling-only smoke')
    check(report['semantic_verdict'] is None and report['runtime_verdict'] is None, 'Unexpected verdict')
    for name in helper['FILES']:
        check((source / name).read_bytes() == (output / 'retained' / name).read_bytes(), 'Input copy changed: ' + name)
    for key in helper['HISTORY_KEYS']:
        check(old[key] == new[key], 'History changed: ' + key)
    for revision, sources in old['sources'].items():
        check(sources == new['sources'][revision], 'Old source bank changed: ' + revision)
    old_correction = load(source / 'correction-record.json')
    check(correction['preserved_mixed_coverage'] == old_correction['preserved_mixed_coverage'], 'Mixed disclosures changed')
    check(correction['preserved_prior_v2'] == old_correction['preserved_prior_v2'], 'Prior corrections changed')
    check(new['semantic_review'] == summary, 'Summary and evidence disagree')
    check(correction['binding'] == summary['binding'], 'Correction and summary binding disagree')
    check(summary['binding']['head_parents'] == report['binding']['head_object']['parents'], 'Head parents disagree')
    check(summary['binding']['base_parents'] == report['binding']['base_object']['parents'], 'Base parents disagree')
    check(len(new['citation_rebinding']) == 279, 'Citation occurrences changed')
    markdown = (output / 'inventory.md').read_text().splitlines()
    line_count = 0
    for previous, current in zip(old['citation_rebinding'], new['citation_rebinding']):
        for key in ('citation', 'canonical_line', 'path', 'old_revision', 'old_command', 'row_text',
                    'historical_row_text', 'historical_row_scope', 'current_disposition'):
            check(current.get(key) == previous.get(key), 'Ledger identity field changed: ' + key)
        check(current['previous_revision'] == previous['new_revision'], 'Previous revision lost')
        check(current['previous_command'] == previous['new_command'], 'Previous command lost')
        check(markdown[current['output_markdown_line'] - 1] == current['current_row_text'], 'Markdown ledger mismatch')
        check(len(current['lines']) == len(previous['lines']), 'Historical cited lines added or lost')
        for before, after in zip(previous['lines'], current['lines']):
            line_count += 1
            check(after['old_line'] == before['old_line'] and after['old_source'] == before['old_source'], 'Old cited source changed')
            check(after['previous_line'] == before['new_line'] and after['previous_source'] == before['new_source'], 'Previous cited source lost')
            number = after['new_line']
            if number is not None:
                snapshot = (new['sources'].get(current['new_revision'], {}).get(current['path'])
                            or new.get('rebind_sources', {}).get(current['new_revision'], {}).get(current['path']))
                actual = snapshot['stdout'].splitlines()[number - 1]
                check(actual == after['new_source'] == after['previous_source'], 'Manufactured source equality')
            else:
                check(after['new_source'] is None, 'Null mapping has invented source')
    check(line_count == 1298, 'Cited line count changed')
    old_captures = {capture['id']: capture for capture in old['captures']}
    new_captures = {capture['id']: capture for capture in new['captures']}
    for row in plan:
        capture = new_captures[row['id']]
        if row['action'] in ('reuse_immutable', 'reuse_identical_scope', 'retain_historical'):
            check(capture == old_captures[row['id']], 'Reused capture altered')
        if row['action'] == 'pending_parent_execution':
            check(capture['exit'] is None and capture['stdout'] is None and capture['stderr'] is None,
                  'Unrun command has claimed output')
            check(row['executed'] is False and row['command'] and row['reason'], 'Pending command incomplete')
    disclosures = {(d['id'], d['source_index']): d for d in report['disclosure_source_status']}
    for group in ('mixed_coverage', 'prior_v2'):
        for item in old['task153_correction_sources'][group]:
            for index, _ in enumerate(item['sources']):
                check((item['id'], index) in disclosures, 'Disclosure source status missing: ' + item['id'])
    changed = {d['path'] for d in report['source_delta']}
    flagged = {w['line'] for w in report['narrative_citation_worklist']}
    retained_lines = (output / 'retained' / 'inventory.md').read_text().splitlines()
    for number, line in enumerate(retained_lines, 1):
        if any(path.removeprefix('packages/daemon/internal/') in line for path in changed):
            check(number in flagged, 'Narrative line citing a changed path not flagged: %d' % number)
    hashes = 0
    for line in (output / 'SHA256SUMS').read_text().splitlines():
        expected, name = line.split('  ', 1)
        check(hashlib.sha256((output / name).read_bytes()).hexdigest() == expected, 'Output hash mismatch: ' + name)
        hashes += 1
    git_type = helper['Git']
    synthetic = git_type.__new__(git_type)
    synthetic.run = lambda argv, allowed=(0,): (
        b'tree ' + b'a' * 40 + b'\nparent ' + b'b' * 40 + b'\nparent ' + b'c' * 40
        + b'\nauthor x <x> 0 +0000\n\nmessage\nparent ' + b'e' * 40 + b'\n', b'', {})
    merge = synthetic.commit('d' * 40)
    check(merge['tree'] == 'a' * 40 and merge['parents'] == ['b' * 40, 'c' * 40],
          'Merge commit parents not all recorded from the header')
    mapping_type = helper['SourceMap']
    old_text = 'package x\nfunc removed() {\n\tif ready {\n\t\treturn value\n\t}\n}\nfunc retained() {\n\tif ready {\n\t\treturn value\n\t}\n}\n'
    new_text = 'package x\nfunc retained() {\n\tif ready {\n\t\treturn value\n\t}\n}\n'
    mapping = mapping_type(old_text, new_text, 'sample.go')
    check(all(mapping.line(number)[0] is None for number in range(2, 7)), 'Common lines mapped to another function')
    check(mapping.line(7)[0] == 2, 'Retained unique function did not map')
    ambiguous = mapping_type('func same() {\n}\nfunc same() {\n}\n', 'func same() {\n}\n', 'sample.go')
    check(ambiguous.line(1)[0] is None and ambiguous.line(3)[0] is None, 'Duplicate scope guessed')
    check(all(read['argv'][0] in ('cat-file', 'diff', 'merge-base') for read in report['git_reads']), 'Census command executed')
    print('PASS tooling-only C1 smoke: 279 occurrences / 1298 lines; all output citations checked')
    print('PASS complete history, old source banks, and all three full mixed disclosures unchanged')
    print('PASS reused captures unchanged; pending captures have no claimed execution or output')
    print('PASS no cross-function or duplicate-scope guessed mapping; no census command executed')
    print('PASS %d output hashes; Markdown, summary, evidence, correction bindings consistent' % hashes)
    print('NOT final-H evidence, compatibility result, semantic verdict, or publication approval')


if __name__ == '__main__':
    main()
