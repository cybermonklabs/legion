import argparse
from contextlib import redirect_stderr
import gzip
import hashlib
import io
import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest


PHRASE = 'Read the whole output before deciding.'
EARLY = '2026-01-03T00:00:00Z'
LATE = '2026-01-04T00:00:00Z'


def passage(pid='p', *, slot='section', text=PHRASE, scope='prompt', first=EARLY):
    return dict(passage_id=pid, file='guide.md', content_hash=f'hash-{pid}', text=text,
                scope=scope, slot=slot, version=f'hash-{pid}', first_observed=first, git_commit=None)


class Fixture:
    def __init__(self, selected, held_out):
        self.episodes = []
        self.labels = []
        self.turns = []
        self.passages = []
        self.catalog = []
        self.observations = []
        self.reconstruction = []
        self.selected = selected
        self.held_out = held_out
        # The episode census exists before any outcomes are supplied. Alternate
        # paths in one host/session must not enter different halves.
        for host, session in selected + held_out:
            for raw_file in ('census-a.jsonl', 'census-b.jsonl'):
                self.episodes.append(dict(id=f'{host}/{session}/{raw_file}', status='linked',
                                          host=host, session_id=session, raw_file=raw_file,
                                          message={'ts': EARLY}, before=[], after=[]))

    def case(self, index=0, *, outcome='yes', kind='mistake', ts=EARLY, turn=2, text='Different action',
             states=(), defaults=('not_loaded', 'not_loaded'), ledger=True, held_out=False,
             baseline=None, observed_at=None):
        host, session = (self.held_out if held_out else self.selected)[index]
        n = 10 + len(self.labels)
        key = dict(host=host, session_id=session, raw_file=f'{session}.jsonl')
        episode_id = f'e-{n}'
        actions = [dict(**key, raw_line=n - 1, role='assistant', kind='assistant',
                        text='Unsampled action', turn=turn - 1, ts=ts),
                   dict(**key, raw_line=n, role='assistant', kind='assistant', text=text, turn=turn, ts=ts),
                   dict(**key, raw_line=n + 1, role='tool_result', kind='tool_result',
                        text=PHRASE, turn=turn, ts=ts)]
        self.episodes.append(dict(**key, id=episode_id, status='linked', message={'ts': ts, 'text': PHRASE},
                                  before=actions, after=[dict(actions[1], raw_line=n + 2, text=PHRASE)]))
        label = dict(**key, episode_id=episode_id, kind=kind, outcome=outcome, decisive_raw_line=n)
        self.labels.append(label)
        if ledger:
            self.turn(key, n, turn, ts, states, defaults, baseline=baseline, observed_at=observed_at)
        return self.episodes[-1], label

    def turn(self, key, line, turn, ts, states=(), defaults=('not_loaded', 'not_loaded'),
             *, baseline=None, observed_at=None):
        self.turns.append(dict(**key, raw_line=line, turn=turn, ts=ts, source='fixture',
                               prompt_default=defaults[0], skill_default=defaults[1], baseline=baseline or {}))
        row = dict(host=key['host'], session_id=key['session_id'], turn=turn)
        explicit = dict(zip(('@prompt', '@skill'), defaults))
        explicit.update(states)
        for pid, state in explicit.items():
            is_default = pid in ('@prompt', '@skill')
            self.passages.append(dict(**row, passage_id=pid, state=state, file=None if is_default else 'guide.md',
                                      git_commit=None, content_hash=f'hash-{pid}' if state == 'loaded' else None,
                                      written_at=ts))
            if state == 'loaded':
                p = next(p for p in self.catalog if p['passage_id'] == pid)
                scopes = ('prompt', 'skill') if p['scope'] == 'both' else (p['scope'],)
                self.observations.append(dict(**row, passage_id=pid, origins=[
                    dict(scope=scope, version=p['version'], slot=p['slot'],
                         observed_at=observed_at or ts, evidence='recorded') for scope in scopes
                ]))

    def run(self, *, window=(), corrupt=None, turn_scope='all', compressed=False,
            receipt_bounds=('2025-12-01', '2026-02-01')):
        import screens

        with TemporaryDirectory() as directory:
            root = Path(directory)
            files = {}
            for name, rows in (('episodes', self.episodes), ('labels', self.labels), ('turns', self.turns),
                               ('passages', self.passages), ('catalog', self.catalog),
                               ('observations', self.observations), ('reconstruction', self.reconstruction)):
                filename = f'{name}.jsonl'
                data = ''.join(json.dumps(r) + '\n' for r in rows).encode()
                if name in ('catalog', 'observations', 'turns', 'passages'):
                    if compressed:
                        data = gzip.compress(data, mtime=0)
                    files[filename] = {'bytes': len(data), 'sha256': hashlib.sha256(data).hexdigest()}
                    if compressed:
                        files[filename]['compression'] = 'gzip'
                        filename += '.gz'
                (root / filename).write_bytes(data)
            receipt = {'files': files, 'turn_scope': turn_scope}
            if receipt_bounds is not None:
                receipt['start'], receipt['end'] = receipt_bounds
            (root / 'receipt.json').write_text(json.dumps(receipt))
            if corrupt is not None:
                corrupt(root)
            parser = argparse.ArgumentParser()
            screens.configure(parser)
            extra = ['--reconstruction', str(root / 'reconstruction.jsonl')] if self.reconstruction else []
            args = parser.parse_args(['--ledger-dir', str(root), '--episodes', str(root / 'episodes.jsonl'),
                                      '--labels', str(root / 'labels.jsonl'), '--out-dir', str(root / 'out'),
                                      '--seed', 'fixture', *window, *extra])
            if corrupt is not None:
                stderr = io.StringIO()
                with redirect_stderr(stderr):
                    code = screens.run(args)
                return code, stderr.getvalue(), (root / 'out').exists()
            assert screens.run(args) == 0
            out = root / 'out'
            return (json.loads((out / 'screens.json').read_text()),
                    json.loads((out / 'held-out.json').read_text()),
                    [json.loads(line) for line in (out / 'passage-packets.jsonl').read_text().splitlines()])


