from pathlib import Path
import json
import os
import sys

from jsonschema import Draft202012Validator

old = Path(os.environ['W11_OLD_SOURCE']) / 'packages/contracts/fixtures/approval-readers'
captured = json.loads(Path(os.environ['W11_APPROVAL_CAPTURE']).read_text())['approval']
extra = {'current_sha256', 'digest_owed', 'query_revision'}
for version, path in zip(('v1', 'v2'), sys.argv[1:], strict=True):
    whole = json.loads(Path(path).read_text())
    components = whole['components']
    approval = components['schemas']['ArtifactApproval']
    validator = Draft202012Validator({'$ref': '#/components/schemas/ArtifactApproval', 'components': components})
    cases = json.loads((old / f'{version}-artifact.json').read_text())
    assert len(cases) == 7
    for name, case in cases.items():
        errors = list(validator.iter_errors(case['approval']))
        assert not errors, (version, name, [error.message for error in errors])
    assert captured.keys() - approval['properties'].keys() == extra
    errors = list(validator.iter_errors(captured))
    if version == 'v2':
        assert len(errors) == 1 and errors[0].validator == 'additionalProperties'
        assert all(member in errors[0].message for member in extra)
        validator.validate({k: v for k, v in captured.items() if k not in extra})
        print('Archived v2 schema: 7 older approvals pass; the marked v1 capture fails on exactly the three new members.')
    else:
        assert not errors
        print('Archived v1 schema: 7 older approvals pass; the schema allows extra members, while the legacy TypeScript parser refuses them.')
