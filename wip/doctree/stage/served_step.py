import pathlib, re, sys
W = pathlib.Path('/legion/workspaces/cybermonklabs/legion/infra-8402.doctree')
P = 'packages/envoy/internal/dispatch/pmdoc'
out = pathlib.Path(sys.argv[1]); schema = pathlib.Path('schema-step')
changed = {}
def read(p): return changed.get(p) or ((schema / p) if (schema / p).exists() else (W / p)).read_text()
def put(p, old, new, n=1):
    t = read(p); assert t.count(old) == n, (p, old, t.count(old)); changed[p] = t.replace(old, new)
prod = ['block_parts.go', 'edited_read.go', 'find.go', 'layout.go', 'path_copy.go', 'question_blocks.go', 'read.go', 'valid_document.go']
tests = [f.name for f in sorted((W / P).glob('*_test.go')) if re.search(r'\bactive\.(Load|Store)\(', f.read_text())]
print(tests)
for f in prod + tests:
    t = read(f'{P}/{f}')
    n = len(re.findall(r'\bactive\.Load\(\)', t))
    t = re.sub(r'\bactive\.Load\(\)', 'servedManifest()', t)
    changed[f'{P}/{f}'] = t
    print(f, n)
put(f'{P}/manifest_test.go', '	active.Store(nil)\n', '	(*compiledManifest)(nil).install()\n')
put(f'{P}/manifest.go', '''func (m *compiledManifest) install() {
	active.Store(m)
}
''', '''func (m *compiledManifest) install() {
	active.Store(m)
}

func servedManifest() *compiledManifest { return active.Load() }
''')
put(f'{P}/counted_work_test.go', 'if id := attrs.BlockID.value; attrs.BlockID.state == attrHeld && countedMintedBlockID.MatchString(id) {', 'if id, held := attrs.BlockID.Get(); held && countedMintedBlockID.MatchString(id) {')
for p, t in changed.items():
    assert not re.search(r'\bactive\.(Load|Store)\(', t) or p.endswith('manifest.go') or 'find.go' in p, p
    to = out / p; to.parent.mkdir(parents=True, exist_ok=True); to.write_text(t)
pathlib.Path(out.name + '.txt').write_text('\n'.join(sorted(changed)) + '\n')
