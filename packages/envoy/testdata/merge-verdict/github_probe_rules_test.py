import importlib.util
from pathlib import Path
import unittest

_spec = importlib.util.spec_from_file_location('github_probe', Path(__file__).with_name('github-probe.py'))
github_probe = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(github_probe)

REPO = 'example-org/disposable'
HEAD = 'a' * 40
BASE = 'b' * 40
IMAGE = 'sha256:' + 'c' * 64
BOT_APP = 5341240
WINDOW_APP = 5341305
CI_APP = 15368
CUTOVER = {'ci': CI_APP, 'merge-bot': BOT_APP, 'merge-window': WINDOW_APP}


class NoLiveFacts:
    def phase(self, p):
        return {}


def target_rules(checks, queue):
    return {'approvals': 1, 'codeowners': False, 'queue': queue, 'checks': dict(checks)}


class LegionRulesTest(unittest.TestCase):
    """The profile legion judges a target with the rules of Legion's cutover: ci from its App, merge-bot from App 5341240 and merge-window from App 5341305."""

    def phase(self, checks, *, post=BOT_APP, queue=False):
        candidate = {'rules': {'main': target_rules(checks, queue)}, 'actor_app_ids': {'post': post},
                     'images': {'dispatch': IMAGE, 'listener': IMAGE, 'window': IMAGE},
                     'routes': {'bot': {'role': 'dispatch'}}}
        p = {'number': 7, 'head': HEAD, 'base': BASE, 'at': 1, 'target': 'main', 'rules': target_rules(checks, queue),
             'draft': False, 'mergeable': 'MERGEABLE', 'reviewDecision': 'APPROVED', 'checks': [],
             'decision': {'route': 'bot', 'repo': REPO, 'number': 7, 'head': HEAD, 'base': BASE,
                          'image': IMAGE, 'source': 'dispatch', 'admitted': True}}
        return github_probe.Probe(REPO, candidate, {}, NoLiveFacts(), 'legion').phase(p, True)

    def test_accepts_ci_merge_bot_and_merge_window_each_from_its_app(self):
        self.phase(CUTOVER)

    def test_refuses_other_rules(self):
        cases = {
            'merge-bot alone': {'merge-bot': BOT_APP},
            'no merge-window': {'ci': CI_APP, 'merge-bot': BOT_APP},
            'no ci': {'merge-bot': BOT_APP, 'merge-window': WINDOW_APP},
            'ci-ok in the place of ci': {'ci-ok': CI_APP, 'merge-bot': BOT_APP, 'merge-window': WINDOW_APP},
            'another check beside the three': dict(CUTOVER, **{'ci-ok': CI_APP}),
            'ci from no App': dict(CUTOVER, ci=0),
            'merge-bot from the window App': dict(CUTOVER, **{'merge-bot': WINDOW_APP}),
            'merge-window from the merge-bot App': dict(CUTOVER, **{'merge-window': BOT_APP}),
        }
        for name, checks in cases.items():
            with self.subTest(name):
                with self.assertRaisesRegex(github_probe.Unknown, 'the profile legion requires'):
                    self.phase(checks)

    def test_refuses_a_merge_queue_and_another_posting_app(self):
        with self.assertRaisesRegex(github_probe.Unknown, 'the profile legion requires'):
            self.phase(CUTOVER, queue=True)
        with self.assertRaisesRegex(github_probe.Unknown, 'the profile legion requires'):
            self.phase(CUTOVER, post=WINDOW_APP)

    def test_the_queue_reason_names_the_cutover_rules(self):
        reason = github_probe.QUEUE_NOT_APPLICABLE
        for name in ('ci', 'merge-bot', 'merge-window', str(BOT_APP), str(WINDOW_APP)):
            with self.subTest(name):
                self.assertIn(name, reason)
        self.assertNotIn('alone', reason)


if __name__ == '__main__':
    unittest.main()
