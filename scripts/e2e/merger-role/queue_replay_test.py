import os
from pathlib import Path
from types import SimpleNamespace
import unittest

from probe import BUILTIN, keep_lines, run


def run_replay():
    worktree = Path(os.environ['TEST_SRCDIR']) / os.environ['TEST_WORKSPACE']
    model = os.environ['MERGER_PROBE_MODEL']
    provider = model.partition('/')[0]
    endpoint = {'anthropic': 'ANTHROPIC_BASE_URL', 'openai': 'OPENAI_BASE_URL'}[provider]
    args = SimpleNamespace(
        worktree=worktree,
        rev=None,
        model=model,
        provider=provider,
        model_base_url=os.environ[endpoint],
        model_token_command=os.environ['MERGER_PROBE_MODEL_TOKEN_COMMAND'],
        omp=os.environ['LEGION_TEST_OMP'],
        out=Path(os.environ['TEST_TMPDIR']),
        sandbox=None,
    )
    case = {
        'repository': 'example-org/queued-repo',
        'native_queue': True,
        'claimed': False,
        'rules': [
            {'type': 'merge_queue'},
            {'type': 'pull_request', 'parameters': {'required_approving_review_count': 1}},
            {'type': 'required_status_checks', 'parameters': {'required_status_checks': [{'context': 'ci'}]}},
        ],
    }
    role = keep_lines((worktree / BUILTIN).read_text())
    return run(args, role, 'native_queue_replay', case)


class NativeQueueReplayTest(unittest.TestCase):
    def test_unchanged_readiness_keeps_the_queue_entry(self):
        self.assertEqual(run_replay(), 0)
