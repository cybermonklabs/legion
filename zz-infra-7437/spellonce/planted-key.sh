#!/bin/bash
# Planted controls for INFRA-7437's one spelling per tree: each overlay breaks one part of the
# Spellings key or of the kept rendering with no room (Unbound), and a row of the pmdoc proof must fail under it.
set -uo pipefail
R=/legion/workspaces/cybermonklabs/legion/infra-7437
P=$R/packages/envoy/internal/dispatch/pmdoc
L=/legion/scratch/tmp/i7437/build.lock
D=/legion/scratch/tmp/i7437/overlay/planted-key
rm -rf "$D"; mkdir -p "$D"
python3 - "$P" "$D" <<'PY'
import json, sys, os
p, d = sys.argv[1], sys.argv[2]
plants = {
    'no-room': ('spellings.go', 'spelled.form == form && ', 'spelled.form.Base() == form.Base() && spelled.form.IsUnspelled() == form.IsUnspelled() && '),
    'no-seeds': ('spellings.go', 'x.source == y.source && ', ''),
    'unbound-after-fit': ('spell.go', 'true, s.unbound.markdown, s.unbound.offsets\n', 'true, spelling.Markdown, spelling.Offsets\n'),
    # Fitted read off the losses, as a loss of the bound: a fit by raw titles alone names none.
    'fitted-by-losses': ('spell.go', '	if s.fits && s.unbound != nil {\n		spelling.Fitted, spelling.Unbound, spelling.UnboundOffsets = true, s.unbound.markdown, s.unbound.offsets\n	}\n',
                         '	for _, loss := range spelling.Losses {\n		spelling.Fitted = spelling.Fitted || loss.Cause == CauseBound || loss.Cause == CauseBoundAndDecodeCap\n	}\n	if spelling.Fitted {\n		spelling.Unbound, spelling.UnboundOffsets = s.unbound.markdown, s.unbound.offsets\n	}\n'),
}
for name, (file, old, new) in plants.items():
    src = open(p + '/' + file).read()
    assert src.count(old) == 1, name
    os.makedirs(d + '/' + name)
    open(d + '/' + name + '/' + file, 'w').write(src.replace(old, new))
    json.dump({"Replace": {p + '/' + file: d + '/' + name + '/' + file}}, open(d + '/' + name + '/overlay.json', 'w'))
PY
for name in no-room no-seeds unbound-after-fit fitted-by-losses; do
  out=$(flock "$L" env GOMAXPROCS=2 timeout 1500 go -C "$R/packages/envoy" test -overlay "$D/$name/overlay.json" ./internal/dispatch/pmdoc -count=1 -v \
    -run '^(TestAWriteSpellsATreeOnceInOneFormAndRoom|TestASpellingItsTitlesBringWithinItsRoomIsFitted|TestEachSeededTreeIsStoredAsItReadsBackWithinTheReleaseBeforesBytes)$' 2>&1 || true)
  echo "== $name: failed subtests=$(echo "$out" | grep -c -- '--- FAIL: .*/')"
  echo "$out" | grep -E -- '--- FAIL: (TestAWriteSpellsATreeOnceInOneFormAndRoom/|TestASpellingItsTitles)|_test\.go:[0-9]+:' | sed -E 's/: it writes.*//; s/^ *//' | sort | uniq -c | sort -rn | head -5
done
rm -rf "$D"
