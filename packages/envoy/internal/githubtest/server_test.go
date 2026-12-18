package githubtest

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// recordingT is a test whose failures the row reads rather than suffers: Unexpected's
// verdict on a request is what the rows below prove.
type recordingT struct {
	testing.TB
	mu       sync.Mutex
	failures []string
}

func (r *recordingT) Helper() {}

func (r *recordingT) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failures = append(r.failures, fmt.Sprintf(format, args...))
}

func (r *recordingT) read() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.failures...)
}

// strictFake is a fake GitHub server for which any request is unexpected, as most of
// Envoy's fakes are for a path they did not plan for. It answers its URL, the verdicts
// Unexpected gave, and the paths Record saw.
func strictFake(t *testing.T) (string, *recordingT, func() []string) {
	t.Helper()
	verdicts := &recordingT{TB: t}
	var mu sync.Mutex
	var recorded []string
	base := Server(t, Spec{
		Record: func(r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			recorded = append(recorded, r.URL.Path)
		},
		Handle: func(w http.ResponseWriter, r *http.Request) { Unexpected(verdicts, w, r) },
	})
	return base, verdicts, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), recorded...)
	}
}

func get(t *testing.T, address string) int {
	t.Helper()
	resp, err := http.Get(address)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode
}

// A fake's port is one any process on the machine can reach, and the machine's other
// processes keep dialling ports their own servers freed: a fake running beside them got a
// browser debugger's probe, GET /json/version, and failed its test on a request no code of
// the test had sent (INFRA-7852). A request that does not carry the fake's own URL is a
// stranger's: the fake answers it 404 and neither records it nor fails the test.
func TestAStrangersRequestFailsNoTest(t *testing.T) {
	base, verdicts, recorded := strictFake(t)
	parsed, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	if status := get(t, "http://"+parsed.Host+"/json/version"); status != http.StatusNotFound {
		t.Errorf("a stranger's GET /json/version was answered %d, want 404", status)
	}
	if failures := verdicts.read(); len(failures) != 0 {
		t.Errorf("a stranger's GET /json/version failed the test: %q", failures)
	}
	if paths := recorded(); len(paths) != 0 {
		t.Errorf("a stranger's GET /json/version was recorded: %q", paths)
	}
}

// The control of the row above: a request on the fake's own URL that the fake did not plan
// for still fails the test, so a call our client makes to a wrong path is caught, and the
// handler and the record see the path GitHub would, with nothing of the fake's own URL
// before it.
func TestARequestOnTheFakesURLItDidNotPlanForFailsTheTest(t *testing.T) {
	base, verdicts, recorded := strictFake(t)
	if status := get(t, strings.TrimSuffix(base, "/")+"/repos/acme/web/unplanned"); status != http.StatusNotFound {
		t.Errorf("an unplanned request on the fake's URL was answered %d, want 404", status)
	}
	if failures := verdicts.read(); len(failures) != 1 || failures[0] != "unexpected GitHub request GET /repos/acme/web/unplanned" {
		t.Errorf("an unplanned request on the fake's URL failed the test with %q, want one failure naming GET /repos/acme/web/unplanned", failures)
	}
	if paths := recorded(); len(paths) != 1 || paths[0] != "/repos/acme/web/unplanned" {
		t.Errorf("an unplanned request on the fake's URL was recorded as %q, want /repos/acme/web/unplanned", paths)
	}
}
