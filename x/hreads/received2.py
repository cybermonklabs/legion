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
BRIDGE = 'platform.RequestKeyMalformedRefusalForTest.Code'
EDIT = U['UNION'] | {
    P + 'api/platform/bridge_shared_testhooks.go': sub(('var RequestKeyMalformedRefusalForTest = requestKeyMalformedRefusal\n\n', '')),
    P + 'api/tests/requests/v2_invocations_test.go': sub((BRIDGE, 'apicode.KeyInvalid'), ('internal/dispatch/api/platform"', 'internal/dispatch/api/apicode"')),
    P + 'api/tests/rest/invocation_refusals_test.go': sub((BRIDGE, 'apicode.KeyInvalid'), ('\t"github.com/sjawhar/envoy/internal/dispatch/api/platform"\n', '')),
    P + 'app/request_keys_test.go': sub(
        ('read.Output.CacheControl != "private, no-store"', 'read.Header.Get("Cache-Control") != "private, no-store"'),
        ('the read answers %+v, want the length %d and a Cache-Control of private, no-store", read.Output, write.ContentLength)',
         'the read answers %+v with the headers %v, want the length %d and a Cache-Control of private, no-store", read.Output, read.Header, write.ContentLength)')),
}
