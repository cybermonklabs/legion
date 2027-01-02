"""join_search.py <movers.tsv> [main commit]: joins the movers onto main one after the other and searches the result for calls of /api/v1.

In a new pod: JOIN_ROOT is an existing folder with a folder waiting/ in it, and JOIN_REPO a clone made with
git clone --filter=blob:none --no-checkout https://github.com/cybermonklabs/legion <folder>

It pushes nothing and moves no branch. It writes waiting/search-<time>.md and keeps every conflict of a program's file in waiting/search-<time>/.
"""
import collections, json, os, re, subprocess, sys, time
T = os.environ.get('JOIN_ROOT', '/legion/scratch/tmp').rstrip('/') + '/'; W = T + 'waiting/'; REPO = os.environ.get('JOIN_REPO', T + 'clones/me'); SLUG = 'cybermonklabs/legion'
ENV = dict(os.environ, GIT_NO_LAZY_FETCH='1', GIT_AUTHOR_NAME='join_search', GIT_AUTHOR_EMAIL='join_search@localhost', GIT_COMMITTER_NAME='join_search', GIT_COMMITTER_EMAIL='join_search@localhost')
ENV.pop('GIT_INDEX_FILE', None)
PROGRAMS = ['packages/envoy-client', 'packages/contracts/src', 'packages/claude-envoy', 'packages/pi-envoy', 'packages/pi-legion', 'packages/pi-shared', 'packages/cipher-client', 'packages/dispatch-client', 'packages/daemon/cmd', 'packages/daemon/docker', 'packages/daemon/internal', 'packages/envoy/internal/roles', 'packages/envoy/dispatchsettings', 'packages/envoy/cmd/envoy', 'packages/envoy/cmd/envoy-agent', 'packages/envoy/cmd/agent-secrets', 'plugins', 'skills', 'scripts/install-role-files.sh', 'scripts/activate-role.sh']
NOT_SHIPPED = re.compile(r'(__tests__/|\.test\.|_test\.go|/tests?/|/testdata/|/fixtures/|test-support|CHANGELOG|/\.changes/|/store/migrations/|^packages/(pi-legion|pi-envoy|envoy-client)/scripts/|ARCHITECTURE\.md|AGENTS\.md|^packages/contracts/src/generated/)')
PATTERN = r'api/v1|"v1"|' + "'v1'" + r'|/api/\$\{|/api/%s|/api/v\$|"/?api/v?"|"api", [a-zA-Z]|API_V1|apiV1'
NOT_DISPATCH = re.compile(r'api/v1/namespaces|ateapi/v1|Version: +"v1"|apiVersion|cgroup|RecordVersion|AGENT_INPUT_VERSION|"release", "|gh|/v1/(interests|enrollments|oauth)|ghCacheKeyField|sqlite')
TEAM = [(r'direct-replies|/comments|comment', 'INFRA-10465'), (r'/messages|"messages"|[mM]essage', 'INFRA-10495'), (r'events|[sS]earch', 'INFRA-10462'), (r'asks|[aA]sk', 'INFRA-10469'), (r'results|answers|/agents$|/agents |[rR]esult|Answers|transcript|handoff', 'INFRA-10471'), (r'artifact|markdown|premortem|liveText|docRead|specForm|fileVersion|blocks', 'INFRA-10464'), (r'projects|settings|whoami|sources|credential|people|tokens|daemon', 'INFRA-10470'), (r'issues|claim|rank|plans|checks', 'INFRA-10468')]

COMMIT = re.compile(r'[0-9a-f]{12,40}$')

def say(*a): print(time.strftime('%T', time.gmtime()), *a, flush=True)
def git(*a, ok=(0,), data=None, text=True):
    r = subprocess.run(['git', *a], cwd=REPO, env=ENV, input=data, capture_output=True, text=text, errors='replace' if text else None)
    if r.returncode not in ok: raise SystemExit('git %s: %s %s' % (' '.join(a)[:160], r.returncode, (r.stderr if text else r.stderr.decode(errors='replace'))[:400]))
    return r.stdout if ok == (0,) else (r.returncode, r.stdout)
