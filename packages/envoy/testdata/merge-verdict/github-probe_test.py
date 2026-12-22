#!/usr/bin/env python3
"""Faults in recorded GitHub answers must fail the live probe's judge."""
import copy
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

from github_probe_fixture import Fixture
from github_probe_http_fixture import run_live

HERE = Path(__file__).resolve().parent
PROBE = Path(os.environ.get('GITHUB_PROBE_UNDER_TEST', HERE / 'github-probe.sh'))
REPO = 'example/disposable'
BASE, FIRST, LAST, TREE, STAGING = [c * 40 for c in 'abcde']
DIGESTS = {role: 'sha256:' + c * 64 for role, c in zip(('dispatch', 'listener', 'window'), 'abc')}
ACTORS = {'read': 'reader[bot]', 'stage': 'stage[bot]', 'post': 'checks[bot]', 'merge': 'merger[bot]', 'enqueue': 'queue[bot]'}
RULES = {'approvals': 1, 'codeowners': False, 'checks': {'ci-ok': 10, 'merge-bot': 20}, 'queue': False}
ZERO = dict(RULES, approvals=0, codeowners=True)
QUEUE = dict(RULES, checks={'ci-ok': 10, 'merge-window': 30}, queue=True)
CANDIDATE = {
    'commit': 'f' * 40, 'images': DIGESTS, 'authorization': 'https://example.org/scratch-authorization',
    'repository': REPO, 'repository_id': 700,
    'actors': ACTORS,
    'rules': {'main': RULES, 'queue': QUEUE, 'owners': ZERO},
    'routes': {'bot': {'source': 'app:20', 'app_id': 20, 'role': 'dispatch', 'deployment_id': 'fixture-bot'},
               'native': {'source': 'app:30', 'app_id': 30, 'role': 'window', 'deployment_id': 'fixture-native'}},
}


def sha(n):
    return f'{n:040x}'


def phase(n, *, base=BASE, target='main', admitted=True, review='APPROVED', conflict='MERGEABLE', draft=False,
          ci=(10, 'success'), own=None, optional=False, seq=10, candidate_base=None):
    checks = []
    own_name, own_app = ('merge-window', 30) if target == 'queue' else ('merge-bot', 20)
    for name, outcome in [('ci-ok', ci), (own_name, (own_app, own) if own else None),
                          ('optional', (10, 'failure') if optional else None)]:
        if outcome:
            checks.append({'name': name, 'app': {'id': outcome[0]}, 'status': 'completed',
                           'conclusion': outcome[1], 'head_sha': sha(n), 'id': n * 10 + len(checks) + 1})
    route = 'native' if target == 'queue' else 'bot'
    return {'number': n, 'head': sha(n), 'base': base, 'target': target, 'reviewDecision': review,
            'mergeable': conflict, 'draft': draft, 'rules': CANDIDATE['rules'].get(target, RULES),
            'checks': checks, 'at': seq,
            'decision': {'route': route, 'repo': REPO, 'number': n, 'head': sha(n), 'base': candidate_base or base,
                         'admitted': admitted, 'source': f'journal:{route}:{n}:{seq}',
                         'image': DIGESTS['window' if route == 'native' else 'dispatch']}}


def receipt(p, request_id, *, status=200, message='', merged=FIRST, at=20):
    return {'request_id': request_id, 'actor': ACTORS['merge'], 'method': 'PUT',
            'path': f'/repos/{REPO}/pulls/{p["number"]}/merge', 'at': at,
            'request': {'sha': p['head'], 'merge_method': 'squash'}, 'status': status,
            'body': {'merged': True, 'sha': merged} if status == 200 else {'message': message}}


def refusal(p, key, reason):
    p['operation'] = receipt(p, key, status=405, message=reason, at=p['at'] + 9)
    return p


def landed(p, key, merged):
    if p['number'] < 8:
        merged = sha(100 + p['number'])
    p['operation'] = receipt(p, key, merged=merged, at=p['at'] + 2)
    p['commit'] = {'sha': merged, 'parents': [p['base']], 'tree': TREE}
    return p