def fixture(hosts=('box-a',) * 4):
    from screens import split_sessions

    candidates = [(host, f's-{index}') for index, host in enumerate(hosts)]
    selected, held = split_sessions(candidates, 'fixture')
    return Fixture(sorted(selected), sorted(held))


def cross_session_version_fixture():
    f = fixture(hosts=('box-a',) * 16 + ('box-b',) * 8)
    comparison = next(i for i, (host, _) in enumerate(f.selected) if host == 'box-b')
    before, boundary = '2026-01-11T00:00:00Z', '2026-01-13T00:00:00Z'
    f.catalog = [passage('a'), passage('b', text='Read every tool result.')]
    f.case(0, ts='2026-01-01T00:00:00Z', states=[('b', 'loaded')])
    f.case(0, turn=3, ts='2026-01-03T00:00:00Z', states=[('b', 'loaded')])
    f.case(1, ts='2026-01-02T00:00:00Z', states=[('a', 'loaded')])
    f.case(1, turn=3, ts=before, states=[('a', 'loaded')])
    f.case(2, ts=boundary, outcome='no', states=[('b', 'loaded')])
    f.case(comparison, ts=before, outcome='no', states=[('a', 'loaded')])
    f.case(comparison, turn=3, ts=boundary, outcome='no', states=[('a', 'loaded')])
    return f, boundary


def result(report, passage_id='p'):
    return next(r for r in report['kinds']['mistake']['passages'] if r['passage_id'] == passage_id)