def have(c): return subprocess.run(['git', 'cat-file', '-e', c + '^{commit}'], cwd=REPO, env=ENV, capture_output=True).returncode == 0
def ancestor(a, b): return subprocess.run(['git', 'merge-base', '--is-ancestor', a, b], cwd=REPO, env=ENV).returncode == 0
def fetch(args, data=None):
    for n in (1, 2):
        r = subprocess.run(['flock', '-w', '3000', T + 'git.lock', 'timeout', '900', 'git', *args], cwd=REPO, env=ENV, input=data, capture_output=True, text=True)
        say('fetch', 'try', n, 'exit', r.returncode, r.stderr[-200:].strip())
        if r.returncode == 0: return True
    return False
def contents(pairs):
    want = set()
    for a, b in pairs:
        for l in git('diff-tree', '-r', '--no-renames', a, b).splitlines():
            want.update(x for x in l.split()[2:4] if set(x) != {'0'})
    r = subprocess.run(['git', 'cat-file', '--batch-check'], cwd=REPO, env=ENV, input='\n'.join(want) + '\n', capture_output=True, text=True).stdout
    miss = [l.split()[0] for l in r.splitlines() if l.endswith('missing')]
    if miss:
        say('contents to fetch:', len(miss))
        if not fetch(['-c', 'fetch.negotiationAlgorithm=noop', 'fetch', '-q', 'origin', '--no-tags', '--no-write-fetch-head', '--recurse-submodules=no', '--filter=blob:none', '--stdin'], '\n'.join(miss) + '\n'): raise SystemExit('the contents could not be fetched')
def shipped(p): return any(p == x or p.startswith(x + '/') for x in PROGRAMS) and not NOT_SHIPPED.search(p)
def show(c, p):
    r = subprocess.run(['git', 'show', '%s:%s' % (c, p)], cwd=REPO, env=ENV, capture_output=True); return r.stdout.decode(errors='replace') if r.returncode == 0 else ''
METHOD = re.compile(r'^(?:  )?(?:export )?(?:async |static |private |function |const )*([#\w]+)(?:<[^(]*>)?(?:\(| = )')
def comment(p, s): return s.startswith(('//', '*', '/*', '--')) or (p.endswith(('.sh', '.toml', '.yaml', '.yml', '.py')) and s.startswith('#'))
def hits(c):
    """{(file, method or '', line without its old version): (count, kind, first line number)} of a commit or tree"""
    _, out = git('grep', '-nIE', PATTERN, c, '--', *PROGRAMS, ok=(0, 1)); by = collections.defaultdict(list)
    for l in out.splitlines():
        p, n, s = l.split(':', 1)[1].split(':', 2)
        if shipped(p) and not NOT_DISPATCH.search(s.replace('GET', '')) and not comment(p, s.strip()): by[p].append((int(n), s.strip()))
    found = {}
    for p, rows in by.items():
        lines = show(c, p).split('\n') if p.endswith('.ts') else []
        for n, s in rows:
            m = ''
            for k in range(min(n, len(lines)) - 1, -1, -1):
                g = METHOD.match(lines[k])
                if g and g.group(1) not in ('if', 'for', 'while', 'switch', 'return', 'catch', 'const', 'let'): m = g.group(1); break
            if p.endswith('dispatch-commands/api.ts'): kind = 'table'
            elif re.search(r'"v1"|' + "'v1'", s): kind = 'call'
            elif re.search(r'"api", [a-zA-Z]', s) and 'api/v1' not in s: kind = 'variable'
            elif p.endswith('.sh') or re.search(r'(fetch|request|get|http\.\w+|call\w*)\(.*api/v1', s): kind = 'call'
            elif 'api/v1' in s: kind = 'text'
            else: kind = 'variable'
            key = (p, m, re.sub(r'\s+', ' ', s)); old = found.get(key); found[key] = (1 + (old[0] if old else 0), kind, old[2] if old else n)
    return found
def same(k):
    p, m, s = k; a = re.search(r'"v1",?(.*)', s); return (p, m, re.sub(r'[^a-zA-Z#/{}-]', '', re.sub(r'await this\.#resolveIssue\([^)]*\)', 'key', a.group(1))) if a else '')
