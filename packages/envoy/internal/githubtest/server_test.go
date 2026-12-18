package githubtest

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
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

// Each shape of request a fake meets: the handler sees the path GitHub would name, the fake's own
// part taken off, its query and escaping kept; a path that only begins with the fake's own part,
// or the root alone, is a stranger's; and a stranger gets 404 even from a fake whose bearer gate
// would answer 401.
func TestAFakeSeesEachPathWithoutItsOwnPart(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	base := Server(t, Spec{
		Token: "ghs_fake",
		Handle: func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			seen = append(seen, r.URL.EscapedPath()+"?"+r.URL.RawQuery)
			_, _ = w.Write([]byte(`{}`))
		},
	})
	parsed, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	host := "http://" + parsed.Host
	send := func(address string) int {
		t.Helper()
		request, err := http.NewRequest(http.MethodGet, address, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer ghs_fake")
		resp, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	for _, row := range []struct {
		address string
		status  int
		seen    string
	}{
		{base, http.StatusOK, "/?"},
		{base + "/", http.StatusOK, "/?"},
		{base + "/repos/acme/web?per_page=100&page=2", http.StatusOK, "/repos/acme/web?per_page=100&page=2"},
		{base + "/repos/acme/web/contents/a%2Fb", http.StatusOK, "/repos/acme/web/contents/a%2Fb?"},
		{base + "x/repos/acme/web", http.StatusNotFound, ""},
		{host + "/", http.StatusNotFound, ""},
	} {
		mu.Lock()
		before := len(seen)
		mu.Unlock()
		if status := send(row.address); status != row.status {
			t.Errorf("GET %s was answered %d, want %d", strings.TrimPrefix(row.address, host), status, row.status)
		}
		mu.Lock()
		got := seen[before:]
		mu.Unlock()
		switch {
		case row.seen == "" && len(got) != 0:
			t.Errorf("GET %s, a stranger's, reached the handler as %q", strings.TrimPrefix(row.address, host), got)
		case row.seen != "" && (len(got) != 1 || got[0] != row.seen):
			t.Errorf("GET %s reached the handler as %q, want %q", strings.TrimPrefix(row.address, host), got, row.seen)
		}
	}
	request, err := http.NewRequest(http.MethodGet, host+"/json/version", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("a stranger's GET /json/version with no credential was answered %d by a fake with a bearer gate, want 404", resp.StatusCode)
	}
}

// A redirect a handler builds with URL, and a next-page link LinkNextPage writes for an escaped
// path, lead back to the same fake, which sees the path they name.
func TestAFakesOwnURLsLeadBackToIt(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	base := Server(t, Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.EscapedPath())
		mu.Unlock()
		switch r.URL.Path {
		case "/moved":
			http.Redirect(w, r, URL(r, "/landed"), http.StatusFound)
		case "/landed":
			_, _ = w.Write([]byte(`{}`))
		default:
			LinkNextPage(w, r, 2)
			_, _ = w.Write([]byte(`[]`))
		}
	}})
	if status := get(t, base+"/moved"); status != http.StatusOK {
		t.Fatalf("GET /moved, which redirects with URL, ended at %d, want 200", status)
	}
	resp, err := http.Get(base + "/repos/acme/web/contents/a%2Fb")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	next := strings.TrimSuffix(strings.TrimPrefix(strings.SplitN(resp.Header.Get("Link"), ";", 2)[0], "<"), ">")
	if status := get(t, next); status != http.StatusOK {
		t.Fatalf("the next-page link %q was answered %d, want 200", next, status)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"/moved", "/landed", "/repos/acme/web/contents/a%2Fb", "/repos/acme/web/contents/a%2Fb"}
	if !slices.Equal(seen, want) {
		t.Fatalf("the fake saw %q, want %q", seen, want)
	}
}
