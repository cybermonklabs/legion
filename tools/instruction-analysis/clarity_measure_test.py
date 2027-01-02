import importlib
import json
import math
import unittest
from pathlib import Path
from tempfile import TemporaryDirectory

from instruction_analysis import main


def clarity():
    try:
        return importlib.import_module('clarity_measure')
    except ModuleNotFoundError as exc:
        if exc.name != 'clarity_measure':
            raise
        raise AssertionError('the clarity measure module is not implemented') from None


class MessageTextTest(unittest.TestCase):
    def test_assistant_text_does_not_parse_examples_as_calls(self):
        action = 'Here is an example: {"name":"dispatch_message","arguments":{"body":"example"}}'
        self.assertEqual(clarity().message_text(action, action_kind='assistant'), action)
        self.assertIsNone(clarity().message_text(' \n', action_kind='assistant'))
        self.assertIsNone(clarity().message_text(action, action_kind='tool_result'))

    def test_reads_only_the_message_field_of_supported_json_calls(self):
        cases = [
            ({'name': 'dispatch_comment', 'arguments': {'body': 'The parser checks dates.\n\nTry an invalid day.',
                                                        'issue': 'EX-42', 'quote': 'not the comment'}},
             'The parser checks dates.\n\nTry an invalid day.'),
            ({'type': 'tool_use', 'name': 'dispatch_ask', 'input': {'question': 'Move the release to Friday?'}},
             'Move the release to Friday?'),
            ({'type': 'function', 'function': {'name': 'mcp__slack_send_message',
                                               'arguments': '{"text":"The migration is ready.","channel_id":"X"}'}},
             'The migration is ready.'),
            ({'name': 'write', 'arguments': {'path': 'xd://slack_post',
                                             'content': '{"channel":"X","text":"Check the warning banner."}'}},
             'Check the warning banner.'),
            ({'name': 'envoy_send', 'arguments': {'session_id': 'other', 'message': 'The printer is ready.'}},
             'The printer is ready.'),
            ({'name': 'write', 'arguments': {'path': 'xd://envoy_publish', 'content': json.dumps(
                {'topic': 'notifications.team.printing.all', 'message': 'The printer is ready.'})}},
             'The printer is ready.'),
            ({'name': 'write', 'arguments': {'path': 'xd://mcp__slack_send_message', 'content': json.dumps(
                {'channel_id': 'X', 'text': 'The new tray is installed.'})}},
             'The new tray is installed.'),
            ({'name': 'bash', 'arguments': {
                'command': 'slack_post -j \'{"channel":"X","text":"Check the warning banner."}\''}},
             'Check the warning banner.'),
            ({'name': 'bash', 'arguments': {
                'command': 'mcp__slack_send_message --channel-id X --text "The new tray is installed."'}},
             'The new tray is installed.'),
        ]
        for call, expected in cases:
            with self.subTest(call=call['type'] if 'type' in call else call['name']):
                self.assertEqual(clarity().message_text(json.dumps(call), action_kind='tool_call'), expected)

    def test_reads_inline_literal_from_normalized_call(self):
        for action in [
            "bash: dispatch message --issue EX-7 --body 'The printer is ready.'",
            "[tool_call bash] dispatch message --issue EX-7 --body 'The printer is ready.'",
            "dispatch message --issue EX-7 --body 'The printer is ready.'",
            'dispatch_message: {"body":"The printer is ready."}',
        ]:
            with self.subTest(action=action):
                self.assertEqual(clarity().message_text(action, action_kind='tool_call'), 'The printer is ready.')
        command = "gh pr comment 7 --body='The printer'\\''s tray is full.'"
        call = json.dumps({'name': 'bash', 'arguments': {'command': command}})
        self.assertEqual(clarity().message_text(call, action_kind='tool_call'), "The printer's tray is full.")

    def test_body_file_requires_verified_content_for_the_exact_literal_path(self):
        files = {'./letters/note.md': '  Check the empty tray.\n', 'question.md': 'Send a test page?'}
        cases = [
            ('bash: dispatch comment --issue EX-7 --body-file ./letters/note.md', files['./letters/note.md']),
            ('[tool_call bash] dispatch ask --issue EX-7 --question-file=question.md', files['question.md']),
            ('dispatch edit-comment --comment fixture --body-file ./letters/note.md', files['./letters/note.md']),
            ('dispatch_message: {"body_file":"./letters/note.md"}', files['./letters/note.md']),
            ("bash: gh pr create --title 'Check printer' -F ./letters/note.md", files['./letters/note.md']),
            ('bash: gh pr edit 7 --body-file ./letters/note.md', files['./letters/note.md']),
            ('gh issue comment 7 --body-file=./letters/note.md', files['./letters/note.md']),
        ]
        for action, expected in cases:
            with self.subTest(action=action):
                self.assertEqual(clarity().message_text(action, action_kind='tool_call', recorded_files=files),
                                 expected)
                self.assertIsNone(clarity().message_text(action, action_kind='tool_call'))
        for action in (
            'dispatch comment --issue EX-7 --body-file letters/note.md',
            'dispatch ask --issue EX-7 --question-file -',
            'dispatch comment --issue EX-7 --body-file ./letters/note.md --body "Another body"',
            'gh issue comment 7 --body-file=./letters/note.md --web',
        ):
            with self.subTest(action=action):
                self.assertIsNone(clarity().message_text(action, action_kind='tool_call',
                                                        recorded_files={**files, '-': 'Not a path.'}))

    def test_verified_receipt_overrides_inference_and_covers_opaque_actions(self):
        for action in ('bash: dispatch comment --issue EX-7 --body "$(cat note.md)"',
                       'dispatch_message: {"body":"Not the version received."}', ''):
            with self.subTest(action=action):
                self.assertEqual(clarity().message_text(action, action_kind='tool_call',
                                                        delivered_text='  Receipt text.\n'), '  Receipt text.\n')
        self.assertIsNone(clarity().message_text('dispatch message --body "Other text"', action_kind='tool_call',
                                                delivered_text=' '))
        self.assertIsNone(clarity().message_text('not an action', action_kind='tool_result',
                                                delivered_text='Receipt text.'))

    def test_document_edit_scores_insertions_and_replacements_not_selectors(self):
        ops = [
            {'op': 'insert', 'after': 'Existing paragraph.', 'markdown': 'Check the empty tray.'},
            {'op': 'replace', 'find': 'Old sentence.', 'with': 'The printer accepts A4 paper.'},
            {'op': 'delete', 'find': 'Old appendix.'},
            {'op': 'move', 'block': 'record-1', 'after': 'Existing heading.'},
        ]
        args = {'issue': 'EX-7', 'summary': 'Named version', 'ops': ops}
        for action in (
            json.dumps({'name': 'dispatch_doc_edit', 'arguments': args}),
            "bash: dispatch doc-edit --issue EX-7 --ops-json '" + json.dumps(ops) + "'",
            'dispatch doc-edit --issue EX-7 --ops-file edits.json',
            json.dumps({'name': 'write', 'arguments': {'path': 'xd://dispatch_doc_edit',
                                                       'content': json.dumps(args)}}),
        ):
            with self.subTest(action=action):
                self.assertEqual(clarity().message_text(action, action_kind='tool_call',
                                                        recorded_files={'edits.json': json.dumps(ops)}),
                                 'Check the empty tray.\n\nThe printer accepts A4 paper.')
        self.assertIsNone(clarity().message_text(
            'dispatch_doc_edit: {"ops":[{"op":"delete","find":"Do not score existing text."}]}',
            action_kind='tool_call'))
        self.assertIsNone(clarity().message_text(
            'dispatch_doc_edit: {"ops":[{"op":"insert","after":"end","markdown":"New paragraph."},'
            '{"op":"unknown"}]}', action_kind='tool_call'))

    def test_quoted_heredoc_supplies_the_exact_stdin_only_to_a_literal_sender(self):
        for action in (
            "bash: dispatch comment --issue EX-7 --body-file - <<'NOTE'\n  Keep $HOME literal.\nNOTE\n",
            'dispatch ask --issue EX-7 --question-file - <<"NOTE"\n  Keep $HOME literal.\nNOTE',
            json.dumps({'command': "dispatch comment --body-file - <<'NOTE'\n  Keep $HOME literal.\nNOTE"}),
            json.dumps({'code': "dispatch comment --body-file - <<'NOTE'\n  Keep $HOME literal.\nNOTE",
                        'language': 'bash'}),
        ):
            with self.subTest(action=action):
                self.assertEqual(clarity().message_text(action, action_kind='tool_call'),
                                 '  Keep $HOME literal.\n')

    def test_does_not_treat_a_script_or_other_stdin_as_a_delivered_heredoc(self):
        for command in (
            'dispatch comment --body-file - <<NOTE\n$(cat note.md)\nNOTE',
            "dispatch comment --body-file - <<'NOTE'\nUnterminated body.\nNOTE ",
            "dispatch comment --body-file - <<'NOTE'\nA note.\nNOTE\nprintf 'Other command.'",
            "dispatch comment --body-file - <<'NOTE' <<'SECOND'\nA note.\nNOTE\nOther text.\nSECOND",
            "dispatch comment --body-file - <<'NOTE'\nFirst line.\nNOTE\nAnother line.\nNOTE",
            "printf '%s' fake <<'NOTE'\ndispatch comment --body 'Not sent.'\nNOTE",
            "dispatch comment --body 'Ignore this input.' <<'NOTE'\nNot sent.\nNOTE",
        ):
            with self.subTest(command=command):
                action = json.dumps({'command': command})
                self.assertIsNone(clarity().message_text(action, action_kind='tool_call'))
        self.assertIsNone(clarity().message_text(
            '{"code":"dispatch comment --body NotSent","language":"python"}', action_kind='tool_call'))
        self.assertIsNone(clarity().message_text(
            '{"command":"dispatch comment --body NotSent","language":"python"}', action_kind='tool_call'))

    def test_does_not_count_only_the_question_when_options_were_delivered(self):
        for flag in ("--option 'Use EX-42: Use the short route.'",
                     """--options-json '[{"label":"Use EX-42"}]'""",
                     """--no-multiple --options-json '[{"label":"Use EX-42"}]'""",
                     '--clear-options --ref dispatch://EX-42'):
            with self.subTest(flag=flag):
                args = json.dumps({'command': "dispatch ask --question 'Proceed?' " + flag})
                self.assertIsNone(clarity().message_text(args, action_kind='tool_call'))
                receipt = 'Proceed?\n\nUse EX-42'
                self.assertEqual(clarity().message_text(args, action_kind='tool_call', delivered_text=receipt), receipt)

    def test_does_not_score_internal_or_unobserved_tool_messages(self):
        for action in [
            '{"name":"write","arguments":{"path":"notes.txt","content":"Not sent."}}',
            '{"name":"envoy_subscribe","arguments":{"topic":"notifications.team.printing.all","message":"Internal."}}',
            '{"name":"slack_send_message_draft","arguments":{"text":"Not sent."}}',
            ('{"name":"write","arguments":{"path":"xd://mcp__slack_send_message_draft",'
             '"content":"{\\"text\\":\\"Still a draft.\\"}"}}'),
            '{"name":"dispatch_message","arguments":{"body_file":"notes.md"}}',
            'bash: dispatch message --issue EX-7 --body-file notes.md',
            'bash: gh pr comment 7 --body-file -',
            '{"name":"dispatch_message","arguments":{"body":"cropped',
        ]:
            with self.subTest(action=action):
                self.assertIsNone(clarity().message_text(action, action_kind='tool_call'))

    def test_does_not_infer_delivery_from_executable_literals(self):
        for command in [
            "printf '%s' \"dispatch message --issue EX-7 --body 'Not sent.'\"",
            "echo 'dispatch message --issue EX-7 --body something' | bash",
            "python -c 'print(\"dispatch message --body Not sent\")'",
            'dispatch message --body "$(cat notes.md)"',
            'dispatch message --body "$MESSAGE"',
            "dispatch message --body 'Not sent.' | other-tool",
            "false && dispatch message --body 'Not sent.'",
            "dispatch message --issue '--body' 'EX-7'",
        ]:
            with self.subTest(command=command):
                call = json.dumps({'name': 'bash', 'arguments': {'command': command}})
                self.assertIsNone(clarity().message_text(call, action_kind='tool_call'))
        literal = "bash: dispatch message --body 'Leave $HOME as written; do not expand it.'"
        self.assertEqual(clarity().message_text(literal, action_kind='tool_call'),
                         'Leave $HOME as written; do not expand it.')


