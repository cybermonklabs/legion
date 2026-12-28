import json
from pathlib import Path

here = Path(__file__).resolve().parent
before = '4c0b2387ab0b9b762929d47ba18deb0cbeb5acd5'
head = 'd7b7afed0da74a83c3773b06f20e895e04eef3cb'
for kind in ('server', 'browsers', 'readers', 'rollback'):
    source = (here / f'{kind}-integrated.sh').read_text()
    source = source.replace(before, head).replace('e6c807775f0de0fe6904c0e1dcc650d7b558ca93', 'c468906df74f7da9e25a0fc7f23549177232b20a')
    source = source.replace('HEAD^1) == 44ea7cb0', 'HEAD^1^1) == 44ea7cb0')
    if kind in ('server', 'readers'):
        source = source.replace('HEAD^2)', 'HEAD^1^2)')
    if kind == 'browsers':
        assert source.count('HEAD^1^1^1^1) == "$previous"') == 1
        source = source.replace('HEAD^1^1^1^1) == "$previous"', 'HEAD^1^1^1^1^1) == "$previous"')
    if kind == 'readers':
        assert source.count('c4eaafe10a2e755fffd273b4211453e02539c833') == 1
        source = source.replace('c4eaafe10a2e755fffd273b4211453e02539c833', 'db487e360941ee2f5e26e9b67524d2e6cdc92b77')
    if kind == 'rollback':
        assert 'envoy-dispatch' in source and 'ROLLBACK_MUTE_COMPATIBILITY=FAIL' in source
    (here / f'{kind}-corrected.sh').open('x').write(source)
plan = json.loads((here / 'run-plan-integrated.json').read_text())
assert plan['a']['commit'] == before
plan['a'] = {'commit': head, 'ref': f'refs/jj/keep/{head}'}
(here / 'run-plan-corrected.json').open('x').write(json.dumps(plan, separators=(',', ':')) + '\n')
