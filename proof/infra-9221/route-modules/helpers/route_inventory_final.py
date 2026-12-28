import collections
import json
from pathlib import Path
import subprocess

BASE = '096df1fd85775588ff1ec06fcfc07384b0d52f8a'
HEAD = '675d01399f02f00511f750786e072e45ed674cac'
ROOT = 'packages/contracts/'
FRAGMENTS = (ROOT + 'schemas/dispatch-openapi/', ROOT + 'schemas/dispatch-openapi-v2/')
PATTERN = r'dispatch-openapi(-v2)?([.]json|/)|dispatch_openapi|openapi-files|openapifiles|adopt-api-layout|OpenAPIDocumentPath|dispatch-api(-v2)?[.]generated|gen-api[.]ts|gen:api|api_documents|api_generated|openapi_check'
DIRECT = r'contracts/generated|dispatch-api-v[12]/openapi[.]json|api[.]RenderOpenAPI\('


def git(*args):
    return subprocess.check_output(['git', *args], text=True).splitlines()


def paths(ref):
    values = set(git('ls-tree', '-r', '--name-only', ref))
    expected_count = {BASE: 41052, HEAD: 38709}[ref]
    assert len(values) == expected_count and {'AGENTS.md', 'packages/contracts/BUILD.bazel', 'packages/envoy/internal/dispatch/api/routes_table.go'} <= values
    return values


def matches(ref, regex):
    values = git('grep', '-l', '-E', regex, ref, '--', '.', *(f':!{name}**' for name in FRAGMENTS))
    assert len(values) > 10
    return {line.removeprefix(ref + ':') for line in values}


def require_no_fragments(values):
    wanted = sorted(path for path in values if path.startswith(FRAGMENTS))
    if wanted:
        raise ValueError(f'{len(wanted)} tracked fragments, first is {wanted[0]}')


base, head = paths(BASE), paths(HEAD)
first = next(path for path in sorted(base) if path.startswith(FRAGMENTS[1]))
for label, sample in [('main', base), ('one restored fragment', head | {first})]:
    try:
        require_no_fragments(sample)
    except ValueError as refusal:
        print(label, 'CONTROL rejected', refusal)
    else:
        raise AssertionError(f'{label} was not rejected')
require_no_fragments(head)
A, B = matches(BASE, PATTERN), matches(HEAD, PATTERN)
C, D = matches(BASE, DIRECT), matches(HEAD, DIRECT)
separate = {'packages/pi-legion/scripts/skill-scenarios/controller-p0-api-fields.test.ts', 'packages/envoy/cmd/merge-bot-check/contract_test.go', 'packages/envoy-client/test/route-answers.ts'}
assert separate <= D, separate - D

historical = ('packages/dispatch/e2e/tools/replay/', 'packages/envoy/internal/dispatch/mergebot/runner/testdata/')
known_history = {'packages/envoy/internal/dispatch/api/testdata/search-response-before-record.schema.json', 'packages/contracts/fixtures/dispatch-openapi-v2-cli-members.json'}
rows = []
for path in sorted(A | B | C | D):
    if path not in head:
        state = 'removed'
    elif path.startswith(historical) or path in known_history or '/.changes/' in path or '/CHANGELOG' in path:
        state = 'historical or release record'
    elif path in D:
        state = 'names generated path or Go renderer'
    elif path not in B:
        state = 'legacy reference removed'
    else:
        state = 'search match for individual reader classification'
    rows.append({'path': path, 'base': path in A, 'head': path in B, 'base_direct': path in C, 'head_direct': path in D, 'state': state})
summary = {'base_paths': len(base), 'head_paths': len(head), 'base_fragments': sum(p.startswith(FRAGMENTS) for p in base), 'head_fragments': sum(p.startswith(FRAGMENTS) for p in head), 'base_matches': len(A), 'head_matches': len(B), 'base_direct': len(C), 'head_direct': len(D), 'states': dict(collections.Counter(row['state'] for row in rows))}
print(json.dumps(summary, sort_keys=True))
Path('.git/route-inventory-096.json').write_text(json.dumps({'base': BASE, 'head': HEAD, 'summary': summary, 'rows': rows}, indent=2) + '\n')
