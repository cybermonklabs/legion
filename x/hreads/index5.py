"""Index: the tests of tests/routes that build the server from the table alone mount the modules, and the 304 of the internal document writes no body."""
import importlib.util
s = importlib.util.spec_from_file_location('i3', '/legion/scratch/tmp/i10462/x/hreads/index3.py'); i3 = importlib.util.module_from_spec(s); s.loader.exec_module(i3)
T = 'packages/envoy/internal/dispatch/api/tests/routes/'
def serve(text):
    old = '\tw.WriteHeader(answer.Status)\n\t_, _ = w.Write(answer.Body)\n'
    assert text.count(old) == 1
    return text.replace(old, '\tw.WriteHeader(answer.Status)\n\tif answer.Status == http.StatusOK {\n\t\t_, _ = w.Write(answer.Body)\n\t}\n')
EDIT = {T + f: i3.hunk(T + f) for f in ('internal_calls_test.go', 'internal_codes_test.go', 'route_switch_test.go', 'routes_table_test.go')}
EDIT['packages/envoy/internal/dispatch/api/openapi_serve.go'] = serve
