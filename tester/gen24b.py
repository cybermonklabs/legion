import difflib, os, re, subprocess, sys
C, N, OUT = '/legion/scratch/tmp/t2/clone', sys.argv[1], '/legion/scratch/tmp/t2/work/p24'
P21 = '/legion/scratch/tmp/t2/work/p21/'
D = 'packages/envoy/internal/dispatch/'; K = D + 'statements/kinds.txt'; TS = D + 'store/table_statements.txt'
SEVEN = ['priority', 'step', 'plan', 'milestone', 'attestation', 'attestation_run', 'pull_request_attestation']
env = {**os.environ, 'GIT_INDEX_FILE': '/legion/scratch/tmp/t2/up/idx24'}
def git(*a, **k): return subprocess.run(['git', '-C', C, *a], check=True, capture_output=True, text=True, env=env, **k).stdout
git('read-tree', N)
def old(path): return git('show', f'{N}:{path}')
def save(name, path, new):
    a = old(path); assert a != new, name
    d = ''.join(difflib.unified_diff(a.splitlines(True), new.splitlines(True), 'a/' + path, 'b/' + path)); open(f'{OUT}/{name}.patch', 'w').write(f'diff --git a/{path} b/{path}\n' + d)
def gone(name, path, key):
    a = old(path).splitlines(True); b = [l for l in a if not l.startswith(key + ' ')]; assert len(a) - len(b) == 1, key; save(name, path, ''.join(b))
def nokind(l):
    m = re.match(r'node/(\w+) ', l); return re.sub(r' \| kind ' + m[1] + r'(?= \||$)', '', l) if m and m[1] in SEVEN else l
a = old(K).split('\n'); b = [nokind(l) for l in a]; assert sum(x != y for x, y in zip(a, b)) == 7; save('seven_no_kind', K, '\n'.join(b))
gone('milestone_none', K, 'node/milestone'); gone('reports_none', K, 'link/reports'); gone('table_copies_none', TS, 'table_copies')
def form(name, src, x, y):
    s = open(P21 + src).read(); assert x in s, (src, x); open(f'{OUT}/{name}.patch', 'w').write(s.replace(x, y))
form('handoff_migration', 'step_migration.patch', "'step'", "'handoff'"); form('plan_type_gone', 'type_gone_migration.patch', "'callout'", "'plan'")
V = "values ('decision', 'one', 'decision'"
for name, kind, typ in (('left_block_step', 'block', 'step'), ('left_step_plan', 'step', 'plan'), ('left_step_step', 'step', 'step'), ('left_handoff_type', 'handoff', 'handoff')): form(name, 'pair_left.patch', V, f"values ('{kind}', 'one', '{typ}'")
OLD = 'node_none node_copy node_own link_none link_copy link_own graph_link_none graph_node_none graph_own pair_declared pair_declared_type pair_line pair_own pair_no_kind_line pair_migration pair_left pair_left_own type_gone_migration left_by_a_small_test left_in_database view_fixed_none command_none command_copy command_own command_alone command_milestone_none help_cut store_unplugged sensor_unplugged left_pair'.split()
for n in OLD: open(f'{OUT}/{n}.patch', 'w').write(open(P21 + n + '.patch').read())
G = D + 'graphstore/kinds.go'; MT = 'packages/contracts/src/dispatch-tools/dispatch_milestone.ts'; MG = D + 'toolspec/dispatch_tool_dispatch_milestone_generated.go'
def after(text, start, new):
    L = text.splitlines(True); i = [k for k, l in enumerate(L) if re.match(start, l)]; assert len(i) == 1, (start, len(i)); L.insert(i[0] + 1, new + '\n'); return ''.join(L)
def put(text, *new):
    L = text.splitlines(True)
    for n in new:
        k = n.split(' ')[0]; i = next((j for j, l in enumerate(L) if re.match(r'(link|node)/', l) and l.split(' ')[0] > k), len(L)); L.insert(i, n + '\n')
    return ''.join(L)
def many(name, files):
    d = ''
    for path, new in files: save('_part', path, new); d += open(f'{OUT}/_part.patch').read()
    os.remove(f'{OUT}/_part.patch'); open(f'{OUT}/{name}.patch', 'w').write(d)
TC = '\tTypeCourier                = declareType("courier", "courier")'; g0, k0 = old(G), old(K); withType = after(g0, r'\tTypeConstraint\s', TC)
many('graph_node_none', [(G, withType)])
many('graph_own', [(G, after(withType, r'\tLinkConstrainedBy\s', '\tLinkEscortedBy    = declareLink("escorted_by")')), (K, put(k0, 'link/escorted_by link | an issue has this session walk beside it | nearest link/followed_by: that one is for the news of a question', 'node/courier actor | somebody who carries a parcel from one desk to another | kind courier | nearest node/session: a session is an agent, and a courier is a vehicle'))])
many('pair_declared', [(G, g0 + '\nvar _ = declareType("decision", "decision")\n')]); many('pair_declared_type', [(G, g0 + '\nvar _ = declareType(blockKind, "artifact")\n')])
WAY = ' text | the list of what one bag holds | kind %s | nearest node/session: a session carries nothing'
many('pair_own', [(G, g0 + '\nvar _ = declareType("courier", "waybill")\n'), (K, put(k0, 'node/courier node | somebody who carries bags | nearest node/session: a session carries nothing', 'node/waybill' + WAY % 'courier'))])
many('pair_no_kind_line', [(K, put(k0, 'node/waybill' + WAY % 'satchel'))])
m, mg = old(MT), old(MG); m2 = re.sub(r'    nearest: \{\n.*?\n    \},\n', '', m, flags=re.S); mg2 = re.sub(r'\tNearest: .*\n', '', mg); many('command_milestone_none', [(MT, m2), (MG, mg2)])
bad = 0
for f in sorted(os.listdir(OUT)):
    r = subprocess.run(['git', '-C', C, 'apply', '--cached', '--check', f'{OUT}/{f}'], capture_output=True, text=True, env=env)
    if r.returncode: bad += 1; print('DOES NOT APPLY', f, r.stderr[:200])
print(len(os.listdir(OUT)), 'patches,', bad, 'do not apply')
