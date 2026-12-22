"""Build API-shaped recordings for the offline probe (never issues a request)."""
from datetime import datetime, timezone
import json


def iso(seconds):
    return datetime.fromtimestamp(seconds, timezone.utc).isoformat()


def rule_rows(rule):
    rows = [
        {'type': 'pull_request', 'parameters': {'required_approving_review_count': rule['approvals'],
                                                'require_code_owner_review': rule['codeowners']}},
        {'type': 'required_status_checks', 'parameters': {
            'strict_required_status_checks_policy': False, 'required_status_checks': [
                {'context': name, 'integration_id': app} for name, app in rule['checks'].items()]}},
    ]
    if rule['queue']:
        rows.append({'type': 'merge_queue', 'parameters': {'merge_method': 'SQUASH'}})
    return rows


class Fixture:
    def __init__(self, root, candidate, evidence):
        self.root = root
        self.candidate = candidate
        self.repo = candidate['repository']
        self.repo_path = f'/repos/{self.repo}'
        self.evidence = evidence
        self.responses = {}
        self.sequence = 0

    def save(self, label, value):
        (self.root / f'{label}.json').write_text(json.dumps(value), encoding='utf-8')
        return label

    def answer(self, path, body, method='GET', status=200):
        self.sequence += 1
        return {'request_id': f'raw-{self.sequence}', 'method': method, 'path': path,
                'status': status, 'body': body, 'at': 1}

    def get(self, path, body):
        self.responses[f'GET {path}'] = self.answer(path, body)

    def phase(self, p, label):
        repo, path, number, head, base = self.repo, self.repo_path, p['number'], p['head'], p['base']
        rules = [dict(r, ruleset_id=88, ruleset_source_type='Repository', ruleset_source=repo)
                 for r in rule_rows(p['rules'])]
        pull = {'id': p.get('node_id', f'PR_{number}'), 'number': number, 'state': 'OPEN', 'headRefOid': head,
                'baseRefName': p['target'], 'baseRef': {'target': {'oid': base}},
                'isDraft': p['draft'], 'reviewDecision': p['reviewDecision'], 'mergeable': p['mergeable'],
                'potentialMergeCommit': {'parents': {'nodes': [{'oid': base}, {'oid': head}]}}}
        github = {'data': {'repository': {'nameWithOwner': repo, 'pullRequest': pull}}}
        snapshot = {'pull': self.answer('/graphql', github, 'POST'),
                    'pull_again': self.answer('/graphql', github, 'POST'),
                    'captures_at': p['at'] - 1, 'completed_at': p['at'] + 1,
                    'rules': self.answer(f'{path}/rules/branches/{p["target"]}', rules),
                    'classic_protection': self.answer(f'{path}/branches/{p["target"]}/protection',
                                                      {'message': 'Branch not protected'}, status=404),
                    'applicable_rulesets': [self.answer(f'{path}/rulesets/88',
                                                        {'id': 88, 'updated_at': iso(1), 'bypass_actors': []})],
                    'check_runs': self.answer(f'{path}/commits/{head}/check-runs?filter=all&per_page=100',
                                              {'total_count': len(p['checks']), 'check_runs': p['checks']}),
                    'statuses': self.answer(f'{path}/commits/{head}/status?per_page=100',
                                            {'sha': head, 'total_count': 0, 'statuses': []})}
        reviews = []
        permissions = {}
        if p['reviewDecision'] == 'CHANGES_REQUESTED':
            reviews = [{'id': 61, 'state': 'APPROVED', 'commit_id': head,
                        'submitted_at': iso(18), 'user': {'login': 'writer'}},
                       {'id': 62, 'state': 'CHANGES_REQUESTED', 'commit_id': head,
                        'submitted_at': iso(20), 'user': {'login': 'reviewer'}}]
            permissions['writer'] = self.answer(f'{path}/collaborators/writer/permission',
                                                 {'permission': 'write', 'user': {'login': 'writer'}})
        snapshot['reviews'] = self.answer(f'{path}/pulls/{number}/reviews?per_page=100', reviews)
        snapshot['review_permissions'] = permissions
        d = p['decision']
        decision = dict(number=d['number'], head=d['head'], owner_approved=d.get('owner_approved', False))
        if not d['admitted']:
            if label.startswith(('ordinary-', 'wrong_app-')):
                decision.update(reason='check_not_passed', check='ci-ok')
            else:
                decision['reason'] = {'review': 'not_approved', 'draft': 'draft', 'conflict': 'not_mergeable'}.get(
                    label.split('-', 1)[0], 'fact_not_read')
            if label == 'fresh_base-stale':
                decision['fact'] = 'state'
        group = {'id': d['source'], 'base_sha': d['base'], 'pass_at': iso(p['at']), 'judgement': 1,
                 'members': [decision] if d['admitted'] else [], 'left_out': [] if d['admitted'] else [decision]}
        if label == 'stack-1':
            group['base_sha'] = self.evidence['arms']['stack']['staging']['base']
        event = {'number': d['number'], 'head': d['head'], 'source_id': d['source'], 'decided_at': iso(p['at']),
                 'verdict': 'free' if d.get('slot', True) else 'held', 'holders': d.get('holders', [])}
        out = {'repository': repo, 'route': d['route'], 'before': snapshot, 'after': snapshot,
               'dispatch': {'groups': [group], 'decisions': [event]}}
        if 'tail' in p:
            out['dispatch']['tail'] = p['tail']
        index = {'capture': label, 'decision': {'route': d['route'], 'source': d['source']}}
        if 'operation' in p:
            op = p['operation']
            out['operation'] = op
            out['after_attempt_policy'] = {k: snapshot[k] for k in ('rules', 'classic_protection', 'applicable_rulesets')}
            out['after_attempt_policy']['policy_read_at'] = op['at'] + 1
            index['operation_capture'] = label
        if 'commit' in p:
            self.merged(p, p['commit'])
        if d['base'] != base or label == 'stack-1':
            read_at = p['at'] - 2
            index['observation'] = self.save(label + '-observation',
                {'head': head, 'base_ref': p['target'], 'base': d['base'], 'read_at': iso(read_at)})
        self.save(label, out)
        return index

    def merged(self, member, commit, at=None):
        sha = commit['sha']
        self.get(f'{self.repo_path}/pulls/{member["number"]}',
                 {'number': member['number'], 'head': {'sha': member['head']}, 'merged': True,
                  'merged_by': {'login': self.candidate['actors']['merge']}, 'merge_commit_sha': sha,
                  'merged_at': iso(member['operation']['at'] if at is None else at)})
        self.get(f'{self.repo_path}/git/commits/{sha}',
                 {'sha': sha, 'tree': {'sha': commit['tree']}, 'parents': [{'sha': p} for p in commit['parents']]})

    def stage(self, arm, label):
        s = arm['staging']
        members = arm['members'] if 'members' in arm else [arm['tested']]
        stage = {'id': s['id'], 'base_sha': s['base'], 'sha': s['head'], 'tree': s['tree'],
                 'verdict': 'passed', 'started_at': iso(s['started']), 'ended_at': iso(s['passed']),
                 'pushes': [{'run': s['run']['id'], 'ref': s['run']['head_branch']}], 'members': s['members']}
        run = dict(s['run'], path='.github/workflows/ci.yaml', run_attempt=1, triggering_actor=s['run']['actor'])
        self.get(f'{self.repo_path}/actions/runs/{run["id"]}', run)
        self.get(f'{self.repo_path}/git/commits/{s["head"]}', {'sha': s['head'], 'tree': {'sha': s['tree']}})
        journal = []
        rereads = {}
        previous = None
        commits = arm.get('commits', [m.get('commit') for m in members])
        for member, post, commit in zip(members, s['posts'], commits):
            main_before = s['base']
            if previous is not None and label == 'two_member':
                main_before = previous['sha']
                rereads[str(member['number'])] = self.save(f'{label}-reread-{member["number"]}', {
                    'repo': self.repo, 'number': member['number'], 'head': member['head'], 'base': main_before,
                    'base_ref': member['target'], 'read_at': iso(post['at'] - 1)})
            self.get(f'{self.repo_path}/check-runs/{post["id"]}', {
                'id': post['id'], 'name': 'merge-bot', 'head_sha': member['head'],
                'app': {'id': member['rules']['checks']['merge-bot']}, 'status': 'completed',
                'conclusion': 'success', 'completed_at': iso(post['at'])})
            journal.append({'staging': s['id'], 'main_before': main_before, 'posted_at': iso(post['at']),
                            'confirmed_at': iso(post['at'] + 2), 'layers': [{
                                'number': member['number'], 'head': member['head'],
                                'commit': commit['sha']}]})
            previous = commit
        return dict(s, run={'id': s['run']['id']}, rereads=rereads, capture=self.save(label + '-staging',
                                        {'repository': self.repo, 'route': 'bot',
                                         'dispatch': {'staging': [stage], 'journal': journal}}))

    def queue(self, a, label):
        repository = {'nameWithOwner': self.repo, 'defaultBranchRef': {'name': a['first']['target'],
                      'target': {'oid': a['first']['base']}}}
        index = {}
        for phase in ('before', 'after'):
            page = {'pageInfo': {'hasNextPage': False}, 'nodes': [
                {'id': entry['id'], 'position': position, 'headCommit': None,
                 'pullRequest': {'number': entry['number'], 'headRefOid': entry['head']}}
                for position, entry in enumerate(a[phase], 1)]}
            body = {'data': {'repository': dict(repository, mergeQueue={'entries': page})}}
            answer = dict(self.answer('/graphql', body, 'POST'), at=7 if phase == 'before' else 25)
            index[f'{phase}_capture'] = self.save(label + '-' + phase, answer)
        return index

    def deliveries(self):
        for route, events in self.evidence['routes'].items():
            for kind, data in events.items():
                if 'github' not in data:
                    continue
                raw, consumed = data['github'], data['consumed']
                spec = self.candidate['routes'][route]
                capture = dict(self.answer(f'/app/hook/deliveries/{raw["id"]}', raw), source=consumed['source'],
                               app=self.answer('/app', {'id': spec['app_id']}))
                consumed['capture'] = self.save(f'delivery-{route}-{kind}', capture)
                effect = dict(data.pop('effect'), deployment_id=spec['deployment_id'])
                consumed['effect_capture'] = self.save(f'effect-{route}-{kind}', effect)

    def build(self):
        e, c = self.evidence, self.candidate
        self.get(self.repo_path, {'id': c['repository_id'], 'full_name': self.repo, 'archived': False})
        self.get(f'/repos/cybermonklabs/legion/compare/{c["commit"]}...main', {'merge_base_commit': {'sha': c['commit']}})
        c['codeowner'] = 'code-owner'
        c['actor_app_ids'] = {'read': 11, 'stage': 12, 'post': 20, 'merge': 23, 'enqueue': 30}
        for role, login in c['actors'].items():
            slug = login.removesuffix('[bot]')
            self.get(f'/apps/{slug}', {'slug': slug, 'id': c['actor_app_ids'][role]})
        for rule in c['rules'].values():
            rule['effective_rules'] = sorted(rule_rows(rule), key=lambda r: json.dumps(r, sort_keys=True))
            rule['bypass_actors'] = []
        e['deployments'] = {}
        for route, spec in c['routes'].items():
            spec['url'] = f'https://candidate.example.org/{route}'
            e['deployments'][route] = {'repository_id': c['repository_id'], 'commit': c['commit'],
                                      'image_ids': c['images'], 'url': spec['url'], 'identities': c['actors'],
                                      'provenance': 'https://build.example.org/123'}
            e['deployments'][route]['actor_app_ids'] = c['actor_app_ids']
            e['deployments'][route].update(app_id=spec['app_id'], deployment_id=spec['deployment_id'])
        before, restored = e['rules_before'], e['rules_restored']
        classic = {}
        for target in c['rules']:
            path = f'{self.repo_path}/branches/{target}/protection'
            body = {'message': 'Branch not protected'}
            classic[target] = {'status': 404, 'body': body}
            self.responses[f'GET {path}'] = self.answer(path, body, status=404)
        e['rules_before_capture'], e['rules_restored_capture'] = 'rules_before', 'rules_restored'
        self.get(f'{self.repo_path}/rulesets?includes_parents=true&per_page=100', [
            {'id': r['id'], 'source': self.repo, 'source_type': 'Repository'} for r in before])
        for r in before:
            r['bypass_actors'] = []
            self.get(f'{self.repo_path}/rulesets/{r["id"]}', r)
        # The raw captures and the independent GitHub readback have the same visible scope.
        self.save('rules_before', {'repository': self.repo, 'at': 1, 'rulesets': before, 'classic': classic})
        if isinstance(restored, list):
            for r in restored:
                r['bypass_actors'] = []
        self.save('rules_restored', {'repository': self.repo, 'at': 70, 'rulesets': restored, 'classic': classic})
        for key, arm in e['arms'].items():
            if 'staging' in arm:
                arm['staging'] = self.stage(arm, key)
            if key == 'queue':
                arm.update(self.queue(arm, key))
                arm['first']['tail'] = {'queue_cap': arm.pop('cap'), 'queue_entries': len(arm['before']),
                                        'refused': '', 'queue_read_at': iso(8), 'repo': self.repo}
                del arm['before'], arm['after']
            if key == 'codeowner':
                number = arm['owned_after']['number']
                review = arm['owner_review']
                self.get(f'{self.repo_path}/pulls/{number}/reviews/{review["id"]}',
                         dict(review, user={'login': 'code-owner'}, submitted_at=iso(20)))
                self.get(f'{self.repo_path}/pulls/{arm["unowned"]["number"]}/reviews?per_page=100', arm['unowned_reviews'])
            if key == 'stack':
                for member, commit in zip(arm['members'], arm.pop('commits')):
                    self.merged(member, commit, at=18)
                for name in ('request', 'terminal'):
                    arm[f'{name}_capture'] = self.save('stack-' + name,
                                                       {'repository': self.repo, 'operation': arm.pop(name)})
            for name, p in list(arm.items()):
                if isinstance(p, dict) and 'decision' in p:
                    arm[name] = self.phase(p, key + '-' + name)
                elif name == 'members':
                    arm[name] = [self.phase(member, f'{key}-{i}') for i, member in enumerate(p)]
        self.deliveries()
        self.save('transport', self.responses)
        self.save('evidence', e)
