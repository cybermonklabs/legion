P = 'packages/envoy/internal/dispatch/'
def sub(*pairs):
    def edit(text):
        for old, new in pairs:
            assert text.count(old) >= 1, old
            text = text.replace(old, new, 1)
        return text
    return edit
SKIP = '''func rowsAlone(routes []core.ApiRoute) []core.ApiRoute {
	return slices.DeleteFunc(slices.Clone(routes), func(route core.ApiRoute) bool { return route.Ref.NamesOperation() })
}

'''
EDIT = {
    P + 'api/declared_routes.go': sub(
        ('func mountedRoutes(routes []core.ApiRoute) []MountedRoute {\n', SKIP + 'func mountedRoutes(routes []core.ApiRoute) []MountedRoute {\n\troutes = rowsAlone(routes)\n'),
        ('range composedRoutes(routes, nil) {', 'range rowsAlone(composedRoutes(routes, nil)) {')),
    P + 'api/route_declarations.go': sub(('requestkit.ServedAt(core.ApiV2, composedRoutes(routes, nil))', 'requestkit.ServedAt(core.ApiV2, rowsAlone(composedRoutes(routes, nil)))')),
    P + 'api/v2_row_refusals.go': sub(('requestkit.ServedAt(core.ApiV2, composedRoutes(routes, nil))', 'requestkit.ServedAt(core.ApiV2, rowsAlone(composedRoutes(routes, nil)))')),
    P + 'platform/routing/operation.go': sub(('if op.Policy.Versions != 0 && ', 'if op.Policy.Versions > 1000 && ')),
    P + 'platform/routing/registry.go': sub(('\tif !ok {\n\t\tswitch values, mapped', '\tif !ok || stated != nil {\n\t\tswitch values, mapped')),
}
