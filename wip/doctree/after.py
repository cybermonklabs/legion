import pathlib, sys
pm = pathlib.Path('internal/dispatch/pmdoc'); dt = pathlib.Path('internal/dispatch/doctree')
hooks = dt / 'nohooks_test.go'
assert hooks.read_text().count('\nfunc ') == 1, hooks.read_text()
hooks.unlink()
p = pm / 'nohooks_test.go'; t = p.read_text()
head = '//go:build !testhooks\n\npackage pmdoc\n'
assert t.startswith(head)
p.write_text(t.replace(head, head + '''
func SetBlockIDGenerator(func() string) {
	panic("doctree lets a test mint the block ids only in a build with -tags testhooks")
}
''', 1))

src = pm / 'manifest.go'; t = src.read_text()
a = t.index('func init() {\n'); b = t.index('\n}\n', a) + 3
body = t[a:b]; t = t[:a] + t[b:].lstrip('\n')
if 'doctree.' not in t.replace('dispatch/doctree"', ''):
    t = t.replace('\n\n\t"github.com/sjawhar/envoy/internal/dispatch/doctree"\n', '\n', 1)
src.write_text(t)
for old, new in (('compileManifest(blockSchemaJSON)', 'CompileManifest(BlockSchemaJSON)'), ('doctree.Embedded', 'Embedded')):
    assert body.count(old) == 1, (old, body); body = body.replace(old, new)
dst = dt / 'manifest.go'; t = dst.read_text(); var = 'var Embedded *CompiledManifest\n'
assert t.count(var) == 1
dst.write_text(t.replace(var, var + '\n' + body, 1))

names, tests = pm / 'doctree_names.go', pm / 'doctree_names_test.go'
t = names.read_text(); lines = t.split('\n')
var = [l for l in lines if l.split() == ['blockSchemaJSON', '=', 'doctree.BlockSchemaJSON']]
fun = [l for l in lines if l.startswith('func compileManifest(')]
assert len(var) == 1 and len(fun) == 1 and fun[0].endswith('}'), (var, fun)
names.write_text('\n'.join(l for l in lines if l not in (var[0], fun[0])))
tests.write_text(tests.read_text().rstrip('\n') + '\n\nvar blockSchemaJSON = doctree.BlockSchemaJSON\n\n' + fun[0] + '\n')
import subprocess
subprocess.run(['gofmt', '-w', str(names), str(tests), str(src), str(dst)], check=True)
