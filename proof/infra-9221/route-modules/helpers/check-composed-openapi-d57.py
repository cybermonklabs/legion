def module_overlay(tag, *, duplicate=False):
    modules = HEAD / ENVOY / 'internal/dispatch/app/modules.go'
    definitions = HEAD / ENVOY / 'internal/dispatch/api/module_routes.go'
    anchor = '{Name: "v1legacy", Bindings: api.V1LegacyBindings},'
    text = modules.read_text()
    assert text.count(anchor) == 1
    binding = 'api.Bindings' if duplicate else 'api.VerificationModuleBindings'
    replacement = WORK / f'{tag}-modules.go'
    replacement.write_text(text.replace(anchor, anchor + '\n\t{Name: "scratch", Bindings: ' + binding + '},', 1))
    paths = {str(modules): str(replacement)}
    if not duplicate:
        extra = WORK / 'scratch-api-routes.go'
        extra.write_text(definitions.read_text() + '''
func VerificationModuleBindings(deps Deps) []Route {
    var rows []Route
    for _, route := range append(Bindings(deps), V1LegacyBindings(deps)...) {
        if route.Method() != "GET" || (route.Pattern() != "/api/v1" && route.Pattern() != "/api/v2") {
            continue
        }
        route.module = "scratch"
        route.route.Pattern += "/module-proof"
        rows = append(rows, route)
    }
    return rows
}
''')
        paths[str(definitions)] = str(extra)
    overlay = WORK / f'{tag}.json'
    overlay.write_text(json.dumps({'Replace': paths}))
    return overlay


def composed_output():
    duplicate = module_overlay('duplicate', duplicate=True)
    binary = WORK / 'duplicate-bin'
    run('compile-duplicate-module', HEAD / ENVOY, 'go', 'build', '-p', '5', '-overlay='+str(duplicate), '-o', str(binary), './cmd/dispatch')
    for version in (1, 2):
        missing = WORK / f'duplicate-v{version}.json'
        run(f'duplicate-openapi-v{version}', HEAD, str(binary), 'openapi', '--version', str(version), '--out', str(missing), expect=1, contains=b'POST /api/v2/issues is declared by api and by scratch')
        assert not missing.exists()
    scratch = module_overlay('scratch')
    scratch_binary = WORK / 'scratch-bin'
    run('compile-scratch-module', HEAD / ENVOY, 'go', 'build', '-p', '5', '-overlay='+str(scratch), '-o', str(scratch_binary), './cmd/dispatch')
    results = []
    originals = [path.read_bytes() for path in (HEAD / member for member in DOCS)]
    try:
        for version, path, clean_bytes in zip((1, 2), DOCS, originals):
            route = f'/api/v{version}/module-proof'
            emitted = run(f'emit-scratch-v{version}', HEAD, str(scratch_binary), 'openapi', '--version', str(version), '--out', '-')
            clean, changed = json.loads(clean_bytes), json.loads(emitted)
            assert route not in clean['paths'] and 'get' in changed['paths'][route]
            del changed['paths'][route]
            assert changed == clean, f'v{version} changed beyond the scratch operation'
            (OUTPUT / f'scratch-v{version}.json').write_bytes(emitted)
            (HEAD / path).write_bytes(emitted)
            run(f'scratch-old-output-control-v{version}', HEAD, str(scratch_binary), 'openapi', '--version', str(version), '--check', '--out', str(OUTPUT / f'head-v{version}.json'), expect=1, contains=b' is stale')
            results.append({'api_version': version, 'clean_paths': len(clean['paths']), 'scratch_paths': len(changed['paths']) + 1, 'scratch_sha256': sha(emitted)})
        run('scratch-type-reader', HEAD / CONTRACTS, 'bun', 'run', 'gen:api', env={'DISPATCH_OPENAPI_PREBUILT': '1'})
        for version, path in zip((1, 2), TYPES):
            assert f'/api/v{version}/module-proof' in (HEAD / path).read_text(), path
    finally:
        for path, data in zip(DOCS, originals):
            (HEAD / path).write_bytes(data)
        run('rebuild-clean-types', HEAD / CONTRACTS, 'bun', 'run', 'gen:api', env={'DISPATCH_OPENAPI_PREBUILT': '1'})
    for version, path in zip((1, 2), TYPES):
        assert f'/api/v{version}/module-proof' not in (HEAD / path).read_text(), path
    run('composed-policy-tests', HEAD / ENVOY, 'go', 'test', '-count=1', '-v', './internal/dispatch/app', '-run', '^Test(EveryRouteResolvesItsPolicy|TheCompositionRefusesARouteOfAnotherModule)$')
    return {'versions': results}


def covered_answers():
    file = HEAD / ENVOY / 'internal/dispatch/api/routes_v2_tour_test.go'
    text = file.read_text()
    anchor = '\t\t\t\troute := tour.stepRoute(t, step)\n'
    assert text.count(anchor) > 1
    mutant = WORK / 'missing-answer.go'
    mutant.write_text(text.replace(anchor, anchor + '\t\t\t\tif route.Method == "GET" && route.Pattern == "/api/v2/me" { t.Log("CONTROL did not send GET /api/v2/me"); return }\n', 1))
    overlay = WORK / 'missing-answer.json'
    overlay.write_text(json.dumps({'Replace': {str(file): str(mutant)}}))
    start = ('go', 'test', '-p', '4', '-count=1', '-v', '-timeout=9m')
    end = ('./internal/dispatch/api', '-run', '^TestV2RouteTour$/^contract$')
    control = run('contract-omitted-answer', HEAD / ENVOY, *start, '-overlay='+str(overlay), *end, expect=1, contains=b'no recorded answer for GET /api/v2/me')
    assert set(re.findall(rb'no recorded answer for (.+)', control)) == {b'GET /api/v2/me'}
    assert b'CONTROL did not send GET /api/v2/me' in control and b'--- SKIP:' not in control
    clean = run('contract-covered-answers', HEAD / ENVOY, *start, *end)
    counts = re.findall(rb'mounted operations in scope: (\d+), operations with recorded answers: (\d+)', clean)
    assert len(counts) == 1 and counts[0][0] == counts[0][1] and int(counts[0][0]) > 100
    cases = re.findall(rb'--- PASS: TestV2RouteTour/contract/(?:GET|PUT|POST|DELETE|PATCH|HEAD|OPTIONS)_/', clean)
    assert len(cases) >= int(counts[0][0]) and b'--- SKIP:' not in clean
    return {'operations': int(counts[0][0]), 'cases': len(cases)}


probe('c-no-track-source', tracking)
probe('c-built-cli', install_and_compile)
if VERDICTS['c-built-cli']['status'] == 'RAN':
    probe('c-same-api-cli', compare_cli)
    probe('compose-scratch-both-versions', composed_output)
    probe('c-same-api-served', compare_live)
    probe('merge-bot-reader', merge_bot_readers)
    probe('controller-reader', controller_readers)
    probe('c-contract-omitted-answer', covered_answers)
assert all(row['status'] == 'RAN' for row in VERDICTS.values()), VERDICTS
