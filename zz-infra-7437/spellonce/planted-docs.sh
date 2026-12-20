#!/bin/bash
# Planted controls for TestAWriteSpellsEachOfItsTreesOnce: each overlay brings back one repeated
# spelling, and a row of the test must fail under it.
set -uo pipefail
R=/legion/workspaces/cybermonklabs/legion/infra-7437
E=$R/packages/envoy
L=/legion/scratch/tmp/i7437/build.lock
D=/legion/scratch/tmp/i7437/overlay/planted-docs
rm -rf "$D"; mkdir -p "$D"
python3 - "$E/internal/dispatch" "$D" <<'PY'
import json, sys, os
p, d = sys.argv[1], sys.argv[2]
plants = {
    # Spellings gives no spelling again: every call spells.
    'no-memo': ('pmdoc/spellings.go', '		if spelled.form == form && spelledAs(spelled.tree, tree) {', '		if false {'),
    # The seed spelled with no bound first, as the base spells it.
    'seed-twice': ('docs/mutation.go', '	within := form.Within(pmdoc.MaxDocumentBytes)\n	seeded, spelling, err := spelledSeed(within, tree)\n',
                   '	within := form.Within(pmdoc.MaxDocumentBytes)\n	if _, _, err := spelledSeed(form, tree); err != nil {\n		return renderedTree{}, form, nil, err\n	}\n	seeded, spelling, err := spelledSeed(within, tree)\n'),
}
for name, (file, old, new) in plants.items():
    src = open(p + '/' + file).read()
    assert src.count(old) == 1, name
    os.makedirs(d + '/' + name)
    base = os.path.basename(file)
    open(d + '/' + name + '/' + base, 'w').write(src.replace(old, new))
    json.dump({"Replace": {p + '/' + file: d + '/' + name + '/' + base}}, open(d + '/' + name + '/overlay.json', 'w'))
PY
for name in no-memo seed-twice; do
  out=$(cd "$E/internal/dispatch/docs" && flock "$L" env DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" GOMAXPROCS=2 timeout 1500 go -C "$E" test -overlay "$D/$name/overlay.json" ./internal/dispatch/docs -count=1 -v \
    -run '^TestAWriteSpellsEachOfItsTreesOnce$' 2>&1 || true)
  echo "== $name"
  echo "$out" | grep -E -- '--- (PASS|FAIL): TestAWriteSpellsEachOfItsTreesOnce/|spell_once_test\.go:[0-9]+:' | sed -E 's/^ *//' | cut -c1-200
done
rm -rf "$D"
