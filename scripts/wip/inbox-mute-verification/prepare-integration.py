import json
from pathlib import Path
import re

here = Path(__file__).resolve().parent
head = '4c0b2387ab0b9b762929d47ba18deb0cbeb5acd5'
updated = {
    'be2f5fc12c68bebcbc9205dba28d507b592f88e3': head,
    'ecfc23aa3543e241f108dfa87f1f235b32bc4fbe': 'e6c807775f0de0fe6904c0e1dcc650d7b558ca93',
    'cd9d633342fdb6a3d8fac60d11a8e02f0c5f8649': '44ea7cb001b3b049ccb75626481ae47afd528025',
    '477c8d349da6e5f31fc1645f99887bedd377e2d8': '7723b7bb9940fb53160baed42a8158879c122b7c',
}
pattern = re.compile('|'.join(updated))
for name in ('server', 'browsers', 'readers'):
    source = (here / f'{name}-final.sh').read_text()
    source = pattern.sub(lambda match: updated[match[0]], source)
    if name == 'browsers':
        assert source.count('HEAD^1^1^1) == "$previous"') == 1
        source = source.replace('HEAD^1^1^1) == "$previous"', 'HEAD^1^1^1^1) == "$previous"')
    if name == 'server':
        assert source.endswith('exit "$status"\n')
        source = source.removesuffix('exit "$status"\n') + '''
${db[@]} go -C packages/envoy test ./internal/dispatch/api -count=1 -timeout=10m -v -run '^(TestEveryGoingWriteIsBoundOrExcluded|TestEveryRouteDeclaresWhoMayCallIt)$' | tee "$out/composed.log" || status=1
for test in TestEveryGoingWriteIsBoundOrExcluded TestEveryRouteDeclaresWhoMayCallIt; do
  grep -Fq -- "--- PASS: $test " "$out/composed.log" || status=1
done
go -C packages/envoy vet ./internal/dispatch/api || status=1
(cd packages/envoy && bash scripts/code-rules-vet.sh) || status=1
printf 'INTEGRATION_SERVER status=%d\\n' "$status"
exit "$status"
'''.replace('${db[@]} go', '"${db[@]}" go')
    (here / f'{name}-integrated.sh').open('x').write(source)
plan = json.loads((here / 'run-plan-final.json').read_text())
plan['a'] = {'commit': head, 'ref': f'refs/jj/keep/{head}'}
(here / 'run-plan-integrated.json').open('x').write(json.dumps(plan, separators=(',', ':')) + '\n')
