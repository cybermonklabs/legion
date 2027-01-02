import runpy
U = runpy.run_path('/legion/scratch/tmp/i10462/x/hreads/union.py')
P = U['P']
def sub(*pairs):
    def edit(text):
        for old, new in pairs:
            assert text.count(old) >= 1, old
            text = text.replace(old, new)
        return text
    return edit
EDIT = U['UNION'] | {
    P + 'api/tests/issues/BUILD.bazel': sub(('        "//packages/envoy/internal/dispatch/platform/apiform",\n', '        "//packages/envoy/internal/dispatch/platform/apiform",\n        "//packages/envoy/internal/dispatch/platform/routing",\n')),
    P + 'app/route_index_test.go': sub(
        ('document.Output.ETag == ""', 'document.Header.Get("ETag") == ""'),
        ('document.Status, document.Output.ETag, err)', 'document.Status, document.Header.Get("ETag"), err)')),
}
