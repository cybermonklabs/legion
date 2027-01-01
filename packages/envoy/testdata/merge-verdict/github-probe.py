#!/usr/bin/env python3
"""Judge GitHub and candidate receipts without treating a missing fact as a pass."""
import argparse
import json
from pathlib import Path
import re
import sys

SHA = re.compile('[0-9a-f]{40}\\Z')
DIGEST = re.compile('sha256:[0-9a-f]{64}\\Z')
REPO = re.compile('[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+\\Z')
GOOD = {'success', 'neutral', 'skipped'}
EVENTS = ('status', 'repository_ruleset')
PROFILES = ('legion', 'queue')
LEGION_APP = 5341240
WINDOW_APP = 5341305
# The rules of required-set's profile cutover: ci stays required beside Dispatch's two checks.
LEGION_CHECKS = {'ci', 'merge-bot', 'merge-window'}
LEGION_RULES = f'ci, merge-bot from App {LEGION_APP} and merge-window from App {WINDOW_APP}, and no other check'
QUEUE_NOT_APPLICABLE = f'the profile legion holds no merge queue: the bot merges, and main requires {LEGION_RULES}'


class Unknown(ValueError):
    pass


def need(ok, why):
    if not ok:
        raise Unknown(why)


def text(value):
    return isinstance(value, str) and bool(value.strip())


def ident(value):
    return type(value) is int and value > 0


def oid(value):
    return isinstance(value, str) and bool(SHA.fullmatch(value))


def read_json(path):
    return json.loads(path.read_text(encoding='utf-8'))


def matched(a, b, *changed):
    fields = {'number', 'head', 'base', 'target', 'rules', 'reviewDecision', 'mergeable', 'draft'}
    need(all(a[k] == b[k] for k in fields.difference(changed)), 'head, base, rules or another independent input changed')


def checks(p, name):
    return [c for c in p['checks'] if c['name'] == name]


def passed(p, name):
    app = p['rules']['checks'][name]
    matching = [c for c in checks(p, name) if c['app']['id'] == app]
    if not matching:
        return False
    latest = max(matching, key=lambda c: c['id'])
    return latest['status'] == 'completed' and latest['conclusion'] in GOOD


def same_checks(a, b, excluded=()):
    def facts(p):
        return sorted((c['name'], c['app']['id'], c['status'], c['conclusion'] or '')
                      for c in p['checks'] if c['name'] not in excluded)
    need(facts(a) == facts(b), 'an unrelated check changed')


