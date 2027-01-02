"""The join of received with #22047 and #23117: the route is /api/v2 alone, and KEY_NOT_RECEIVING a code of /api/v2 alone."""
import importlib.util, re, subprocess
s = importlib.util.spec_from_file_location('u', '/legion/scratch/tmp/i10462/x/hreads/union.py'); u = importlib.util.module_from_spec(s); s.loader.exec_module(u)
D = 'packages/envoy/internal/dispatch/'
API = D + 'api/'
def once(text, old, new):
    assert text.count(old) == 1, (text.count(old), old)
    return text.replace(old, new)
def arriving(text):
    def one(m):
        assert 'asked' in m[1]
        return m[1].replace('platform.RequestKeyReceivedForTest', 'requestkeys.RequestKeyReceived')
    text = u.BLOCK.sub(one, text)
    assert '<<<<<<<' not in text and 'RequestKeyReceivedForTest' not in text
    return text
def operation(text):
    text = once(text, '\t\t\t{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown},\n', '')
    text = once(text, '\t\tKind:     routing.KindReport,\n', '\t\tKind:     routing.KindReport,\n\t\tVersions: routing.OnlyV2,\n')
    text = once(text, 'Sight:    routing.SightOwn,\n', 'Sight:    routing.SightOwn,\n\t\tOnRequestPool: true,\n')
    return subprocess.run(['gofmt'], input=text, capture_output=True, text=True, check=True).stdout
def v1codes(text):
    text, n = re.subn(r'(?m)^KEY_NOT_RECEIVING 404 #[^\n]*\n', '', text); assert n == 1
    return once(text, '# PROJECT_UNMAPPED 400', '# KEY_NOT_RECEIVING 404 # INFRA-10462, how much of an upload arrived is read under /api/v2 alone\n# PROJECT_UNMAPPED 400')
R = API + 'testdata/code-renderings/v2-KEY_NOT_RECEIVING-404.v1-'
NAME = 'v2 KEY_NOT_RECEIVING 404, v1 none'
RENDERED = (f'v2 problem {NAME}\t404\tapplication/problem+json\t{{}}\t{{"type":"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#key_not_receiving",'
            '"title":"Not Found","status":404,"detail":"m","code":"KEY_NOT_RECEIVING","error":"m"}\n'
            f'v2 {NAME}\t404\tapplication/json\t{{}}\t{{"code":"KEY_NOT_RECEIVING","error":"m"}}\n')
EDIT = dict(u.UNION)
EDIT.update({
    API + 'platform/route_api_v2_request-keys_{key}_received+get.go': lambda _: None,
    API + 'tests/requests/request_key_received_test.go': arriving,
    'packages/envoy/dispatchops/requestkeys/requestkeys.go': operation,
    API + 'apicode/codes.go': lambda t: once(t, 'both("KEY_NOT_RECEIVING"', 'v2Only("KEY_NOT_RECEIVING"'),
    API + 'testdata/v1-codes.txt': v1codes,
    R + 'KEY_NOT_RECEIVING-404.txt': lambda _: None,
    'packages/envoy/.changes/unreleased/INFRA-10462-received-operation-Changed-20270102-040000.yaml':
        lambda t: once(t, '/received` and its `/api/v1` address are served', '/received` is served'),
    R + 'none.txt': lambda _: RENDERED,
})
