"""second.py: the second reading. `await second()` checks that every server and worker runs the release of #22250, reads, and sends STOP if a number is not 0."""
import asyncio, json, re, shlex, time
P = '/legion/scratch/tmp/tester/prod'
CLONE = '/legion/scratch/tmp/tester/own'
ARCHITECT, REVIEWER = '01a2cf59-7ce0-7b27-9af0-3e22d04bcfbd', '01a2d1f6-450e-7277-9a51-827ce5f2862a'

def run(*cmd, cwd='/', timeout=50):
    """Run a command in the session's shell, which has the settings of gh and kubectl. Give (exit code, output with errors)."""
    try: return 0, sh(shlex.join(cmd), cwd=cwd, timeout=timeout).strip()
    except Exception as e: return getattr(e, 'exit_code', None) or 99, str(getattr(e, 'output', None) or e).strip()

def read_json(what, *cmd):
    code, out = run(*cmd)
    try: return json.loads(out[out.index('{'):]) if code == 0 else None, f'{what} gave no answer: {out[:250]}'
    except ValueError: return None, f'{what} gave no JSON: {out[:250]}'

def now(): return time.strftime('%H:%M:%SZ', time.gmtime())

def gate(merge=None):
    """Give (the commit that runs, None), or (None, why it is too early)."""
    if merge is None:
        pr, why = read_json('GitHub', 'gh', 'pr', 'view', '22250', '-R', 'cybermonklabs/legion', '--json', 'state,mergeCommit')
        if pr is None: return None, why
        if pr['state'] != 'MERGED': return None, '#22250 is not merged: ' + pr['state']
        merge = pr['mergeCommit']['oid']
    health, why = read_json('healthz', 'curl', '-s', '-m', '10', 'https://dispatch.theorem.dev/healthz')
    if health is None: return None, why
    commit, fleet = health['commit'], health['fleet_commit']
    if commit != fleet: return None, f'servers differ: commit {commit[:12]}, fleet_commit {str(fleet)[:12]}'
    for c in (merge, commit):
        if run('git', 'cat-file', '-e', c + '^{commit}', cwd=CLONE)[0]:
            run('git', 'fetch', '-q', '--no-tags', 'https://github.com/cybermonklabs/legion', c, cwd=CLONE)
    code = run('git', 'merge-base', '--is-ancestor', merge, commit, cwd=CLONE)[0]
    if code == 1: return None, f'production runs {commit[:12]}, without #22250 ({merge[:12]})'
    if code: return None, f'git could not compare {merge[:12]} and {commit[:12]}'
    pods, why = read_json('the cluster', 'kubectl', '--context', 'dispatch', '-n', 'dispatch', 'get', 'pods', '-l', 'app in (dispatch,dispatch-worker)', '-o', 'json')
    if pods is None: return None, why
    pods = pods['items']
    kinds = {p['metadata']['labels']['app'] for p in pods}
    images = {c['image'] for p in pods for c in p['spec']['containers'] if c['name'] == 'envoy-dispatch'}
    unready = [p['metadata']['name'] for p in pods if p['metadata'].get('deletionTimestamp') or not all(s['ready'] for s in p['status'].get('containerStatuses', [{'ready': False}]))]
    if kinds != {'dispatch', 'dispatch-worker'} or len(images) != 1 or unready:
        return None, f'pods: kinds {sorted(kinds)}, {len(images)} images, not ready or leaving {unready}'
    return commit, None

LINE = re.compile(r"agreements with a decision (\d+) \| rows of decision_keeps (\d+) \| apart by the migration's comparison (\d+) \| stored links (\d+), in force (\d+), of these without an agreement (\d+) \| stored values (\d+), in force (\d+), of these without an agreement (\d+)")

def judge(text):
    """Give (the three numbers, a line that says all), or (None, why there is none)."""
    m = LINE.search(text)
    if not m: return None, 'NO READING: ' + text[-400:]
    n = [int(x) for x in m.groups()]
    return (n[2], n[5], n[8]), m[0]

def differs(numbers):
    """Say in plain sentences what the numbers that are not 0 mean."""
    apart, links, values = numbers
    said = []
    if apart: said.append(f"For {apart} decision{'s' * (apart > 1)}, the old table decision_keeps and the new table agreements do not say the same about who agreed.")
    if links: said.append(f"{links} stored link{'s' * (links > 1)} kept_by in force {'have' if links > 1 else 'has'} no agreement in the table agreements.")
    if values: said.append(f"{values} stored value{'s' * (values > 1)} kept_text_sum in force {'have' if values > 1 else 'has'} no agreement in the table agreements.")
    if links or values: said.append('The next release would delete what has no agreement, and nothing else keeps it.')
    else: said.append('The migration of the next release would stop at this and delete nothing, so that release could not go out.')
    return ' '.join(said)

async def second(merge=None, dry=False, text=None):
    began = now()
    commit, early = gate(merge)
    if early: return f'{began} TOO EARLY, nothing read: {early}'
    if text is None: text = run('bash', P + '/ready.sh')[1]
    numbers, line = judge(text)
    if numbers is None: return f'{began} {commit[:12]} {line}'
    if not any(numbers): return f'{began} {commit[:12]} ALL THREE ARE 0. {line}\n{text}'
    stop = f"""STOP. INFRA-10514's tester: block the next move of production now. Production at {commit[:12]}, read at {now()}, every server and worker on it.

WHAT DIFFERS, for the review: {differs(numbers)}

THE NUMBERS: decisions apart {numbers[0]}, links without an agreement {numbers[1]}, values without an agreement {numbers[2]}.

I look for the cause now, and write to you both when the reason is gone.

The whole line: {line}"""
    if dry: return f'{began} WOULD SEND to both:\n{stop}'
    sent = await asyncio.gather(*(tool.write(path='xd://envoy_send', content=json.dumps({'session_id': to, 'message': stop}), i='STOP: the old places hold something that agreements lacks') for to in (REVIEWER, ARCHITECT)), return_exceptions=True)
    return f'{began} STOP SENT: ' + ' | '.join(str(s)[:120] for s in sent) + '\n' + text
