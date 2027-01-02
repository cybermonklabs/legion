D = '        "//packages/envoy/internal/dispatch/'
def build(text):
    at = text.index('name = "app_test"')
    library, test = text[:at], text[at:]
    def one(part, old, new):
        assert part.count(old) == 1, (old, part.count(old))
        return part.replace(old, new)
    library = one(library, '        "openapi.go",\n', '        "openapi.go",\n        "schema.go",\n')
    library = one(library, D + 'api/core/requestkit",\n', D + 'api/core/requestkit",\n' + D + 'api/documents",\n')
    test = one(test, '        "refused_key_test.go",\n', '        "refused_key_test.go",\n        "schema_test.go",\n')
    test = one(test, '        ":app",\n', '        ":app",\n        "//packages/envoy/dispatchops/schema",\n')
    if D + 'api/core/requestkit",\n' not in test:
        test = one(test, D + 'api/core",\n', D + 'api/core",\n' + D + 'api/core/requestkit",\n')
    test = one(test, D + 'platform/routing",\n', D + 'platform/routing",\n' + D + 'pmdoc",\n')
    return library + test
EDIT = {'packages/envoy/internal/dispatch/app/BUILD.bazel': build}