class ScreensTest(unittest.TestCase):
    def test_split_is_a_seeded_half_of_host_session_pairs_and_keeps_holdout_blind(self):
        from screens import split_sessions

        identities = [(box, str(i)) for box in ('box-a', 'box-b') for i in range(15)]
        discovery, held = split_sessions(identities, 'seed-a')
        self.assertEqual((len(discovery), len(held)), (15, 15))
        self.assertEqual(discovery | held, set(identities))
        self.assertFalse(discovery & held)
        self.assertEqual(split_sessions(list(reversed(identities)) + identities, 'seed-a'), (discovery, held))
        self.assertNotEqual(split_sessions(identities, 'seed-b')[0], discovery)
        self.assertEqual(tuple(map(len, split_sessions(identities[:-1], 'seed-a'))), (14, 15))

        f = fixture()
        f.catalog = [passage(), passage('held-only')]
        f.case(0, states=[('p', 'loaded')])
        _, held_label = f.case(0, held_out=True, kind='held-only', states=[('held-only', 'loaded')],
                               text='Text from held-out action')
        report, held_ids, packets = f.run()
        held_label['outcome'] = 'no'
        held_label['kind'] = 'different-held-kind'
        self.assertEqual(f.run(), (report, held_ids, packets))
        f.labels.remove(held_label)
        self.assertEqual(f.run(), (report, held_ids, packets))
        self.assertEqual(set(report['kinds']), {'mistake'})
        self.assertEqual(report['split']['discovery_sessions'], 2)
        self.assertEqual(held_ids, [dict(host=h, session_id=s) for h, s in f.held_out])
        self.assertEqual([packet['passage_id'] for packet in packets], ['p'])

    def test_held_out_scope_and_slot_cannot_change_discovery_ranks(self):
        f = fixture()
        f.catalog = [passage(), passage('new', first=LATE, text='Read every tool result.')]
        f.case(0, states=[('p', 'loaded')])
        f.case(1, outcome='no', defaults=('not_loaded', 'unknown'))
        f.case(0, turn=3, ts=LATE, states=[('new', 'loaded')])
        f.case(1, turn=3, ts=LATE, outcome='no', states=[('new', 'loaded')])
        original, held, packets = f.run()
        self.assertIn('p', original['kinds']['mistake']['suspects'])
        self.assertEqual(result(original)['scope'], 'prompt')
        self.assertEqual(packets[0]['slot'], 'section')

        # The shared catalog contains global provenance. Add the same passage
        # with a different origin on a session which could not vote in ranking.
        f.catalog[0].update(scope='skill', slot='other-section', version='held-document')
        f.case(0, held_out=True, states=[('p', 'loaded')])
        f.catalog[0]['scope'] = 'both'
        second, held_again, packets_again = f.run()
        self.assertEqual(second['kinds'], original['kinds'])
        self.assertEqual(held_again, held)
        self.assertEqual(packets_again, packets)

    def test_held_out_duplicate_in_another_slot_cannot_remove_a_version_suspect(self):
        f = fixture(hosts=tuple(f'box-{i}' for i in range(8)))
        f.catalog = [passage('old'), passage('new', text='Read every tool result.')]
        f.case(0, outcome='no', states=[('old', 'loaded')])
        f.case(0, turn=3, ts=LATE, states=[('new', 'loaded')])
        f.case(1, outcome='no', states=[('old', 'loaded')])
        f.case(1, turn=3, ts=LATE, outcome='no', states=[('old', 'loaded')])
        original, _, _ = f.run()
        self.assertEqual(original['kinds']['mistake']['suspects'], ['new'])
        f.catalog[0]['slot'] = 'other-section'
        f.case(0, held_out=True, states=[('old', 'loaded')])
        report, _, _ = f.run()
        self.assertEqual(report['kinds']['mistake'], original['kinds']['mistake'])

    def test_truncated_passage_file_refuses_even_at_a_complete_row_boundary(self):
        f = fixture()
        f.catalog = [passage()]
        f.case(0, states=[('p', 'loaded')])
        f.case(1, outcome='no')
        report, _, _ = f.run()
        self.assertEqual(result(report)['exposure']['known_outcome_counts']['loaded']['yes'], 1)

        def delete_loaded_row(root):
            path = root / 'passages.jsonl'
            lines = path.read_bytes().splitlines(keepends=True)
            index = next(i for i, line in enumerate(lines) if json.loads(line)['state'] == 'loaded')
            del lines[index]
            path.write_bytes(b''.join(lines))

        code, error, wrote_output = f.run(corrupt=delete_loaded_row)
        self.assertEqual(code, 2)
        self.assertIn('passages.jsonl', error)
        self.assertFalse(wrote_output)

    def test_same_length_passage_mutation_refuses_on_digest(self):
        f = fixture()
        f.catalog = [passage()]
        f.case(0, states=[('p', 'loaded')])

        def replace_file_name(root):
            path = root / 'passages.jsonl'
            data = path.read_bytes()
            changed = data.replace(b'guide.md', b'other.md')
            self.assertNotEqual(changed, data)
            self.assertEqual(len(changed), len(data))
            path.write_bytes(changed)

        code, error, wrote_output = f.run(corrupt=replace_file_name)
        self.assertEqual(code, 2)
        self.assertIn('passages.jsonl', error)
        self.assertFalse(wrote_output)

    def test_compressed_ledger_produces_the_same_discovery_results(self):
        f = fixture()
        f.catalog = [passage('old'), passage('new', text='Read every tool result.')]
        f.case(0, states=[('old', 'loaded')])
        f.case(0, turn=3, ts=LATE, states=[('new', 'loaded')])
        f.case(1, outcome='no')
        self.assertEqual(f.run(compressed=True), f.run())

    def test_propensity_stratifies_by_pre_exposure_role_and_reports_missing_overlap(self):
        f = fixture(hosts=('box-a',) * 12)
        f.catalog = [passage()]
        f.case(0, states=[('p', 'loaded')], baseline={'role': 'builder'})
        f.case(1, outcome='no', baseline={'role': 'reviewer'})
        f.case(2, states=[('p', 'loaded')])
        f.case(3, outcome='no')
        f.case(4, outcome='UNKNOWN')
        report, _, _ = f.run()
        propensity = result(report)['exposure']['propensity']
        self.assertEqual(propensity['used'], {'loaded': {'yes': 1, 'no': 0},
                                             'not_loaded': {'yes': 0, 'no': 1}})
        self.assertEqual(propensity['outside_overlap'], {'loaded': 1, 'not_loaded': 1})
        self.assertEqual(propensity['known_exposure'], {'loaded': 2, 'not_loaded': 3})
        missing = next(row for row in propensity['strata'] if row['role'] is None)
        self.assertEqual(missing['known_outcome'], {'loaded': 1, 'not_loaded': 1})
        self.assertAlmostEqual(missing['p_loaded'], 1 / 3)

    def test_unknown_exposures_and_outcomes_do_not_become_controls(self):
        f = fixture()
        f.catalog = [passage(), passage('skill', scope='skill', slot='skill')]
        f.case(0, states=[('p', 'loaded'), ('skill', 'loaded')], defaults=('unknown', 'unknown'))
        f.case(1, outcome='no', states=[('skill', 'unknown')])  # known absence for p by prompt default
        f.case(1, outcome='no', turn=3, states=[('p', 'unknown')])  # explicit unknown overrides default
        f.case(0, outcome='no', turn=4, ledger=False)  # even if other turns in the session exist
        f.case(1, outcome='UNKNOWN', turn=5, states=[('p', 'not_loaded')])
        f.case(0, outcome='no', turn=6, defaults=('unknown', 'not_loaded'))
        f.case(1, outcome='no', turn=7, states=[('p', 'not_loaded'), ('@skill', 'unknown')],
               defaults=('unknown', 'unknown'))
        f.case(1, outcome='no', turn=8, states=[('p', 'loaded')], defaults=('not_loaded', 'unknown'))
        f.passages[-1]['content_hash'] = 'different-content'
        report, _, _ = f.run()
        self.assertEqual(report['coverage']['invalid_passage_states_or_hashes'], 1)
        self.assertNotIn('passage_rows_without_catalog', report['coverage'])
        r = result(report)['exposure']
        self.assertEqual(r['known_outcome_counts'], {
            'loaded': {'yes': 1, 'no': 0}, 'not_loaded': {'yes': 0, 'no': 2},
            'unknown': {'yes': 0, 'no': 4},
        })
        self.assertEqual(r['unknown_outcome_count'], 1)
        self.assertEqual(r['propensity']['status'], 'estimated')
        self.assertEqual(r['propensity']['used']['not_loaded']['no'], 1)
        self.assertAlmostEqual(r['propensity']['risk_difference'], 1)
        skill = result(report, 'skill')['exposure']['known_outcome_counts']
        self.assertEqual(skill['not_loaded']['no'], 2)  # separate skill default
        self.assertEqual(skill['unknown']['no'], 4)

    def test_passage_with_two_sources_is_absent_only_if_both_are_known_absent(self):
        f = fixture()
        f.catalog = [passage(scope='both')]
        f.case(0, states=[('p', 'loaded')])
        f.case(1, outcome='no', defaults=('not_loaded', 'unknown'))
        f.case(1, outcome='no', turn=3)
        report, _, _ = f.run()
        self.assertEqual(result(report)['exposure']['known_outcome_counts'], {
            'loaded': {'yes': 1, 'no': 0}, 'not_loaded': {'yes': 0, 'no': 1},
            'unknown': {'yes': 0, 'no': 1},
        })

    def test_echo_uses_decisive_action_not_message_followup_or_tool_receipt(self):
        f = fixture()
        f.catalog = [passage(text='Avoid burying work. Read the whole output before deciding.')]
        f.case(0, text='READ the whole output before deciding!', states=[('p', 'loaded')])
        f.case(1, outcome='no', text='Read only part of it.', states=[('p', 'loaded')])
        f.case(0, outcome='UNKNOWN', turn=3, text=PHRASE, states=[('p', 'loaded')])
        report, _, packets = f.run()
        echo = result(report)['echo']
        self.assertEqual(echo['yes'], {'actions': 1, 'matches': 1})
        self.assertEqual(echo['no'], {'actions': 1, 'matches': 0})
        self.assertEqual(echo['risk_difference'], 1)
        self.assertEqual(echo['example_echoes']['yes'][0]['raw_line'], 10)
        self.assertEqual(echo['example_echoes']['no'], [])
        self.assertEqual(packets[0]['loaded_decisive_turns'], 3)
        self.assertEqual(packets[0]['text'], f.catalog[0]['text'])
        self.assertEqual(packets[0]['rubric_observations']['negative_openings'], 1)
        self.assertEqual(packets[0]['review_status'], 'human_review_required')
        self.assertEqual(result(report)['evidence_level'], 'suspect')

    def test_unknown_or_no_overlap_yields_no_estimate_not_a_zero(self):
        f = fixture()
        f.catalog = [passage()]
        f.case(0, turn=1, states=[('p', 'loaded')])
        f.case(1, outcome='no', turn=3, states=[('p', 'not_loaded')])
        report, _, _ = f.run()
        r = result(report)
        self.assertEqual(r['exposure']['propensity']['status'], 'no_overlap')
        self.assertIsNone(r['exposure']['propensity']['risk_difference'])
        self.assertEqual(r['echo']['status'], 'no_clean_action')
        self.assertEqual(r['version_changes']['status'], 'no_observed_change')

    def test_exact_join_refuses_other_host_session_file_line_and_non_action(self):
        f = fixture()
        f.catalog = [passage()]
        f.case(0, text=PHRASE, states=[('p', 'loaded')])
        _, case = f.case(1, outcome='no', states=[('p', 'loaded')])
        case['decisive_raw_line'] += 1  # there is a tool result, not an assistant action, at that line
        _, case = f.case(1, outcome='no', turn=3)
        case['raw_file'] = 'different.jsonl'
        ep, case = f.case(1, outcome='no', turn=4)
        ep['before'][1]['host'] = 'other-host'
        ep, case = f.case(1, outcome='no', turn=5)
        ep['before'][1]['session_id'] = 'other-session'
        _, case = f.case(1, outcome='no', turn=6)
        case['decisive_raw_line'] += 2  # action exists only after the correction
        _, case = f.case(1, outcome='no', turn=7)
        f.turns[-1]['raw_file'] = 'different-ledger-path.jsonl'
        report, _, _ = f.run()
        k = report['kinds']['mistake']
        self.assertEqual(k['exclusions']['episode_key_mismatch'], 1)
        self.assertEqual(k['exclusions']['no_exact_action'], 4)
        self.assertEqual(result(report)['exposure']['known_outcome_counts']['not_loaded']['no'], 0)
        self.assertEqual(result(report)['exposure']['known_outcome_counts']['unknown']['no'], 1)
        self.assertEqual(result(report)['echo']['yes']['matches'], 1)

    def test_version_change_subtracts_an_unchanged_comparison_on_the_same_dates(self):
        # One host changes hash. Another retains the old hash. Both change
        # failure rates. The treated difference is -1; the comparison is -.5.
        from screens import split_sessions

        keys = [(f'box-{i}', f's-{i}') for i in range(16)]
        selected, held = split_sessions(keys, 'fixture')
        f = Fixture(sorted(selected), sorted(held))
        f.catalog = [passage('old', first='2025-12-20T00:00:00Z'),
                     passage('new', first='2025-12-27T00:00:00Z', text='Read every tool result.')]
        f.case(0, ts=EARLY, states=[('old', 'loaded')])
        f.case(0, ts=LATE, turn=3, outcome='no', states=[('new', 'loaded')])
        f.case(1, ts=EARLY, states=[('old', 'loaded')])
        f.case(1, ts=EARLY, turn=3, states=[('old', 'loaded')])
        f.case(1, ts=LATE, turn=4, states=[('old', 'loaded')])
        f.case(1, ts=LATE, turn=5, outcome='no', states=[('old', 'loaded')])
        f.case(2, ts=EARLY, outcome='UNKNOWN', states=[('old', 'loaded')])
        f.case(2, ts=LATE, turn=3, states=[('new', 'loaded')])
        f.case(3, ts=EARLY, states=[('old', 'loaded')])
        f.case(3, ts=LATE, turn=3, states=[('old', 'unknown')])  # not an unchanged control
        f.case(0, ts='2026-01-11T00:00:00Z', turn=6, states=[('new', 'loaded')])
        f.case(0, ts=EARLY, held_out=True, states=[('new', 'loaded')])
        report, _, _ = f.run(window=('--start', '2025-12-28', '--end', '2026-01-11'))
        [change] = result(report, 'new')['version_changes']['comparisons']
        self.assertEqual(change['first_observed'], LATE)
        self.assertEqual(change['status'], 'estimated')
        self.assertEqual(change['treated']['before'], {'yes': 1, 'no': 0})
        self.assertEqual(change['treated']['after'], {'yes': 0, 'no': 1})
        self.assertEqual(change['comparison']['before'], {'yes': 2, 'no': 0})
        self.assertEqual(change['comparison']['after'], {'yes': 1, 'no': 1})
        self.assertAlmostEqual(change['risk_difference'], -.5)
        self.assertGreaterEqual(change['excluded_hosts']['unknown_or_absent_slot'], 1)
        self.assertGreaterEqual(change['excluded_hosts']['no_known_outcome_on_both_sides'], 1)

    def test_version_change_counts_dated_action_without_ledger_turn_as_unknown(self):
        f = fixture(hosts=tuple(f'box-{i}' for i in range(12)))
        f.catalog = [passage('old'), passage('new', text='Read every tool result.')]
        f.case(0, states=[('old', 'loaded')])
        f.case(0, turn=3, ts=LATE, outcome='no', states=[('new', 'loaded')])
        f.case(1, states=[('old', 'loaded')])
        f.case(1, turn=3, ts=LATE, outcome='no', states=[('old', 'loaded')])
        report, _, _ = f.run()
        [complete] = result(report, 'new')['version_changes']['comparisons']
        self.assertEqual(complete['status'], 'estimated')

        episode, _ = f.case(0, turn=4, ts=LATE, outcome='UNKNOWN', ledger=False)
        episode['message']['ts'] = EARLY
        report, _, _ = f.run()
        self.assertEqual(report['kinds']['mistake']['exclusions']['no_ledger_turn'], 1)
        [change] = result(report, 'new')['version_changes']['comparisons']
        self.assertEqual(change['status'], 'no_changing_series')
        self.assertIsNone(change['risk_difference'])
        self.assertEqual(change['excluded_hosts']['unknown_or_absent_slot'], 1)
        self.assertEqual(change['coverage']['unclassified']['before']['unknown'], 0)
        after = change['coverage']['unclassified']['after']
        self.assertEqual((after['loaded'], after['not_loaded'], after['unknown']), (1, 0, 1))
        self.assertEqual(after['known_outcome'], {'yes': 0, 'no': 1})
        self.assertEqual(after['unknown_outcome'], 1)
        self.assertEqual(change['hosts']['comparison'], [f.selected[1][0]])

        f.case(0, turn=4, ts=LATE, outcome='UNKNOWN')
        f.turns[-1]['ts'] = None
        report, _, _ = f.run()
        [undated] = result(report, 'new')['version_changes']['comparisons']
        self.assertEqual(undated['coverage']['unclassified']['after']['unknown'], 2)

    def test_earlier_overlap_does_not_hide_a_later_observed_switch(self):
        f = fixture()
        f.catalog = [passage('old'), passage('new', text='Read every tool result.')]
        f.case(0, ts='2026-01-01T00:00:00Z', states=[('new', 'loaded')])
        f.case(0, turn=3, ts='2026-01-03T00:00:00Z', states=[('new', 'loaded')])
        f.case(1, ts='2026-01-02T00:00:00Z', states=[('old', 'loaded')])
        f.case(1, turn=3, ts='2026-01-11T00:00:00Z', states=[('old', 'loaded')])
        f.case(1, turn=4, ts='2026-01-13T00:00:00Z', states=[('new', 'loaded')])
        report, _, _ = f.run()
        observed = [c for c in result(report, 'new')['version_changes']['comparisons']
                    if c.get('boundary_at') == '2026-01-13T00:00:00Z']
        self.assertEqual([(c['previous_version'], c['current_version']) for c in observed],
                         [('hash-old', 'hash-new')])

    def test_late_cross_session_switch_uses_clean_host_windows_after_overlap(self):
        f, boundary = cross_session_version_fixture()

        held_switching_host = next(i for i, (host, _) in enumerate(f.held_out) if host == 'box-a')
        f.case(held_switching_host, ts=boundary, kind='other', ledger=False, held_out=True)

        report, _, _ = f.run()
        changes = result(report, 'b')['version_changes']['comparisons']
        self.assertEqual([c['status'] for c in changes], ['estimated', 'insufficient_chronology'])
        change, uncertain = changes
        self.assertEqual((change['previous_version'], change['current_version']), ('hash-a', 'hash-b'))
        self.assertEqual(change['date_basis'], 'first_discovery_exposure')
        self.assertEqual((change['boundary_at'], change['first_observed']), (boundary, boundary))
        self.assertEqual(change['window_start'], '2026-01-06T00:00:00Z')
        self.assertEqual(change['window_end_exclusive'], '2026-01-20T00:00:00Z')
        self.assertEqual(change['hosts'], {'treated': ['box-a'], 'comparison': ['box-b']})
        self.assertEqual(change['treated'], {'before': {'yes': 1, 'no': 0}, 'after': {'yes': 0, 'no': 1}})
        self.assertEqual(change['comparison'], {'before': {'yes': 0, 'no': 1}, 'after': {'yes': 0, 'no': 1}})
        self.assertEqual(change['risk_difference'], -1.0)
        self.assertEqual(uncertain['observed_versions'],
                         [{'passage_id': 'a', 'version': 'hash-a'}, {'passage_id': 'b', 'version': 'hash-b'}])

    def test_cross_session_switch_does_not_estimate_with_partial_date_coverage(self):
        f, boundary = cross_session_version_fixture()
        complete_bounds = ('2026-01-01', '2026-01-20')
        report, _, _ = f.run(receipt_bounds=complete_bounds)
        passage = result(report, 'b')
        self.assertEqual(passage['version_changes']['comparisons'][0]['status'], 'estimated')

        # A ledger ending Jan 15 contains the apparent switch but cannot show
        # a Jan 16 return. An analysis cutoff can hide the same observed turn.
        short_bounds = ('2026-01-01', '2026-01-15')
        short_ledger, _, _ = f.run(receipt_bounds=short_bounds)
        no_receipt_bounds, _, _ = f.run(receipt_bounds=None)
        host, session = f.selected[2]
        f.turn(dict(host=host, session_id=session, raw_file=f'{session}.jsonl'),
               90, 3, '2026-01-16T00:00:00Z', states=[('a', 'loaded')])
        short_analysis, _, _ = f.run(window=('--start', short_bounds[0], '--end', short_bounds[1]),
                                    receipt_bounds=complete_bounds)
        for source, limited in (('ledger', short_ledger), ('missing bounds', no_receipt_bounds),
                                ('analysis', short_analysis)):
            with self.subTest(source=source):
                screened = result(limited, 'b')
                changes = screened['version_changes']['comparisons']
                [change] = [c for c in changes if c.get('boundary_at') == boundary]
                self.assertEqual(change['status'], 'partial_version_window')
                self.assertIsNone(change['risk_difference'])
                self.assertEqual(screened['echo'], passage['echo'])
                self.assertEqual(screened['exposure']['propensity'], passage['exposure']['propensity'])

    def test_late_cross_session_switch_requires_a_clean_window_on_the_switching_host(self):
        for extra in (
            dict(index=3, ts='2026-01-07T00:00:00Z', states=[('b', 'loaded')]),
            dict(index=3, ts='2026-01-13T00:00:00Z', states=[('a', 'loaded')]),
            dict(index=2, turn=3, ts='2026-01-13T00:00:00Z', ledger=False),
            dict(index=2, turn=3, ts=None, ledger=False),
            dict(index=2, turn=3, ts='2026-01-13T00:00:00Z', kind='other', ledger=False),
            dict(index=2, turn=3, ts=None, kind='other', ledger=False),
        ):
            with self.subTest(extra=extra):
                f, _ = cross_session_version_fixture()
                f.case(**extra, outcome='UNKNOWN')
                report, _, _ = f.run()
                changes = result(report, 'b')['version_changes']['comparisons']
                self.assertEqual([c['status'] for c in changes], ['insufficient_chronology'])

    def test_date_filter_keeps_undated_action_as_coverage_only(self):
        f, boundary = cross_session_version_fixture()
        episode, _ = f.case(index=2, turn=3, ts=None, kind='other', ledger=False, outcome='yes')
        episode['message']['ts'] = boundary
        bounds = ('2026-01-01', '2026-01-20')
        report, _, _ = f.run(window=('--start', bounds[0], '--end', bounds[1]), receipt_bounds=bounds)
        changes = result(report, 'b')['version_changes']['comparisons']
        self.assertEqual([c['status'] for c in changes], ['insufficient_chronology'])
        self.assertEqual(report['kinds']['other']['outcomes'], {'yes': 0, 'no': 0, 'UNKNOWN': 0})

    def test_version_change_counts_cross_kind_gaps_once_without_mixing_outcomes(self):
        for dated, duplicate_dated in ((True, True), (True, False), (False, False)):
            with self.subTest(dated=dated, duplicate_dated=duplicate_dated):
                f, boundary = cross_session_version_fixture()
                comparison = next(i for i, (host, _) in enumerate(f.selected) if host == 'box-b')
                episode, label = f.case(comparison, turn=4, ts=boundary if dated else None,
                                        kind='other', ledger=False)
                duplicate_ts = boundary if duplicate_dated else None
                duplicate, duplicate_label = f.case(comparison, turn=4, ts=duplicate_ts, kind='another',
                                                    outcome='UNKNOWN', ledger=False)
                duplicate['before'] = [dict(episode['before'][1], ts=duplicate_ts)]
                duplicate_label['decisive_raw_line'] = label['decisive_raw_line']

                report, _, _ = f.run()
                change = result(report, 'b')['version_changes']['comparisons'][0]
                self.assertEqual(change['status'], 'no_comparison_series')
                self.assertIsNone(change['risk_difference'])
                self.assertEqual(change['hosts'], {'treated': ['box-a'], 'comparison': []})
                reason = 'unknown_or_absent_slot' if dated else 'undated_action'
                self.assertEqual(change['excluded_hosts'], {reason: 1})
                after = change['coverage']['unclassified']['after']
                self.assertEqual(after['unknown'], int(dated))
                self.assertEqual(after['known_outcome'], {'yes': 0, 'no': 1})
                self.assertEqual(after['unknown_outcome'], 0)
                kinds = report['kinds']
                self.assertEqual(kinds['mistake']['outcomes'], {'yes': 4, 'no': 3, 'UNKNOWN': 0})
                self.assertEqual(kinds['other']['outcomes'], {'yes': 1, 'no': 0, 'UNKNOWN': 0})
                self.assertEqual(kinds['another']['outcomes'], {'yes': 0, 'no': 0, 'UNKNOWN': 1})

    def test_version_changes_include_return_to_an_already_observed_version(self):
        f = fixture()
        returned = '2026-01-05T00:00:00Z'
        f.catalog = [passage('old'), passage('new', text='Read every tool result.')]
        f.case(0, states=[('old', 'loaded')])
        f.case(0, turn=3, ts=LATE, states=[('new', 'loaded')])
        f.case(0, turn=4, ts=returned, states=[('old', 'loaded')])
        report, _, packets = f.run()
        changes = result(report, 'old')['version_changes']['comparisons']
        self.assertEqual(
            [(c['previous_version'], c['current_version'], c['first_observed']) for c in changes],
            [('hash-old', 'hash-new', LATE), ('hash-new', 'hash-old', returned)],
        )
        [old_packet] = [p for p in packets if p['passage_id'] == 'old']
        self.assertEqual(old_packet['first_observed'], EARLY)

    def test_version_changes_include_restoration_of_an_earlier_origin(self):
        f = fixture()
        returned = '2026-01-05T00:00:00Z'
        f.catalog = [passage('old'), passage('new', text='Read every tool result.')]
        f.case(0, states=[('old', 'loaded')])
        f.case(0, turn=3, ts=LATE, states=[('new', 'loaded')])
        f.case(0, turn=4, ts=returned, observed_at=EARLY, states=[('old', 'loaded')])
        report, _, _ = f.run()
        changes = result(report, 'old')['version_changes']['comparisons']
        self.assertEqual(
            [(c['previous_version'], c['current_version'], c['first_observed']) for c in changes],
            [('hash-old', 'hash-new', LATE), ('hash-new', 'hash-old', returned)],
        )

    def test_overlapping_observations_do_not_establish_a_version_change(self):
        f = fixture()
        f.catalog = [passage('old'), passage('new', text='Read every tool result.')]
        f.case(0, states=[('old', 'loaded')])
        f.case(1, ts=LATE, states=[('new', 'loaded')])
        # The earlier origin is still loaded on this host, not a new read.
        f.case(0, turn=3, ts='2026-01-05T00:00:00Z', observed_at=EARLY, states=[('old', 'loaded')])
        report, _, _ = f.run()
        version_changes = result(report, 'new')['version_changes']
        self.assertEqual(version_changes['status'], 'insufficient_chronology')
        [uncertain] = version_changes['comparisons']
        self.assertEqual(uncertain['status'], 'insufficient_chronology')
        self.assertIsNone(uncertain['risk_difference'])
        self.assertNotIn('current_version', uncertain)

    def test_simultaneous_versions_do_not_establish_a_version_change(self):
        f = fixture()
        f.catalog = [passage('old'), passage('new', text='Read every tool result.')]
        f.case(0, states=[('old', 'loaded'), ('new', 'loaded')])
        report, _, _ = f.run()
        version_changes = result(report, 'new')['version_changes']
        self.assertEqual(version_changes['status'], 'insufficient_chronology')
        self.assertIsNone(version_changes['comparisons'][0]['risk_difference'])

    def test_versions_on_different_hosts_do_not_establish_a_switch(self):
        f = fixture(hosts=tuple(f'box-{i}' for i in range(4)))
        f.catalog = [passage('old'), passage('new', text='Read every tool result.')]
        f.case(0, states=[('old', 'loaded')])
        f.case(1, ts=LATE, states=[('new', 'loaded')])
        report, _, _ = f.run()
        self.assertEqual(result(report, 'new')['version_changes']['status'], 'insufficient_chronology')

    def test_exact_git_boundary_does_not_backdate_discovery_exposure(self):
        f = fixture()
        commit = '2026-01-03T08:00:00Z'
        f.catalog = [passage('old'), passage('new', text='Read every tool result.')]
        f.case(0, states=[('old', 'loaded')])
        f.case(0, turn=3, ts='2026-01-03T12:00:00Z', states=[('old', 'loaded')])
        f.case(0, turn=4, ts=LATE, states=[('new', 'loaded')])
        f.observations[-1]['origins'][0].update(git_commit='b' * 40, git_commit_at=commit)
        report, _, packets = f.run()
        [change] = result(report, 'new')['version_changes']['comparisons']
        self.assertEqual(change['date_basis'], 'git_commit')
        self.assertEqual(change['boundary_at'], commit)
        self.assertEqual(change['first_observed'], LATE)
        self.assertEqual(change['status'], 'no_changing_series')
        self.assertEqual(change['excluded_hosts']['other_or_mixed_versions'], 1)
        self.assertEqual(change['coverage']['unclassified']['after']['loaded'], 2)
        [new_packet] = [p for p in packets if p['passage_id'] == 'new']
        self.assertEqual(new_packet['first_observed'], LATE)
        self.assertEqual(new_packet['loaded_decisive_turns'], 1)

    def test_recorded_only_or_unsupported_git_date_uses_discovery_observation(self):
        for commit, stamp in (
            (None, '2026-01-03T08:00:00Z'),
            ('b' * 40, '2026-01-05T00:00:00Z'),
        ):
            with self.subTest(commit=commit, stamp=stamp):
                f = fixture()
                f.catalog = [passage('old'), passage('new', text='Read every tool result.')]
                f.case(0, states=[('old', 'loaded')])
                f.case(0, turn=3, ts=LATE, states=[('new', 'loaded')])
                f.observations[-1]['origins'][0].update(git_commit=commit, git_commit_at=stamp)
                report, _, _ = f.run()
                [change] = result(report, 'new')['version_changes']['comparisons']
                self.assertEqual(change['date_basis'], 'first_discovery_exposure')
                self.assertEqual(change['boundary_at'], LATE)
                self.assertEqual(change['first_observed'], LATE)

    def test_version_date_uses_discovery_exposure_clock_not_turn_or_catalog_time(self):
        f = fixture()
        f.catalog = [passage('old'), passage('new', first=EARLY)]
        f.case(0, states=[('old', 'loaded')])
        f.case(0, turn=3, ts='2026-01-05T00:00:00Z', observed_at=LATE, states=[('new', 'loaded')])
        f.case(0, held_out=True, states=[('new', 'loaded')])
        report, _, packets = f.run()
        [change] = result(report, 'new')['version_changes']['comparisons']
        self.assertEqual(change['first_observed'], LATE)
        [new_packet] = [p for p in packets if p['passage_id'] == 'new']
        self.assertEqual(new_packet['first_observed'], LATE)

    def test_unchanged_passage_reports_both_discovery_document_versions(self):
        f = fixture()
        f.catalog = [passage()]
        f.case(0, states=[('p', 'loaded')])
        f.catalog[0]['version'] = 'new-document'
        f.case(0, turn=3, ts=LATE, states=[('p', 'loaded')])
        report, _, [packet] = f.run()
        self.assertEqual(result(report)['content_hash'], 'hash-p')
        self.assertIsNone(result(report)['version'])
        self.assertEqual({row['version'] for row in packet['document_versions']}, {'hash-p', 'new-document'})
        [change] = result(report)['version_changes']['comparisons']
        self.assertEqual((change['previous_version'], change['current_version']), ('hash-p', 'new-document'))
        self.assertEqual((change['previous_passage_id'], change['current_passage_id']), ('p', 'p'))

    def test_unlabelled_turn_blocks_always_loaded_and_counts_one_sided_outcomes(self):
        keys = [(f'box-{i}', f's-{i}') for i in range(16)]
        from screens import split_sessions
        selected, held = split_sessions(keys, 'fixture')
        f = Fixture(sorted(selected), sorted(held))
        f.catalog = [passage('old'), passage('new', first=LATE)]
        f.case(0, states=[('old', 'loaded')])
        f.case(0, turn=3, ts=LATE, outcome='no', states=[('new', 'loaded')])
        f.case(1, states=[('old', 'loaded')])  # one labelled side
        f.case(1, turn=3, ts=LATE, outcome='UNKNOWN', states=[('old', 'loaded')])
        host, session = f.selected[0]
        f.turn(dict(host=host, session_id=session, raw_file=f'{session}.jsonl'),
               90, 4, LATE, defaults=('unknown', 'unknown'))
        report, _, _ = f.run()
        [change] = result(report, 'new')['version_changes']['comparisons']
        self.assertEqual(change['status'], 'no_changing_series')
        self.assertEqual(change['excluded_hosts']['unknown_or_absent_slot'], 1)
        self.assertEqual(change['coverage']['unclassified']['after']['unknown'], 1)
        self.assertEqual(change['coverage']['unclassified']['after']['known_outcome'], {'yes': 0, 'no': 1})
        self.assertEqual(change['coverage']['comparison']['before']['known_outcome'], {'yes': 1, 'no': 0})
        self.assertEqual(change['coverage']['comparison']['after']['known_outcome'], {'yes': 0, 'no': 0})

    def test_reconstructed_echoes_do_not_turn_into_exact_exposure(self):
        f = fixture()
        f.catalog = [passage()]
        f.case(0, text=PHRASE, defaults=('unknown', 'unknown'))
        f.case(1, outcome='no', defaults=('unknown', 'unknown'))
        f.case(0, held_out=True, text=PHRASE)
        exact, held, packets = f.run()
        for label in f.labels:
            f.reconstruction.append(dict(
                **{field: label[field] for field in ('host', 'session_id', 'raw_file')},
                passage_id='p', file='guide.md', content_hash='hash-p', text=PHRASE, version='hash-p',
                git_commit='abc', source='repository-as-of-session-start', evidence='reconstructed'))
        f.reconstruction.append({**f.reconstruction[0], 'raw_file': 'wrong-file.jsonl', 'passage_id': 'other'})
        report, held_again, packets_again = f.run()
        kind = report['kinds']['mistake']
        [candidate] = kind['reconstructed_candidates']
        self.assertEqual(candidate['evidence'], 'reconstructed')
        self.assertEqual(candidate['echo']['yes'], {'actions': 1, 'matches': 1})
        self.assertEqual(candidate['echo']['no'], {'actions': 1, 'matches': 0})
        self.assertEqual(kind['passages'], exact['kinds']['mistake']['passages'])
        self.assertEqual(kind['suspects'], exact['kinds']['mistake']['suspects'])
        self.assertEqual((held_again, packets_again), (held, packets))

    def test_unmeasured_version_change_stays_inspectable(self):
        f = fixture()
        f.catalog = [passage('old'), passage('new', first=LATE)]
        f.case(0, ts=EARLY, states=[('old', 'loaded')])
        f.case(0, ts=LATE, turn=3, states=[('new', 'loaded')])
        report, _, _ = f.run()
        [change] = result(report, 'new')['version_changes']['comparisons']
        self.assertEqual(change['status'], 'no_comparison_series')
        self.assertIsNone(change['risk_difference'])
        self.assertEqual(change['treated']['before'], {'yes': 1, 'no': 0})

        report, _, _ = f.run(turn_scope='episode assistant lines')
        [partial] = result(report, 'new')['version_changes']['comparisons']
        self.assertEqual(partial['status'], 'partial_ledger_turn_scope')
        self.assertEqual(partial['coverage']['treated']['before']['known_outcome'], {'yes': 1, 'no': 0})


if __name__ == '__main__':
    unittest.main()
