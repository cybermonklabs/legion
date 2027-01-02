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
