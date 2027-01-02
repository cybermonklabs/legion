import re
def stores(text):
    old = '''		routes := slices.Concat(api.Bindings(core.Deps{}), api.V1LegacyBindings(core.Deps{}))
		if faults := api.StampRoutes(routes); len(faults) > 0 {
			t.Fatal(strings.Join(faults, "; "))
		}
		var printed strings.Builder
		if err := api.WriteRouteIndexOf(&printed, int(core.ApiV2ForTest), routes); err != nil {
'''
    new = '''		var printed strings.Builder
		if err := api.WriteRouteIndexOf(&printed, int(core.ApiV2ForTest), apptest.Composed(false)); err != nil {
'''
    assert text.count(old) == 1
    text = text.replace(old, new)
    if 'slices.' not in text:
        text = text.replace('\t"slices"\n', '', 1)
    line = '\t"github.com/sjawhar/envoy/internal/dispatch/app"\n'
    assert text.count(line) == 1 and 'dispatch/apptest"' not in text
    return text.replace(line, line + '\t"github.com/sjawhar/envoy/internal/dispatch/apptest"\n')
EDIT = {'packages/envoy/internal/dispatch/api/tests/rest/store_missing_test.go': stores}
