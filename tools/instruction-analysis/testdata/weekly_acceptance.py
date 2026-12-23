"""Exercise weekly CLI, real Inspect .eval export and 20/10/0 page reviews."""

import json
import subprocess
import sys
from hashlib import sha256
from pathlib import Path
from tempfile import TemporaryDirectory

from inspect_ai.log import read_eval_log

CLI = Path(__file__).resolve().parents[1] / 'instruction_analysis.py'
WEEK = '2026-01-05'
REVIEWER = 'fixture-reviewer@example.invalid'
DATASET = 'fixture-week'
KNOWN = 'bad_count'
NEW = 'missed_receipt'


def cell(outcome):
    return {'outcome': outcome, 'reason': 'Read the fixture evidence.', 'lines': [1]}


def run(root):
    fixture = root / 'fixture'
    fixture.mkdir()
    episodes = []
    rsp = {name: {} for name in ('jev', 'classify-frozen', 'discover-free', 'classify-provisional',
                                 'audit-first', 'audit-second', 'audit-third')}
    rsp['grouping'] = {'_model': 'fixture-third', 'assignments': [{'item': i, 'kind': NEW} for i in range(5)],
                       'new_kinds': [{'id': NEW, 'definition': 'Skip a required receipt.', 'include': 'Skipped a receipt',
                                      'exclude': 'No receipt required'}]}
    for i in range(20):
        ident = f'episode-{i:02d}'
        text = 'Include the required release receipt.' if i >= 15 else f'Fixture correction number {i}.'
        preceding = 'I released it without the required receipt.' if i >= 15 else 'This is a synthetic report.'
        episodes.append({'id': ident, 'session_id': ident, 'raw_file': 'synthetic.jsonl', 'status': 'linked',
                         'before': [{'raw_line': 1, 'kind': 'assistant', 'text': preceding}],
                         'message': {'ts': WEEK + 'T12:00:00Z', 'raw_line': 2, 'text': text}, 'after': []})
        rsp['jev'][text] = {KNOWN: .9 if i < 13 else .2, NEW: .9 if i >= 15 else .1}
        rsp['classify-frozen'][ident] = {'cells': {KNOWN: cell('yes' if i < 13 else 'no')}}
        if i >= 15:
            rsp['discover-free'][ident] = {'failures': [{'description': 'The agent skipped a required receipt.',
                                                           'lines': [1]}]}
        else:
            rsp['discover-free'][ident] = {'failures': []}
        rsp['classify-provisional'][ident] = {'cells': {NEW: cell('yes' if i >= 15 else 'no')}}
        for stage in ('audit-first', 'audit-second'):
            rsp[stage][ident] = {'cells': {KNOWN: cell('yes' if i < 10 else 'no'),
                                          NEW: cell('yes' if i >= 15 else 'no')}}
    rsp['audit-second']['episode-00']['cells'][KNOWN] = cell('no')
    rsp['audit-third']['episode-00'] = {'cells': {KNOWN: cell('yes')}}
    (fixture / 'responses.json').write_text(json.dumps(rsp))
    (fixture / 'episodes.jsonl').write_text(''.join(json.dumps(e) + '\n' for e in episodes))
    codebook = root / 'codebook.json'
    codebook.write_text(json.dumps({'kinds': [{'id': KNOWN, 'definition': 'The count was wrong.', 'include': 'wrong count',
                                             'exclude': 'correct count', 'tier': 'A'}]}))
    trust = root / 'trust.json'
    trust.write_text('{}')
    digest = lambda p: sha256(p.read_bytes()).hexdigest()
    command = [sys.executable, '-B', str(CLI), 'weekly', '--week-start', WEEK, '--dataset', DATASET, '--seed', '56',
               '--audit-reviewer', REVIEWER, '--codebook', str(codebook), '--codebook-sha256', digest(codebook),
               '--trust', str(trust), '--trust-sha256', digest(trust), '--fixture', str(fixture)]
    output, logs, receipts = root / 'out', root / 'page-logs', root / 'review-batches'
    command += ['--output', str(output), '--page-logs', str(logs), '--review-batches', str(receipts)]
    subprocess.run(command + ['--prepare-review'], check=True)
    draw = json.loads((output / 'review-draw.json').read_bytes())
    cases = draw['members']
    packet = read_eval_log(str(logs / f'{DATASET}.eval'))
    receipt = json.loads((receipts / f'{DATASET}.json').read_bytes())
    assert len(draw['sampled']) == 20 and len(cases) == 40
    assert {(s.id, s.metadata['sample_commit']) for s in packet.samples} == {
        (case_id, row['sample_commit']) for case_id, row in cases.items()
    }
    assert receipt['packet_sha256'] == digest(logs / f'{DATASET}.eval')
    for labelled in (20, 10, 0):
        # Keep positive and negative prediction strata represented in the partial control.
        answered = set(range(20) if labelled == 20 else [0, 1, 2, 3, 10, 11, 12, 13, 15, 16] if labelled else [])
        records = []
        for case, row in cases.items():
            i = int(row['episode_id'].split('-')[-1])
            if i not in answered:
                continue
            truth = 'yes' if (i < 10 if row['kind'] == KNOWN else i >= 15) else 'no'
            records.append({'dataset': DATASET, 'case_id': case, 'sample_commit': row['sample_commit'],
                            'labeler': REVIEWER, 'identity_source': 'tailscale',
                            'at': WEEK + 'T13:00:00Z', 'verdict': 'agree' if truth == 'yes' else 'disagree'})
        for case, row in list(cases.items())[:1]:
            # Strong negative control: valid case and revision, but wrong dataset or identity.
            foreign = {'case_id': case, 'sample_commit': row['sample_commit'], 'at': WEEK + 'T14:00:00Z',
                       'verdict': 'disagree', 'identity_source': 'tailscale'}
            records += [{**foreign, 'dataset': 'planted-check', 'labeler': REVIEWER},
                        {**foreign, 'dataset': DATASET, 'labeler': 'other@example.invalid'},
                        {**foreign, 'dataset': DATASET, 'labeler': REVIEWER, 'at': 'not-an-iso-time'},
                        {**foreign, 'dataset': DATASET, 'labeler': REVIEWER, 'sample_commit': 'stale'}]
        page = root / f'page-{labelled}.jsonl'
        page.write_text(''.join(json.dumps(r) + '\n' for r in reversed(records)))
        subprocess.run(command + ['--page-labels', str(page)], check=True)
        candidates = [json.loads(p.read_bytes()) for p in output.glob('weekly-*.json')]
        check = next(r for r in candidates if (f'in {labelled} of 20' in r['audit_source'] if labelled else
                                               r['audit_source'] == 'two model readers (synthetic)'))
        assert check['discovery']['provisional'][NEW]['discovery_episodes'] == [f'episode-{i}' for i in range(15, 20)]
        assert all(cell['kind'] != NEW for cell in json.loads((output / 'frozen-outcomes.json').read_bytes()))
        row = check['rates'][KNOWN]
        assert row['checked'] == (labelled or 20) and row['raw_positive'] == 13 and row['population'] == 20
        assert row['interval95'] == ([.2, .7] if labelled == 10 else [.5, .5])
        assert abs(row['rate'] - (.65 * 4 / 7 if labelled == 10 else .5)) < 1e-12
        novel = check['rates'][NEW]
        assert novel['rate'] == .25
        assert novel['interval95'] == ([.1, .6] if labelled == 10 else [.25, .25])
        if labelled:
            assert f'{labelled * 2} accepted cases in {labelled} of 20 drawn episodes' in check['audit_source']
        else:
            assert check['model_audit_coverage'][KNOWN]['third_checked'] == 1
        print(f'{labelled} labelled episodes: {row["raw_positive"]}/20 raw, {row["rate"]:.1%} audited; '
              f'interval {row["interval95"]}; {check["audit_source"]}')


if __name__ == '__main__':
    with TemporaryDirectory(prefix='weekly-control-') as tmp:
        run(Path(tmp))