def staging(members):
    return {'id': 'group', 'members': [{'number': p['number'], 'head': p['head']} for p in members],
            'base': members[0]['base'], 'head': STAGING, 'tree': TREE, 'started': 11, 'passed': 15,
            'run': {'id': 901, 'head_sha': STAGING, 'head_branch': 'automation/merge-bot/group/1',
                    'head_repository': {'full_name': REPO}, 'event': 'push', 'status': 'completed',
                    'conclusion': 'success', 'actor': {'login': ACTORS['stage']}},
            'posts': [{'number': p['number'], 'id': p['number'] * 10 + 2, 'head': p['head'],
                       'actor': ACTORS['post'], 'at': p.get('operation', {}).get('at', p['at'] + 2) - 1} for p in members]}


def delivery_fixture(route, spec, kind, i):
    guid, ref, head = f'event-{i}', 'refs/heads/main', sha(1)
    sent, applied, refreshed = ('2026-12-20T00:00:01Z', '2026-12-20T00:00:02Z', '2026-12-20T00:00:03Z')
    payload = {'repository': {'id': 700, 'full_name': REPO}, 'sha': head, 'ref': ref}
    normalized = {'repo': REPO}
    rules = {'ref': 'main', 'required': ['fixture-status'], 'reviews': {'Approvals': 1}, 'read_at': refreshed}
    before = {'head': head, 'base': BASE, 'base_ref': 'main', 'read_at': '2026-12-20T00:00:00Z',
              'rules': dict(rules, read_at='2026-12-20T00:00:00Z')}
    after = dict(before, rules=rules, read_at=refreshed)
    if kind == 'status':
        payload.update(context='fixture-status', state='success', created_at=sent)
        normalized.update(kind='readiness_status', sha=head, context='fixture-status', state='success', created_at=sent)
        before['head_checks'] = {'commit': head, 'contexts': [{'name': 'fixture-status', 'state': 'PENDING'}]}
        after['head_checks'] = {'commit': head, 'contexts': [{'name': 'fixture-status', 'state': 'SUCCESS', 'at': sent}]}
    else:
        payload.update(action='edited', repository_ruleset={'id': 88, 'target': 'branch',
                       'conditions': {'ref_name': {'include': [ref], 'exclude': []}},
                       'rules': [{'type': 'pull_request', 'parameters': {'required_approving_review_count': 2}}]})
        normalized.update(kind='policy', action='edited')
        rules['reviews'] = {'Approvals': 2}
    return {'github': {'id': i, 'guid': guid, 'event': kind, 'status_code': 200, 'delivered_at': sent,
                       'request': {'payload': payload}},
            'consumed': {'guid': guid, 'event': kind, 'source': spec['source'], 'repository': REPO, 'route': route,
                         'image': DIGESTS[spec['role']], 'head': head, 'ref': ref},
            'effect': {'envelope': {'source': 'github', 'source_event_id': guid, 'github_event': kind,
                                    'topic': 'notifications.github.example.disposable.repository',
                                    'payload': json.dumps(normalized), 'github_body': json.dumps(payload)},
                       'applied': {'delivery_id': guid, 'effect': 'merge_window', 'applied_at': applied},
                       'observation': {'repo': REPO, 'number': 1, 'before': before, 'after': after,
                                       'github_readiness_invalidated_at': applied}}}


