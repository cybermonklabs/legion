"""Index's join with the group and INFRA-10469's branch: each side's new lines stay, each side's removed lines go.

Package app imports package routes now, so an internal test of routes cannot name app.MountAPI: an external
test file of the same target gives it to them.
"""
import sys
sys.path.insert(0, '/legion/scratch/tmp/i10462/x/hreads')
from union import UNION, P, union
def once(text, old, new):
    assert text.count(old) == 1, (text.count(old), old)
    return text.replace(old, new)
def without(*gone):
    def edit(text):
        text = union(True)(text)
        for line in gone:
            text = once(text, line, '')
        return text
    return edit
APP = '\t"github.com/sjawhar/envoy/internal/dispatch/app"\n'
def modules(*gone):
    def edit(text):
        text = without(APP, *gone)(text)
        assert text.count('app.MountAPI')
        return text.replace('app.MountAPI', 'MountModules')
    return edit
def router(text):
    return once(modules()(text), '// newTestRouter injects header identity without configuring sign-in.\n',
        '// MountModules is app.MountAPI. Package app imports this one, so only a file of package routes_test can name it.\n'
        'var MountModules APIMount\n\n// newTestRouter injects header identity without configuring sign-in.\n')
def build(text):
    return once(union(True)(text), '        "mounted_paths_hooks_test.go",\n', '        "module_list_test.go",\n        "mounted_paths_hooks_test.go",\n')
def document(text):
    text = once(text, 'server := api.RegisterForTest(mounted.mux,', 'server := app.MountForTest(mounted.mux,')
    return once(text, '\t\tapi.Register(second,', '\t\tapp.MountAPI(second,')
EDIT = {**UNION,
    P + 'api/BUILD.bazel': union(True),
    P + 'api/usecases/BUILD.bazel': without('        "route_api_v2+get.go",\n', '        "route_api_v2_agents+get.go",\n'),
    P + 'api/tests/routes/openapi_serve_test.go': document,
    P + 'routes/BUILD.bazel': build,
    P + 'routes/caller_header_test.go': modules(),
    P + 'routes/keyed_writes_test.go': modules('\t"github.com/sjawhar/envoy/internal/dispatch/api"\n'),
    P + 'routes/router_test.go': router,
    P + 'routes/whoami_test.go': modules(),
    P + 'routes/module_list_test.go': lambda _: '''package routes_test

import (
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
)

func init() { routes.MountModules = app.MountAPI }
''',
}
