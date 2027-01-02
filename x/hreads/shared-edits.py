def build(text):
    for old, new in (('        "compose_testhooks.go",\n', '        "compose_testhooks.go",\n        "declared.go",\n'),
                     ('        "//packages/envoy/internal/dispatch/api/allroutes",\n        "//packages/envoy/internal/dispatch/api/core",\n',
                      '        "//packages/envoy/internal/dispatch/api/allroutes",\n        "//packages/envoy/internal/dispatch/api/apicode",\n        "//packages/envoy/internal/dispatch/api/core",\n        "//packages/envoy/internal/dispatch/api/core/requestkit",\n')):
        assert text.count(old) == 1, old
        text = text.replace(old, new)
    return text
EDIT = {'packages/envoy/internal/dispatch/app/BUILD.bazel': build}
