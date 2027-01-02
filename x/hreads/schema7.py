def order(text):
    old = '    "work_under_no_priority",\n    "priority_work_parked",\n    "items",\n    "total",\n    "limit",\n    "offset"\n'
    assert text.count(old) == 1
    return text.replace(old, '    "items",\n    "total",\n    "limit",\n    "offset",\n    "work_under_no_priority",\n    "priority_work_parked"\n')
EDIT = {'packages/contracts/schemas/dispatch-openapi-v2/components/schemas/PrioritiesV2.json': order}
