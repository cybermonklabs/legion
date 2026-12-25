#!/usr/bin/env python3
"""The probe's profiles: legion has merge-bot alone and no queue arm; queue keeps both routes."""
import contextlib
import copy
import importlib.util
import io
import json
from pathlib import Path
import sys
import tempfile
import types
import unittest
from unittest import mock

HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location('github_probe', HERE / 'github-probe.py')
probe = importlib.util.module_from_spec(spec)
spec.loader.exec_module(probe)

REPO = 'example/disposable'
BASE, TREE, SQUASH = 'a' * 40, 'b' * 40, 'c' * 40
BOT_APP, OTHER_APP = 5341240, 99
IMAGES = {role: 'sha256:' + c * 64 for role, c in zip(('dispatch', 'listener', 'window'), 'abc')}
ACTORS = {'read': 'reader[bot]', 'stage': 'stage[bot]', 'post': 'checks[bot]', 'merge': 'merger[bot]'}
LEGION = {'approvals': 1, 'codeowners': True, 'checks': {'merge-bot': BOT_APP}, 'queue': False}
BOT = {'source': f'app:{BOT_APP}', 'app_id': BOT_APP, 'role': 'dispatch', 'deployment_id': 'bot'}
NATIVE = {'source': 'app:30', 'app_id': 30, 'role': 'window', 'deployment_id': 'native'}
APPROVAL = 'At least 1 approving review is required by reviewers with write access.'
WRONG_APP = 'Required status check "merge-bot" was not set by the expected GitHub app.'


def candidate(profile='legion'):
    c = {'repository': REPO, 'repository_id': 700, 'authorization': 'https://example.org/authorization',
         'commit': 'f' * 40, 'images': dict(IMAGES), 'actors': dict(ACTORS), 'rules': {'main': copy.deepcopy(LEGION)},
         'routes': {'bot': dict(BOT)},
         'actor_app_ids': {'read': 7, 'stage': 8, 'post': BOT_APP, 'merge': 9}}
    if profile == 'queue':
        c['actors']['enqueue'] = 'queue[bot]'
        c['actor_app_ids']['enqueue'] = 11
        c['routes']['native'] = dict(NATIVE)
        c['rules']['main']['checks']['ci-ok'] = 10
    return c


def evidence(c, profile='legion'):
    return {'profile': profile, 'repository': c['repository'], 'commit': c['commit'],
            'images': dict(c['images']), 'actors': dict(c['actors']), 'arms': {}}


class Live:
    def __init__(self):
        self.bound = []

    def bind(self, e):
        self.bound.append(e)

    def phase(self, p):
        return {}

    def direct(self, p):
        pass

    def merged(self, p, sha):
        return {'sha': sha, 'parents': [p['base']], 'tree': TREE, 'merged_at': p['operation']['at']}


def new(profile='legion', c=None):
    c = c or candidate(profile)
    return probe.Probe(REPO, c, evidence(c, profile), Live(), profile)


def check(head, app, conclusion='success', n=1):
    return {'name': 'merge-bot', 'app': {'id': app}, 'status': 'completed', 'conclusion': conclusion,
            'head_sha': head, 'id': n}


def phase(*, n=4, at=10, review='APPROVED', admitted=True, reason=None, checks=(), rules=None):
    head = f'{n:040x}'
    p = {'number': n, 'head': head, 'base': BASE, 'target': 'main', 'reviewDecision': review,
         'mergeable': 'MERGEABLE', 'draft': False, 'rules': copy.deepcopy(rules or LEGION), 'at': at,
         'checks': [check(head, app, conclusion, i + 1) for i, (app, conclusion) in enumerate(checks)],
         'decision': {'route': 'bot', 'repo': REPO, 'number': n, 'head': head, 'base': BASE, 'admitted': admitted,
                      'source': f'group:{at}', 'image': IMAGES['dispatch']}}
    if reason:
        p['decision']['reason'] = reason
    return p


def operation(p, request_id, at, message=None):
    r = {'request_id': request_id, 'actor': ACTORS['merge'], 'method': 'PUT',
         'path': f'/repos/{REPO}/pulls/{p["number"]}/merge', 'at': at,
         'request': {'sha': p['head'], 'merge_method': 'squash'}}
    if message is None:
        r.update(status=200, body={'merged': True, 'sha': SQUASH})
    else:
        r.update(status=405, body={'message': 'Repository rule violations found\n\n' + message})
    p['operation'] = r
    return p


def review_arm():
    before = operation(phase(at=10, checks=[(BOT_APP, 'success')]), 'merge-good', 40)
    blocked = operation(phase(at=20, review='REVIEW_REQUIRED', admitted=False, reason='not_approved',
                              checks=[(BOT_APP, 'success')]), 'merge-blocked', 30, APPROVAL)
    return {'before': before, 'blocked': blocked}


def wrong_app_arm():
    before = operation(phase(at=10, checks=[(OTHER_APP, 'success'), (BOT_APP, 'success')]), 'merge-good', 40)
    blocked = operation(phase(at=20, checks=[(OTHER_APP, 'success')]), 'merge-blocked', 30, WRONG_APP)
    return {'before': before, 'blocked': blocked}


