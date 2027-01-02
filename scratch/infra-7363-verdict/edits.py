"""edits.py: three small changes of the 900 KB scratch document on INFRA-7363, each read back right after its save."""
import hashlib, json, random, re, subprocess, time
NAME, ISSUE, ID = 'version-pass-proportion-check.md', 'INFRA-7363', 'daaab7d9-48dd-42f8-b769-33d22316145e'
D = '/legion/scratch/tmp/t7363/look107/'; r = random.Random(107)
def run(*a):
    p = subprocess.run(a, capture_output=True, text=True, stdin=subprocess.DEVNULL, cwd='/'); return p.returncode, p.stdout, p.stderr
def api(path): return json.loads(run('dispatch', 'api', '--path', path)[1])
now = lambda: time.strftime('%TZ', time.gmtime())
for k in range(3):
    t = api(f'/api/v1/artifacts/{ID}/text'); p = t['markdown'].rstrip('\n').split('\n\n'); i = 900 + 1700 * k; w = p[i].split(' '); old = ' '.join(w[3:])
    new = ' '.join(r.sample(w[3:-1], len(w) - 4)) + ' again.'; p[i] = ' '.join(w[:3]) + ' ' + new; text = '\n\n'.join(p) + '\n'
    n = t['version'] + 1; f = f'{D}e{n}.md'; open(f, 'w').write(text)
    c, o, e = run('dispatch', 'artifact', '--issue', ISSUE, '--name', NAME, '--path', f, '--summary', f'Test of INFRA-7363: about 100 letters changed in one paragraph', '--force', '--precondition-json', json.dumps({'document': t['token']}))
    got = api(f'/api/v1/artifacts/{ID}/versions/{n}')['markdown']
    print(now(), 'version', n, 'exit', c, '|', len(old), 'letters of paragraph', i + 1, 'changed | read back', len(got.encode()), 'bytes, same as sent:', got == text, hashlib.sha256(got.encode()).hexdigest()[:12], (e or o)[:200] if c else '', flush=True)
