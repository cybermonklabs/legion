from functools import partial
import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest


def _episodes(count):
    return [{'id': f'example:{i}', 'before': [{'raw_line': 1}], 'after': [],
             'message': {'raw_line': 2, 'text': ('failed ' if i % 2 else 'clean ') + str(i)}}
            for i in range(count)]


def _reader(model, purpose, _, state):
    if purpose == 'free label':
        failed = state['human_message']['text'].startswith('failed')
        return {'_model': model, 'failures': [{'description': 'Failed check', 'lines': [1, 2]}] if failed else []}
    if purpose == 'freeze check':
        failed = state['episode']['human_message']['text'].startswith('failed')
        return {'_model': model, 'kinds': ['failed_check'] if failed else []}
    raise AssertionError(f'unexpected reader purpose: {purpose}')


def _rows(path, filename):
    return [json.loads(line) for line in (path / filename).read_text().splitlines()]


def _validation_rows(path):
    return _rows(path, 'freeze-check.jsonl')


def _model(identity, read):
    read.cache_identity = identity
    return read


def _wide_reader(model, side, purpose, _, state):
    if purpose == 'free label':
        index = int(state['human_message']['text'].split()[-1])
        failures = [{'description': f'failure_{2 * index + side}', 'lines': [1, 2]}] if index < 50 else []
        return {'_model': model, 'failures': failures}
    index = int(state['episode']['human_message']['text'].split()[-1]) - 300
    assert 0 <= index < 50
    assert {kind['id'] for kind in state['kinds']} == {f'failure_{i}' for i in range(100)}
    found = ['failure_0'] if index % 2 else []
    if index < (6 if side else 10):
        found.append('failure_99')
    return {'_model': model, 'kinds': found}


def _synthetic_merge(state):
    existing = {kind['definition']: kind['id'] for kind in state['existing']}
    additions, assignments = {}, []
    for failure in state['failures']:
        description = failure['description']
        if description in existing:
            name = existing[description]
        elif state.get('match_only'):
            name = None
        else:
            name = description
            additions[name] = dict(id=name, definition=name, include=f'Shows {name}', exclude=f'Not {name}')
        assignments.append({'item': failure['id'], 'kind': name})
    return {'_model': 'synthetic-third', 'assignments': assignments, 'new_kinds': list(additions.values())}


def _records(descriptions):
    return [{'episode_id': f'example:{i}', 'proposals': [{'description': text}], 'supported': [0]}
            for i, text in enumerate(descriptions)]


