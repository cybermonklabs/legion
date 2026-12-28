from contextlib import contextmanager
import json
import os
from pathlib import Path
import re
import subprocess
from urllib.parse import urlsplit

ROOT = Path.cwd()
OUT = Path('/work/out/go-controls')
ENVOY = ROOT / 'packages/envoy'
API = './internal/dispatch/api'
ROUTES = './internal/dispatch/routes'
API_SRC = ENVOY / 'internal/dispatch/api'
ROUTES_SRC = ENVOY / 'internal/dispatch/routes'
DOC_SRC = ENVOY / 'internal/dispatch/docs/service.go'


def git(*args):
    return subprocess.check_output(['git', *args], cwd=ROOT, text=True).strip()


def replace_once(source, before, after):
    if source.count(before) != 1:
        raise ValueError(f'Expected one match for {before!r}')
    return source.replace(before, after, 1)


@contextmanager
def changed(changes):
    originals = {path: path.read_bytes() for path, _ in changes}
    try:
        for path, transform in changes:
            path.write_text(transform(originals[path].decode()))
        print(git('diff', '--stat'), flush=True)
        yield
    finally:
        for path, original in originals.items():
            path.write_bytes(original)
        if git('diff', '--name-only'):
            raise ValueError('A mutation left source changes outside the pinned index')


def alter(path, before, after):
    return path, lambda source: replace_once(source, before, after)


base_env = os.environ.copy()
for name in ('DATABASE_URL', 'DISPATCH_TEST_DATABASE_URL', 'DISPATCH_TEST_DATABASE_URL_FROM', 'DISPATCH_E2E_SERVER_URL', 'PLAYWRIGHT_BASE_URL'):
    base_env.pop(name, None)
dsn = os.environ['LEGION_TEST_PG_DSN']
if urlsplit(dsn).hostname not in {'127.0.0.1', 'localhost', '::1'}:
    raise ValueError('The Build Service PostgreSQL fixture must be loopback')
base_env['DISPATCH_TEST_DATABASE_URL'] = dsn


def cases(label, pkg, expected, diagnostics=()):
    selector = '^(' + '|'.join(expected) + ')$'
    cmd = ['go', 'test', '-json', '-count=1', '-timeout=5m', '-run', selector, pkg]
    log = OUT / f'{label}.jsonl'
    with log.open('w') as output:
        result = subprocess.run(cmd, cwd=ENVOY, env=base_env, stdout=output, stderr=subprocess.STDOUT, check=False)
    text = log.read_text()
    outcomes = {}
    for line in text.splitlines():
        try:
            event = json.loads(line)
        except ValueError:
            continue
        name, action = event.get('Test'), event.get('Action')
        if name and '/' not in name and action in ('pass', 'fail', 'skip'):
            if name in outcomes:
                raise ValueError(f'{label} returned two terminal outcomes for {name}')
            outcomes[name] = action
    status = 1 if 'fail' in expected.values() else 0
    matched = all(re.search(pattern, text) for pattern in diagnostics)
    print(json.dumps({'label': label, 'command': cmd, 'exit': result.returncode, 'rows': outcomes,
                      'expected': expected, 'diagnostics_matched': matched}), flush=True)
    if result.returncode != status or outcomes != expected or not matched:
        for line in text.splitlines():
            if any(key in line for key in ('Error', 'error', 'FAIL', 'SKIP', 'fatal:')):
                print(line, flush=True)
        return False
    return True


frame = 'TestAFramedPageVersionAnswersASandboxedPage'
attachment = 'TestAPageVersionOutsideAFrameIsADownload'
document = 'TestADocumentSocketRefusesANullOrigin'
live = 'TestAForeignOriginIsRefused'
live_cookie = 'TestALiveSocketRefusesANullOriginWithCookie'
write = 'TestCookieAuthenticatedUnsafeRequestsRequireSameOrigin'
media = 'TestThePagePolicyLetsMediaPlayFromBlob'
page_source = API_SRC / 'artifact_page.go'
page_tests = {name: 'pass' for name in (frame, attachment, 'TestAPageVersionAnswers304ToItsOwnTag',
                                     'TestADocumentVersionIsNotAPage', 'TestAFilePageRejectsAnUnknownVersion',
                                     'TestAnOctetStreamFilePageIsHTMLInAFrame')}