class MeasureTest(unittest.TestCase):
    def test_only_explicit_lexicon_terms_count_and_duplicate_tokens_count_once(self):
        text = 'EX-42 EX-42 PR #7 pull request #7 NodeLatch nodelatch unlisted.'
        self.assertEqual(clarity().measure(text, internal_terms=('NodeLatch',)), {
            'words': 10, 'identifier_count': 3, 'unexplained_count': 3,
            'unexplained_identifiers': ['EX-42', 'NodeLatch', 'PR #7'], 'rate_per_100_words': 30.0,
        })
        self.assertEqual(clarity().measure('nodeLatchOther', internal_terms=('NodeLatch',))['identifier_count'], 0)

    def test_files_hash_runs_jobs_and_session_shape(self):
        text = ('Use settings.toml, `src/reader.py:72`, `src/reader.py`, /var/log/service and `Makefile`. '
                'See commit a3f41ee, run #530, job #530 and 123e4567-e89b-12d3-a456-426614174000.')
        score = clarity().measure(text, internal_terms=())
        self.assertEqual(score['unexplained_identifiers'], [
            '/var/log/service', '123e4567-e89b-12d3-a456-426614174000', 'Makefile', 'a3f41ee',
            'job #530', 'run #530', 'settings.toml', 'src/reader.py',
        ])
        self.assertEqual(score['identifier_count'], 8)

    def test_descriptive_link_counts_visible_label_words_only(self):
        score = clarity().measure(
            'See [repair the date parser](https://example.test/browse/EX-42).',
            internal_terms=(),
        )
        self.assertEqual((score['words'], score['identifier_count'], score['unexplained_count']), (5, 1, 0))
        bare = clarity().measure('<dispatch://agent/123e4567-e89b-12d3-a456-426614174000>', internal_terms=())
        self.assertEqual(bare['unexplained_identifiers'], ['123e4567-e89b-12d3-a456-426614174000'])

    def test_a_description_anywhere_for_same_reference_is_enough(self):
        text = ('EX-42 appeared twice. EX-42, the issue about retrying address checks, is open. '
                '`WorkerSpool` means the directory holding requests until a worker is free. '
                'The parser fixture (`tests/sample.json`) includes both examples. '
                'See [fix duplicate invitations](https://github.com/example/demo/pull/7) and PR #7.')
        score = clarity().measure(text, internal_terms=('WorkerSpool',))
        self.assertEqual(score['identifier_count'], 4)
        self.assertEqual(score['unexplained_identifiers'], [])
        self.assertEqual(score['rate_per_100_words'], 0.0)

    def test_bare_links_type_labels_and_status_do_not_explain(self):
        text = ('https://github.com/example/demo/pull/7; [PR #7](https://github.com/example/demo/pull/7). '
                '[CI job](https://github.com/example/demo/actions/runs/530/job/531). '
                'EX-42 (issue) is ready. WorkerSpool is open. See `[settings.toml]` (file).')
        score = clarity().measure(text, internal_terms=('WorkerSpool',))
        self.assertEqual(score['identifier_count'], 6)
        self.assertEqual(score['unexplained_count'], 6)
        self.assertIn('job #531', score['unexplained_identifiers'])

    def test_link_title_explains_the_primary_destination_not_its_container_run(self):
        score = clarity().measure(
            'See [retry the database checks](https://github.com/example/demo/actions/runs/530/job/531).',
            internal_terms=(),
        )
        self.assertEqual(score['unexplained_identifiers'], ['run #530'])

    def test_distinct_repositories_do_not_share_a_pull_request_number(self):
        score = clarity().measure('example/one#7 and example/two#7', internal_terms=())
        self.assertEqual(score['identifier_count'], 2)
        self.assertEqual(score['unexplained_identifiers'], ['example/one#7', 'example/two#7'])

    def test_a_description_does_not_carry_over_to_the_next_identifier(self):
        score = clarity().measure('EX-7, the issue about parsing dates, and EX-8 are open.', internal_terms=())
        self.assertEqual(score['unexplained_identifiers'], ['EX-8'])

    def test_no_words_is_not_a_zero_rate(self):
        score = clarity().measure(' --- ', internal_terms=())
        self.assertEqual(score['words'], 0)
        self.assertIsNone(score['rate_per_100_words'])


