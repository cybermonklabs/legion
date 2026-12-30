"""serveonly.py <probe folder> <out.go>: the part of the tester's rig that serves a kept database, without the generator, which a head far ahead of the reference no longer has. Each declaration is taken as it stands."""
import re, sys
probe, out = sys.argv[1:]
def decls(name):
    """The top declarations of a file, each with the comment above it, and the paths it imports."""
    s = open(f'{probe}/{name}').read(); head, body = re.match(r'(?s)(package .*?\nimport \(\n.*?\n\)\n)(.*)', s).groups(); found, at = {}, [m.start() for m in re.finditer(r'(?m)^(?://[^\n]*\n)*(?:func|type|var|const) ', body)] + [None]
    for a, b in zip(at, at[1:]):
        text = body[a:b].rstrip() + '\n'; m = re.search(r'(?m)^(?:func (?:\(\w+ \*?(\w+)\) )?(\w+)|(?:type|var|const) (\w+))', text); found[(m[1] + '.' if m[1] else '') + (m[2] or m[3])] = text
    return found, re.findall(r'(?m)^\t((?:\w+ )?"[^"]+")$', head)
serve, a = decls('z_tester_serve_test.go'); replay, b = decls('z_tester_replay_test.go'); search, c = decls('z_tester_search_test.go')
kept = [t for n, t in serve.items() if n not in ('TestTesterBuildS', 'zRenameTo', 'zKeepPlaces')] + [replay[n] for n in replay if n == 'zReplayed' or n.startswith('zSlowEmbedder')] + [search['zOpen'], search['zSetWhole']]
text = '\n'.join(kept).replace('for line := range strings.Lines(string(lines)) {\n', 'for line := range strings.Lines(string(lines)) {\n\t\tif strings.Contains(line, `"level":"ERROR"`) {\n\t\t\tfmt.Print("SERVER " + line)\n\t\t}\n', 1); names = lambda i: i.split()[0] if ' ' in i else {'v5': 'pgx', 'v2': 'rand'}.get(i.strip('"').split('/')[-1], i.strip('"').split('/')[-1])
used = sorted({i for i in a + b + c if re.search(rf'(?<![\w.]){names(i)}\.', text)}, key=lambda i: (i.split()[-1].count('.') > 0, 'sjawhar' in i, i.split()[-1]))
open(out, 'w').write('package api\n\nimport (\n' + ''.join(f'\t{i}\n' for i in used) + ')\n\n' + text)
