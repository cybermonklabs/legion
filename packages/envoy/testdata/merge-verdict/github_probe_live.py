"""Capture live GitHub/Dispatch replies and bind the judge's index to them."""
import datetime as dt
import json
import os
from pathlib import Path
import re
import subprocess
from urllib import error, parse, request


LABEL = re.compile(r'[A-Za-z0-9_-]+\Z')
OID = re.compile(r'[0-9a-f]{40}\Z')
PULL = '''query($owner:String!,$repo:String!,$number:Int!){
 repository(owner:$owner,name:$repo){nameWithOwner pullRequest(number:$number){
 id number state headRefOid baseRefName baseRef { target { oid } }
 isDraft reviewDecision mergeable potentialMergeCommit { parents(first:2) { nodes { oid } } }
 }}}
'''
ENQUEUE = '''mutation($id:ID!,$head:GitObjectID!){
 enqueuePullRequest(input:{pullRequestId:$id,expectedHeadOid:$head}){mergeQueueEntry{id}}
}'''
ROUTES = {
    'decisions': ('merge-window/decisions', 'events'),
    'groups': ('merge-bot/groups', 'groups'),
    'staging': ('merge-bot/staging', 'stagings'),
    'journal': ('merge-bot/journal', 'entries'),
}
PRODUCTION = {'cybermonklabs/legion', 'theorem-labs/agent-infra'}
QUEUE = '''query($owner:String!,$repo:String!){
 repository(owner:$owner,name:$repo){nameWithOwner defaultBranchRef{name target{oid}}
 mergeQueue{entries(first:100){pageInfo{hasNextPage} nodes{id position headCommit{oid}
 pullRequest{number headRefOid}}}}}
}'''