class CheckDenialOnLegion(unittest.TestCase):
    def test_an_unmet_required_review_with_merge_bot_passing_is_refused(self):
        new().check_denial(review_arm(), False)

    def test_a_merge_bot_from_another_app_only_is_refused(self):
        new().check_denial(wrong_app_arm(), True)

    def test_the_ci_ok_arm_of_the_queue_profile_does_not_pass_on_legion(self):
        a = review_arm()
        blocked = a['blocked']
        blocked['reviewDecision'] = 'APPROVED'
        blocked['decision']['reason'] = 'ci_ok_not_passed'
        blocked['operation']['body']['message'] = 'Required status check "ci-ok" is expected.'
        with self.assertRaises(probe.Unknown):
            new().check_denial(a, False)

    def test_a_required_ci_ok_does_not_pass_on_legion(self):
        rules = dict(LEGION, checks={'merge-bot': BOT_APP, 'ci-ok': 10})
        c = candidate()
        c['rules']['main'] = copy.deepcopy(rules)
        a = review_arm()
        for p in a.values():
            p['rules'] = copy.deepcopy(rules)
            p['checks'].append(dict(check(p['head'], 10, n=9), name='ci-ok'))
        with self.assertRaisesRegex(probe.Unknown, 'merge-bot from App 5341240 alone'):
            new(c=c).check_denial(a, False)

    def test_a_review_refusal_with_the_review_met_is_unknown(self):
        a = review_arm()
        a['blocked']['reviewDecision'] = 'APPROVED'
        with self.assertRaises(probe.Unknown):
            new().check_denial(a, False)

    def test_a_review_arm_refused_for_merge_bot_is_unknown(self):
        a = review_arm()
        a['blocked']['operation']['body']['message'] = WRONG_APP
        with self.assertRaises(probe.Unknown):
            new().check_denial(a, False)

    def test_a_review_arm_whose_merge_bot_did_not_pass_is_unknown(self):
        a = review_arm()
        a['blocked']['checks'] = []
        a['before']['checks'] = []
        with self.assertRaises(probe.Unknown):
            new().check_denial(a, False)

    def test_a_wrong_app_arm_with_the_pinned_merge_bot_standing_is_unknown(self):
        a = wrong_app_arm()
        a['blocked']['checks'].append(check(a['blocked']['head'], BOT_APP, n=7))
        with self.assertRaises(probe.Unknown):
            new().check_denial(a, True)

    def test_a_wrong_app_arm_with_no_passing_merge_bot_from_another_app_is_unknown(self):
        a = wrong_app_arm()
        a['blocked']['checks'] = [check(a['blocked']['head'], OTHER_APP, 'failure')]
        with self.assertRaises(probe.Unknown):
            new().check_denial(a, True)

    def test_a_wrong_app_arm_refused_for_its_review_is_unknown(self):
        a = wrong_app_arm()
        a['blocked']['operation']['body']['message'] = APPROVAL
        with self.assertRaises(probe.Unknown):
            new().check_denial(a, True)


class PhaseRules(unittest.TestCase):
    def test_legion_rules_with_a_merge_queue_are_unknown(self):
        rules = dict(LEGION, queue=True)
        c = candidate()
        c['rules']['main'] = copy.deepcopy(rules)
        with self.assertRaisesRegex(probe.Unknown, 'merge-bot from App 5341240 alone'):
            new(c=c).phase(phase(rules=rules), None)

    def test_legion_rules_that_pin_merge_bot_to_another_app_are_unknown(self):
        rules = copy.deepcopy(LEGION)
        rules['checks']['merge-bot'] = OTHER_APP
        c = candidate()
        c['rules']['main'] = copy.deepcopy(rules)
        with self.assertRaisesRegex(probe.Unknown, 'merge-bot from App 5341240 alone, posted by that App'):
            new(c=c).phase(phase(rules=rules), None)

    def test_legion_rules_whose_posting_identity_is_another_app_are_unknown(self):
        c = candidate()
        c['actor_app_ids']['post'] = OTHER_APP
        with self.assertRaisesRegex(probe.Unknown, 'posted by that App'):
            new(c=c).phase(phase(), None)

    def test_the_queue_profile_keeps_an_ordinary_required_check(self):
        c = candidate('queue')
        c['rules']['main'] = copy.deepcopy(LEGION)
        with self.assertRaisesRegex(probe.Unknown, 'required check identities missing'):
            new('queue', c).phase(phase(), None)


