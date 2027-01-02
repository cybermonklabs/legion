P = 'packages/envoy/internal/dispatch/'
def sub(*pairs):
    def edit(text):
        for old, new in pairs:
            assert text.count(old) == 1, (old, text.count(old))
            text = text.replace(old, new)
        return text
    return edit
EDIT = {
    P + 'api/route_index_operations.go': sub(('Offset: in.Offset}', 'Offset: 0 * in.Offset}')),
    P + 'api/openapi_serve.go': sub(('CacheControl: "max-age=300", ETag: representation.tag}', 'CacheControl: "max-age=300", ETag: ""}')),
}
