"""commit.py <head> <base rev> <ref> <message file>: gofmt over the edited files, and one commit of them on base, in qf.git."""
import json, os, subprocess, sys, tempfile
head, base, ref, message = sys.argv[1:5]
G = ['git', '--git-dir=qf.git']
edit = json.load(open(f'/tmp/srv-10462/edit.{head}.json'))
src = json.load(open('/tmp/srv-10462/t.json'))
edit = {p: t for p, t in edit.items() if t != src.get(p)}
with tempfile.TemporaryDirectory(dir='/dev/shm') as tmp:
    names = {}
    for k, (p, t) in enumerate(edit.items()):
        names[p] = f'{tmp}/{k}.go' if p.endswith('.go') else f'{tmp}/{k}.txt'
        open(names[p], 'w').write(t)
    go = [f for f in names.values() if f.endswith('.go')]
    r = subprocess.run(['gofmt', '-w', *go], capture_output=True, text=True)
    if r.returncode:
        sys.exit(r.stderr[:3000])
    out = {p: open(f).read() for p, f in names.items()}
who = subprocess.check_output(G + ['log', '-1', '--format=%an <%ae>', 'refs/a/dropv2'], text=True).strip()
when = subprocess.check_output(['date', '+%s +0000'], text=True).strip()
def data(b):
    return b'data %d\n' % len(b) + b + b'\n'
s = [f'commit {ref}\nauthor {who} {when}\ncommitter {who} {when}\n'.encode(), data(open(message, 'rb').read()), f'from {base}\n'.encode()]
for p in sorted(out):
    s += [f'M 100644 inline {p}\n'.encode(), data(out[p].encode())]
subprocess.run(G + ['fast-import', '--quiet', '--force'], input=b''.join(s), check=True)
print(subprocess.check_output(G + ['log', '-1', '--format=%H %an', ref], text=True).strip(), len(out), 'files')
