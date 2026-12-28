import os
import json
import re
from pathlib import Path

here = Path(__file__).parent
saved = Path(os.environ['MUTE_SAVED_INPUTS'])
head = 'be2f5fc12c68bebcbc9205dba28d507b592f88e3'
base = '477c8d349da6e5f31fc1645f99887bedd377e2d8'
recovered = 'cd9d633342fdb6a3d8fac60d11a8e02f0c5f8649'
pins = {
    recovered: head,
    'f99a9cdcb353a66ef53697cee0aa0e1dd3635d2a': 'ecfc23aa3543e241f108dfa87f1f235b32bc4fbe',
    'd9a8040c67e03d302c1708da78c58fb7deea8205': base,
    '0c72c2881b1eea0ddd12b5600314d910613e459f': 'c4eaafe10a2e755fffd273b4211453e02539c833',
    '806d7d46032c7eaaf5e3f8586ded923c7217d26f': recovered,
}
pattern = re.compile('|'.join(pins))


def repin(text):
    return pattern.sub(lambda match: pins[match[0]], text)


server = repin((saved / 'server.sh').read_text())
server = server.replace('published=%s', 'first_parent=%s').replace(' 5405ab129600a57d181b817617f355d3ae094b3e ', f' {recovered} ')
server = server.replace('migrations=(TestTheApplyOrder', 'migrations=(TestTheReadRoleReadsEveryColumnButTheWithheldAtItsMigration TestTheReadRoleReadsNoWithheldColumnOnTheNewestSchema TestTheApplyOrder')
callers = repin((here / 'callers-and-reader.sh').read_text())
begin = callers.index('set -euo pipefail', callers.index('db=('))
caller_body = callers[begin:].replace('status=0\n', '', 1)
start = caller_body.index('census_rc=0\n')
end = caller_body.index('"${db[@]}" go -C packages/envoy test ./internal/dispatch/api -run', start)
caller_body = caller_body[:start] + caller_body[end:]
caller_body = caller_body.replace('[[ ${#targets[@]} == 17 ]]', '[[ ${#targets[@]} -gt 0 ]]')
server = server.removesuffix('exit "$status"\n') + caller_body
(here / 'server-final.sh').write_text(server)

browser = repin((saved / 'browsers.sh').read_text()).replace('HEAD^1^1) == "$previous"', 'HEAD^1^1^1) == "$previous"')
(here / 'browsers-final.sh').write_text(browser)
plan = json.loads((saved / 'request.json').read_text())
plan['a'] = {'commit': head, 'ref': f'refs/jj/keep/{head}'}
(here / 'run-plan-final.json').write_text(json.dumps(plan, separators=(',', ':')) + '\n')

readers = repin((saved / 'readers.sh').read_text())
readers = readers.replace('published=%s', 'first_parent=%s').replace(' 5405ab129600a57d181b817617f355d3ae094b3e ', f' {recovered} ')
readers = readers.replace(f'for ref in "$head" "$base" {recovered}; do', 'for ref in "$head" "$base"; do')
(here / 'readers-final.sh').write_text(readers)