def good_record():
    own = phase(1, seq=16)
    review_required = phase(4, own='success', review='REVIEW_REQUIRED', admitted=False)
    generic = 'At least 1 approving review is required by reviewers with write access.'
    codeowner = 'Review required from code owners.'
    zero_before = phase(9, target='owners', review=None, own='success')
    zero_after = phase(9, target='owners', review=None, own='success', seq=21)
    zero_unowned = phase(10, target='owners', review=None, own='success', seq=30, base=FIRST)
    q1 = phase(11, target='queue', own='failure')
    q2 = phase(12, target='queue', own='failure')
    q2_after = phase(12, target='queue', own='failure', seq=21)
    q1_after = phase(11, target='queue', own='success', seq=18)
    for loser in (q2, q2_after):
        loser['decision'].update(slot=False, holders=[{'number': 11, 'head': q1['head']}])
    q1_after['decision']['slot'] = True
    q1['node_id'] = 'PR_11'
    q1['operation'] = {'request_id': 'queue-before', 'actor': ACTORS['enqueue'], 'method': 'POST',
                       'path': '/graphql', 'at': 12, 'status': 200,
                       'request': {'head': q1['head'], 'pullRequestId': 'PR_11'},
                       'body': {'errors': [{'type': 'UNPROCESSABLE', 'path': ['enqueuePullRequest'],
                                            'message': 'Required status check "merge-window" is failing.'}]}}
    q2_after['operation'] = dict(q1['operation'], request_id='queue-second-no', at=23,
                                 request={'head': q2['head'], 'pullRequestId': 'PR_12'})
    q1_after['operation'] = {'request_id': 'queue-one', 'actor': ACTORS['enqueue'], 'method': 'POST',
                             'path': '/graphql', 'at': 19, 'status': 200,
                             'request': {'head': q1['head'], 'pullRequestId': 'PR_11'},
                             'body': {'data': {'enqueuePullRequest': {'mergeQueueEntry': {
                                 'id': 'entry-new', 'enqueuer': {'login': ACTORS['enqueue']}}}}}}
    q1_after['node_id'] = 'PR_11'
    m1 = landed(phase(14, seq=16), 'group-first', FIRST)
    m2 = landed(phase(15, seq=16), 'group-last', LAST)
    m2['operation']['at'] = 24
    m2['commit']['parents'] = [FIRST]
    s1 = phase(16, seq=16)
    s2 = phase(17, seq=16, base=s1['head'], target='stack-lower')
    first_stack_commit = {'sha': sha(60), 'parents': [BASE], 'tree': sha(50)}
    last_stack_commit = {'sha': sha(61), 'parents': [first_stack_commit['sha']], 'tree': TREE}
    stack_path = f'/repos/{REPO}/pulls/17/merge-async'
    absent = refusal(phase(1, seq=5), 'self-no', 'Required status check "merge-bot" is expected.')
    absent['operation']['at'] = 8
    return {'repository': REPO, 'commit': CANDIDATE['commit'], 'images': DIGESTS,
            'actors': ACTORS, 'rules_before': [{'id': 87, 'enforcement': 'active'}],
            'rules_restored': [{'id': 87, 'enforcement': 'active'}],
            'routes': {
                route: {kind: delivery_fixture(route, spec, kind, i)
                        for kind, i in [('status', j * 2 + 1), ('repository_ruleset', j * 2 + 2)]}
                for j, (route, spec) in enumerate(CANDIDATE['routes'].items())},
            'arms': {
                'self_check': {'absent': absent,
                               'tested': landed(own, 'self-yes', FIRST), 'staging': staging([own])},
                'ordinary': {'before': landed(phase(2, own='success', seq=21), 'ordinary-yes', FIRST),
                             'blocked': refusal(phase(2, ci=None, own='success', admitted=False), 'ordinary-no',
                                                'Required status check "ci-ok" is expected.')},
                'wrong_app': {'before': landed(phase(3, own='success', seq=21), 'wrong-yes', FIRST),
                              'blocked': refusal(phase(3, ci=(99, 'success'), own='success', admitted=False), 'wrong-no',
                                                 'Required status check "ci-ok" was not set by the expected GitHub App.')},
                'review': {'before': phase(4, own='success', seq=5),
                           'required': refusal(review_required, 'review-no', generic),
                           'changes': refusal(phase(4, own='success', review='CHANGES_REQUESTED', admitted=False, seq=21),
                                              'changes-no', 'Changes requested by a reviewer.'),
                           'approved': landed(phase(4, own='success', seq=32), 'review-yes', FIRST)},
                'optional': {'before': phase(5, own='success', seq=5),
                             'after': landed(phase(5, own='success', optional=True), 'optional-yes', FIRST)},
                'draft': {'before': phase(6, own='success', seq=5),
                          'blocked': refusal(phase(6, draft=True, own='success', admitted=False), 'draft-no',
                                             'Pull Request is still a draft.')},
                'conflict': {'before': phase(7, own='success', seq=5),
                             'blocked': refusal(phase(7, base=FIRST, conflict='CONFLICTING', own='success', admitted=False),
                                                'conflict-no', 'Pull Request is not mergeable')},
                'fresh_base': {'before': phase(8, seq=5),
                               'stale': phase(8, base=FIRST, candidate_base=BASE, admitted=False),
                               'fresh': phase(8, base=FIRST, seq=12)},
                'codeowner': {'owned_before': refusal(zero_before, 'owner-no', codeowner),
                              'owned_after': landed(zero_after, 'owner-yes', FIRST),
                              'unowned': landed(zero_unowned, 'unowned-yes', LAST),
                              'owner_review': {'state': 'APPROVED', 'commit_id': zero_after['head'], 'id': 71},
                              'unowned_reviews': []},
                'queue': {'first': q1, 'second': q2, 'winner': q1_after, 'cap': 2,
                          'second_attempt': q2_after,
                          'before': [{'id': 'entry-retained', 'number': 13, 'head': sha(13)}],
                          'after': [{'id': 'entry-retained', 'number': 13, 'head': sha(13)},
                                    {'id': 'entry-new', 'number': 11, 'head': sha(11)}]},
                'two_member': {'staging': staging([m1, m2]), 'members': [m1, m2]},
                'stack': {'staging': staging([s1, s2]), 'members': [s1, s2],
                          'request': {'request_id': 'stack-accepted', 'actor': ACTORS['merge'], 'method': 'PUT',
                                      'path': stack_path, 'at': 18, 'status': 202,
                                      'request': {'sha': s2['head'], 'merge_method': 'squash'}, 'body': {'uuid': 's42'}},
                          'terminal': {'request_id': 'stack-terminal', 'actor': ACTORS['merge'], 'method': 'GET',
                                       'path': stack_path + '/s42', 'at': 19, 'status': 200,
                                       'body': {'status': 'merged', 'details': {'sha': last_stack_commit['sha']}}},
                          'commits': [first_stack_commit, last_stack_commit]},
            }}