class Probe:
    def __init__(self, repo, candidate, evidence, live, profile):
        need(profile in PROFILES, f'the profile is legion or queue, not {profile!r}')
        self.repo, self.candidate, self.evidence, self.live, self.profile = repo, candidate, evidence, live, profile
        self.request_ids = set()
        self.delivery_ids = set()
        self.deliveries = 0
        self.not_applicable = {}

    def bind(self):
        c, e = self.candidate, self.evidence
        need(e.get('profile') == self.profile, f'the evidence does not record the profile {self.profile}')
        need(REPO.fullmatch(self.repo) and c['repository'] == e['repository'] == self.repo
             and ident(c['repository_id']) and text(c['authorization']), 'repository not pinned to authorization')
        need(oid(c['commit']) and c['commit'] == e['commit'] and c['images'] == e['images']
             and set(c['images']) == {'dispatch', 'listener', 'window'}
             and all(DIGEST.fullmatch(x) for x in c['images'].values()), 'candidate commit or images do not match')
        queue = self.profile == 'queue'
        actors = {'read', 'stage', 'post', 'merge'} | ({'enqueue'} if queue else set())
        need(c['actors'] == e['actors'] and set(c['actors']) == actors
             and all(map(text, c['actors'].values())), 'candidate identities do not match')
        if queue:
            need({'bot', 'native'} <= c['routes'].keys(), 'both bot and native queue routes are required')
        else:
            need('bot' in c['routes'], 'the bot route is required')
            need((c.get('actor_app_ids') or {}).get('post') == LEGION_APP,
                 f'the profile legion posts merge-bot as App {LEGION_APP}, and the candidate pins its posting identity to another App')
        for r in c['routes'].values():
            need(text(r['source']) and ident(r['app_id']) and text(r['deployment_id']) and r['role'] in c['images'],
                 'route has no authorized App, deployment or image')
        self.live.bind(e)

    def restore(self):
        self.live.restore(self.evidence)

    def phase(self, p, admitted, *, stale=False):
        p.update(self.live.phase(p))
        need(ident(p['number']) and oid(p['head']) and oid(p['base']) and ident(p['at']), 'missing head/base observation')
        profile = p.get('profile', p['target'] if p['target'] in self.candidate['rules'] else 'main')
        need(p['rules'] == self.candidate['rules'][profile], 'effective rules do not match the intended profile')
        rules = p['rules']
        need(type(rules['approvals']) is int and rules['approvals'] >= 0 and type(rules['codeowners']) is bool
             and type(rules['queue']) is bool, 'review/queue policy missing')
        own = 'merge-window' if rules['queue'] else 'merge-bot'
        if self.profile == 'legion':
            pinned = rules['checks']
            need(not rules['queue'] and set(pinned) == LEGION_CHECKS and ident(pinned['ci'])
                 and pinned['merge-bot'] == LEGION_APP and pinned['merge-window'] == WINDOW_APP
                 and (self.candidate.get('actor_app_ids') or {}).get('post') == LEGION_APP,
                 f'the profile legion requires {LEGION_RULES}, merge-bot posted by App {LEGION_APP}, and no merge queue')
        else:
            need(own in rules['checks'] and len(rules['checks']) >= 2
                 and all(map(ident, rules['checks'].values())), 'required check identities missing')
        need(type(p['draft']) is bool and p['mergeable'] in ('MERGEABLE', 'CONFLICTING', 'UNKNOWN')
             and p['reviewDecision'] in (None, 'APPROVED', 'REVIEW_REQUIRED', 'CHANGES_REQUESTED'), 'unread GitHub inputs')
        for check in p['checks']:
            need(ident(check['id']) and check['head_sha'] == p['head'] and ident(check['app']['id']),
                 'incomplete check receipt or check at a different head')
        need(len({c['id'] for c in p['checks']}) == len(p['checks']), 'duplicate check receipt')
        d = p['decision']
        route = 'native' if rules['queue'] else 'bot'
        need(d['route'] == route and d['repo'] == self.repo and d['number'] == p['number'] and d['head'] == p['head']
             and oid(d['base']) and (d['base'] != p['base'] if stale else d['base'] == p['base'])
             and d['image'] == self.candidate['images'][self.candidate['routes'][route]['role']]
             and text(d['source']), 'candidate verdict not bound to this pull request, head, base or image')
        if route == 'bot':
            need(type(d['admitted']) is bool and (admitted is None or d['admitted'] == admitted), 'wrong readiness decision')
        if p['reviewDecision'] is None:
            need(d.get('owner_approved') is not True, 'null review decision counted as code-owner approval')
        return p

    def positive(self, p, *, own=False, zero=False):
        self.phase(p, None if zero else True)
        expected = None if zero else 'APPROVED'
        need(p['reviewDecision'] == expected and (p['rules']['approvals'] == 0 if zero else p['rules']['approvals'] > 0),
             'review does not match the intended approval count')
        need(not p['draft'] and p['mergeable'] == 'MERGEABLE', 'positive control is not open and mergeable')
        self.required(p, own=own)
        return p

    def required(self, p, *, own, except_name=None):
        omit = 'merge-window' if p['rules']['queue'] else 'merge-bot'
        need(all(passed(p, name) for name in p['rules']['checks']
                 if name != except_name and (own or name != omit)), 'another required check did not pass from its pinned App')

    def receipt(self, r, method, path, actor):
        req = r['request_id']
        need(text(req) and req not in self.request_ids, 'missing or reused GitHub request ID')
        need(r['method'] == method and r['path'] == path and r['actor'] == self.candidate['actors'][actor]
             and ident(r['at']) and isinstance(r['body'], dict) and not r.get('synthetic'),
             'not a GitHub request made by the intended identity')
        self.request_ids.add(req)

    def merge(self, p, reason=None, *, direct=True, expected_base=None):
        r = p['operation']
        self.receipt(r, 'PUT', f'/repos/{self.repo}/pulls/{p["number"]}/merge', 'merge')
        need(r['at'] >= p['at'] and r['request'] == {'sha': p['head'], 'merge_method': 'squash'},
             'merge request was not pinned to the tested head')
        if direct:
            self.live.direct(p)
        if reason:
            message = r['body']['message']
            need(r['status'] in (405, 409, 422) and r['body'].get('merged') is not True
                 and re.search(reason, message, re.I) and not re.search('permission|bad credentials|not accessible|not authori[sz]ed|rate limit', message, re.I),
                 'not a terminal GitHub refusal for the intended rule')
        else:
            body = r['body']
            need(r['status'] == 200 and body['merged'] is True and oid(body['sha']), 'no terminal squash receipt')
            commit = self.live.merged(p, body['sha'])
            need(commit['parents'] == [p['base'] if expected_base is None else expected_base]
                 and oid(commit['tree']), 'squash used another base')
            p['commit'] = commit
        return r

    def stage(self, s, members, operations):
        need(text(s['id']) and oid(s['head']) and oid(s['tree']) and s['base'] == members[0]['base']
             and s['members'] == [{k: p[k] for k in ('number', 'head')} for p in members], 'staging used other members or base')
        need(ident(s['started']) and 0 < s['passed'] - s['started'] <= 300, 'staging did not pass inside five minutes')
        need(ident(s['run']['id']), 'missing GitHub staging run ID')
        need(len(s['posts']) == len(members) == len(operations), 'missing tested-head success publication')
        for post, member, op in zip(s['posts'], members, operations):
            need(not checks(member, 'merge-bot'), 'staged member must have a pre-post head observation')
            need(post['number'] == member['number'] and post['head'] == member['head']
                 and post['actor'] == self.candidate['actors']['post'] and s['passed'] <= post['at'] <= op['at'],
                 'success was not published on the tested head between staging and merge')
        self.live.stage(s, members, operations)

    def self_check(self, a):
        before = self.positive(a['absent'])
        after = self.positive(a['tested'])
        matched(before, after)
        same_checks(before, after, ('merge-bot',))
        need(not checks(before, 'merge-bot'), 'head was not untouched')
        no = self.merge(before, r'required status check ["\']?merge-bot["\']? is expected')
        yes = self.merge(after, direct=False)
        s = a['staging']
        self.stage(s, [after], [yes])
        need(no['at'] < s['started'] and s['tree'] == after['commit']['tree'], 'untested denial or tested final tree is missing')

    def check_denial(self, a, wrong_app):
        if self.profile == 'legion':
            return self.legion_denial(a, wrong_app)
        good = self.positive(a['before'], own=True)
        bad = self.phase(a['blocked'], False)
        decision = bad['decision']
        need(decision['reason'] == 'ci_ok_not_passed'
             or decision['reason'] == 'check_not_passed' and decision['check'] == 'ci-ok',
             'candidate excluded the head for a different reason than the required check')
        matched(good, bad)
        same_checks(good, bad, ('ci-ok',))
        self.required(bad, own=True, except_name='ci-ok')
        seen = checks(bad, 'ci-ok')
        if wrong_app:
            need(all(c['app']['id'] != bad['rules']['checks']['ci-ok'] for c in seen),
                 'a ci-ok from the pinned App also stands')
            need(not passed(bad, 'ci-ok') and any(c['app']['id'] != bad['rules']['checks']['ci-ok']
                 and c['status'] == 'completed' and c['conclusion'] == 'success' for c in seen),
                 'wrong-App check did not have a passing outcome')
        else:
            need(not seen, 'ordinary check is not missing')
        no = self.merge(bad, r'required status check ["\']?ci-ok["\']?')
        yes = self.merge(good)
        need(no['at'] < yes['at'], 'matching successful merge did not follow the refusal')

    def legion_denial(self, a, wrong_app):
        good = self.positive(a['before'], own=True)
        if wrong_app:
            bad = self.phase(a['blocked'], None)
            matched(good, bad)
            same_checks(good, bad, ('merge-bot',))
            self.required(bad, own=False)
            app = bad['rules']['checks']['merge-bot']
            seen = checks(bad, 'merge-bot')
            need(all(c['app']['id'] != app for c in seen), 'a merge-bot from the pinned App also stands')
            need(any(c['app']['id'] != app and c['status'] == 'completed' and c['conclusion'] == 'success' for c in seen),
                 'wrong-App merge-bot did not have a passing outcome')
            no = self.merge(bad, r'required status check ["\']?merge-bot["\']?')
        else:
            bad = self.phase(a['blocked'], False)
            need(bad['decision']['reason'] == 'not_approved', 'candidate excluded the head for a reason other than review')
            need(bad['reviewDecision'] == 'REVIEW_REQUIRED', 'GitHub did not report the unmet required review')
            matched(good, bad, 'reviewDecision')
            same_checks(good, bad)
            self.required(bad, own=True)
            no = self.merge(bad, r'approving review|approval')
        yes = self.merge(good)
        need(no['at'] < yes['at'], 'matching successful merge did not follow the refusal')

    def review(self, a):
        good = self.positive(a['before'], own=True)
        times = []
        for key, state in (('required', 'REVIEW_REQUIRED'), ('changes', 'CHANGES_REQUESTED')):
            p = self.phase(a[key], False)
            need(p['decision']['reason'] == 'not_approved', 'candidate excluded the head for a reason other than review')
            matched(good, p, 'reviewDecision')
            same_checks(good, p)
            need(p['reviewDecision'] == state, 'GitHub did not report the review control')
            if key == 'required':
                reason = r'approving review|approval'
            else:
                self.live.standing_approvals(p)
                reason = r'changes (?:have been )?requested|requested changes'
            times.append(self.merge(p, reason)['at'])
        approved = self.positive(a['approved'], own=True)
        matched(good, approved)
        same_checks(good, approved)
        final = self.merge(approved)
        need(good['at'] < times[0] < times[1] < final['at'], 'review transitions out of order')

    def optional(self, a):
        before, after = (self.positive(a[key], own=True) for key in ('before', 'after'))
        matched(before, after)
        same_checks(before, after, ('optional',))
        need(not checks(before, 'optional') and 'optional' not in after['rules']['checks']
             and any(c['status'] == 'completed' and c['conclusion'] == 'failure' for c in checks(after, 'optional')),
             'no new failed optional check')
        self.merge(after)

    def disabled(self, a, key, value, reason, *, advances_base=False):
        before = self.positive(a['before'], own=True)
        after = self.phase(a['blocked'], False)
        need(after['decision']['reason'] == ('not_mergeable' if advances_base else 'draft'),
             'candidate exclusion did not report the intended conflict or draft')
        if advances_base:
            # With the same head and base commits the trees cannot acquire a new conflict.
            matched(before, after, key, 'base')
            need(before['base'] != after['base'], 'conflict control must advance the target base')
        else:
            matched(before, after, key)
        same_checks(before, after)
        need(after[key] == value, 'GitHub did not report the intended blocking fact')
        self.merge(after, reason)

    def fresh_base(self, a):
        before, stale, fresh = self.positive(a['before']), self.phase(a['stale'], False, stale=True), self.positive(a['fresh'])
        need(stale['decision']['reason'] == 'fact_not_read' and stale['decision']['fact'] == 'state',
             'candidate did not report the stale head/base state as unread')
        matched(before, fresh, 'base')
        matched(before, stale, 'base')
        same_checks(before, stale)
        same_checks(before, fresh)
        need(before['base'] != fresh['base'] == stale['base'] and stale['decision']['base'] == before['base']
             and before['at'] < stale['at'] < fresh['at'], 'no refusal of the old base followed by exact fresh admission')

    def codeowner(self, a):
        before, after, unowned = (self.positive(a[k], own=True, zero=True) for k in ('owned_before', 'owned_after', 'unowned'))
        matched(before, after)
        same_checks(before, after)
        need(unowned['head'] != after['head'] and unowned['number'] != after['number']
             and unowned['rules'] == after['rules'] and after['rules']['codeowners'] is True,
             'missing matched owned and unowned diffs under zero approvals')
        owner = a['owner_review']
        need(ident(owner['id']) and owner['state'] == 'APPROVED' and owner['commit_id'] == after['head']
             and a['unowned_reviews'] == [], 'missing owner approval or an unowned head with a review')
        no = self.merge(before, r'code[ -]?owners?')
        yes = self.merge(after)
        self.merge(unowned)
        need(no['at'] < yes['at'], 'owner-approved merge did not follow GitHub refusal')
        self.live.codeowner(a)

    def enqueue(self, p, *, refused):
        r = p['operation']
        self.receipt(r, 'POST', '/graphql', 'enqueue')
        need(r['status'] == 200 and r['request'] == {'head': p['head'], 'pullRequestId': p['node_id']}
             and text(p['node_id']) and r['at'] >= p['at'], 'enqueue did not target this exact head')
        self.live.direct(p)
        response = r['body']
        if refused:
            errors = response['errors']
            need(not (response.get('data') or {}).get('enqueuePullRequest')
                 and len(errors) == 1 and errors[0]['type'] == 'UNPROCESSABLE'
                 and errors[0]['path'] == ['enqueuePullRequest']
                 and re.search(r'required status check ["\']?merge-window["\']?', errors[0]['message'], re.I),
                 'no terminal enqueue refusal for the failed window check')
            return None
        entry = response['data']['enqueuePullRequest']['mergeQueueEntry']
        need(text(entry['id']) and entry['enqueuer']['login'] == self.candidate['actors']['enqueue']
             and not response.get('errors'), 'no terminal queue entry from the intended enqueuer')
        return entry['id']

    def queue(self, a):
        p1, p2 = (self.positive(a[key]) for key in ('first', 'second'))
        winner = self.positive(a['winner'], own=True)
        second_attempt = self.positive(a['second_attempt'])
        matched(p2, second_attempt)
        same_checks(p2, second_attempt)
        matched(p1, winner)
        matched(p1, p2, 'head', 'number')
        same_checks(p1, winner, ('merge-window',))
        need(p1['number'] != p2['number'] and p1['head'] != p2['head'] and p1['rules']['queue'] is True
             and p1['decision']['slot'] is True and winner['decision']['slot'] is True
             and all(p['decision']['slot'] is False and {'number': winner['number'], 'head': winner['head']}
                     in p['decision']['holders'] and not passed(p, 'merge-window') for p in (p2, second_attempt))
             and any(c['status'] == 'completed' and c['conclusion'] == 'failure'
                     and c['app']['id'] == p1['rules']['checks']['merge-window'] for c in checks(p1, 'merge-window'))
             and not passed(p1, 'merge-window'), 'no recovery from the failed window check or two candidates got a slot')
        self.enqueue(p1, refused=True)
        entry = self.enqueue(winner, refused=False)
        self.enqueue(second_attempt, refused=True)
        need(p1['operation']['at'] < winner['operation']['at'] < second_attempt['operation']['at'],
             'enqueue requests did not exercise the free place in order')
        before, after, cap = self.live.queue(a)
        need(ident(cap) and len(before) == cap - 1 and len(before) > 0 and len(after) == cap
             and after == before + [{'id': entry, 'number': winner['number'], 'head': winner['head']}]
             and len({x['id'] for x in after}) == cap and len({x['number'] for x in after}) == cap
             and all(text(x['id']) and ident(x['number']) and oid(x['head']) and x['number'] != p2['number'] for x in after),
             'not exactly one free place filled with retained entries unchanged')

    def group(self, a, stack):
        one, two = [self.positive(p) for p in a['members']]
        s = a['staging']
        need(one['number'] != two['number'] and one['head'] != two['head'], 'staging does not cover two exact heads')
        if stack:
            r, terminal = (self.live.operation(a[key]) for key in ('request_capture', 'terminal_capture'))
            endpoint = f'/repos/{self.repo}/pulls/{two["number"]}/merge-async'
            self.receipt(r, 'PUT', endpoint, 'merge')
            request = r['body']['uuid']
            need(text(request) and r['status'] == 202 and r['request'] == {'sha': two['head'], 'merge_method': 'squash'},
                 'stack request was not accepted at the pinned top head')
            self.receipt(terminal, 'GET', f'{endpoint}/{request}', 'merge')
            need(two['base'] == one['head'] and two['target'] != one['target']
                 and terminal['status'] == 200 and terminal['at'] > r['at'] and terminal['body']['status'] == 'merged'
                 and oid(terminal['body']['details']['sha']), 'stack lacks an exact-base terminal merge')
            first = self.live.merged(one)
            last = self.live.merged(two, terminal['body']['details']['sha'])
            one['commit'], two['commit'] = first, last
            operations = [r, r]
        else:
            need(two['target'] == one['target'] and one['base'] == two['base'] == s['base'],
                 'group members were not observed at the same base before landing')
            first_op = self.merge(one, direct=False)
            first = one['commit']
            last_op = self.merge(two, direct=False, expected_base=first['sha'])
            last = two['commit']
            need(max(one['at'], two['at']) <= first['merged_at'] <= last['merged_at'],
                 'the pre-landing observations or merge times were out of order')
            operations = [first_op, last_op]
        self.stage(s, [one, two], operations)
        need(oid(first['sha']) and oid(last['sha']) and first['sha'] != last['sha']
             and first['parents'] == [one['base']] and last['parents'] == [first['sha']] and last['tree'] == s['tree'],
             'the two squashes did not leave the tested tree')

    def delivery(self, route, kind):
        spec = self.candidate['routes'][route]
        r = self.evidence['routes'][route][kind]
        c = r['consumed']
        g = self.live.delivery_receipt(route, c)
        payload = g['request']['payload']
        repo = payload['repository']
        need(ident(g['id']) and text(g['guid']) and g['event'] == kind
             and type(g['status_code']) is int and 200 <= g['status_code'] < 300
             and not g.get('synthetic') and not c.get('synthetic') and repo['id'] == self.candidate['repository_id']
             and repo['full_name'] == c['repository'] == self.repo and c['guid'] == g['guid'] and c['event'] == kind
             and c['source'] == spec['source'] and c['route'] == route and c['image'] == self.candidate['images'][spec['role']],
             'missing or unmatched real route delivery')
        key = self.live.delivery_effect(kind, g, c)
        need(key not in self.delivery_ids, 'GitHub delivery already used for this effect')
        self.delivery_ids.add(key)
        self.deliveries += 1

    def run(self):
        arms = {
            'self_check': self.self_check,
            'ordinary': lambda a: self.check_denial(a, False),
            'wrong_app': lambda a: self.check_denial(a, True),
            'review': self.review,
            'optional': self.optional,
            'draft': lambda a: self.disabled(a, 'draft', True, r'\bdraft\b'),
            'conflict': lambda a: self.disabled(a, 'mergeable', 'CONFLICTING', r'conflict|not mergeable', advances_base=True),
            'fresh_base': self.fresh_base,
            'codeowner': self.codeowner,
            'queue': self.queue,
            'two_member': lambda a: self.group(a, False),
            'stack': lambda a: self.group(a, True),
        }
        if self.profile == 'legion':
            del arms['queue']
            self.not_applicable['queue'] = QUEUE_NOT_APPLICABLE
        verify('candidate', self.bind)
        verify('rules restore', self.restore)
        for name, check in arms.items():
            verify(name, lambda: check(self.evidence['arms'][name]))
        for route in self.candidate['routes']:
            for kind in EVENTS:
                verify(f'delivery {route}/{kind}', lambda: self.delivery(route, kind))
        return len(arms), self.deliveries


