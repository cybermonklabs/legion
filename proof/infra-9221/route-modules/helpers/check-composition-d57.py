import json
import re


def duplicate_module():
    file = HEAD / ENVOY / 'internal/dispatch/app/modules.go'
    text = file.read_text()
    anchor = '{Name: "v1legacy", Bindings: api.V1LegacyBindings},'
    assert text.count(anchor) == 1
    mutant = WORK / 'duplicate-module.go'
    mutant.write_text(text.replace(anchor, anchor + '\n\t{Name: "scratch", Bindings: api.Bindings},', 1))
    overlay = WORK / 'duplicate-module.json'
    overlay.write_text(json.dumps({'Replace': {str(file): str(mutant)}}))
    binary = WORK / 'duplicate-module'
    run('build-duplicate-module', HEAD / ENVOY, 'go', 'build', '-p', '5', '-overlay='+str(overlay), '-o', str(binary), './cmd/dispatch')
    run('route-index-duplicate-control', HEAD, str(binary), 'routes', '--version', '2', expect=1, contains=b'POST /api/v2/issues is declared by api and by scratch')
    output = run('openapi-duplicate-response', HEAD, str(binary), 'openapi', '--version', '2', '--out', '-')
    value = json.loads(output)
    assert 'post' in value['paths']['/api/v2/issues'] and len(value['paths']) > 100
    (OUTPUT / 'duplicate-openapi.json').write_bytes(output)
    run('composed-route-tests', HEAD / ENVOY, 'go', 'test', '-count=1', '-v', './internal/dispatch/app', '-run', '^Test(EveryRouteResolvesItsPolicy|TheCompositionRefusesARouteOfAnotherModule)$')
    return {'openapi_paths_on_duplicate': len(value['paths']), 'openapi_missed_duplicate': True}


def missing_answer():
    file = HEAD / ENVOY / 'internal/dispatch/api/routes_v2_tour_test.go'
    text = file.read_text()
    needle = '\t\t\t\troute := tour.stepRoute(t, step)\n'
    assert text.count(needle) > 1
    mutant = WORK / 'missing-me-answer.go'
    mutant.write_text(text.replace(needle, needle + '\t\t\t\tif route.Method == "GET" && route.Pattern == "/api/v2/me" { t.Log("CONTROL did not send GET /api/v2/me"); return }\n', 1))
    overlay = WORK / 'missing-me-answer.json'
    overlay.write_text(json.dumps({'Replace': {str(file): str(mutant)}}))
    prefix = ('go', 'test', '-p', '4', '-count=1', '-v', '-timeout=10m')
    suffix = ('./internal/dispatch/api', '-run', '^TestV2RouteTour$/^contract$')
    result = run('contract-omitted-answer-control', HEAD / ENVOY, *prefix, '-overlay='+str(overlay), *suffix, contains=b'CONTROL did not send GET /api/v2/me')
    rows = re.findall(rb'--- PASS: TestV2RouteTour/contract/(?:GET|PUT|POST|DELETE|PATCH|HEAD|OPTIONS)_/', result)
    assert b'no recorded answer' not in result and b'--- SKIP:' not in result and len(rows) > 100
    result = run('contract-tour-existing-answers', HEAD / ENVOY, *prefix, *suffix)
    clean_rows = re.findall(rb'--- PASS: TestV2RouteTour/contract/(?:GET|PUT|POST|DELETE|PATCH|HEAD|OPTIONS)_/', result)
    assert b'CONTROL did not send GET /api/v2/me' not in result and len(clean_rows) == len(rows)
    return {'controlled_cases': len(rows), 'clean_cases': len(clean_rows), 'tour_missed_omitted_answer': True}


probe('compose-duplicate-control', duplicate_module)
probe('contract-omission-control', missing_answer)
assert all(row['status'] == 'RAN' for row in VERDICTS.values()), VERDICTS