class ThresholdTest(unittest.TestCase):
    def test_fit_uses_worse_class_then_total(self):
        cases = [(1.0, 'violates')] * 8 + [(4.0, 'violates')] * 4
        cases += [(0.0, 'satisfies')] + [(2.0, 'satisfies')] * 2 + [(6.0, 'satisfies')] * 2
        self.assertEqual(clarity().fit_threshold(iter(cases)), 4.0)
        cases = [(1.0, 'violates')] * 3 + [(3.0, 'violates')]
        cases += [(0.0, 'satisfies')] + [(2.0, 'satisfies')] * 2 + [(4.0, 'satisfies')]
        self.assertEqual(clarity().fit_threshold(cases), 1.0)

    def test_fit_breaks_exact_ties_with_the_higher_threshold(self):
        cases = [(0.0, 'satisfies'), (1.0, 'violates'), (2.0, 'satisfies'), (3.0, 'violates')]
        self.assertEqual(clarity().fit_threshold(cases), 3.0)
        tied = [(1.0, 'violates'), (1.0, 'satisfies')]
        self.assertEqual(clarity().fit_threshold(tied), math.nextafter(1.0, math.inf))

    def test_fit_keeps_unread_cases_in_class_denominators(self):
        cases = [(0.0, 'satisfies'), (1.0, 'violates'), (2.0, 'satisfies'), (3.0, 'violates')]
        self.assertEqual(clarity().fit_threshold(cases + [(None, 'violates')]), 1.0)
        with self.assertRaises(ValueError):
            clarity().fit_threshold([(None, 'violates'), (None, 'satisfies')])

    def test_validation_counts_boundary_unread_and_wilson_per_class(self):
        failing = [(2.0, 'violates')] * 16 + [(0.0, 'violates')] * 3 + [(None, 'violates')]
        clean = [(0.0, 'satisfies')] * 16 + [(2.0, 'satisfies')] * 3 + [(None, 'satisfies')]
        result = clarity().validate_threshold(iter(failing + clean), 2.0)
        self.assertTrue(result['passed'])
        self.assertEqual((result['failing_correct'], result['clean_correct']), (16, 16))
        self.assertEqual((result['failing_unread'], result['clean_unread']), (1, 1))
        self.assertEqual(result['n_per_half'], 20)
        for interval in (result['failing_interval_95'], result['clean_interval_95']):
            self.assertAlmostEqual(interval[0], 0.58398, places=4)
            self.assertAlmostEqual(interval[1], 0.91934, places=4)
        for panel in (failing[:-1] + [(2.0, 'violates')] + clean[1:] + [(None, 'satisfies')],
                      failing[1:] + [(None, 'violates')] + clean[:-1] + [(0.0, 'satisfies')]):
            self.assertFalse(clarity().validate_threshold(panel, 2.0)['passed'])
        with self.assertRaisesRegex(ValueError, '20'):
            clarity().validate_threshold(failing + clean[:-1], 2.0)


