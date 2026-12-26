import unittest

from reply_framing import parse_trailing_object


class ReplyFramingTest(unittest.TestCase):
    def test_direct_object_is_not_reported_as_recovered(self):
        self.assertEqual(parse_trailing_object(' \n {"answer":{"items":["} { ```", 2]}}\t',
                                              lambda value: 'answer' in value),
                         ({'answer': {'items': ['} { ```', 2]}}, 'direct'))

    def test_prose_and_matching_fence_are_the_only_recovered_framing(self):
        answer = '{"answer":"ready"}'
        for text in (
            'Here is the review: ' + answer,
            '```json\n' + answer + '\n```',
            'Here is the review:\r\n```JSON\r\n' + answer + '\r\n```\r\n',
            '~~~\n' + answer + '\n~~~',
        ):
            with self.subTest(text=text):
                self.assertEqual(parse_trailing_object(text, lambda value: 'answer' in value),
                                 ({'answer': 'ready'}, 'framing_recovered'))

    def test_multiple_values_or_content_after_the_object_are_unread(self):
        answer = '{"answer":"ready"}'
        for text in (
            answer + '\n' + answer,
            'Example: {"example":true}\nActual: ' + answer,
            'null\n' + answer,
            'Here is the review: ' + answer + '\nDone.',
            '```json\n' + answer + '\n```\nDone.',
        ):
            with self.subTest(text=text):
                self.assertEqual(parse_trailing_object(text, lambda value: 'answer' in value),
                                 (None, 'invalid_framing'))

    def test_never_recovers_a_nested_object_from_a_json_container(self):
        answer = '{"answer":"ready"}'
        for text, status in (
            ('[' + answer + ']', 'invalid_output_schema'),
            ('{"wrapper":' + answer + '}', 'invalid_output_schema'),
            ('Here is the review: {"wrapper":' + answer, 'invalid_json'),
            ('Here is the review: [\n' + answer, 'invalid_framing'),
        ):
            with self.subTest(text=text):
                self.assertEqual(parse_trailing_object(text, lambda value: 'answer' in value), (None, status))

    def test_a_fence_must_close_with_its_opening_marker_on_its_own_line(self):
        answer = '{"answer":"ready"}'
        for text in (
            '```json\n' + answer,
            answer + '\n```',
            '```json\n' + answer + '\n~~~',
            '````json\n' + answer + '\n```',
            '```json\n' + answer + '```',
            '```json\n```\n' + answer,
        ):
            with self.subTest(text=text):
                self.assertEqual(parse_trailing_object(text, lambda value: 'answer' in value),
                                 (None, 'invalid_framing'))

    def test_duplicate_keys_and_nonfinite_numbers_are_malformed_at_any_depth(self):
        for payload in (
            '{"answer":0,"answer":1}',
            '{"answer":{"nested":{"key":0,"key":1}}}',
            '{"answer":NaN}',
            '{"answer":Infinity}',
            '{"answer":-Infinity}',
            '{"answer":[1e1000]}',
        ):
            for text in (payload, 'Here is the review:\n```json\n' + payload + '\n```'):
                with self.subTest(text=text):
                    self.assertEqual(parse_trailing_object(text, lambda _: True), (None, 'invalid_json'))

    def test_direct_and_framed_objects_must_pass_the_same_validator(self):
        for text in ('{}', '```json\n{}\n```'):
            with self.subTest(text=text):
                self.assertEqual(parse_trailing_object(text, lambda value: 'answer' in value),
                                 (None, 'invalid_output_schema'))
        self.assertEqual(parse_trailing_object('{}', lambda value: value == {}), ({}, 'direct'))
