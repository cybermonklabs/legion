import subprocess, sys, pathlib
clone = '/legion/repos/github.com/cybermonklabs/legion'
rev, out, *paths = sys.argv[1:]
if paths == ['-']:
    paths = sys.stdin.read().split()
p = subprocess.Popen(['git', '-C', clone, 'cat-file', '--batch'], stdin=subprocess.PIPE, stdout=subprocess.PIPE)
for path in paths:
    p.stdin.write(f'{rev}:{path}\n'.encode()); p.stdin.flush()
    head = p.stdout.readline().decode().split()
    if head[-1] == 'missing':
        print('missing', path); continue
    data = p.stdout.read(int(head[2])); p.stdout.read(1)
    to = pathlib.Path(out, path); to.parent.mkdir(parents=True, exist_ok=True); to.write_bytes(data)
p.stdin.close(); print('exit', p.wait(), len(paths), 'files')