def verify(section, action):
    try:
        return action()
    except (KeyError, TypeError, ValueError, OSError, AttributeError) as exc:
        raise Unknown(f'{section}: {exc}') from None


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--repo', required=True)
    parser.add_argument('--candidate', required=True, type=Path, help='authorized repository and main-built candidate manifest')
    parser.add_argument('--record', required=True, type=Path, help='directory for GitHub and Dispatch evidence')
    parser.add_argument('--profile', choices=PROFILES,
                        help="the rules judged: legion (ci, merge-bot and merge-window, each from its App, and no merge "
                             "queue) or queue (the bot's and the native queue's routes); required to judge")
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument('--fixture', action='store_true', help='test the judge offline; never reports a live pass')
    mode.add_argument('--capture', metavar='LABEL', help='save a named live observation')
    parser.add_argument('--pull', type=int)
    parser.add_argument('--route')
    parser.add_argument('--attempt', choices=['merge', 'enqueue'], help='send a protected operation during capture')
    capture_kind = parser.add_mutually_exclusive_group()
    capture_kind.add_argument('--queue-snapshot', action='store_true', help='save the current complete native queue')
    capture_kind.add_argument('--delivery', type=int, help='save an actual GitHub App webhook delivery by ID')
    args = parser.parse_args()
    if not args.capture and any((args.pull, args.route, args.attempt, args.queue_snapshot, args.delivery)):
        parser.error('capture options require --capture')
    if args.attempt and (not args.pull or not args.route):
        parser.error('--attempt requires --pull and --route')
    if (args.queue_snapshot or args.delivery) and (args.pull or args.attempt):
        parser.error('queue and delivery captures cannot send protected operations or read a pull request')
    if not args.capture and not args.profile:
        parser.error('judging requires --profile legion or --profile queue')
    try:
        c = read_json(args.candidate)
        from github_probe_live import Live
        transport = read_json(args.record / 'transport.json') if args.fixture else None
        if args.fixture:
            need(isinstance(transport, dict), 'fixture transport must be a JSON object')
        live = Live(args.repo, c, args.record, need, transport=transport)
        if args.capture:
            live.capture(args.capture, args.pull, args.route, args.attempt,
                         queue=args.queue_snapshot, delivery=args.delivery)
            return 0
        evidence = read_json(args.record / 'evidence.json')
        probe = Probe(args.repo, c, evidence, live, args.profile)
        arms, events = probe.run()
    except (KeyError, TypeError, ValueError, OSError, AttributeError) as exc:
        print(f'UNKNOWN {exc}', file=sys.stderr)
        return 1
    scope = 'fixture ' if args.fixture else ''
    print(f'PASS {scope}c-github-verdict-live on the profile {args.profile}: {arms} arms, {events} deliveries')
    for name, reason in probe.not_applicable.items():
        print(f'{name}: not applicable on the profile {args.profile}: {reason}')
    if not args.fixture:
        print('This does not authorize an apply or prove owner-filtered holders or slots where reviewDecision is null.')
    return 0


if __name__ == '__main__':
    sys.exit(main())