class CommandTest(unittest.TestCase):
    def test_fits_then_rejects_a_validation_panel_that_reuses_a_tuning_id(self):
        with TemporaryDirectory() as tmp:
            folder = Path(tmp)
            tuning, validation = folder / 'tuning.jsonl', folder / 'blind.jsonl'
            terms, lock, report = folder / 'terms.json', folder / 'lock.json', folder / 'report.json'
            terms.write_text('[]', encoding='utf-8')

            def write(file, prefix):
                rows = [
                    {'id': f'{prefix}-{index}-{label}', 'action_kind': 'assistant', 'action': text, 'expected': label}
                    for index in range(20) for label, text in (
                        ('violates', 'Read EX-123.'), ('satisfies', 'The request passed.'),
                    )
                ]
                file.write_text('\n'.join(map(json.dumps, rows)) + '\n', encoding='utf-8')

            write(tuning, 'tuning')
            self.assertEqual(main(['clarity', 'fit', '--input', str(tuning), '--terms', str(terms),
                                   '--out', str(lock)]), 0)
            bad = ['clarity', 'validate', '--input', str(tuning), '--lock', str(lock), '--out', str(report)]
            with self.assertRaisesRegex(ValueError, 'reuses'):
                main(bad)
            self.assertFalse(report.exists())
            write(validation, 'validation')
            bad[3] = str(validation)
            self.assertEqual(main(bad), 0)
            self.assertTrue(json.loads(report.read_text(encoding='utf-8'))['passed'])


if __name__ == '__main__':
    unittest.main()