class GithubProbe(unittest.TestCase):
    def run_probe(self, data, alter_raw=None, *, live=False, attempt=False):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            candidate = root / 'candidate.json'
            manifest = copy.deepcopy(CANDIDATE)
            Fixture(root, manifest, data).build()
            candidate.write_text(json.dumps(manifest))
            if alter_raw:
                alter_raw(root)
            if live:
                return run_live(PROBE, root, candidate, REPO, attempt=attempt)
            return subprocess.run(['bash', PROBE, '--fixture', '--repo', REPO, '--candidate', candidate,
                                   '--record', root], capture_output=True, text=True, check=False)

    def reject(self, fault, section, patch):
        data = copy.deepcopy(good_record())
        patch(data)
        result = self.run_probe(data)
        self.assertEqual(result.returncode, 1, f'{fault}: {result.stdout}{result.stderr}')
        self.assertIn('UNKNOWN ' + section + ':', result.stderr, f'{fault}: {result.stderr}')
        self.assertNotIn('PASS c-github-verdict-live', result.stdout)
        print(f'rejected {fault}', flush=True)

    def test_accepts_only_complete_positive(self):
        result = self.run_probe(good_record())
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stderr, '')
        self.assertEqual(result.stdout.strip(), 'PASS fixture c-github-verdict-live: 12 arms, 4 deliveries')

    def test_arms_reject_planted_faults(self):
        for section, path, bad in [
            ('self_check', ('absent', 'operation', 'status'), 200),
            ('self_check', ('tested', 'commit', 'tree'), sha(777)),
            ('ordinary', ('blocked', 'decision', 'admitted'), True),
            ('ordinary', ('blocked', 'operation', 'body', 'message'), 'Resource not accessible by integration'),
            ('wrong_app', ('blocked', 'checks', 0, 'app', 'id'), 10),
            ('wrong_app', ('blocked', 'operation', 'body', 'message'), 'Bad credentials'),
            ('review', ('changes', 'decision', 'admitted'), True),
            ('review', ('required', 'operation', 'status'), 403),
            ('optional', ('after', 'decision', 'admitted'), False),
            ('draft', ('blocked', 'draft'), False),
            ('conflict', ('blocked', 'mergeable'), 'UNKNOWN'),
            ('fresh_base', ('fresh', 'decision', 'base'), BASE),
            ('codeowner', ('owned_after', 'base'), LAST),
            ('codeowner', ('owned_before', 'decision', 'owner_approved'), True),
            ('codeowner', ('unowned_reviews',), [{'state': 'APPROVED'}]),
            ('queue', ('after',), [{'id': 'entry-retained', 'number': 13, 'head': sha(13)},
                                   {'id': 'entry-new', 'number': 11, 'head': sha(11)},
                                   {'id': 'entry-extra', 'number': 12, 'head': sha(12)}]),
            ('queue', ('before',), [{'id': 'lost-entry', 'number': 13, 'head': sha(13)}]),
            ('queue', ('first', 'checks', -1, 'conclusion'), 'success'),
            ('queue', ('winner', 'operation', 'body'), {'errors': [{'type': 'FORBIDDEN'}]}),
            ('queue', ('second', 'decision', 'slot'), True),
            ('two_member', ('members', 1, 'decision', 'base'), FIRST),
            ('two_member', ('staging', 'passed'), 312),
            ('stack', ('terminal', 'body', 'status'), 'pending'),
            ('stack', ('members', 1, 'decision', 'base'), BASE),
        ]:
            with self.subTest(section=section, path=path):
                def change(data):
                    row = data['arms'][section]
                    for key in path[:-1]:
                        row = row[key]
                    row[path[-1]] = bad
                self.reject(f'{section} {path}', section, change)

    def test_every_mandatory_arm_and_receipt(self):
        for section in ('self_check', 'ordinary', 'wrong_app', 'review', 'optional', 'draft', 'conflict',
                        'fresh_base', 'codeowner', 'queue', 'two_member', 'stack'):
            with self.subTest(section=section):
                self.reject('skipped ' + section, section, lambda d: d['arms'].pop(section))
        self.reject('no request id', 'self_check', lambda d: d['arms']['self_check']['absent']['operation'].pop('request_id'))
        self.reject('CLI preflight', 'self_check', lambda d: d['arms']['self_check']['absent']['operation'].pop('path'))
        self.reject('fake status delivery', 'delivery bot/status', lambda d: d['routes']['bot']['status']['github'].update(synthetic=True))
        self.reject('wrong policy subject', 'delivery native/repository_ruleset',
                    lambda d: d['routes']['native']['repository_ruleset']['consumed'].update(ref='refs/heads/other'))
        self.reject('missing serving route', 'delivery native/status', lambda d: d['routes'].pop('native'))
        self.reject('scratch rules changed', 'rules restore', lambda d: d.update(rules_restored={}))

    def test_delivery_has_an_effect_on_its_required_subject(self):
        for route, kind, fault, edit in (
            ('bot', 'status', 'unmatched envelope', lambda d: d['effect']['envelope'].update(source_event_id='other')),
            ('bot', 'status', 'parked delivery', lambda d: d['effect']['observation'].pop('github_readiness_invalidated_at')),
            ('bot', 'status', 'stale refresh', lambda d: d['effect']['observation']['after'].update(read_at='2026-12-20T00:00:02Z')),
            ('bot', 'status', 'wrong status outcome', lambda d: d['effect']['observation']['after']['head_checks']['contexts'][0].update(state='FAILURE')),
            ('native', 'repository_ruleset', 'no policy change', lambda d: d['effect']['observation']['after']['rules'].update(reviews={'Approvals': 1})),
        ):
            with self.subTest(fault=fault):
                self.reject(fault, f'delivery {route}/{kind}', lambda d: edit(d['routes'][route][kind]))

    def test_a_correct_index_cannot_hide_raw_receipt_faults(self):
        for section, name, mutate in (
            ('self_check', 'self_check-tested', lambda r: r.pop('operation')),
            ('self_check', 'self_check-absent', lambda r: r['dispatch']['groups'].clear()),
            ('self_check', 'self_check-absent', lambda r: r['before']['applicable_rulesets'][0]['body']['bypass_actors'].append(
                {'actor_type': 'Integration', 'actor_id': 23})),
            ('self_check', 'self_check-absent', lambda r: r['before']['classic_protection'].update(status=200)),
            ('self_check', 'self_check-tested', lambda r: r['dispatch']['groups'].append(
                dict(r['dispatch']['groups'][0], judgement=2, id='latest'))),
            ('ordinary', 'ordinary-blocked', lambda r: r['dispatch']['groups'][0]['left_out'][0].update(reason='beyond_size')),
            ('stack', 'stack-request', lambda r: r['operation']['request'].update(sha=BASE)),
            ('stack', 'stack-terminal', lambda r: r.pop('operation')),
            ('queue', 'queue-after', lambda r: r['body']['data']['repository']['mergeQueue']['entries']['nodes'][0]['pullRequest'].update(headRefOid=BASE)),
            ('queue', 'queue-after', lambda r: r['body']['data']['repository']['mergeQueue']['entries']['nodes'][1].update(id='not-the-enqueued-entry')),
            ('queue', 'queue-after', lambda r: r['body']['data']['repository']['mergeQueue']['entries']['nodes'][0].update(pullRequest=None)),
            ('queue', 'queue-first', lambda r: r['dispatch']['tail'].update(queue_cap=3)),
        ):
            with self.subTest(section=section, name=name):
                def fault(root):
                    path = root / (name + '.json')
                    record = json.loads(path.read_text())
                    mutate(record)
                    path.write_text(json.dumps(record))
                result = self.run_probe(good_record(), fault)
                self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
                self.assertIn(f'UNKNOWN {section}:', result.stderr)

    def test_live_http_boundaries(self):
        good = self.run_probe(good_record(), live=True)
        self.assertEqual(good.returncode, 0, good.stderr)
        self.assertIn('PASS c-github-verdict-live: 12 arms, 4 deliveries', good.stdout)
        for section, name, mutate in (
            ('self_check', 'self_check-absent', lambda r: r['after']['pull']['body']['data']['repository']['pullRequest'].update(isDraft=True)),
            ('self_check', 'self_check-absent', lambda r: r['dispatch']['groups'][0].update(pass_at='1970-01-01T00:01:00Z')),
            ('self_check', 'self_check-absent', lambda r: r['operation']['request'].update(sha=BASE)),
            ('self_check', 'transport', lambda r: r[f'GET /repos/{REPO}/pulls/1']['body']['merged_by'].update(login='other')),
            ('rules restore', 'transport', lambda r: r[f'GET /repos/{REPO}/rulesets/87']['body'].update(enforcement='disabled')),
            ('queue', 'queue-after', lambda r: r['body']['data']['repository']['mergeQueue']['entries']['nodes'].pop()),
            ('delivery bot/status', 'delivery-bot-status', lambda r: r['body'].update(guid='different')),
            ('self_check', 'self_check-absent', lambda r: r['before']['applicable_rulesets'][0]['body']['bypass_actors'].append(
                {'actor_id': 20, 'actor_type': 'Integration', 'bypass_mode': 'always'})),
            ('self_check', 'self_check-absent', lambda r: r['before']['rules']['body'][1]['parameters'].update(
                strict_required_status_checks_policy=True)),
            ('self_check', 'self_check-absent', lambda r: r['before']['rules']['body'][0].update(type='unfamiliar_rule')),
            ('self_check', 'transport', lambda r: r[f'GET /repos/{REPO}/check-runs/12']['body']['app'].update(id=123)),
            ('self_check', 'transport', lambda r: r[f'GET /repos/{REPO}/pulls/1']['body'].update(merged_at='1970-01-01T00:00:16Z')),
            ('two_member', 'two_member-staging', lambda r: r['dispatch']['journal'][1].update(confirmed_at='1970-01-01T00:05:20Z')),
            ('review', 'review-changes', lambda r: r['before']['review_permissions']['writer']['body'].update(permission='read')),
            ('fresh_base', 'fresh_base-stale', lambda r: r['dispatch']['groups'][0]['left_out'][0].update(fact='rank')),
            ('queue', 'queue-second', lambda r: r['dispatch']['decisions'][0].update(holders=[])),
            ('queue', 'queue-after', lambda r: r.update(at=22)),
            ('queue', 'queue-winner', lambda r: r['operation']['body']['data']['enqueuePullRequest']['mergeQueueEntry']['enqueuer'].update(
                login='other[bot]')),
            ('delivery native/status', 'delivery-native-status', lambda r: r['app']['body'].update(id=999)),
            ('delivery native/status', 'effect-native-status', lambda r: r.update(deployment_id='fixture-bot')),
            ('self_check', 'transport', lambda r: r[f'GET /repos/{REPO}/actions/runs/901']['body'].update(
                path='.github/workflows/unrelated.yaml')),
            ('self_check', 'transport', lambda r: r[f'GET /repos/{REPO}/actions/runs/901']['body'].update(run_attempt=2)),
            ('self_check', 'transport', lambda r: r[f'GET /repos/{REPO}/actions/runs/901']['body']['triggering_actor'].update(
                login='other[bot]')),
            ('candidate', 'transport', lambda r: r['GET /apps/merger'].update(status=404)),
            ('candidate', 'transport', lambda r: r['GET /apps/merger'].pop('request_id')),
            ('self_check', 'self_check-absent', lambda r: r['after_attempt_policy']['applicable_rulesets'][0]['body'].update(
                updated_at='1970-01-01T00:00:04Z')),
            ('two_member', 'two_member-reread-15', lambda r: r.update(read_at='1970-01-01T00:00:17Z')),
            ('rules restore', 'rules_restored', lambda r: r['classic']['main'].update(status=200)),
        ):
            with self.subTest(section=section, name=name):
                def fault(root):
                    path = root / (name + '.json')
                    record = json.loads(path.read_text())
                    mutate(record)
                    path.write_text(json.dumps(record))
                result = self.run_probe(good_record(), fault, live=True)
                self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
                self.assertIn(f'UNKNOWN {section}:', result.stderr)

    def test_declared_bypass_does_not_allow_the_candidate_merge_app(self):
        def bypass(root):
            actor = {'actor_id': 23, 'actor_type': 'Integration', 'bypass_mode': 'always'}
            manifest = root / 'candidate.json'
            data = json.loads(manifest.read_text())
            data['rules']['main']['bypass_actors'] = [actor]
            manifest.write_text(json.dumps(data))
            for label in ('self_check-absent', 'self_check-tested'):
                path = root / (label + '.json')
                raw = json.loads(path.read_text())
                for bracket in ('before', 'after'):
                    raw[bracket]['applicable_rulesets'][0]['body']['bypass_actors'] = [actor]
                path.write_text(json.dumps(raw))
        result = self.run_probe(good_record(), bypass, live=True)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn('UNKNOWN self_check: an applicable ruleset grants bypass to a candidate App', result.stderr)

    def test_capture_refuses_an_app_other_than_the_authorized_one(self):
        def wrong_app(root):
            path = root / 'delivery-bot-status.json'
            record = json.loads(path.read_text())
            record['app']['body']['id'] = 999
            path.write_text(json.dumps(record))
        result = self.run_probe(good_record(), wrong_app, live=True)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn('UNKNOWN webhook credential does not belong to the authorized App', result.stderr)

    def test_delivery_cannot_be_reused_under_another_route(self):
        def relabel(root):
            candidate = root / 'candidate.json'
            manifest = json.loads(candidate.read_text())
            manifest['routes']['native']['app_id'] = manifest['routes']['bot']['app_id']
            candidate.write_text(json.dumps(manifest))
            index = root / 'evidence.json'
            evidence = json.loads(index.read_text())
            evidence['deployments']['native']['app_id'] = manifest['routes']['native']['app_id']
            old = evidence['routes']['bot']['status']['consumed']
            other = evidence['routes']['native']['status']['consumed']
            other.update(guid=old['guid'])
            index.write_text(json.dumps(evidence))
            capture = json.loads((root / f'{old["capture"]}.json').read_text())
            capture['source'] = other['source']
            (root / f'{other["capture"]}.json').write_text(json.dumps(capture))
            effect = json.loads((root / f'{old["effect_capture"]}.json').read_text())
            effect['deployment_id'] = manifest['routes']['native']['deployment_id']
            (root / f'{other["effect_capture"]}.json').write_text(json.dumps(effect))
        result = self.run_probe(good_record(), relabel, live=True)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn('UNKNOWN delivery native/status: GitHub delivery already used', result.stderr)

    def test_claimed_actor_id_cannot_hide_the_merge_apps_bypass(self):
        def wrong_actor_id(root):
            actor = {'actor_id': 23, 'actor_type': 'Integration', 'bypass_mode': 'always'}
            manifest = root / 'candidate.json'
            data = json.loads(manifest.read_text())
            data['actor_app_ids']['merge'] = 99
            for rule in data['rules'].values():
                rule['bypass_actors'] = [actor]
            manifest.write_text(json.dumps(data))
            index = root / 'evidence.json'
            evidence = json.loads(index.read_text())
            for deployment in evidence['deployments'].values():
                deployment['actor_app_ids']['merge'] = 99
            index.write_text(json.dumps(evidence))
            for path in root.glob('*.json'):
                raw = json.loads(path.read_text())
                if 'before' not in raw or not isinstance(raw['before'], dict) or 'applicable_rulesets' not in raw['before']:
                    continue
                for bracket in ('before', 'after'):
                    raw[bracket]['applicable_rulesets'][0]['body']['bypass_actors'] = [actor]
                if 'after_attempt_policy' in raw:
                    raw['after_attempt_policy']['applicable_rulesets'][0]['body']['bypass_actors'] = [actor]
                path.write_text(json.dumps(raw))
        result = self.run_probe(good_record(), wrong_actor_id, live=True)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn('UNKNOWN candidate: GitHub App identity does not match merge', result.stderr)

    def test_the_attempt_credential_does_not_need_to_read_bypass_actors(self):
        result = self.run_probe(good_record(), live=True, attempt=True)
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_both_group_members_are_read_before_landing(self):
        result = self.run_probe(good_record(), live=True)
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_independent_policy_controls(self):
        def pinned_failure(record):
            bad = record['arms']['wrong_app']['blocked']
            bad['checks'].append({'name': 'ci-ok', 'app': {'id': 10}, 'status': 'completed',
                                  'conclusion': 'failure', 'head_sha': bad['head'], 'id': 39})

        def second_passing(record):
            for key in ('second', 'second_attempt'):
                next(c for c in record['arms']['queue'][key]['checks']
                     if c['name'] == 'merge-window')['conclusion'] = 'success'

        for section, fault, patch in (
            ('wrong_app', 'also has pinned failure', pinned_failure),
            ('queue', 'second head has passing window check', second_passing),
            ('queue', 'second attempt absent', lambda d: d['arms']['queue'].pop('second_attempt')),
            ('queue', 'second enqueue succeeds', lambda d: d['arms']['queue']['second_attempt']['operation'].update(
                body={'data': {'enqueuePullRequest': {'mergeQueueEntry': {'id': 'extra'}}}})),
            ('review', 'changes refusal is only approval count', lambda d: d['arms']['review']['changes']['operation']['body'].update(
                message='At least 1 approving review is required.')),
            ('fresh_base', 'stale head is independently unread', lambda d: d['arms']['fresh_base']['stale'].update(mergeable='UNKNOWN')),
        ):
            with self.subTest(fault=fault):
                self.reject(fault, section, patch)


if __name__ == '__main__':
    unittest.main(verbosity=2)
