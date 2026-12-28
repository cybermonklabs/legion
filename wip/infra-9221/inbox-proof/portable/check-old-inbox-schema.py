import os
from copy import deepcopy
from hashlib import sha256
from io import BytesIO
import json
from pathlib import Path
import re
import subprocess
import tarfile

from jsonschema import Draft202012Validator

work = Path(__file__).resolve().parent
repo = Path(os.environ["W19_SOURCE_ROOT"])
base = 'fa855bddcfaa3d2868b0f6045f0bfb3006a4cb44'
schema_path = 'packages/contracts/schemas/dispatch-openapi'
archive_path = work / 'heading-contract-results.tar.gz'
assert sha256(archive_path.read_bytes()).hexdigest() == '973ba53d9aac0489d849ab5e3fa834c26de6745836064167e64587a6dec851b6'
schema_bytes = subprocess.check_output(['git', 'archive', base, schema_path], cwd=repo)
with tarfile.open(fileobj=BytesIO(schema_bytes)) as archive:
    bundle = {
        item.name.removeprefix(schema_path + '/'): json.load(archive.extractfile(item))
        for item in archive if item.isfile() and item.name.endswith('.json')
    }
assert bundle['metadata.json']['openapi'] == '3.1.0'
components = {
    filename.removeprefix('components/schemas/').removesuffix('.json'): content
    for filename, content in bundle.items() if filename.startswith('components/schemas/')
}
strict_components = deepcopy(components)
strict_components['InboxIssue']['additionalProperties'] = False
strict_components['MyReplyRow']['additionalProperties'] = False
rows = (
    ('%2Fapi%2Fv1%2Finbox.json', 'inbox', "'status'"),
    ('%2Fapi%2Fv1%2Fme%2Freplies.json', 'my-replies', "'issue_status'"),
)


def captured_response(captures, filename):
    raw = captures.extractfile(filename).read()
    pattern = rb'("(?:id|event_id|opened_event_id|source_seq)":)"<EVENT:(\d+)>"'
    return json.loads(re.sub(pattern, rb'\1\2', raw))


with tarfile.open(archive_path) as captures:
    for operation, subject, extra in rows:
        response = bundle['paths/' + operation]['get']['responses']['200']['content']['application/json']['schema']
        strict = Draft202012Validator(dict(response, components={'schemas': strict_components}))
        actual = Draft202012Validator(dict(response, components={'schemas': components}))
        for suffix in ('', '-trees'):
            name = f'read-{subject}{suffix}.json'
            baseline = captured_response(captures, f'heading-contract-results/baseline/{name}')
            heading = captured_response(captures, f'heading-contract-results/heading/{name}')
            control = [error for error in strict.iter_errors(heading) if error.validator == 'additionalProperties' and extra in error.message]
            assert control, f'{name}: strict old response schema did not reject {extra}'
            actual.validate(baseline)
            actual.validate(heading)
            print(f'{name}: forced strictness rejected {extra}; old generated schema accepted both captures')