def team(k):
    p, m, s = k
    for src in (s.split('"v1"', 1)[-1] if '"v1"' in s else s, m, p):
        for r, t in TEAM:
            if re.search(r, src): return t
    return 'nobody named'
def resolve(ours, base, theirs, note):
    d = subprocess.check_output(['mktemp', '-d', T + 'waiting/merge.XXXX'], text=True).strip()
    for n, t in (('o', ours), ('b', base), ('t', theirs)): open(d + '/' + n, 'w').write(t)
    out = subprocess.run(['git', 'merge-file', '-p', '--diff3', '-L', 'OURS', '-L', 'BASE', '-L', 'THEIRS', d + '/o', d + '/b', d + '/t'], capture_output=True, text=True, errors='replace').stdout
    for n in 'obt': os.unlink(d + '/' + n)
    os.rmdir(d); hunks = []
    def pick(g):
        o, b, t = g.groups(); old = lambda x: len(re.findall(PATTERN, x)); take = t if old(t) < old(o) else o
        if old(o) + old(b) + old(t): hunks.append(g.group(0))
        return take
    text = re.sub(r'^<<<<<<< OURS\n(.*?)^\|\|\|\|\|\|\| BASE\n(.*?)^=======\n(.*?)^>>>>>>> THEIRS\n', pick, out, flags=re.S | re.M)
    if hunks: open(note, 'a').write('\n\n'.join(hunks) + '\n')
    return text, len(hunks)
def join(j, head, base, name, outdir):
    a = ['merge-tree', '--write-tree'] + (['--merge-base=' + base] if base else []) + [j, head]
    code, out = git(*a, ok=(0, 1)); rows = out.split('\n'); tree = rows[0]
    if code == 0: return tree, [], []
    st = collections.defaultdict(dict)
    for l in rows[1:]:
        g = re.match(r'(\d{6}) ([0-9a-f]{40}) ([123])\t(.*)$', l)
        if not g: break
        st[g.group(4)][g.group(3)] = (g.group(1), g.group(2))
    idx = outdir + '/index'; env = dict(ENV, GIT_INDEX_FILE=idx); run = lambda *a: subprocess.run(['git', *a], cwd=REPO, env=env, check=True, capture_output=True, text=True).stdout
    run('read-tree', tree); ours, other = [], []
    for p, s in st.items():
        blob = lambda n: git('cat-file', 'blob', s[n][1], text=False).decode(errors='replace') if n in s else ''
        if shipped(p) and '2' in s and '3' in s:
            text, n = resolve(blob('2'), blob('1'), blob('3'), '%s/%s-%s' % (outdir, name.strip('#'), p.replace('/', '_')))
            oid = subprocess.run(['git', 'hash-object', '-w', '--stdin'], cwd=REPO, env=env, input=text.encode(), capture_output=True, check=True).stdout.decode().strip()
            run('update-index', '--add', '--cacheinfo', '100644,%s,%s' % (oid, p)); ours.append((p, n))
        else:
            keep = s.get('2') if not shipped(p) else (s.get('2') if '3' in s or '1' not in s else None)
            if keep: run('update-index', '--add', '--cacheinfo', '%s,%s,%s' % (keep[0], keep[1], p))
            else: run('update-index', '--force-remove', p)
            other.append(p)
    tree = run('write-tree', '--missing-ok').strip(); os.unlink(idx); return tree, ours, other

