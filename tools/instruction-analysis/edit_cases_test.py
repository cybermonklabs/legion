import hashlib
import json
import unittest

import edit_cases as C

SETTINGS = {'model': 'claude-opus-5-5', 'body': {'max_tokens': 100, 'thinking': {'type': 'adaptive'}}}


def responses(**extra):
    return json.dumps({
        'model': 'gpt-6.2-sol', 'instructions': 'Base prompt.',
        'input': [
            {'role': 'developer', 'content': [{'type': 'input_text', 'text': 'Rules text.'}]},
            {'role': 'user', 'content': [{'type': 'input_text', 'text': 'Do the task.'}]},
            {'type': 'reasoning', 'encrypted_content': 'opaque'},
            {'type': 'function_call', 'call_id': 'call_1|fc_2', 'name': 'bash', 'arguments': '{"command": "ls"}'},
            {'type': 'function_call_output', 'call_id': 'call_1|fc_2', 'output': 'a.py'},
        ],
        'tools': [{'type': 'function', 'name': 'bash', 'description': 'Run.', 'strict': True,
                   'parameters': {'type': 'object', 'properties': {'command': {'type': 'string'}}}},
                  {'type': 'custom', 'name': 'edit', 'description': 'Patch.'}],
        **extra}).encode()


class TransplantTest(unittest.TestCase):
    def test_carries_text_history_and_tools(self):
        out = json.loads(C.transplant(responses(), SETTINGS))
        self.assertEqual([b['text'] for b in out['system']], ['Base prompt.', 'Rules text.'])
        self.assertEqual(out['model'], 'claude-opus-5-5')
        self.assertEqual(out['thinking'], {'type': 'adaptive'})
        self.assertEqual([m['role'] for m in out['messages']], ['user', 'assistant', 'user'])
        call = out['messages'][1]['content'][0]
        result = out['messages'][2]['content'][0]
        self.assertEqual(call['id'], 'call_1_fc_2')
        self.assertEqual(result['tool_use_id'], call['id'])
        self.assertEqual(call['input'], {'command': 'ls'})
        self.assertNotIn('strict', out['tools'][0])
        self.assertEqual(out['tools'][1]['input_schema']['required'], ['input'])
        self.assertNotIn('opaque', json.dumps(out))

    def test_refuses_what_it_cannot_carry(self):
        with self.assertRaises(ValueError):
            C.transplant(responses(input=[{'role': 'user', 'content': 'x'}, {'type': 'web_search_call'}]), SETTINGS)
        with self.assertRaises(ValueError):
            C.transplant(responses(input=[{'role': 'user', 'content': 'x'},
                                          {'role': 'assistant', 'content': 'last word'}]), SETTINGS)


class JournalTest(unittest.TestCase):
    def test_locate_and_prompt_proof(self):
        blocks = ['Base.', 'Rules.']
        rows = [{'type': 'title'}, {'type': 'session', 'id': 's'},
                {'type': 'custom', 'customType': 'system-prompt-digest', 'data': 'd1'},
                {'type': 'custom', 'customType': 'system-prompt', 'data': {'digest': 'd1', 'blocks': blocks}},
                {'type': 'message', 'id': 'e1', 'message': {'role': 'assistant'}}]
        text = '\n'.join(json.dumps(r) for r in rows) + '\n'
        line, entry, before = C.locate(text, 'e1')
        self.assertEqual((line, entry['id'], len(before)), (5, 'e1', 4))
        proof, found = C.prompt_proof(before)
        self.assertEqual(found, blocks)
        self.assertEqual(proof['prompt_sha256'], hashlib.sha256(b'["Base.","Rules."]').hexdigest())
        with self.assertRaises(ValueError):
            C.prompt_proof(before[:2])


if __name__ == '__main__':
    unittest.main()