class KindsTest(unittest.TestCase):
    def test_alpha_distinguishes_agreement_disagreement_and_no_variance(self):
        from kinds import nominal_alpha
        self.assertEqual(nominal_alpha([(True, True), (False, False)]), 1.0)
        self.assertEqual(nominal_alpha([(False, False)] * 50), None)
        self.assertAlmostEqual(nominal_alpha([(True, False), (False, True)]), -0.5)
        self.assertAlmostEqual(nominal_alpha([(True, True), (False, False), (True, False)]), 4 / 9)

    def test_stop_requires_minimum_sample_and_two_quiet_rounds(self):
        from kinds import discovery_done
        self.assertFalse(discovery_done(250, [20, 20, 20]))
        self.assertFalse(discovery_done(300, [20, 21, 22]))
        self.assertTrue(discovery_done(300, [20, 21, 21]))
        self.assertTrue(discovery_done(300, [0, 0, 0]))

    def test_evidence_must_be_an_existing_line_in_the_episode(self):
        from kinds import checked_lines
        e = dict(message={'raw_line': 8}, before=[{'raw_line': 6}], after=[{'raw_line': 9}])
        self.assertEqual(checked_lines(e, [6, 8]), (6, 8))
        for lines in ([], [77], ['6'], [True]):
            with self.subTest(lines=lines), self.assertRaises(ValueError):
                checked_lines(e, lines)

    def test_freeze_checks_an_unchanged_book_on_a_fresh_round(self):
        from kinds import freeze_codebook

        def reader(model, purpose, prompt, state):
            if purpose == 'free label':
                text = state['human_message']['text']
                self.assertLess(int(text.split()[-1]), 300)
            else:
                self.assertEqual(purpose, 'freeze check')
                text = state['episode']['human_message']['text']
                self.assertGreaterEqual(int(text.split()[-1]), 300)
            return _reader(model, purpose, prompt, state)

        readers = (partial(reader, 'synthetic-claude'), partial(reader, 'synthetic-gpt'))

        with TemporaryDirectory() as directory:
            path = Path(directory)
            book = freeze_codebook(_episodes(350), readers, self._adjudicate, path, 2)
            [kind] = book.kinds
            self.assertEqual(kind.id, 'failed_check')
            self.assertEqual(kind.alpha, 1.0)
            data = json.loads((path / 'codebook.json').read_text())
            self.assertEqual((data['discovery_count'], data['validation_count']), (300, 50))
            self.assertEqual(data['version'], book.version)

    def test_discovery_does_not_count_colliding_served_models(self):
        from kinds import freeze_codebook

        for collision in ('proposal', 'evidence check'):
            with self.subTest(collision=collision), TemporaryDirectory() as directory:
                def right(purpose, prompt, state):
                    model = 'synthetic-gpt'
                    if (collision == 'proposal' and purpose == 'free label'
                            and state['human_message']['text'] == 'failed 1'):
                        model = 'synthetic-claude'
                    return _reader(model, purpose, prompt, state)

                def third(purpose, prompt, state):
                    reply = self._adjudicate(purpose, prompt, state)
                    if (collision == 'evidence check' and purpose == 'check evidence'
                            and state['episode']['human_message']['text'] == 'failed 1'):
                        reply['_model'] = 'synthetic-claude'
                    return reply

                path = Path(directory)
                readers = (partial(_reader, 'synthetic-claude'), right)
                book = freeze_codebook(_episodes(351), readers, third, path, 2)
                data = json.loads((path / 'codebook.json').read_text())
                self.assertEqual(data['discovery_unknown'], 1)
                self.assertEqual(data['discovery_count'], 300)
                self.assertEqual([kind.id for kind in book.kinds], ['failed_check'])
                self.assertEqual([row['episode_id'] for row in _validation_rows(path)],
                                 [f'example:{i}' for i in range(301, 351)])

    def test_freeze_excludes_agreement_from_the_same_served_model(self):
        from kinds import freeze_codebook

        def right(purpose, prompt, state):
            model = 'synthetic-claude' if purpose == 'freeze check' else 'synthetic-gpt'
            return _reader(model, purpose, prompt, state)

        with TemporaryDirectory() as directory:
            path = Path(directory)
            readers = (partial(_reader, 'synthetic-claude'), right)
            book = freeze_codebook(_episodes(350), readers, self._adjudicate, path, 2)
            self.assertEqual(book.kinds, ())
            data = json.loads((path / 'codebook.json').read_text())
            self.assertEqual(data['validation_count'], 50)
            self.assertEqual(data['freeze_read_unknown'], 50)
            [kind] = data['assessed_kinds']
            self.assertEqual(kind['compared'], 0)
            self.assertIsNone(kind['alpha'])
            self.assertEqual([row['reads'] for row in _validation_rows(path)][:2],
                             [[[], []], [['failed_check'], ['failed_check']]])

    def test_freeze_requires_the_full_fixed_round_of_readable_pairs(self):
        from kinds import freeze_codebook
        from sources import SourceError

        for compared in (2, 49):
            with self.subTest(compared=compared), TemporaryDirectory() as directory:
                def right(purpose, prompt, state):
                    if purpose == 'freeze check':
                        index = int(state['episode']['human_message']['text'].split()[-1])
                        if index >= 300 + compared:
                            raise SourceError('synthetic unread episode')
                    return _reader('synthetic-gpt', purpose, prompt, state)

                path = Path(directory)
                readers = (partial(_reader, 'synthetic-claude'), right)
                book = freeze_codebook(_episodes(350), readers, self._adjudicate, path, 2)
                self.assertEqual(book.kinds, ())
                data = json.loads((path / 'codebook.json').read_text())
                self.assertEqual(data['validation_count'], 50)
                self.assertEqual(data['freeze_read_unknown'], 50 - compared)
                [kind] = data['assessed_kinds']
                self.assertEqual(kind['compared'], compared)
                rows = _validation_rows(path)
                self.assertEqual([row['episode_id'] for row in rows], [f'example:{i}' for i in range(300, 350)])
                self.assertEqual([row['reads'] for row in rows[:2]],
                                 [[[], []], [['failed_check'], ['failed_check']]])
                self.assertEqual(rows[-1]['reads'], [['failed_check'], None])

    def test_audit_accepts_an_outside_codebook_correction(self):
        from kinds import closed_read

        def reader(*_):
            return {'_model': 'synthetic-auditor', 'kinds': ['outside_codebook']}

        episode = _episodes(1)[0]
        with self.assertRaises(ValueError):
            closed_read(reader, episode, (), 'freeze check')
        self.assertEqual(closed_read(reader, episode, (), 'independent held-out audit', allow_outside=True),
                         {'outside_codebook'})

    def test_audit_rejects_outside_codebook_mixed_with_a_named_kind(self):
        from kinds import Kind, closed_read

        def reader(*_):
            return {'_model': 'synthetic-auditor', 'kinds': ['outside_codebook', 'failed_check']}

        kind = Kind('failed_check', 'Incorrect success claim', 'Claim of success after error',
                    'Successful tool call', ())
        with self.assertRaises(ValueError):
            closed_read(reader, _episodes(1)[0], (kind,), 'independent held-out audit', allow_outside=True)

    def test_merge_rejects_outside_codebook_as_a_discovered_kind(self):
        from kinds import _merge

        def adjudicate(purpose, prompt, state):
            reply = self._adjudicate(purpose, prompt, state)
            reply['new_kinds'][0]['id'] = 'outside_codebook'
            reply['assignments'][0]['kind'] = 'outside_codebook'
            return reply

        records = [{'episode_id': 'example:1', 'proposals': [{'description': 'Failed check'}], 'supported': [0]}]
        with self.assertRaises(ValueError):
            _merge({}, records, adjudicate)

    def test_wide_round_keeps_distinct_kinds_and_validates_them_all(self):
        from kinds import freeze_codebook

        merges = []

        def adjudicate(purpose, _, state):
            if purpose == 'check evidence':
                return {'_model': 'synthetic-third', 'supported': [0, 1]}
            self.assertEqual(purpose, 'merge failure kinds')
            self.assertLessEqual(len(state['failures']) + len(state['existing']), 60)
            merges.append(state)
            return _synthetic_merge(state)

        with TemporaryDirectory() as directory:
            path = Path(directory)
            readers = (partial(_wide_reader, 'synthetic-left', 0), partial(_wide_reader, 'synthetic-right', 1))
            book = freeze_codebook(_episodes(350), readers, adjudicate, path, 2)
            self.assertTrue(any(state.get('match_only') for state in merges))
            self.assertEqual([(kind.id, kind.alpha) for kind in book.kinds], [('failure_0', 1.0)])
            receipt, *quiet = _rows(path, 'merge-rounds.jsonl')
            self.assertEqual(len(quiet), 5)
            self.assertTrue(all(row['items'] == row['assignments'] == row['new_kinds'] == [] for row in quiet))
            self.assertEqual(len(receipt['items']), 100)
            self.assertEqual(len(receipt['assignments']), 100)
            self.assertEqual({row['item']: row['kind'] for row in receipt['assignments']},
                             {i: f'failure_{i}' for i in range(100)})
            self.assertEqual([row['episode'] for row in receipt['items']],
                             [f'example:{i // 2}' for i in range(100)])
            discovery = _rows(path, 'discovery.jsonl')
            self.assertEqual([row['episode_id'] for row in discovery], [f'example:{i}' for i in range(300)])
            self.assertTrue(all(row['supported'] == [0, 1] for row in discovery[:50]))
            validation = _validation_rows(path)
            self.assertEqual([row['episode_id'] for row in validation], [f'example:{i}' for i in range(300, 350)])
            self.assertEqual(validation[6]['reads'], [['failure_99'], []])
            result = json.loads((path / 'codebook.json').read_text())
            self.assertEqual(result['round_counts'], [0, 100, 100, 100, 100, 100, 100])
            assessed = {kind['id']: kind for kind in result['assessed_kinds']}
            self.assertEqual(len(assessed), 100)
            self.assertEqual(assessed['failure_99']['compared'], 50)
            self.assertAlmostEqual(assessed['failure_99']['alpha'], 79 / 112)

    def test_reconciliation_checks_beyond_the_first_existing_kind_page(self):
        from kinds import Kind, _merge

        kinds = {f'old_{i}': Kind(f'old_{i}', f'old_{i}', 'Observable failure', 'Other behavior', ())
                 for i in range(75)}
        seen = set()

        def adjudicate(_, __, state):
            self.assertLessEqual(len(state['failures']) + len(state['existing']), 60)
            seen.update(row['id'] for row in state['existing'])
            return _synthetic_merge(state)

        merged, receipt = _merge(kinds, _records(['old_74', 'new_kind'] * 35), adjudicate)
        self.assertLessEqual(set(kinds), seen)
        self.assertEqual(set(merged), kinds.keys() | {'new_kind'})
        self.assertEqual(merged['old_74'].definition, kinds['old_74'].definition)
        self.assertEqual({row['item']: row['kind'] for row in receipt['assignments']},
                         {i: 'old_74' if i % 2 == 0 else 'new_kind' for i in range(70)})

    def test_wide_groups_do_not_rematch_novel_descriptions_to_frozen_kinds(self):
        from kinds import Kind, _merge

        frozen = {'check': Kind('check', 'Skipped a required check.', 'A required check was skipped.',
                                 'Release receipts are not checks.', ())}
        frozen.update((f'old_{i}', Kind(f'old_{i}', f'Old failure {i}.', 'Matches the description.', 'Other failures.', ()))
                      for i in range(57))
        raw = 'Skipped a required release receipt.'
        records = [{'episode_id': f'e{i}', 'supported': [0], 'proposals': [{'description': raw}]}
                   for i in range(3)]

        def read(purpose, prompt, state):
            if state['match_only']:
                catalog = {k['id'] for k in state['existing']}
                def match(item):
                    return 'check' if item['description'] == 'Skipped a required check.' and 'check' in catalog else None
                return {'new_kinds': [], 'assignments': [{'item': item['id'], 'kind': match(item)}
                                                         for item in state['failures']]}
            return {'new_kinds': [{'id': 'release_receipt', 'definition': 'Skipped a required check.',
                                   'include': 'A required release receipt was skipped.',
                                   'exclude': 'The release needed no receipt.'}],
                    'assignments': [{'item': item['id'], 'kind': 'release_receipt'} for item in state['failures']]}

        merged, receipt = _merge(frozen, records, read)
        self.assertIn('release_receipt', merged)
        self.assertEqual([row['kind'] for row in receipt['assignments']], ['release_receipt'] * 3)

    def test_a_merge_read_by_two_models_records_both(self):
        from kinds import _merge

        calls = []

        def adjudicate(_, __, state):
            calls.append(state)
            return {**_synthetic_merge(state), '_model': f'model-{len(calls) % 2}'}

        _, receipt = _merge({}, _records([f'kind_{i}' for i in range(70)]), adjudicate)
        self.assertGreater(len(calls), 1)
        self.assertNotIn('_model', receipt)
        self.assertEqual(receipt['served_models'], ['model-0', 'model-1'])

    def test_incomplete_merge_retries_only_at_half_candidate_width(self):
        from kinds import _merge
        from sources import MergeIncomplete, SourceError

        for error, fail_children, widths in ((MergeIncomplete, False, [12, 6, 6]),
                                             (MergeIncomplete, True, [12, 6]),
                                             (SourceError, True, [12])):
            with self.subTest(error=error, fail_children=fail_children):
                attempted = []

                def adjudicate(_, __, state):
                    if not state.get('match_only'):
                        count = len(state['failures'])
                        attempted.append(count)
                        if count > 6 or fail_children:
                            raise error('synthetic merge failure')
                    return _synthetic_merge(state)

                records = _records(['one_kind'] * 12)
                if fail_children:
                    with self.assertRaisesRegex(error, 'synthetic merge failure'):
                        _merge({}, records, adjudicate)
                else:
                    merged, receipt = _merge({}, records, adjudicate)
                    self.assertEqual(list(merged), ['one_kind'])
                    self.assertEqual(receipt['assignments'],
                                     [{'item': i, 'kind': 'one_kind'} for i in range(12)])
                self.assertEqual(attempted, widths)

    def test_merge_retries_overlong_escaped_definitions_instead_of_cutting_them(self):
        from kinds import _merge

        calls = 0

        def adjudicate(_, __, state):
            nonlocal calls
            calls += 1
            reply = _synthetic_merge(state)
            if calls == 1:
                reply['new_kinds'][0]['include'] = 'line\n' * 90
            return reply

        merged, _ = _merge({}, _records(['one_kind']), adjudicate)
        self.assertEqual(calls, 2)
        self.assertEqual(merged['one_kind'].include, 'Shows one_kind')

    def test_resume_reuses_completed_reads_and_merges_but_not_omitted_assignments(self):
        from kinds import freeze_codebook

        failed = True
        calls = []

        def reader(model, side, purpose, prompt, state):
            episode = state if purpose == 'free label' else state['episode']
            calls.append((purpose, side, episode['human_message']['text']))
            return _wide_reader(model, side, purpose, prompt, state)

        def adjudicate(purpose, _, state):
            if purpose == 'check evidence':
                calls.append((purpose, state['episode']['human_message']['text']))
                return {'_model': 'synthetic-third', 'supported': [0, 1]}
            descriptions = tuple(row['description'] for row in state['failures'])
            calls.append((purpose, descriptions, bool(state.get('match_only'))))
            reply = _synthetic_merge(state)
            if failed and 'failure_99' in descriptions:
                reply['assignments'].pop()
            return reply

        readers = tuple(_model(model, partial(reader, model, side))
                        for side, model in enumerate(('synthetic-left', 'synthetic-right')))
        _model('synthetic-third', adjudicate)
        episodes = _episodes(350)
        with TemporaryDirectory() as directory:
            path = Path(directory)
            (path / 'model-trace.jsonl').write_text('{"purpose":"free label","response_id":"no-body"}\n')
            with self.assertRaisesRegex(ValueError, 'left out'):
                freeze_codebook(episodes, readers, adjudicate, path, 1)
            self.assertEqual(sum(call[0] == 'free label' for call in calls), 100)
            self.assertTrue(any(call[0] == 'merge failure kinds' and 'failure_0' in call[1] for call in calls))
            self.assertFalse((path / 'codebook.json').exists())
            self.assertFalse((path / 'freeze-check.jsonl').exists())
            completed_reads = {call for call in calls if call[0] != 'merge failure kinds'}
            failed = False
            calls.clear()
            result = freeze_codebook(episodes, readers, adjudicate, path, 1)
            self.assertTrue(completed_reads.isdisjoint(calls))
            self.assertTrue(any(call[0] == 'merge failure kinds' and 'failure_99' in call[1] for call in calls))
            self.assertFalse(any(call[0] == 'merge failure kinds' and 'failure_0' in call[1] for call in calls))
            files = ('codebook.json', 'discovery.jsonl', 'merge-rounds.jsonl', 'freeze-check.jsonl')
            receipts = [(path / filename).read_bytes() for filename in files]
            calls.clear()
            self.assertEqual(freeze_codebook(episodes, readers, adjudicate, path, 1), result)
            self.assertEqual(calls, [])
            self.assertEqual([(path / filename).read_bytes() for filename in files], receipts)

    def test_resume_keeps_individual_answers_and_respects_reader_identity(self):
        from kinds import freeze_codebook
        from sources import SourceError

        failed = True
        free_reads = []

        def reader(model, purpose, prompt, state):
            if purpose == 'free label':
                text = state['human_message']['text']
                free_reads.append((model, text))
                if failed and (model, text) == ('synthetic-right', 'failed 1'):
                    raise SourceError('synthetic missing answer')
            return _reader(model, purpose, prompt, state)

        def adjudicate(*args):
            return self._adjudicate(*args)

        left = _model('left route', partial(reader, 'synthetic-left'))
        right = _model('right route', partial(reader, 'synthetic-right'))
        _model('third route', adjudicate)
        episodes = _episodes(350)
        with TemporaryDirectory() as directory:
            path = Path(directory)
            with self.assertRaisesRegex(SourceError, 'two quiet rounds'):
                freeze_codebook(episodes, (left, right), adjudicate, path, 1)
            free_reads.clear()
            failed = False
            book = freeze_codebook(episodes, (left, right), adjudicate, path, 1)
            self.assertEqual(free_reads, [('synthetic-right', 'failed 1')])
            self.assertEqual([kind.id for kind in book.kinds], ['failed_check'])
            self.assertEqual(_rows(path, 'discovery.jsonl')[1]['supported'], [0, 1])
            cache = path / '.kind-checkpoints'
            self.assertEqual(cache.stat().st_mode & 0o777, 0o700)
            answers = list(cache.glob('*.json'))
            self.assertTrue(answers)
            self.assertTrue(all(answer.stat().st_mode & 0o777 == 0o600 for answer in answers))

            free_reads.clear()
            right.cache_identity = 'different right route'
            self.assertEqual(freeze_codebook(episodes, (left, right), adjudicate, path, 1), book)
            self.assertEqual(free_reads, [('synthetic-right', e['message']['text']) for e in episodes[:300]])

    def _adjudicate(self, purpose, _, state):
        if purpose == 'check evidence':
            return {'_model': 'synthetic-third', 'supported': [0, 1]}
        self.assertEqual(purpose, 'merge failure kinds')
        kind = {'id': 'failed_check', 'definition': 'Incorrect success claim',
                'include': 'Claim of success after error', 'exclude': 'Successful tool call'}
        return {'_model': 'synthetic-third',
                'assignments': [{'item': failure['id'], 'kind': kind['id']} for failure in state['failures']],
                'new_kinds': [] if state['existing'] else [kind]}