def main():
    stamp = time.strftime('%Y%m%d-%H%M', time.gmtime()); out = W + 'search-' + stamp; os.makedirs(out, exist_ok=True)
    movers = []
    for l in open(sys.argv[1]):
        if not l.strip() or re.match(r'# ', l): continue
        f = (l.rstrip('\n').split('\t') + [''] * 5)[:5]; movers.append(dict(zip(('name', 'ref', 'was', 'team', 'base'), (x.strip() for x in f))))
    refs = {m['name']: ('refs/%s/head' % m['ref'] if m['ref'].startswith('pull/') else 'refs/heads/' + m['ref']) for m in movers if not COMMIT.match(m['ref'])}
    now = dict(reversed(l.split('\t')) for l in subprocess.run(['timeout', '120', 'git', 'ls-remote', 'https://github.com/' + SLUG, 'refs/heads/main', *refs.values()], capture_output=True, text=True, check=True).stdout.splitlines())
    base = sys.argv[2] if len(sys.argv) > 2 else now['refs/heads/main']; say('main', base)
    nums = [m['ref'].split('/')[1] for m in movers if m['ref'].startswith('pull/')]; state = {}
    if nums:
        q = 'query{r:repository(owner:"cybermonklabs",name:"legion"){%s}}' % ' '.join('p%s:pullRequest(number:%s){state}' % (n, n) for n in nums)
        state = {k[1:]: v['state'] for k, v in json.loads(subprocess.run(['gh', 'api', 'graphql', '-f', 'query=' + q], capture_output=True, text=True, check=True).stdout)['data']['r'].items()}
    for m in movers:
        m['head'] = now.get(refs[m['name']]) if m['name'] in refs else subprocess.run(['gh', 'api', 'repos/%s/commits/%s' % (SLUG, m['ref']), '--jq', '.sha'], capture_output=True, text=True).stdout.strip() or None
        m['state'] = state.get(m['ref'].split('/')[-1], '') if m['ref'].startswith('pull/') else 'no pull request'
    need = [c for c in [base] + [m['head'] for m in movers if m['head'] and m['state'] != 'MERGED'] if not have(c)]
    say('commits to fetch:', len(need))
    for c in need:
        if not fetch(['fetch', '-q', 'origin', '--no-tags', '--no-write-fetch-head', '--filter=blob:none', c]): say('not fetched:', c)
    if not have(base): raise SystemExit('main is not here')
    contents_needed(base); start = hits(base); say('main holds', sum(v[0] for v in start.values()), 'lines')
    j = base; took, gave = {}, {}
    for m in movers:
        m['ours'], m['other'] = [], []
        if m['state'] == 'MERGED': m['how'] = 'merged on GitHub'; continue
        if not m['head']: m['how'] = 'NOT JOINED: the branch is gone'; continue
        if not have(m['head']): m['how'] = 'NOT JOINED: the head could not be fetched'; continue
        if ancestor(m['head'], base): m['how'] = 'in main already'; continue
        if ancestor(m['head'], j): m['how'] = 'came with another mover'; continue
        own = m['base'] or git('merge-base', base, m['head']).split()[0]; mb = m['base'] or git('merge-base', j, m['head']).split()[0]
        contents([(own, m['head']), (mb, m['head']), (mb, j)]); contents_needed(own); contents_needed(m['head'])
        a, b = collections.Counter(), collections.Counter()
        for c, h in ((a, hits(own)), (b, hits(m['head']))):
            for k, v in h.items():
                if v[1] in ('call', 'text'): c[same(k) if v[1] == 'call' else k] += v[0]
        took[m['name']], gave[m['name']] = a - b, b - a
        tree, m['ours'], m['other'] = join(j, m['head'], m['base'], m['name'], out)
        m['how'] = 'joined' if not m['ours'] + m['other'] else 'joined with conflicts'
        j = git('commit-tree', tree, '-p', j, '-p', m['head'], '-m', 'search only: ' + m['name']).strip(); say(m['name'], m['how'], len(m['ours']), len(m['other']))
    end = hits(j); say('joined', j)
    known = collections.Counter()
    for k, v in start.items(): known[same(k) if v[1] == 'call' else k] += v[0]
    rows = []
    for k, (n, kind, line) in sorted(end.items()):
        s = same(k) if kind == 'call' else k
        rows.append(dict(key=k, n=n, kind=kind, line=line, team=team(k), takes=[x for x in took if took[x][s]], brings=[x for x in gave if gave[x][s]] if not known[s] else []))
    report(out, stamp, base, j, movers, rows); say('join_search.py ends')