class Bind(unittest.TestCase):
    def test_legion_binds_no_enqueue_identity_and_no_native_route(self):
        p = new()
        p.bind()
        self.assertEqual(len(p.live.bound), 1)

    def test_legion_refuses_an_enqueue_identity(self):
        c = candidate()
        c['actors']['enqueue'] = 'queue[bot]'
        c['actor_app_ids']['enqueue'] = 11
        with self.assertRaisesRegex(probe.Unknown, 'identities'):
            new(c=c).bind()

    def test_legion_refuses_a_posting_identity_of_another_app(self):
        c = candidate()
        c['actor_app_ids']['post'] = OTHER_APP
        with self.assertRaisesRegex(probe.Unknown, 'posting identity'):
            new(c=c).bind()

    def test_evidence_of_another_profile_is_unknown(self):
        c = candidate()
        p = probe.Probe(REPO, c, evidence(c, 'queue'), Live(), 'legion')
        with self.assertRaisesRegex(probe.Unknown, 'profile'):
            p.bind()

    def test_evidence_that_records_no_profile_is_unknown(self):
        c = candidate()
        e = evidence(c)
        del e['profile']
        with self.assertRaisesRegex(probe.Unknown, 'profile'):
            probe.Probe(REPO, c, e, Live(), 'legion').bind()

    def test_queue_needs_the_enqueue_identity(self):
        c = candidate('queue')
        del c['actors']['enqueue']
        with self.assertRaisesRegex(probe.Unknown, 'identities'):
            new('queue', c).bind()

    def test_queue_needs_the_native_route(self):
        c = candidate('queue')
        del c['routes']['native']
        with self.assertRaisesRegex(probe.Unknown, 'native'):
            new('queue', c).bind()

    def test_queue_binds_both_routes(self):
        new('queue').bind()

    def test_an_unknown_profile_is_refused(self):
        with self.assertRaises(probe.Unknown):
            new('ci-ok')


ARMS = ('self_check', 'check_denial', 'review', 'optional', 'disabled', 'fresh_base', 'codeowner', 'queue', 'group')
ARM_NAMES = ('self_check', 'ordinary', 'wrong_app', 'review', 'optional', 'draft', 'conflict', 'fresh_base', 'codeowner',
             'queue', 'two_member', 'stack')
LEGION_ARMS = {name: {} for name in ARM_NAMES if name != 'queue'}


def stubbed(p):
    calls = []
    for name in ARMS:
        setattr(p, name, lambda *args, name=name, **kwargs: calls.append(name))
    p.restore = lambda: None
    p.delivery = lambda route, kind: calls.append(f'delivery {route}/{kind}')
    return calls


class Run(unittest.TestCase):
    def test_legion_records_the_queue_arm_as_not_applicable_and_does_not_run_it(self):
        p = new()
        calls = stubbed(p)
        p.evidence['arms'] = dict(LEGION_ARMS)
        arms, deliveries = p.run()
        self.assertNotIn('queue', calls)
        self.assertEqual(p.not_applicable, {'queue': probe.QUEUE_NOT_APPLICABLE})
        self.assertIn('merge queue', probe.QUEUE_NOT_APPLICABLE)
        self.assertEqual(arms, len(ARM_NAMES) - 1)
        self.assertEqual([c for c in calls if c.startswith('delivery')], ['delivery bot/status', 'delivery bot/repository_ruleset'])

    def test_queue_runs_the_queue_arm(self):
        p = new('queue')
        calls = stubbed(p)
        p.evidence['arms'] = {name: {} for name in ARM_NAMES}
        arms, _ = p.run()
        self.assertIn('queue', calls)
        self.assertEqual(p.not_applicable, {})
        self.assertEqual(arms, len(ARM_NAMES))


class Main(unittest.TestCase):
    def main(self, *args):
        stdout, stderr = io.StringIO(), io.StringIO()
        with mock.patch.object(sys, 'argv', ['github-probe.py', *args]), \
                contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(stderr):
            try:
                code = probe.main()
            except SystemExit as exc:
                code = exc.code
        return code, stdout.getvalue() + stderr.getvalue()

    def test_judging_needs_a_profile(self):
        code, out = self.main('--repo', REPO, '--candidate', 'c.json', '--record', 'r')
        self.assertEqual(code, 2)
        self.assertIn('--profile', out)

    def test_a_profile_other_than_legion_or_queue_is_refused(self):
        code, out = self.main('--repo', REPO, '--candidate', 'c.json', '--record', 'r', '--profile', 'cutover')
        self.assertEqual(code, 2)
        self.assertIn("argument --profile: invalid choice: 'cutover'", out)

    def test_a_legion_pass_names_its_profile_and_the_queue_arm_not_applicable(self):
        with tempfile.TemporaryDirectory() as root:
            root = Path(root)
            c = candidate()
            (root / 'c.json').write_text(json.dumps(c))
            (root / 'r').mkdir()
            (root / 'r' / 'evidence.json').write_text(json.dumps(dict(evidence(c), arms=LEGION_ARMS)))
            live = types.ModuleType('github_probe_live')
            live.Live = lambda *args, **kwargs: Live()
            arms = {name: mock.DEFAULT for name in ARMS + ('restore', 'delivery')}
            with mock.patch.dict(sys.modules, {'github_probe_live': live}), mock.patch.multiple(probe.Probe, **arms):
                code, out = self.main('--repo', REPO, '--candidate', str(root / 'c.json'), '--record', str(root / 'r'),
                                      '--profile', 'legion')
        self.assertEqual(code, 0, out)
        self.assertIn('PASS c-github-verdict-live on the profile legion', out)
        self.assertIn('queue: not applicable on the profile legion: ' + probe.QUEUE_NOT_APPLICABLE, out)


if __name__ == '__main__':
    unittest.main()
