from pathlib import Path
from urllib.parse import quote
import json
import sys

root = Path(sys.argv[1]) / 'packages/contracts/schemas'
marker = 'requirements_as_nodes'
failures = []


def require(condition, label):
    if not condition:
        failures.append(label)


def data(path):
    return json.loads(path.read_text())


def route(directory, path):
    return data(directory / 'paths' / (quote(path, safe='') + '.json'))['get']


for version, folder, detail_name in [('v1', 'dispatch-openapi', 'IssueDetails'), ('v2', 'dispatch-openapi-v2', 'IssueReadV2')]:
    directory = root / folder
    schemas = directory / 'components/schemas'
    issue = data(schemas / 'Issue.json')
    detail = data(schemas / f'{detail_name}.json')
    for name, body in [('Issue', issue), (detail_name, detail)]:
        require({'plan_artifact_id', 'verification_artifact_id'} <= body['properties'].keys(), f'{version} {name} loses legacy document IDs')
    require(marker not in issue['properties'], f'{version} common Issue exposes marker')
    require(marker not in detail.get('required', []), f'{version} issue detail requires marker')
    require(detail['properties'].get(marker, {}).get('type') == 'boolean', f'{version} issue detail lacks Boolean marker')
    for schema_path in sorted(schemas.glob('Issue*.json')) + [schemas / 'ClaimedIssue.json']:
        if schema_path.is_file() and schema_path.stem not in {'Issue', detail_name}:
            body = data(schema_path)
            require(marker not in body.get('properties', {}), f'{version} {schema_path.stem} exposes an unrequested marker')
    params = route(directory, f'/api/{version}/issues/{{key}}')['parameters']
    includes = [param['schema'] for param in params if param['name'] == 'include']
    require(len(includes) == 1, f'{version} issue include parameter missing or duplicated')
    if includes:
        require(marker in includes[0].get('items', includes[0]).get('enum', []), f'{version} issue include omits marker')

v2 = root / 'dispatch-openapi-v2'
req = route(v2, '/api/v2/issues/{key}/requirements')
require(any(p.get('name') == 'complete_targets' and p.get('schema', {}).get('type') == 'boolean' for p in req['parameters']), 'Requirements lacks complete_targets')
require(req.get('x-refusal-codes', {}).get('ISSUE_NOT_FOUND') == 404, 'Requirements does not declare ISSUE_NOT_FOUND as 404')
mark = data(v2 / 'components/schemas/MarkedRequirements.json')
require(marker in mark['required'], 'mark command lost its required response marker')

if failures:
    for problem in failures:
        print(problem)
    raise SystemExit(1)
print('Both issue detail schemas negotiate an optional Boolean, shared schemas omit it, legacy IDs remain, and the Requirements and mark command contracts match.')