def contents_needed(c):
    """fetches the contents of the programs' files at one commit that the store lacks; git grep needs them all"""
    want = {l.split()[2] for l in git('ls-tree', '-r', c, '--', *PROGRAMS).splitlines() if l.split()[1] == 'blob'}
    r = subprocess.run(['git', 'cat-file', '--batch-check'], cwd=REPO, env=ENV, input='\n'.join(want) + '\n', capture_output=True, text=True).stdout
    miss = [l.split()[0] for l in r.splitlines() if l.endswith('missing')]
    if miss:
        say('contents of', c[:12], 'to fetch:', len(miss))
        if not fetch(['-c', 'fetch.negotiationAlgorithm=noop', 'fetch', '-q', 'origin', '--no-tags', '--no-write-fetch-head', '--recurse-submodules=no', '--filter=blob:none', '--stdin'], '\n'.join(miss) + '\n'): raise SystemExit('the contents could not be fetched')
    return bool(miss)
def report(out, stamp, base, j, movers, rows):
    L = []; w = L.append; cell = lambda s: s.replace('|', '\\|').replace('`', "'")[:150]
    left = [r for r in rows if r['kind'] == 'call' and not r['takes']]; clash = [r for r in rows if r['kind'] == 'call' and r['takes']]
    w('# Calls of /api/v1 after the join, %s UTC' % stamp); w(''); w('Main `%s` with the movers of the list joined in its order. The joined commit is `%s`, local only.' % (base[:12], j[:12])); w('')
    w('- Calls that no joined mover removes: **%d**' % sum(r['n'] for r in left)); w('- Calls that a mover removes and that stayed because of a conflict in the join: **%d**. Read each one.' % sum(r['n'] for r in clash))
    w('- Texts that name `/api/v1`: %d. Rows of the table of `dispatch api`: %d. Addresses built with a variable: %d.' % tuple(sum(r['n'] for r in rows if r['kind'] == k) for k in ('text', 'table', 'variable'))); w('')
    w('## Left, by team'); w(''); w('| Team | File and line | Method | Call | |'); w('| --- | --- | --- | --- | --- |')
    for r in sorted(left, key=lambda r: (r['team'], r['key'][0], r['line'])): w('| %s | `%s` %d | `%s` | `%s` | %s |' % (r['team'], r['key'][0].replace('packages/', ''), r['line'], r['key'][1], cell(r['key'][2]), 'new, from ' + ', '.join(r['brings']) if r['brings'] else ''))
    w(''); w('## Stayed because of a conflict'); w(''); w('| Team | File and line | Method | Call | Removed by |'); w('| --- | --- | --- | --- | --- |')
    for r in clash: w('| %s | `%s` %d | `%s` | `%s` | %s |' % (r['team'], r['key'][0].replace('packages/', ''), r['line'], r['key'][1], cell(r['key'][2]), ', '.join(r['takes'])))
    for kind, title in (('text', 'Texts'), ('variable', 'Built with a variable: read by hand')):
        w(''); w('## ' + title); w(''); w('| Team | File and line | Line | Removed by |'); w('| --- | --- | --- | --- |')
        for r in rows:
            if r['kind'] == kind: w('| %s | `%s` %d | `%s` | %s |' % (r['team'], r['key'][0].replace('packages/', ''), r['line'], cell(r['key'][2]), ', '.join(r['takes'])))
    w(''); w('## The movers'); w(''); w('| Mover | Team | Head | State | Join | Conflicts in the programs | Other files in conflict |'); w('| --- | --- | --- | --- | --- | --- | --- |')
    for m in movers:
        moved = ' (was %s)' % m['was'] if m['was'] and m['head'] and not m['head'].startswith(m['was']) else ''
        w('| %s | %s | `%s`%s | %s | %s | %s | %d |' % (m['name'], m['team'], (m['head'] or '-')[:12], moved, m['state'], m['how'], ', '.join('`%s`' % p.split('/')[-1] + (' (%d of an old address)' % n if n else '') for p, n in m['ours']), len(m['other'])))
    w(''); w('A conflict in a program is solved for the search alone: per place, the side with fewer old addresses. The places are kept in `%s/`. In all other files the side of the join so far stays.' % out)
    open(out + '.md', 'w').write('\n'.join(L) + '\n'); print(out + '.md')
main()
