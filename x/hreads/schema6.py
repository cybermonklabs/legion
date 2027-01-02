import json
D = 'packages/contracts/schemas/dispatch-openapi-v2/components/schemas/PriorityRow.json'
def order(text):
    schema = json.loads(text); required = schema['required']
    assert required[0] == 'work'
    return text.replace('  "required": [\n    "work",\n', '  "required": [\n').replace('    "made_by"\n  ],\n  "type"', '    "made_by",\n    "work"\n  ],\n  "type"')
EDIT = {D: order}