class NoRedirect(request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def unix(value):
    return int(dt.datetime.fromisoformat(value.replace('Z', '+00:00')).timestamp())


def epoch():
    return int(dt.datetime.now(dt.timezone.utc).timestamp())


class Live:
    def __init__(self, repo, candidate, root, require):
        self.repo, self.c, self.root, self.need = repo, candidate, root, require
        self.need(re.fullmatch(r'[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+', repo) and repo.lower() not in PRODUCTION
                  and repo == candidate['repository'] and type(candidate['repository_id']) is int
                  and str(candidate['authorization']).startswith('https://'), 'not the authorized disposable repository')
        self.repo_path = f'/repos/{repo}'
        self.snapshots = {}

    def gh(self, method, path, body=None):
        argv = ['gh', 'api', '--hostname', 'github.com', '--include', '--method', method,
                '-H', 'Accept: application/vnd.github+json', path]
        payload = None if body is None else json.dumps(body).encode()
        if payload is not None:
            argv += ['--input', '-']
        try:
            result = subprocess.run(argv, input=payload, capture_output=True, timeout=60, check=False)
        except subprocess.TimeoutExpired:
            raise ValueError(f'{method} {path}: GitHub request timed out with no terminal receipt') from None
        raw = result.stdout.replace(b'\r\n', b'\n')
        headers, delim, data = raw.partition(b'\n\n')
        status = re.match(rb'HTTP/\S+ (\d{3})(?: |\n)', headers)
        ids = re.findall(rb'^x-github-request-id:\s*([^\n]+)$', headers, flags=re.I | re.M)
        self.need(delim and status and len(ids) == 1, f'{method} {path}: no GitHub HTTP response or request ID')
        if data.strip():
            content = json.loads(data)
        else:
            content = None
        return {'request_id': ids[0].decode().strip(), 'method': method, 'path': path,
                'status': int(status[1]), 'body': content, 'at': epoch()}

    def get(self, path):
        r = self.gh('GET', path)
        self.need(r['status'] == 200, f'GET {path}: GitHub HTTP {r["status"]}, request {r["request_id"]}')
        return r

    def repository(self):
        r = self.get(self.repo_path)['body']
        self.need(r['id'] == self.c['repository_id'] and r['full_name'] == self.repo and not r['archived'],
                  'GitHub repository ID does not match the authorized writable fixture')

    def pull(self, number):
        owner, repo = self.repo.split('/')
        response = self.gh('POST', '/graphql', {'query': PULL, 'variables': {'owner': owner, 'repo': repo, 'number': number}})
        result = response['body']
        self.need(response['status'] == 200 and not result.get('errors'), 'GitHub pull GraphQL response is incomplete')
        repository = result['data']['repository']
        self.need(repository['nameWithOwner'] == self.repo, 'GraphQL answered for another repository')
        return response, repository['pullRequest']

    def dispatch(self, route, day):
        url = self.c['routes'][route]['url'].rstrip('/')
        host = parse.urlsplit(url)
        self.need((host.scheme == 'https' or host.scheme == 'http' and host.hostname in ('127.0.0.1', 'localhost'))
                  and host.hostname and not (host.username or host.password or host.query or host.fragment),
                  'Dispatch URL must pin a disposable HTTPS server or localhost')
        token = os.environ['GITHUB_PROBE_DISPATCH_TOKEN']
        answer = {}
        for key, (path, field) in ROUTES.items():
            if route == 'native' and key in ('groups', 'staging', 'journal'):
                continue
            query = parse.urlencode({'repo': self.repo, 'day': day})
            req = request.Request(f'{url}/api/v2/{path}?{query}', headers={'Authorization': 'Bearer ' + token})
            try:
                with request.build_opener(NoRedirect).open(req, timeout=30) as res:
                    self.need(res.geturl() == req.full_url and res.status == 200, f'candidate {route}/{key} redirected')
                    answer[key] = json.load(res)[field]
            except (error.URLError, ValueError) as exc:
                raise ValueError(f'cannot read candidate {route}/{key}: {type(exc).__name__}') from None
        return answer

    def raw_rules(self):
        # More than one page must not look like a complete restored rule set.
        response = self.get(f'{self.repo_path}/rulesets?includes_parents=true&per_page=100')
        rows = response['body']
        self.need(isinstance(rows, list) and len(rows) < 100, 'ruleset list incomplete')
        result = []
        for item in sorted(rows, key=lambda r: r['id']):
            self.need(item['source_type'] == 'Repository' and item['source'] == self.repo,
                      'disposable repository inherits rules not controlled by the fixture')
            rule = self.get(f'{self.repo_path}/rulesets/{item["id"]}')['body']
            self.need(isinstance(rule['bypass_actors'], list), 'ruleset response does not expose bypass actors')
            result.append({k: v for k, v in rule.items() if k not in ('created_at', 'updated_at', '_links', 'current_user_can_bypass')})
        return result

    def observe(self, number):
        r, p = self.pull(number)
        self.need(p['number'] == number and p['state'] == 'OPEN', 'expected an open disposable pull request')
        target = parse.quote(p['baseRefName'], safe='')
        head = p['headRefOid']
        self.need(OID.fullmatch(head), 'GitHub did not return a head SHA')
        result = {'pull': r, 'captures_at': epoch(),
                  'rules': self.get(f'{self.repo_path}/rules/branches/{target}'),
                  'check_runs': self.get(f'{self.repo_path}/commits/{head}/check-runs?filter=all&per_page=100'),
                  'statuses': self.get(f'{self.repo_path}/commits/{head}/status?per_page=100')}
        r2, p2 = self.pull(number)
        self.need(p == p2, 'GitHub changed the pull request during the snapshot')
        result['pull_again'] = r2
        result['completed_at'] = epoch()
        return result, p

    def capture(self, label, number, route, attempt, *, queue=False, delivery=None):
        self.need(LABEL.fullmatch(label), 'invalid capture label')
        self.repository()
        self.root.mkdir(mode=0o700, parents=True, exist_ok=True)
        dest = self.root / f'{label}.json'
        self.need(not dest.exists(), 'capture label already exists; do not repeat a protected operation')
        day = dt.datetime.now(dt.timezone.utc).date().isoformat()
        if queue:
            owner, repo = self.repo.split('/')
            result = self.gh('POST', '/graphql', {'query': QUEUE, 'variables': {'owner': owner, 'repo': repo}})
            self.queue_facts(result)
        elif delivery is not None:
            self.need(type(delivery) is int and delivery > 0 and route in self.c['routes'], 'name the GitHub App delivery ID and route')
            receipt = self.get(f'/app/hook/deliveries/{delivery}')
            result = dict(receipt, github=receipt['body'], source=self.c['routes'][route]['source'])
        elif number is None:
            if route:
                result = {'repository': self.repo, 'route': route, 'date': day, 'dispatch': self.dispatch(route, day)}
            else:
                result = {'repository': self.repo, 'at': epoch(), 'rulesets': self.raw_rules()}
        else:
            self.need(type(number) is int and number > 0 and route in self.c['routes'], 'name the pull request and serving route')
            snapshot, pull = self.observe(number)
            result = {'repository': self.repo, 'route': route, 'date': day, 'before': snapshot,
                      'dispatch': self.dispatch(route, day), 'after': self.observe(number)[0]}
            self.need(self.facts(result['before']) == self.facts(result['after']),
                      'GitHub changed head, base, review, rules or checks across the candidate read')
            if attempt:
                self.need(os.environ.get('GITHUB_PROBE_DISPOSABLE_REPO') == self.repo,
                          'set GITHUB_PROBE_DISPOSABLE_REPO to the authorized repository to attempt a write')
                self.need(os.environ.get('GITHUB_PROBE_ACTOR') == self.c['actors'][attempt],
                          'select the scoped token for the intended merge or enqueue identity')
                # Reserve the capture filename before an operation that must not be replayed blindly.
                with dest.open('x', encoding='utf-8') as f:
                    json.dump(result, f, indent=2)
                if attempt == 'merge':
                    body = {'sha': pull['headRefOid'], 'merge_method': 'squash'}
                    receipt = self.gh('PUT', f'{self.repo_path}/pulls/{number}/merge', body)
                else:
                    body = {'head': pull['headRefOid'], 'pullRequestId': pull['id']}
                    receipt = self.gh('POST', '/graphql', {'query': ENQUEUE, 'variables': {'id': pull['id'], 'head': pull['headRefOid']}})
                result['operation'] = dict(receipt, request=body, actor=self.c['actors'][attempt])
                temp = dest.with_suffix('.received')
                with temp.open('x', encoding='utf-8') as f:
                    json.dump(result, f, indent=2)
                temp.replace(dest)
                print(f'saved {dest}: request {receipt["request_id"]}, HTTP {receipt["status"]}')
                return
        with dest.open('x', encoding='utf-8') as f:
            json.dump(result, f, indent=2)
        print(f'saved {dest}')

    def load(self, label):
        self.need(isinstance(label, str) and LABEL.fullmatch(label), 'missing or invalid raw capture label')
        if label not in self.snapshots:
            self.snapshots[label] = json.loads((self.root / f'{label}.json').read_text(encoding='utf-8'))
        return self.snapshots[label]

    def bind(self, e):
        self.repository()
        self.need(OID.fullmatch(self.c['commit']), 'candidate source is not a commit')
        relation = self.get(f'/repos/cybermonklabs/legion/compare/{self.c["commit"]}...main')['body']
        self.need(relation['merge_base_commit']['sha'] == self.c['commit'], 'candidate source is not on Legion main')
        self.need(self.c['routes'].keys() == e['deployments'].keys(), 'missing a serving deployment')
        for route, deployment in e['deployments'].items():
            self.need(deployment['repository_id'] == self.c['repository_id'] and deployment['commit'] == self.c['commit']
                      and deployment['image_ids'] == self.c['images'] and deployment['url'] == self.c['routes'][route]['url']
                      and deployment['provenance'].startswith('https://') and deployment['identities'] == self.c['actors'],
                      'disposable deployment does not match the main-built candidate and scoped identities')

    def restore(self, evidence):
        before = self.load(evidence['rules_before_capture'])
        after = self.load(evidence['rules_restored_capture'])
        self.need(before['repository'] == after['repository'] == self.repo
                  and before['at'] < after['at'] and before['rulesets'] == evidence['rules_before']
                  and after['rulesets'] == evidence['rules_restored'] == self.raw_rules(),
                  'scratch rules do not match the original capture and current GitHub API readback')

    def github_body(self, receipt, method, path):
        self.need(receipt['method'] == method and receipt['path'] == path and receipt['status'] == 200
                  and bool(receipt['request_id']), f'missing successful GitHub receipt for {path}')
        return receipt['body']

    def facts(self, snap):
        raw = self.github_body(snap['pull'], 'POST', '/graphql')
        repository = raw['data']['repository']
        p = repository['pullRequest']
        self.need(not raw.get('errors') and repository['nameWithOwner'] == self.repo and p['state'] == 'OPEN'
                  and snap['pull_again']['body'] == raw, 'incomplete, changed or unrelated GitHub pull response')
        head, base, target = p['headRefOid'], p['baseRef']['target']['oid'], p['baseRefName']
        raw_checks = self.github_body(snap['check_runs'], 'GET', f'{self.repo_path}/commits/{head}/check-runs?filter=all&per_page=100')
        runs = raw_checks['check_runs']
        self.need(raw_checks['total_count'] == len(runs), 'check run page is incomplete')
        combined = self.github_body(snap['statuses'], 'GET', f'{self.repo_path}/commits/{head}/status?per_page=100')
        self.need(combined['total_count'] == len(combined['statuses']) and combined['sha'] == head,
                  'status context page is incomplete')
        rules = self.github_body(snap['rules'], 'GET', f'{self.repo_path}/rules/branches/{parse.quote(target, safe="")}')
        profile = {'approvals': 0, 'codeowners': False, 'checks': {}, 'queue': False}
        for rule in rules:
            parameters = rule.get('parameters', {})
            if rule['type'] == 'pull_request':
                profile['approvals'] = max(profile['approvals'], parameters['required_approving_review_count'])
                profile['codeowners'] |= parameters['require_code_owner_review']
            elif rule['type'] == 'required_status_checks':
                for check in parameters['required_status_checks']:
                    name, app = check['context'], check['integration_id']
                    self.need(profile['checks'].get(name, app) == app, 'same context pinned to different Apps')
                    profile['checks'][name] = app
            elif rule['type'] == 'merge_queue':
                profile['queue'] = True
        fields = ('name', 'status', 'conclusion', 'head_sha', 'id')
        checks = [dict({k: c[k] for k in fields}, app={'id': c['app']['id']}) for c in runs]
        self.need(not any(s['context'] in profile['checks'] for s in combined['statuses']),
                  'a required legacy status has no App provenance in this fixture; use pinned check runs')
        merge_commit = p['potentialMergeCommit']
        # An independently fetched live base prevents accepting an old test merge with a new branch tip.
        if p['mergeable'] == 'MERGEABLE':
            self.need(merge_commit and [n['oid'] for n in merge_commit['parents']['nodes']] == [base, head],
                      'GitHub test merge is still at a different base or head')
        return dict(number=p['number'], node_id=p['id'], head=head, base=base, target=target,
                    reviewDecision=p['reviewDecision'], draft=p['isDraft'], mergeable=p['mergeable'],
                    checks=checks, rules=profile)

    def phase(self, p, stale):
        snapshot = self.load(p['capture'])
        decision = p['decision']
        before, after = snapshot['before'], snapshot['after']
        if 'before_capture' in p:
            before = self.load(p['before_capture'])['before']
        facts = self.facts(before)
        self.need(facts == self.facts(after) and all(p[k] == v for k, v in facts.items() if k != 'node_id'),
                  'raw GitHub phase does not match indexed facts')
        self.need(snapshot['repository'] == self.repo and snapshot['route'] == decision['route']
                  and before['captures_at'] <= p['at'] <= after['completed_at'], 'wrong or unbracketed candidate phase')
        data = snapshot['dispatch']
        if decision['route'] == 'bot':
            rows = [g for g in data['groups'] if g['id'] == decision['source']]
            self.need(len(rows) == 1, 'candidate grouping decision missing from the journal')
            group = rows[0]
            expected = group['members'] if decision['admitted'] else group['left_out']
            self.need(any(x['number'] == p['number'] and x['head'] == p['head'] for x in expected),
                      'candidate group did not decide this exact head as indexed')
            if not stale and 'observation' not in p:
                self.need(group['base_sha'] == p['base'], 'candidate group is for a different trunk')
        else:
            rows = [d for d in data['decisions'] if d['source_id'] == decision['source']
                    and d['number'] == p['number'] and d['head'] == p['head'] and d['decided_at']]
            self.need(len(rows) == 1 and before['captures_at'] <= unix(rows[0]['decided_at']) <= after['completed_at']
                      and (rows[0]['verdict'] == 'free') == decision.get('slot', rows[0]['verdict'] == 'free'),
                      'candidate window verdict missing, stale or for another slot')
        if stale or 'observation' in p:
            observation = self.load(p['observation'])
            self.need(observation['head'] == p['head'] and observation['base_ref'] == p['target']
                      and observation['base'] == decision['base'] and unix(observation['read_at']) <= p['at'],
                      'candidate observation does not bind the decision to the target base')

    def direct(self, p):
        self.need(self.load(p['capture'])['operation'] == p['operation'],
                  'direct operation is not the response captured at this head and base')

    def merged(self, pull, commit):
        number, sha = pull['number'], commit['sha']
        i = self.get(f'{self.repo_path}/pulls/{number}')['body']
        c = self.get(f'{self.repo_path}/git/commits/{sha}')['body']
        self.need(i['number'] == number and i['head']['sha'] == pull['head'] and i['merged'] is True
                  and i['merged_by']['login'] == self.c['actors']['merge'] and i['merge_commit_sha'] == sha
                  and c['sha'] == sha and c['tree']['sha'] == commit['tree']
                  and [p['sha'] for p in c['parents']] == commit['parents'],
                  'GitHub did not read back the pinned terminal merge and tested commit')

    def stage(self, s, members, operations):
        snapshot = self.load(s['capture'])
        records = snapshot['dispatch']
        rows = [r for r in records['staging'] if r['id'] == s['id']]
        self.need(len(rows) == 1, 'no candidate staging row')
        active = rows[0]
        run = self.get(f'{self.repo_path}/actions/runs/{s["run"]["id"]}')['body']
        tested = self.get(f'{self.repo_path}/git/commits/{s["head"]}')['body']
        self.need(all(run[k] == v for k, v in s['run'].items() if k not in ('head_repository', 'actor'))
                  and run['actor']['login'] == s['run']['actor']['login']
                  and run['head_repository']['full_name'] == self.repo and active['base_sha'] == s['base']
                  and active['sha'] == s['head'] and active['tree'] == s['tree'] and active['verdict'] == 'passed'
                  and tested['sha'] == s['head'] and tested['tree']['sha'] == s['tree']
                  and unix(active['started_at']) == s['started'] and unix(active['ended_at']) == s['passed']
                  and any(x['run'] == run['id'] and x['ref'].removeprefix('refs/heads/') == run['head_branch'] for x in active['pushes']),
                  'GitHub workflow is not the passing candidate staging push')
        for member, post, op in zip(members, s['posts'], operations):
            rows = [(r, layer) for r in records['journal'] if r['staging'] == s['id'] and r['confirmed_at']
                    for layer in r['layers'] if layer['number'] == member['number'] and layer['head'] == member['head']]
            self.need(len(rows) == 1, 'no confirmed landing journal entry for the tested head')
            row, layer = rows[0]
            self.need(unix(row['posted_at']) == post['at'] and unix(row['confirmed_at']) >= op['at']
                      and (op['path'].endswith('/merge-async') or row['main_before'] == member['base'])
                      and ('commit' not in member or layer['commit'] == member['commit']['sha']),
                      'journal cannot bind publication and protected request to the tested head and base')
            if member['base'] != s['base'] and member['target'] == members[0]['target']:
                obs = self.load(member['observation'])
                self.need(obs['base'] == member['base'] and obs['head'] == member['head']
                          and obs['base_ref'] == member['target'] and operations[0]['at'] <= unix(obs['read_at']) <= op['at'],
                          'missing exact candidate reread after the first squash')

    def codeowner(self, a):
        before, after, unowned = (a[k] for k in ('owned_before', 'owned_after', 'unowned'))
        identity = self.c['codeowner']
        approved = self.get(f'{self.repo_path}/pulls/{after["number"]}/reviews/{a["owner_review"]["id"]}')['body']
        reviews = self.get(f'{self.repo_path}/pulls/{unowned["number"]}/reviews?per_page=100')['body']
        self.need(approved['state'] == 'APPROVED' and approved['user']['login'] == identity and approved['commit_id'] == before['head']
                  and before['operation']['at'] < unix(approved['submitted_at']) <= after['operation']['at']
                  and reviews == [], 'GitHub did not confirm the head-bound owner approval and review-free unowned head')

    def queue_facts(self, r):
        body = self.github_body(r, 'POST', '/graphql')
        self.need(not body.get('errors'), 'GitHub did not return the native queue')
        repo = body['data']['repository']
        page = repo['mergeQueue']['entries']
        self.need(repo['nameWithOwner'] == self.repo and page['pageInfo']['hasNextPage'] is False,
                  'queue snapshot not complete or not from this repository')
        nodes = sorted(page['nodes'], key=lambda n: n['position'])
        self.need(all(n['headCommit']['oid'] == n['pullRequest']['headRefOid'] for n in nodes),
                  'queue entries do not name the current pull request heads')
        return repo['defaultBranchRef'], [
            {'id': n['id'], 'number': n['pullRequest']['number'], 'head': n['headCommit']['oid']}
            for n in nodes
        ]

    def queue(self, a):
        target = None
        for phase in ('before', 'after'):
            r = self.load(a[f'{phase}_capture'])
            branch, entries = self.queue_facts(r)
            self.need(entries == a[phase] and branch['name'] == a['first']['target']
                      and branch['target']['oid'] == a['first']['base'] and (target is None or target == branch),
                      'queue content or target does not match the one-free-place fixture')
            target = branch
        for key in ('first', 'winner'):
            p = a[key]
            self.need(p['node_id'] == self.facts(self.load(p['capture'])['before'])['node_id'], 'enqueue targeted another node')

    def delivery(self, route, kind, github, consumed):
        spec = self.c['routes'][route]
        raw = self.load(consumed['capture'])
        self.need(raw['github'] == github and raw['source'] == consumed['source'] == spec['source']
                  and raw['request_id'] and raw['method'] == 'GET'
                  and raw['path'] == f'/app/hook/deliveries/{github["id"]}', 'missing GitHub App delivery readback')
        payload = github['request']['payload']
        if kind == 'status':
            self.need(payload['sha'] == consumed['head'] and bool(payload['context'])
                      and payload['state'] in ('pending', 'success', 'failure', 'error'), 'status delivery did not change its subject')
        else:
            rule = payload['repository_ruleset']
            self.need(payload['action'] in ('created', 'edited', 'deleted') and rule['id'] == consumed['ruleset_id']
                      and consumed['ref'] in rule['conditions']['ref_name']['include'], 'policy delivery did not affect the target ref')
        journal = self.load(consumed['journal'])
        self.need(journal['repository'] == self.repo and journal['route'] == route
                  and any(d['source'] == 'github' and d['source_id'] == github['guid'] and d['kind'] == kind and d['decided_at']
                          for d in journal['dispatch']['decisions']), 'candidate journal does not show that GitHub delivery')