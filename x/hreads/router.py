def router(text):
    a = text.index('<<<<<<< '); b = text.index('>>>>>>> '); b = text.index('\n', b) + 1
    text = text[:a] + text[b:]
    old = '''		for _, route := range r.declared {
			patterns = append(patterns, route.Pattern)
		}
'''
    assert text.count(old) == 1
    return text.replace(old, old + '''		for route := range EndedV2Routes {
			_, pattern, _ := strings.Cut(route, " ")
			patterns = append(patterns, pattern)
		}
''')
EDIT = {'packages/envoy/internal/dispatch/routes/router.go': router}
