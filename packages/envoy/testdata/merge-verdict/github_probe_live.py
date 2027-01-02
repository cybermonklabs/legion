"""Capture live GitHub/Dispatch replies and bind the judge's index to them."""
import datetime as dt
import json
import os
import re
import subprocess
from urllib import error, parse, request


LABEL = re.compile(r'[A-Za-z0-9_-]+\Z')
OID = re.compile(r'[0-9a-f]{40}\Z')
REPOSITORY = re.compile(r'[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+\Z')
# The probe writes to its repository, so it never accepts Legion's own, whatever
# GITHUB_PROBE_PRODUCTION_REPOS lists; GitHub owner and repository names compare case-insensitively.
LEGION = 'cybermonklabs/legion'
PULL = '''query($owner:String!,$repo:String!,$number:Int!){
 repository(owner:$owner,name:$repo){nameWithOwner pullRequest(number:$number){
 id number state headRefOid baseRefName baseRef { target { oid } }
 isDraft reviewDecision mergeable potentialMergeCommit { parents(first:2) { nodes { oid } } }
 }}}
'''
ENQUEUE = '''mutation($id:ID!,$head:GitObjectID!){
 enqueuePullRequest(input:{pullRequestId:$id,expectedHeadOid:$head}){mergeQueueEntry{id enqueuer{login}}}
}'''
ROUTES = {
    'decisions': ('merge-window/decisions', 'events'),
    'groups': ('merge-bot/groups', 'groups'),
    'staging': ('merge-bot/staging', 'stagings'),
    'journal': ('merge-bot/journal', 'entries'),
}
RULE_SOURCES = {'ruleset_id', 'ruleset_source', 'ruleset_source_type'}
KNOWN_RULES = {'pull_request', 'required_status_checks', 'merge_queue', 'creation', 'update', 'deletion',
               'non_fast_forward', 'required_linear_history'}
QUEUE_TAIL = re.compile(r'merge-window-tail (?P<repo>\S+): the merge queue as read at (?P<queue_read_at>[^\s,]+), .*\n'
                        r'the queue holds (?P<queue_entries>\d+) entr(?:y|ies) and its cap is (?P<queue_cap>\d+)\n')