api_expected = page_tests | {name: 'pass' for name in (document, live, live_cookie)}
routes_expected = {name: 'pass' for name in (write, media)}


def document_witness(source):
    source = replace_once(source, '\trig.createSpec(t)\n\turl :=',
                          '\trig.createSpec(t)\n\trig.documents.SetFixtureOriginsForViewerMutation(rig.server.URL)\n\turl :=')
    source = replace_once(source, '\t\tt.Fatalf("null Origin: response %v error %v; want 403", response, err)',
                          '\t\tt.Errorf("null Origin: response %v error %v; want 403", response, err)')
    return replace_once(source, '\t_ = connection.Close()\n}\n\nfunc TestALiveSocket',
                        '\t_ = connection.Close()\n\tt.Log("document mutation same-origin partner opened")\n}\n\nfunc TestALiveSocket')


controls = [
    ('sandbox', API, {frame: 'fail'}, (r'sandbox tokens = .*allow-same-origin',), [
        alter(page_source, 'sandbox allow-scripts; frame-ancestors', 'sandbox allow-scripts allow-same-origin; frame-ancestors'),
    ]),
    ('attachment', API, {attachment: 'fail'}, (r'top-level Content-Disposition = .*inline',), [
        alter(page_source, 'if r.Header.Get("Sec-Fetch-Dest") == "iframe" {', 'if true {'),
    ]),
    ('document-origin', API, {document: 'fail'}, (r'101 Switching Protocols.*want 403', r'document mutation same-origin partner opened'), [
        (DOC_SRC, lambda source: source + '\nfunc (s *Service) SetFixtureOriginsForViewerMutation(origin string) {\n\ts.srv.AllowedOrigins = []string{"null", origin}\n}\n'),
        (API_SRC / 'artifact_page_socket_test.go', document_witness),
    ]),
    ('live-origin', API, {live: 'fail', live_cookie: 'fail'}, (r'the upgrade succeeded; want it refused',), [
        alter(API_SRC / 'live_socket.go', 'upgrader := gws.Upgrader{EnableCompression: true, ReadBufferSize: liveSocketReadBuffer}',
              'upgrader := gws.Upgrader{EnableCompression: true, ReadBufferSize: liveSocketReadBuffer, CheckOrigin: func(*http.Request) bool { return true }}'),
    ]),
    ('write-origin', ROUTES, {write: 'fail'}, (r'opaque-origin logout status = 200', r'PASS: TestCookieAuthenticatedUnsafeRequestsRequireSameOrigin/same_origin_is_permitted'), [
        alter(ROUTES_SRC / 'router.go', 'origin != "" && origin == r.ctx.hosts.publicOrigin(req)',
              '(origin == "null" || (origin != "" && origin == r.ctx.hosts.publicOrigin(req)))'),
    ]),
    ('media-blob', ROUTES, {media: 'fail'}, (r'media-src = .*media-src .*self.*want media-src .*blob:',), [
        alter(ROUTES_SRC / 'page_headers.go', "media-src 'self' blob:; font-src", "media-src 'self'; font-src"),
    ]),
]

OUT.mkdir(parents=True, exist_ok=False)
print(f'VIEWER_GO_CONTROLS_BASE={git("rev-parse", "HEAD")} TREE={git("write-tree")}', flush=True)
# Keep the approved literal package probe visible even if the test lives in api at this pin.
listed = subprocess.check_output(['go', 'test', '-list', f'^{document}$', './internal/dispatch/docs'], cwd=ENVOY, env=base_env, text=True)
(OUT / 'document-asks-for-docs.txt').write_text(listed)
print('DOCUMENT_SELECTOR_DOCS=' + ('present' if document in listed.splitlines() else 'zero named tests; use actual API package'), flush=True)
passed = cases('baseline-api', API, api_expected)
passed = cases('baseline-routes', ROUTES, routes_expected) and passed
if not passed:
    raise SystemExit('A named unmodified baseline returned an unexpected result')
for label, pkg, expected, diagnostics, changes in controls:
    with changed(changes):
        passed = cases(label, pkg, expected, diagnostics) and passed
raise SystemExit(0 if passed else 1)
