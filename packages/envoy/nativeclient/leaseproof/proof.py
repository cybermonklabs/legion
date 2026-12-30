# proof.py: each fault that was real and has been repaired, on the state of the part that had it, under today's judge.
# For each it plays the seeds that found it, in both ways, and says whether the judge still stops there and by what.
# Ends with 1 if one of them is no longer seen.
import os, re, subprocess, sys
here = os.path.dirname(os.path.abspath(__file__)); os.makedirs(here + '/out', exist_ok=True)
env = dict(os.environ, GOWORK='off', GOFLAGS='-mod=mod -p=1 -buildvcs=false'); lock = os.environ.get('LOCK', '').split()
again, late = 'a claim follows a lost lease again without a pause', 'the leases are lost, and the claim after that is late'
round_, look = 'a read goes round without a pause', 'a look goes again without a pause, and the library has learned nothing since the last one went out'
beside, pend = 'a claim goes beside a hold, and no word of the host, no rule and no repeat asks for it', 'a claim for a pending role goes again without a pause'
unheard, doubt = 'a read goes again before its pause is over, and the one before has no answer', 'a claim for a hold in doubt goes again without a pause'
faults = [
    ('a `read` that says "nobody" brings the next one at once, in two orders ten times a second', '1239', '404687 406686', round_),
    ('the same, once', '1239', '404644 404032 405538 406221', look),
    ('a second soft claim 0.1 seconds after the first, for the same word again', '1239', '404487', 'a claim goes beside another call on who has the role, before its five seconds are over'),
    ('the `read` for a claim by force takes over older pauses', '1239', '404812', 'a claim by force waits for a look, and none goes for longer than its pause'),
    ('a soft claim beside a new hold, for a heartbeat from before it', '1239', '405935 440656', beside),
    ('a `read` goes beside a claim in the same moment', '1239', '442831', 'a read goes beside another call on who has the role, before its five seconds are over'),
    ("a heartbeat's `read` lends its short pause to those for a claim by force", '1239', '442845', look),
    ('the soft claim for a doubt goes only when a `read` has ended the doubt', '1312', '600067 649846', beside),
    ("the renewal under new rights doesn't go while a claim by force is open", '1312', '648646', 'a heartbeat passes after new rights, and no claim says where to push'),
    ('a `read` goes 15 seconds after the last one, which has no answer', '1334', '803150', unheard),
    ('a claim comes 3.5 seconds late after a refusal in the own name', '1334', '812853 817438', late),
    ("a refusal in a third session's name doesn't lengthen K2's waits", '1334', '810314', pend),
    ('a claim goes at once although the last try of the one before is seconds old', '1334', '1041647 1042158 102136', again),
    ('two series of claims beside each other, five to six a minute for good', '1334', 'K10', again),
    ('a try after a named wait does not renew the age of the claim that counts', '1409', '102136', again),
    ("a claim for a hold in doubt has no pause, or doesn't count (version 82)", '1449', '122988 400079 1241902 1241124', doubt),
    ("K2's waits begin anew after a short hold (version 82)", '1449', '1240557 1241652 1242560', pend),
    ('the `done` for an epoch that was over is taken for news (version 82)', '1449', '1321336', look),
    ('a `read` from before the release was known names a holder (version 82)', '1449', '1322074', 'the host hears that the role is pending, and no answer names another process of the session'),
    ('pending is counted before the host has heard it (version 83)', '1449', '1321681 1322365', 'a role is pending, and no claim goes for longer than its pause'),
]
def stops(text):
    found = {}
    for m in re.finditer(r'^EACH [^\n]*\n(.*?)\nEND$', text, re.M | re.S):
        seed = re.search(r'= seed (\d+)', m[1])[1]; wrong = re.search(r'([\d.]+) WRONG: ([^\n]*)', m[1])
        if wrong: found.setdefault(seed, []).append(wrong[2])
    return found
seen, missed = {}, []
for state in dict.fromkeys(f[1] for f in faults):
    binary = f'{here}/out/{state}.test'
    p = subprocess.run([*lock, 'go', 'test', '-c', '-vet=off', '-o', binary, f'./part{state}'], env=env, cwd=here, capture_output=True, text=True)
    if p.returncode: seen[state] = None; print(state, 'does not compile:', ' '.join(p.stderr.split())[:600]); continue
    seeds = ' '.join(s for f in faults if f[1] == state for s in f[2].split() if s != 'K10')
    play = lambda test, **more: subprocess.run([binary, '-test.v', '-test.parallel=2', '-test.run', test], env=dict(env, **more), capture_output=True, text=True, errors='replace').stdout
    text = play('^TestLeaseRandomOrders', EACH='1', SEEDS=seeds); open(f'{here}/out/{state}.log', 'w').write(text); seen[state] = stops(text)
    if any(f[1] == state and 'K10' in f[2] for f in faults):
        text = play('OnlyTheFirstTryIsAnswered'); open(f'{here}/out/{state}-k10.log', 'w').write(text); seen[state]['K10'] = re.findall(r'WRONG: ([^\n]*)', text)
print('| Fault | State | Seed | Seen by today\'s judge |\n| --- | --- | --- | --- |')
for fault, state, seeds, was in faults:
    for seed in seeds.split():
        now = (seen[state] or {}).get(seed, []) if seen[state] is not None else None
        if not now: missed.append(f'{seed} on {state}')
        said = 'NOT PLAYED' if now is None else 'NO' if not now else 'yes' if was in now else 'yes, but by: ' + now[0]
        print(f'| {fault} | {state} | {seed} | {said} |')
print(len(missed), 'not seen:', ', '.join(missed)); sys.exit(1 if missed else 0)
