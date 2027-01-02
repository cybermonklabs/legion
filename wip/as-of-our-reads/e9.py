"""My tests name v1's side of the differences; the schemas that the cluster generated."""
import os, subprocess
R = "/legion/scratch/tmp/i10462/"
D = "packages/envoy/internal/dispatch/api/tests/routes/logs_and_search_at_a_past_time_test.go"


def tests(t):
    def one(old, new):
        nonlocal t
        assert t.count(old) == 1, (t.count(old), old[:80])
        t = t.replace(old, new)
    one('\tfor target, want := range map[string]string{\n\t\t"/api/v2/issues/" + issue + "/events":       "ISSUE_NOT_FOUND",\n',
        '\told := apitest.DocumentRead(t, handler, testserver.WithAsOf(t, "/api/v1/issues/"+issue+"/events", cut))\n'
        '\tif old.Status != http.StatusOK || strings.TrimSpace(string(old.Body)) != "[]" {\n'
        '\t\tt.Errorf("the /api/v1 events of the issue before it was made: status=%d body=%s, want an empty list", old.Status, old.Body)\n\t}\n'
        '\tfor target, want := range map[string]string{\n\t\t"/api/v2/issues/" + issue + "/events":       "ISSUE_NOT_FOUND",\n')
    one('\tnames := regexp.MustCompile(',
        '\tfor _, target := range []string{"/api/v1/events/log", "/api/v1/issues/" + issue + "/events"} {\n'
        '\t\told := apitest.DocumentRead(t, handler, testserver.WithAsOf(t, target+fmt.Sprintf("?after=%d", highest+1), cut))\n'
        '\t\tif old.Status != http.StatusOK || strings.TrimSpace(string(old.Body)) != "[]" {\n'
        '\t\t\tt.Errorf("GET %s after every position as of the cut: status=%d body=%s, want an empty list", target, old.Status, old.Body)\n\t\t}\n\t}\n'
        '\tnames := regexp.MustCompile(')
    return subprocess.run(["gofmt"], input=t, capture_output=True, text=True, check=True).stdout


EDIT = {D: tests}
base = os.environ.get("SCHEMAS")
if base:
    for root, _, files in os.walk(base):
        for f in files:
            p = os.path.join(root, f)
            EDIT[os.path.relpath(p, base)] = (lambda text: lambda t: text)(open(p).read())