QUEUE_TAIL_SECONDS = 15 * 60
QUEUE = '''query($owner:String!,$repo:String!){
 repository(owner:$owner,name:$repo){nameWithOwner defaultBranchRef{name target{oid}}
 mergeQueue{entries(first:100){pageInfo{hasNextPage} nodes{id position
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
    def __init__(self, repo, candidate, root, require, *, transport=None):
        self.repo, self.c, self.root, self.need = repo, candidate, root, require
        self.need(REPOSITORY.fullmatch(repo) and repo == candidate['repository']
                  and type(candidate['repository_id']) is int
                  and str(candidate['authorization']).startswith('https://'), 'not the authorized disposable repository')
        self.need(repo.lower() != LEGION, f'the authorized repository is {LEGION}, which the probe never writes to')
        self.need(os.environ.get('GITHUB_PROBE_DISPOSABLE_REPO') == repo,
                  'set GITHUB_PROBE_DISPOSABLE_REPO to the authorized repository')
        exclusions_error = 'GITHUB_PROBE_PRODUCTION_REPOS must be a nonempty JSON array of owner/name values'
        try:
            exclusions = json.loads(os.environ.get('GITHUB_PROBE_PRODUCTION_REPOS') or 'null')
        except json.JSONDecodeError as exc:
            raise ValueError(exclusions_error) from exc
        self.need(isinstance(exclusions, list) and exclusions
                  and all(isinstance(name, str) and REPOSITORY.fullmatch(name) for name in exclusions),
                  exclusions_error)
        self.need(repo.lower() not in {name.lower() for name in exclusions},
                  'the authorized repository is in GITHUB_PROBE_PRODUCTION_REPOS')
        self.repo_path = f'/repos/{repo}'
        self.snapshots = {}
        self.transport = transport

    def gh(self, method, path, body=None, *, rules_reader=False):
        if self.transport is not None:
            return self.transport[f'{method} {path}']
        argv = ['gh', 'api', '--hostname', 'github.com', '--include', '--method', method,
                '-H', 'Accept: application/vnd.github+json', path]
        payload = None if body is None else json.dumps(body).encode()
        if payload is not None:
            argv += ['--input', '-']
        env = None
        if rules_reader:
            token = os.environ.get('GITHUB_PROBE_RULES_TOKEN')
            self.need(bool(token), 'GITHUB_PROBE_RULES_TOKEN is required for the read-only rules capture')
            env = dict(os.environ, GH_TOKEN=token)
        try:
            result = subprocess.run(argv, input=payload, capture_output=True, timeout=60, check=False, env=env)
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

    def get(self, path, *, rules_reader=False):
        r = self.gh('GET', path, rules_reader=rules_reader)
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
        query = parse.urlencode({'repo': self.repo, 'day': day})
        paths = {key: (f'/api/v2/{path}?{query}', field) for key, (path, field) in ROUTES.items()}
        answer = {}
        if route == 'native':
            paths = {'decisions': paths['decisions']}
            answer['tail'] = self.queue_tail()
        opener = request.build_opener(NoRedirect)
        for key, (path, field) in paths.items():
            req = request.Request(url + path, headers={'Authorization': 'Bearer ' + token})
            try:
                with opener.open(req, timeout=30) as res:
                    self.need(res.geturl() == req.full_url and res.status == 200, f'candidate {route}/{key} redirected')
                    data = json.load(res)
                    answer[key] = data[field]
            except (error.URLError, ValueError) as exc:
                raise ValueError(f'cannot read candidate {route}/{key}: {type(exc).__name__}') from None
        return answer

    def queue_tail(self):
        with open(os.environ['GITHUB_PROBE_QUEUE_TAIL_FILE'], encoding='utf-8') as printed:
            tail = QUEUE_TAIL.match(printed.read())
        self.need(tail and tail['repo'] == self.repo.lower(),
                  'GITHUB_PROBE_QUEUE_TAIL_FILE does not hold the queue that merge-window-tail prints for the repository')
        read_at = dt.datetime.fromisoformat(tail['queue_read_at']).timestamp()
        self.need(abs(epoch() - read_at) <= QUEUE_TAIL_SECONDS,
                  'GITHUB_PROBE_QUEUE_TAIL_FILE holds a queue that was read more than 15 minutes from this capture')
        return {'repo': self.repo, 'refused': '', 'queue_read_at': tail['queue_read_at'],
                'queue_entries': int(tail['queue_entries']), 'queue_cap': int(tail['queue_cap'])}

    def raw_rules(self):
        # More than one page must not look like a complete restored rule set.
        response = self.get(f'{self.repo_path}/rulesets?includes_parents=true&per_page=100', rules_reader=True)
        rows = response['body']
        self.need(isinstance(rows, list) and len(rows) < 100, 'ruleset list incomplete')
        result = []
        for item in sorted(rows, key=lambda r: r['id']):
            self.need(item['source_type'] == 'Repository' and item['source'] == self.repo,
                      'disposable repository inherits rules not controlled by the fixture')
            rule = self.get(f'{self.repo_path}/rulesets/{item["id"]}', rules_reader=True)['body']
            self.need(isinstance(rule['bypass_actors'], list), 'ruleset response does not expose bypass actors')
            result.append({k: v for k, v in rule.items() if k not in ('created_at', 'updated_at', '_links', 'current_user_can_bypass')})
        return result

    def classic_protection(self, target):
        ref = parse.quote(target, safe='')
        return self.gh('GET', f'{self.repo_path}/branches/{ref}/protection', rules_reader=True)

    def classic_configuration(self):
        result = {}
        for target in sorted(self.c['rules']):
            r = self.classic_protection(target)
            self.need(r['status'] == 200 or r['status'] == 404 and r['body']['message'] == 'Branch not protected',
                      'original or restored classic branch protection is unreadable')
            result[target] = {'status': r['status'], 'body': r['body']}
        return result

    def branch_policy(self, target):
        quoted = parse.quote(target, safe='')
        rules = self.get(f'{self.repo_path}/rules/branches/{quoted}', rules_reader=True)
        classic = self.classic_protection(target)
        rulesets = [self.get(f'{self.repo_path}/rulesets/{i}', rules_reader=True)
                    for i in self.applicable_ids(rules['body'])]
        return dict(rules=rules, classic_protection=classic, applicable_rulesets=rulesets, policy_read_at=epoch())

    def observe(self, number):
        r, p = self.pull(number)
        self.need(p['number'] == number and p['state'] == 'OPEN', 'expected an open disposable pull request')
        head = p['headRefOid']
        self.need(OID.fullmatch(head), 'GitHub did not return a head SHA')
        result = {'pull': r, 'captures_at': epoch(),
                  'check_runs': self.get(f'{self.repo_path}/commits/{head}/check-runs?filter=all&per_page=100'),
                  'statuses': self.get(f'{self.repo_path}/commits/{head}/status?per_page=100')}
        result.update(self.branch_policy(p['baseRefName']))
        result['reviews'] = self.get(f'{self.repo_path}/pulls/{number}/reviews?per_page=100')
        result['review_permissions'] = {}
        if p['reviewDecision'] == 'CHANGES_REQUESTED':
            for login in self.current_approvals(result['reviews']['body'], head):
                result['review_permissions'][login] = self.get(self.permission_path(login))
        r2, p2 = self.pull(number)
        self.need(p == p2, 'GitHub changed the pull request during the snapshot')
        result['pull_again'] = r2
        result['completed_at'] = epoch()
        return result, p

    def capture(self, label, number, route, attempt, *, queue=False, delivery=None):
        self.need(LABEL.fullmatch(label), 'invalid capture label')
        if delivery is None:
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
            app = self.get('/app')
            app_id = self.authorized_webhook_app(route, app)
            receipt = self.get(f'/app/hook/deliveries/{delivery}')
            result = dict(receipt, app=app, source=f'app:{app_id}')
            repository = receipt['body']['request']['payload']['repository']
            self.need(repository['full_name'] == self.repo and repository['id'] == self.c['repository_id'],
                      'App delivery is not for the authorized disposable repository')
        elif number is None:
            if route:
                result = {'repository': self.repo, 'route': route, 'date': day, 'dispatch': self.dispatch(route, day)}
            else:
                result = {'repository': self.repo, 'at': epoch(), 'rulesets': self.raw_rules(),
                          'classic': self.classic_configuration()}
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
                self.write_receipt(dest, result)
                result['after_attempt_policy'] = self.branch_policy(pull['baseRefName'])
                self.write_receipt(dest, result)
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

    @staticmethod
    def write_receipt(dest, result):
        temp = dest.with_suffix('.received')
        with temp.open('x', encoding='utf-8') as f:
            json.dump(result, f, indent=2)
        temp.replace(dest)

    def bind(self, e):
        self.repository()
        self.need(OID.fullmatch(self.c['commit']), 'candidate source is not a commit')
        relation = self.get(f'/repos/cybermonklabs/legion/compare/{self.c["commit"]}...main')['body']
        self.need(relation['merge_base_commit']['sha'] == self.c['commit'], 'candidate source is not on Legion main')
        apps = self.c['actor_app_ids']
        self.need(apps.keys() == self.c['actors'].keys() and all(type(value) is int and value > 0 for value in apps.values())
                  and all(actor.endswith('[bot]') for actor in self.c['actors'].values()),
                  'the equivalent acting identities must be pinned GitHub Apps')
        read_apps = {}
        for role, login in self.c['actors'].items():
            slug = login.removesuffix('[bot]')
            if slug not in read_apps:
                read_apps[slug] = self.get(f'/apps/{parse.quote(slug, safe="")}')['body']
            app = read_apps[slug]
            self.need(type(app['id']) is int and app['id'] == apps[role] and app['slug'] == slug,
                      f'GitHub App identity does not match {role}')
        self.need(self.c['routes'].keys() == e['deployments'].keys(), 'missing a serving deployment')
        for route, deployment in e['deployments'].items():
            self.need(deployment['repository_id'] == self.c['repository_id'] and deployment['commit'] == self.c['commit']
                      and deployment['image_ids'] == self.c['images'] and deployment['url'] == self.c['routes'][route]['url']
                      and deployment['provenance'].startswith('https://') and deployment['identities'] == self.c['actors']
                      and deployment['actor_app_ids'] == apps,
                      'disposable deployment does not match the main-built candidate and scoped identities')
            spec = self.c['routes'][route]
            self.need(deployment['app_id'] == spec['app_id'] and deployment['deployment_id'] == spec['deployment_id'],
                      'webhook route does not name the attested App and deployment')

    def restore(self, evidence):
        before = self.load(evidence['rules_before_capture'])
        after = self.load(evidence['rules_restored_capture'])
        self.need(before['repository'] == after['repository'] == self.repo
                  and before['at'] < after['at'] and isinstance(before['rulesets'], list)
                  and before['rulesets'] == after['rulesets'] == self.raw_rules()
                  and before['classic'] == after['classic'] == self.classic_configuration(),
                  'scratch rules do not match the original capture and current GitHub API readback')

    def github_body(self, receipt, method, path):
        self.need(receipt['method'] == method and receipt['path'] == path and receipt['status'] == 200
                  and bool(receipt['request_id']), f'missing successful GitHub receipt for {path}')
        return receipt['body']

    def applicable_ids(self, rules):
        self.need(isinstance(rules, list) and bool(rules) and all(
            r['ruleset_source_type'] == 'Repository' and r['ruleset_source'] == self.repo
            and type(r['ruleset_id']) is int and r['ruleset_id'] > 0 for r in rules),
            'missing effective scratch repository rules or inherited policy')
        return sorted({r['ruleset_id'] for r in rules})

    def policy_facts(self, snap, target):
        rules = self.github_body(snap['rules'], 'GET', f'{self.repo_path}/rules/branches/{parse.quote(target, safe="")}')
        classic = snap['classic_protection']
        self.need(classic['path'] == f'{self.repo_path}/branches/{parse.quote(target, safe="")}/protection'
                  and classic['method'] == 'GET' and classic['status'] == 404 and classic['request_id']
                  and classic['body']['message'] == 'Branch not protected',
                  'classic branch protection is present or unreadable')
        applicable = self.applicable_ids(rules)
        self.need(len(snap['applicable_rulesets']) == len(applicable), 'missing applicable ruleset bypass read')
        bypass = []
        versions = {}
        for r, ident in zip(snap['applicable_rulesets'], applicable):
            ruleset = self.github_body(r, 'GET', f'{self.repo_path}/rulesets/{ident}')
            self.need(ruleset['id'] == ident and isinstance(ruleset['updated_at'], str) and unix(ruleset['updated_at']) > 0,
                      'applicable ruleset identity or version was unread')
            versions[ident] = ruleset['updated_at']
            self.need(isinstance(ruleset['bypass_actors'], list), 'ruleset bypass actors are unread')
            self.need(not any(actor['actor_type'] == 'Integration' and actor['actor_id'] in self.c['actor_app_ids'].values()
                              for actor in ruleset['bypass_actors']),
                      'an applicable ruleset grants bypass to a candidate App')
            bypass.extend(ruleset['bypass_actors'])
        return rules, sorted(bypass, key=lambda actor: json.dumps(actor, sort_keys=True)), versions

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
        rules, bypass, versions = self.policy_facts(snap, target)
        effective = [{key: value for key, value in r.items() if key not in RULE_SOURCES} for r in rules]
        self.need(all(r['type'] in KNOWN_RULES for r in effective), 'unknown effective rule type cannot pass')
        profile = {'approvals': 0, 'codeowners': False, 'checks': {}, 'queue': False,
                   'effective_rules': sorted(effective, key=lambda r: json.dumps(r, sort_keys=True)),
                   'bypass_actors': bypass}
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
        reviews = self.github_body(snap['reviews'], 'GET', f'{self.repo_path}/pulls/{p["number"]}/reviews?per_page=100')
        self.need(isinstance(reviews, list) and len(reviews) < 100, 'review list is incomplete')
        permissions = {}
        if p['reviewDecision'] == 'CHANGES_REQUESTED':
            for login in self.current_approvals(reviews, head):
                r = self.github_body(snap['review_permissions'][login], 'GET', self.permission_path(login))
                self.need(r['user']['login'] == login, 'approval permission is for a different reviewer')
                permissions[login] = r['permission']
        return dict(number=p['number'], node_id=p['id'], head=head, base=base, target=target,
                    reviewDecision=p['reviewDecision'], draft=p['isDraft'], mergeable=p['mergeable'],
                    checks=checks, rules=profile, review_permissions=permissions, ruleset_versions=versions)

    def permission_path(self, login):
        return f'{self.repo_path}/collaborators/{parse.quote(login, safe="")}/permission'

    def current_approvals(self, reviews, head):
        standing = {}
        for row in sorted(reviews, key=lambda r: (r.get('submitted_at') or '', r['id'])):
            if row['state'] in ('APPROVED', 'CHANGES_REQUESTED', 'DISMISSED'):
                standing[row['user']['login']] = row
        return {login for login, r in standing.items() if r['state'] == 'APPROVED' and r['commit_id'] == head}

    def standing_approvals(self, phase):
        count = sum(permission in ('write', 'maintain', 'admin') for permission in phase['review_permissions'].values())
        self.need(count >= phase['rules']['approvals'], 'changes request is confounded with a missing approval')

    def phase(self, p):
        snapshot = self.load(p['capture'])
        selector = p['decision']
        route = selector['route']
        before, after = snapshot['before'], snapshot['after']
        if 'before_capture' in p:
            before = self.load(p['before_capture'])['before']
        facts = self.facts(before)
        self.need(facts == self.facts(after) and snapshot['repository'] == self.repo and snapshot['route'] == route,
                  'GitHub phase changed or was captured on another route')
        data = snapshot['dispatch']
        decision = {'route': route, 'repo': self.repo, 'source': selector['source'],
                    'number': facts['number'], 'head': facts['head'],
                    'image': self.c['images'][self.c['routes'][route]['role']]}

        def exact(row):
            return row['number'] == facts['number'] and row['head'] == facts['head']

        if route == 'bot':
            groups = [g for g in data['groups'] if unix(g['pass_at']) <= after['completed_at']]
            self.need(bool(groups), 'candidate grouping decision missing from the journal')
            last = max(g['judgement'] for g in groups)
            latest = [g for g in groups if g['judgement'] == last]
            self.need(len(latest) == 1 and latest[0]['id'] == selector['source'],
                      'selected group is not the latest candidate judgement in the bracket')
            group = latest[0]
            selected = [(yes, row) for yes, key in [(True, 'members'), (False, 'left_out')]
                        for row in group[key] if exact(row)]
            self.need(len(selected) == 1, 'missing or contradictory group verdict for this exact head')
            admitted, row = selected[0]
            decision.update(admitted=admitted, base=group['base_sha'], owner_approved=row.get('owner_approved', False))
            if not admitted:
                decision.update(reason=row['reason'], check=row.get('check'), fact=row.get('fact'))
            decided = unix(group['pass_at'])
        else:
            rows = [d for d in data['decisions'] if d['source_id'] == selector['source']
                    and exact(d) and d['decided_at'] and d['verdict'] in ('free', 'held')]
            self.need(len(rows) == 1 and isinstance(rows[0]['holders'], list), 'candidate window verdict missing or ambiguous')
            decision.update(slot=rows[0]['verdict'] == 'free', holders=rows[0]['holders'], base=facts['base'])
            decided = unix(rows[0]['decided_at'])
        if 'observation' in p:
            observation = self.load(p['observation'])
            self.need(observation['head'] == facts['head'] and observation['base_ref'] == facts['target']
                      and unix(observation['read_at']) <= decided, 'candidate observation is not for this decision')
            decision['base'] = observation['base']
        self.need(before['captures_at'] <= decided <= after['completed_at'], 'candidate verdict is outside its GitHub bracket')
        facts.update(at=decided, decision=decision, operation=None)
        if 'operation_capture' in p:
            captured = self.load(p['operation_capture'])
            if 'before' in captured:
                self.need(self.facts(captured['before']) == self.facts(captured['after']) == self.facts(before),
                          'protected operation was made under different head, base, checks or effective rules')
            facts['operation'] = self.operation(p['operation_capture'])
        return facts

    def operation(self, label):
        capture = self.load(label)
        self.need(capture['repository'] == self.repo, 'operation response is for another repository')
        return capture['operation']

    def direct(self, p):
        capture = self.load(p['operation_capture'])
        self.need(capture['route'] == p['decision']['route']
                  and capture['after']['completed_at'] <= p['operation']['at'],
                  'direct operation lacks its preceding no-bypass GitHub bracket')
        after = capture['after_attempt_policy']
        self.need(p['operation']['at'] <= after['policy_read_at']
                  and self.policy_facts(capture['after'], p['target']) == self.policy_facts(after, p['target']),
                  'rules-reader policy changed across the protected operation')

    def merged(self, pull, sha=None):
        number = pull['number']
        row = self.get(f'{self.repo_path}/pulls/{number}')['body']
        sha = row['merge_commit_sha'] if sha is None else sha
        self.need(row['number'] == number and row['head']['sha'] == pull['head'] and row['merged'] is True
                  and row['merged_by']['login'] == self.c['actors']['merge'] and row['merge_commit_sha'] == sha
                  and isinstance(sha, str) and OID.fullmatch(sha), 'GitHub did not read back the pinned terminal merge')
        commit = self.get(f'{self.repo_path}/git/commits/{sha}')['body']
        self.need(commit['sha'] == sha, 'GitHub returned another merge commit')
        return {'sha': sha, 'tree': commit['tree']['sha'], 'parents': [p['sha'] for p in commit['parents']],
                'merged_at': unix(row['merged_at'])}

    def stage(self, s, members, operations):
        snapshot = self.load(s['capture'])
        records = snapshot['dispatch']
        rows = [r for r in records['staging'] if r['id'] == s['id']]
        self.need(len(rows) == 1, 'no candidate staging row')
        active = rows[0]
        run = self.get(f'{self.repo_path}/actions/runs/{s["run"]["id"]}')['body']
        tested = self.get(f'{self.repo_path}/git/commits/{s["head"]}')['body']
        branch = run['head_branch']
        self.need(run['id'] == s['run']['id'] and run['run_attempt'] == 1
                  and run['path'] == '.github/workflows/ci.yaml' and run['event'] == 'push'
                  and run['status'] == 'completed' and run['conclusion'] == 'success'
                  and run['head_sha'] == s['head']
                  and run['actor']['login'] == run['triggering_actor']['login'] == self.c['actors']['stage']
                  and re.fullmatch(r'automation/merge-bot/' + re.escape(s['id']) + r'/[1-9][0-9]*', branch)
                  and run['head_repository']['full_name'] == self.repo and active['base_sha'] == s['base']
                  and active['sha'] == s['head'] and active['tree'] == s['tree'] and active['verdict'] == 'passed'
                  and [{k: m[k] for k in ('number', 'head')} for m in active['members']] == s['members']
                  and tested['sha'] == s['head'] and tested['tree']['sha'] == s['tree']
                  and unix(active['started_at']) == s['started'] and unix(active['ended_at']) == s['passed']
                  and any(x['run'] == run['id'] and x['ref'].removeprefix('refs/heads/') == run['head_branch'] for x in active['pushes']),
                  'GitHub workflow is not the passing candidate staging push')
        previous = None
        for member, post, op in zip(members, s['posts'], operations):
            rows = [(r, layer) for r in records['journal'] if r['staging'] == s['id'] and r['confirmed_at']
                    for layer in r['layers'] if layer['number'] == member['number'] and layer['head'] == member['head']]
            self.need(len(rows) == 1, 'no confirmed landing journal entry for the tested head')
            row, layer = rows[0]
            confirmed = unix(row['confirmed_at'])
            check = self.get(f'{self.repo_path}/check-runs/{post["id"]}')['body']
            self.need(check['id'] == post['id'] and check['name'] == 'merge-bot'
                      and check['app']['id'] == member['rules']['checks']['merge-bot']
                      and check['head_sha'] == member['head'] and check['conclusion'] == 'success'
                      and check['status'] == 'completed' and post['at'] <= member['commit']['merged_at']
                      and s['passed'] <= unix(check['completed_at']) <= member['commit']['merged_at'] <= confirmed,
                      'no successful pinned self-check completed before GitHub merged the tested head')
            self.need(0 < confirmed - s['started'] <= 300, 'confirmed group landing exceeded five minutes')
            stack = op['path'].endswith('/merge-async')
            base_before = s['base'] if previous is None or stack else previous['sha']
            self.need(unix(row['posted_at']) == post['at'] and confirmed >= op['at']
                      and row['main_before'] == base_before and layer['commit'] == member['commit']['sha'],
                      'journal cannot bind publication and protected request to the tested head and base')
            if previous is not None and not stack:
                obs = self.load(s['rereads'][str(member['number'])])
                self.need(obs['repo'] == self.repo and obs['number'] == member['number']
                          and obs['base'] == base_before and obs['head'] == member['head']
                          and obs['base_ref'] == member['target']
                          and previous['merged_at'] <= unix(obs['read_at']) <= member['commit']['merged_at'],
                          'missing exact candidate reread after the previous squash and before this merge')
            previous = member['commit']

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
        self.need(all(n['pullRequest'] and OID.fullmatch(n['pullRequest']['headRefOid']) for n in nodes),
                  'queue entries do not name the current pull request heads')
        return repo['defaultBranchRef'], [
            {'id': n['id'], 'number': n['pullRequest']['number'], 'head': n['pullRequest']['headRefOid']}
            for n in nodes
        ]

    def queue(self, a):
        snapshots = [self.queue_facts(self.load(a[f'{phase}_capture'])) for phase in ('before', 'after')]
        self.need(self.load(a['after_capture'])['at'] > a['second_attempt']['operation']['at'],
                  'final queue was read before GitHub refused the second enqueue')
        for branch, _ in snapshots:
            self.need(branch['name'] == a['first']['target'] and branch['target']['oid'] == a['first']['base'],
                      'queue target changed during the one-free-place fixture')
        tail = self.load(a['first']['capture'])['dispatch']['tail']
        before, after = [entries for _, entries in snapshots]
        self.need(tail['repo'] == self.repo and tail['refused'] == '' and tail['queue_read_at']
                  and tail['queue_entries'] == len(before), 'candidate did not record the queue with the retained entries')
        return before, after, tail['queue_cap']

    def authorized_webhook_app(self, route, response):
        app = self.github_body(response, 'GET', '/app')
        app_id = app['id']
        self.need(type(app_id) is int and app_id > 0 and app_id == self.c['routes'][route]['app_id'],
                  'webhook credential does not belong to the authorized App')
        return app_id

    def delivery_receipt(self, route, consumed):
        raw = self.load(consumed['capture'])
        self.authorized_webhook_app(route, raw['app'])
        github = raw['body']
        return self.github_body(raw, 'GET', f'/app/hook/deliveries/{github["id"]}')

    def delivery_effect(self, kind, github, consumed):
        record = self.load(consumed['effect_capture'])
        self.need(record['deployment_id'] == self.c['routes'][consumed['route']]['deployment_id'],
                  'delivery effect is not from the serving route’s deployment')
        envelope, applied, row = (record[k] for k in ('envelope', 'applied', 'observation'))
        payload = github['request']['payload']
        normalized = json.loads(envelope['payload'])
        event = 'readiness_status' if kind == 'status' else 'policy'
        topic = 'notifications.github.' + self.repo.lower().replace('/', '.') + '.repository'
        self.need(envelope['source'] == 'github' and envelope['source_event_id'] == github['guid']
                  and envelope['github_event'] == kind and envelope['topic'] == topic
                  and normalized['repo'] == self.repo and normalized['kind'] == event
                  and applied['delivery_id'] == github['guid'] and applied['effect'] == 'merge_window',
                  'GitHub delivery was not applied from the matching listener envelope')
        before, after = row['before'], row['after']
        instant = lambda t: dt.datetime.fromisoformat(t.replace('Z', '+00:00'))
        fence = instant(row['github_readiness_invalidated_at'])
        self.need(row['repo'] == self.repo and type(row['number']) is int and row['number'] > 0
                  and before['head'] == after['head'] == consumed['head']
                  and OID.fullmatch(after['head']) and before['base'] == after['base'] and OID.fullmatch(after['base'])
                  and 'refs/heads/' + after['base_ref'] == consumed['ref'] == 'refs/heads/' + before['base_ref']
                  and instant(before['read_at']) < fence < instant(after['read_at'])
                  and instant(github['delivered_at']) <= instant(applied['applied_at']) <= fence,
                  'delivery claim has no fresh observation of the affected subject')
        if kind == 'status':
            context, sha, when = (payload[k] for k in ('context', 'sha', 'created_at'))
            self.need(all(normalized[k] == payload[k] for k in ('sha', 'context', 'state', 'created_at'))
                      and context in after['rules']['required'] and payload['state'] in ('pending', 'success', 'failure', 'error'),
                      'status event did not change a required context')
            expected = payload['state'].upper()
            def matching(observation):
                return [c for key in ('head_checks', 'merge_checks') if (checks := observation.get(key))
                        and checks['commit'] == sha for c in checks['contexts']
                        if c['name'] == context and not c.get('run') and not c.get('app')]
            self.need(any(c['state'] == expected and instant(c['at']) == instant(when) for c in matching(after))
                      and all(c['state'] != expected for c in matching(before)),
                      'refreshed status does not match the delivered change and timestamp')
        else:
            rule = payload['repository_ruleset']
            conditions = rule['conditions']['ref_name']
            self.need(normalized['action'] == payload['action'] == 'edited' and type(rule['id']) is int
                      and rule['target'] == 'branch' and json.loads(envelope['github_body']) == payload
                      and consumed['ref'] in conditions['include'] and not conditions['exclude'],
                      'ruleset delivery did not apply to the exact target branch')
            changed = [r['parameters']['required_approving_review_count']
                       for r in rule['rules'] if r['type'] == 'pull_request']
            self.need(len(changed) == 1 and after['rules']['ref'] == before['rules']['ref'] == after['base_ref']
                      and fence < instant(after['rules']['read_at'])
                      and before['rules']['reviews']['Approvals'] != changed[0] == after['rules']['reviews']['Approvals'],
                      'no fresh read of the changed effective approval rule')
        return applied['delivery_id'], applied['effect']