//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type goingReadsRig struct {
	mux    http.Handler
	db     *store.Store
	served *api.ServerForTest
	agent  *going.AgentListener
	client agentwire.Client
}

func newGoingReadsRig(t *testing.T, settle ...func(*going.AgentListener)) goingReadsRig {
	t.Helper()
	return newGoingReadsRigOn(t, testserver.TestServerOptions{}, settle...)
}

func newGoingReadsRigOn(t *testing.T, options testserver.TestServerOptions, settle ...func(*going.AgentListener)) goingReadsRig {
	t.Helper()
	mux, db, _, served := testserver.NewRegisteredTestServer(t, options)
	listener, err := api.ServerListenAgentAtItsDirectoryForTest(served, "")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	for _, set := range settle {
		set(listener)
	}
	return goingReadsRig{mux: mux, db: db, served: served, agent: listener,
		client: agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}}
}

func (r goingReadsRig) working(t *testing.T, login, words string) (string, string) {
	t.Helper()
	created := apitest.DispatchRequest(t, r.mux, http.MethodPost, apitest.CommandBarRuns, map[string]string{"words": words}, login)
	if created.Code != http.StatusCreated {
		t.Fatalf("create a run of %q: %d %s", words, created.Code, created.Body)
	}
	run := apitest.DecodeBody[struct{ ID string }](t, created).ID
	claim, err := r.client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "bar-reads"})
	if err != nil || claim.Run == nil || claim.Run.ID != run {
		t.Fatalf("claim the run of %q = %+v, %v", words, claim.Run, err)
	}
	t.Cleanup(func() {
		stopped := apitest.DispatchRequest(t, r.mux, http.MethodPut, apitest.CommandBarRuns+"/"+run+"/state",
			map[string]string{"state": "stopped"}, login)
		if stopped.Code != http.StatusOK {
			t.Errorf("stop the run of %q: %d %s", words, stopped.Code, stopped.Body)
		}
	})
	return run, claim.Run.LeaseToken
}

func (r goingReadsRig) saveToolStep(t *testing.T, run, token string, step int, tool, result string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"call": map[string]string{"tool": tool}, "result": result})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.client.Step(t.Context(), agentwire.StepRequest{Run: run, LeaseToken: token, Step: step,
		Kind: agentwire.StepTool, Body: body, Note: "read " + tool}); err != nil {
		t.Fatalf("save the step of %s: %v", tool, err)
	}
}

func (r goingReadsRig) webRead(t *testing.T, run, token string, call int, address string) (agentwire.CallAnswer, error) {
	t.Helper()
	return r.client.Call(t.Context(), agentwire.CallRequest{Run: run, LeaseToken: token, Step: 1, Call: call,
		Kind: agentwire.KindWeb, URL: address})
}

// TestAWebReadStaysPublicWithinOneMegabyteAndTenSeconds holds a web read to R12's bounds: a
// public address only, judged on the address each connection reaches, after the name's DNS answer
// and on every redirect; at most 1 MB; and at most 10 s.
func TestAWebReadStaysPublicWithinOneMegabyteAndTenSeconds(t *testing.T) {
	t.Parallel()
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/large":
			chunk := []byte(strings.Repeat("m", 64<<10))
			for range 48 {
				if _, err := w.Write(chunk); err != nil {
					return
				}
			}
		case "/slow":
			_, _ = w.Write([]byte(strings.Repeat("s", 1024)))
			w.(http.Flusher).Flush()
			select {
			case <-time.After(15 * time.Second):
			case <-r.Context().Done():
			}
		case "/silent":
			select {
			case <-time.After(15 * time.Second):
			case <-r.Context().Done():
			}
		case "/away":
			http.Redirect(w, r, "http://10.0.0.1/", http.StatusFound)
		case "/broken":
			conn, buffered, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			_, _ = buffered.WriteString("HTTP/1.1 200 OK\r\nUPSTREAM-MARKER malformed header\r\n\r\n")
			_ = buffered.Flush()
			_ = conn.Close()
		default:
			_, _ = w.Write([]byte("a page of the web"))
		}
	}))
	testcleanup.Add(t, web.Close)
	loopback := netip.MustParseAddrPort(web.Listener.Addr().String()).Addr()
	rig := newGoingReadsRig(t, func(agent *going.AgentListener) {
		*going.GoingWebReaderAdmitForTest(&agent.Web) = func(address netip.Addr) bool { return address == loopback || going.GoingPublicAddressForTest(address) }
	})
	named := func(t *testing.T, host string) string {
		t.Helper()
		parsed, err := url.Parse(web.URL)
		if err != nil {
			t.Fatal(err)
		}
		return "http://" + host + ":" + parsed.Port() + "/"
	}
	words := "read " + web.URL + "/large, " + web.URL + "/slow, " + web.URL + "/silent, " +
		web.URL + "/away and " + named(t, "localhost")

	t.Run("a page of 3 MB answers 1 MB marked cut", func(t *testing.T) {
		run, token := rig.working(t, "alice", words)
		answer, err := rig.webRead(t, run, token, 1, web.URL+"/large")
		if err != nil || answer.Status != http.StatusOK || len(answer.Body) != agentwire.CallBodyLimit || !answer.Cut {
			t.Fatalf("a read of 3 MB answered %d with %d bytes, cut %v, %v; want 1 MB marked cut",
				answer.Status, len(answer.Body), answer.Cut, err)
		}
	})

	t.Run("a page that takes 15 s ends at 10 s", func(t *testing.T) {
		run, token := rig.working(t, "alice", words)
		started := time.Now()
		answer, err := rig.webRead(t, run, token, 1, web.URL+"/slow")
		took := time.Since(started)
		if err != nil || answer.Status != http.StatusOK || len(answer.Body) != 1024 || !answer.Cut ||
			took < going.GoingWebReadTimeForTest || took > going.GoingWebReadTimeForTest+5*time.Second {
			t.Fatalf("a read of 15 s answered %d with %d bytes, cut %v, after %s, %v; want what it read by 10 s, marked cut",
				answer.Status, len(answer.Body), answer.Cut, took, err)
		}
	})

	t.Run("an address that sends nothing is refused at 10 s", func(t *testing.T) {
		run, token := rig.working(t, "alice", words)
		started := time.Now()
		_, err := rig.webRead(t, run, token, 1, web.URL+"/silent")
		apitest.RequireAgentCode(t, err, apicode.AgentWebFailed.FrameName())
		if took := time.Since(started); took < going.GoingWebReadTimeForTest || took > going.GoingWebReadTimeForTest+5*time.Second {
			t.Fatalf("the read of an address that sends nothing was refused after %s, want at 10 s", took)
		}
	})

	t.Run("a redirect to a private address is refused, naming none", func(t *testing.T) {
		run, token := rig.working(t, "alice", words)
		_, err := rig.webRead(t, run, token, 1, web.URL+"/away")
		apitest.RequireAgentCode(t, err, apicode.AgentAddressRefused.FrameName())
		var refusal *agentwire.Error
		if errors.As(err, &refusal) && strings.Contains(refusal.Message, "10.0.0.1") {
			t.Errorf("the refusal says %q, which names the address the page sent the read to", refusal.Message)
		}
	})

	t.Run("a page that answers no HTTP is refused in the server's words", func(t *testing.T) {
		run, token := rig.working(t, "alice", words)
		_, err := rig.webRead(t, run, token, 1, web.URL+"/broken")
		apitest.RequireAgentCode(t, err, apicode.AgentWebFailed.FrameName())
		var refusal *agentwire.Error
		if errors.As(err, &refusal) && (strings.Contains(refusal.Message, "UPSTREAM-MARKER") || strings.Contains(refusal.Message, "malformed")) {
			t.Errorf("the refusal says %q, which carries the page's words", refusal.Message)
		}
	})

	t.Run("a name that resolves to loopback is refused by the production check", func(t *testing.T) {
		reader := going.NewGoingWebReader()
		_, err := going.GoingWebReaderReadForTest(reader, t.Context(), named(t, "localhost"))
		apitest.RequireAgentCode(t, err, apicode.AgentAddressRefused.FrameName())
	})

	t.Run("the public-address check", func(t *testing.T) {
		for address, public := range map[string]bool{
			"127.0.0.1":              false,
			"::1":                    false,
			"10.0.0.1":               false,
			"172.16.0.1":             false,
			"192.168.1.1":            false,
			"169.254.169.254":        false,
			"fe80::1":                false,
			"fd00:ec2::254":          false,
			"100.64.0.1":             false,
			"0.0.0.0":                false,
			"::ffff:10.0.0.1":        false,
			"::ffff:169.254.169.254": false,
			"64:ff9b::a00:1":         false,
			"2002:0a00:0001::":       false,
			"224.0.0.1":              false,
			"8.8.8.8":                true,
			"2606:4700:4700::1111":   true,
		} {
			if got := going.GoingPublicAddressForTest(netip.MustParseAddr(address)); got != public {
				t.Errorf("goingPublicAddress(%s) = %v, want %v", address, got, public)
			}
		}
	})
}

// TestAFailedWebReadLogsItsHostAlone holds the log of a failed web read to the host it asked: an
// address can carry a signed link in its path and its query, and the error of the read repeats the
// address, so neither stands in the server's log, whether the read reached an address that is not
// public, got no HTTP or lost its page. The control is the line each failure logs with the host.
func TestAFailedWebReadLogsItsHostAlone(t *testing.T) {
	t.Parallel()
	hijacked := func(w http.ResponseWriter, answer string) {
		conn, buffered, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		_, _ = buffered.WriteString(answer)
		_ = buffered.Flush()
		_ = conn.Close()
	}
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/away/"):
			http.Redirect(w, r, "http://10.0.0.1/", http.StatusFound)
		case strings.HasPrefix(r.URL.Path, "/broken/"):
			hijacked(w, "HTTP/1.1 200 OK\r\nUPSTREAM-MARKER malformed header\r\n\r\n")
		case strings.HasPrefix(r.URL.Path, "/cut/"):
			hijacked(w, "HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\npartial")
		}
	}))
	testcleanup.Add(t, web.Close)
	loopback := netip.MustParseAddrPort(web.Listener.Addr().String()).Addr()
	logged, logger := apitest.ServerLog()
	rig := newGoingReadsRigOn(t, testserver.TestServerOptions{Logger: logger}, func(agent *going.AgentListener) {
		*going.GoingWebReaderAdmitForTest(&agent.Web) = func(address netip.Addr) bool { return address == loopback || going.GoingPublicAddressForTest(address) }
	})
	host := strings.TrimPrefix(web.URL, "http://")
	for _, page := range []string{"away", "broken", "cut"} {
		run, token := rig.working(t, "alice", "read the harbour pages")
		before := len(logged.String())
		if _, err := rig.webRead(t, run, token, 1, web.URL+"/"+page+"/path-secret-4242?X-Amz-Signature=query-secret-4242"); err == nil {
			t.Fatalf("the read of /%s answered, want it refused", page)
		}
		lines := logged.String()[before:]
		if !strings.Contains(lines, "dispatch: a web read") || !strings.Contains(lines, "host="+host) {
			t.Errorf("the failed read of /%s logged %q, want a line that names the host %s", page, lines, host)
		}
		for _, secret := range []string{"path-secret-4242", "query-secret-4242"} {
			if strings.Contains(lines, secret) {
				t.Errorf("the failed read of /%s logged %q, which carries %s of the address", page, lines, secret)
			}
		}
	}
}

type githubReadsRig struct {
	goingReadsRig
	host  string
	mu    sync.Mutex
	asked []string
}

func (r *githubReadsRig) reads() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.asked)
}

func newGitHubReadsRig(t *testing.T) *githubReadsRig {
	t.Helper()
	rig := &githubReadsRig{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read","issues":"read"}}`)
	})
	mux.HandleFunc("GET /repos/acme/tokenless/installation", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"message":"UPSTREAM-MARKER the installation store is down"}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	redirect := func(to string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, githubtest.URL(r, to), http.StatusMovedPermanently)
		}
	}
	mux.HandleFunc("GET /repos/acme/widgets/redirect", redirect("/repos/acme/sealed/issues/9"))
	mux.HandleFunc("GET /repos/acme/widgets/moved", redirect("/repos/acme/widgets/issues/7"))
	mux.HandleFunc("GET /repos/acme/widgets/renamed", redirect("/repositories/1/issues/7"))
	mux.HandleFunc("GET /repos/acme/widgets/offsite", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://elsewhere.invalid/repos/acme/widgets/issues/7", http.StatusTemporaryRedirect)
	})
	mux.HandleFunc("GET /repos/acme/widgets/broken", func(w http.ResponseWriter, _ *http.Request) {
		conn, buffered, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		_, _ = buffered.WriteString("HTTP/1.1 200 OK\r\nUPSTREAM-MARKER malformed header\r\n\r\n")
		_ = buffered.Flush()
		_ = conn.Close()
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		read := r.Method + " " + r.URL.EscapedPath()
		if r.URL.RawQuery != "" {
			read += "?" + r.URL.RawQuery
		}
		rig.mu.Lock()
		rig.asked = append(rig.asked, read)
		rig.mu.Unlock()
		fmt.Fprintf(w, `{"read":%q}`, r.URL.EscapedPath())
	})
	base := githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP})
	parsed, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	rig.host = parsed.Host
	rig.goingReadsRig = newGoingReadsRigOn(t, testserver.TestServerOptions{
		App:           &auth.AppConfig{ClientID: "Iv1.reads", PEM: apitest.FixtureAppPEM(t)},
		GithubAPIBase: base,
	})
	for _, project := range []struct{ key, owner, repository string }{
		{"WIDGET", "alice", "widgets"}, {"TOKENLESS", "alice", "tokenless"}, {"SEALED", "bob", "sealed"},
	} {
		made := apitest.DispatchRequest(t, rig.mux, http.MethodPost, "/api/v1/projects",
			map[string]string{"key": project.key, "name": project.key}, project.owner)
		if made.Code != http.StatusCreated {
			t.Fatalf("create the project %s: %d %s", project.key, made.Code, made.Body)
		}
		apitest.SeedExec(t, rig.db, "the project names its repository",
			`update projects set default_repo = $1 where key = $2`, refs.ExternalRepo("acme", project.repository), project.key)
	}
	apitest.SeedExec(t, rig.db, "bob alone reads the sealed project", `update projects set visibility = 'private' where key = 'SEALED'`)
	return rig
}

func (r *githubReadsRig) reader(t *testing.T) func(t *testing.T, path, query string) (agentwire.CallAnswer, error) {
	t.Helper()
	run, token := r.working(t, "alice", "read the comments of acme/widgets issue 7")
	call := 0
	return func(t *testing.T, path, query string) (agentwire.CallAnswer, error) {
		t.Helper()
		call++
		return r.client.Call(t.Context(), agentwire.CallRequest{Run: run, LeaseToken: token, Step: 1, Call: call,
			Kind: agentwire.KindGitHub, Path: path, Query: query})
	}
}

// TestAGitHubReadIsOneGetUnderARepositoryDispatchMapsToAProject holds the one GitHub tool to
// R12: one GET under /repos/{owner}/{repo}, of a repository that is the default repository of a
// project the run's person can read, with the query the read carries beside its path. A path
// outside a repository, a path that leaves one and a path carrying its own query are refused
// before anything is read.
func TestAGitHubReadIsOneGetUnderARepositoryDispatchMapsToAProject(t *testing.T) {
	t.Parallel()
	rig := newGitHubReadsRig(t)
	read := rig.reader(t)
	answer, err := read(t, "/repos/acme/widgets/issues/7/comments", "per_page=2")
	if err != nil || answer.Status != http.StatusOK {
		t.Fatalf("a read under the mapped repository = %+v, %v; want 200", answer, err)
	}
	if got := rig.reads(); len(got) != 1 || got[0] != "GET /repos/acme/widgets/issues/7/comments?per_page=2" {
		t.Fatalf("the App was asked %v, want one GET of the path with its query", got)
	}

	_, err = read(t, "/repos/acme/unmapped/pulls/1", "")
	apitest.RequireAgentCode(t, err, apicode.AgentRepositoryUnmapped.FrameName())
	_, err = read(t, "/repos/acme/sealed/pulls/1", "")
	apitest.RequireAgentCode(t, err, apicode.AgentRepositoryUnmapped.FrameName())
	for path, code := range map[string]string{
		"/user":                                 apicode.AgentCallRefused.FrameName(),
		"/orgs/acme/repos":                      apicode.AgentCallRefused.FrameName(),
		"/repositories/1":                       apicode.AgentCallRefused.FrameName(),
		"repos/acme/widgets/pulls/1":            apicode.AgentCallRefused.FrameName(),
		"/repos/acme":                           apicode.AgentCallRefused.FrameName(),
		"/repos/acme/widgets/../sealed/pulls/1": apicode.AgentBadRequest.FrameName(),
		"/repos/acme/widgets/./pulls/1":         apicode.AgentBadRequest.FrameName(),
		"https://api.github.com/repos/acme/widgets/pulls/1": apicode.AgentBadRequest.FrameName(),
		"/repos/acme/widgets/pulls?state=open":              apicode.AgentBadRequest.FrameName(),
	} {
		_, err := read(t, path, "")
		apitest.RequireAgentCode(t, err, code)
	}
	_, err = read(t, "/repos/acme/widgets/pulls", "%zz")
	apitest.RequireAgentCode(t, err, apicode.AgentBadRequest.FrameName())
	if got := rig.reads(); len(got) != 1 {
		t.Errorf("the App was asked %v, want the one read of the mapped repository alone", got)
	}
}

// TestAGitHubRedirectIsJudgedWhereItLeads holds the GitHub read's repository check to the place
// a redirect leads: a redirect from a mapped repository to one the person may not read is refused
// as the direct read of that repository is, and nothing there is read; a redirect within a mapped
// repository is followed; a redirect to a path that names no repository is refused.
func TestAGitHubRedirectIsJudgedWhereItLeads(t *testing.T) {
	t.Parallel()
	rig := newGitHubReadsRig(t)
	read := rig.reader(t)
	_, err := read(t, "/repos/acme/sealed/issues/9", "")
	apitest.RequireAgentCode(t, err, apicode.AgentRepositoryUnmapped.FrameName())
	_, err = read(t, "/repos/acme/widgets/redirect", "")
	apitest.RequireAgentCode(t, err, apicode.AgentRepositoryUnmapped.FrameName())
	_, err = read(t, "/repos/acme/widgets/renamed", "")
	apitest.RequireAgentCode(t, err, apicode.AgentRepositoryUnmapped.FrameName())
	_, err = read(t, "/repos/acme/widgets/offsite", "")
	apitest.RequireAgentCode(t, err, apicode.AgentRepositoryUnmapped.FrameName())
	if got := rig.reads(); len(got) != 0 {
		t.Fatalf("the App was asked %v, want nothing read where a redirect left the mapped repository", got)
	}
	answer, err := read(t, "/repos/acme/widgets/moved", "")
	if err != nil || answer.Status != http.StatusOK {
		t.Fatalf("a redirect within the mapped repository = %+v, %v; want it followed to a 200", answer, err)
	}
	if got := rig.reads(); len(got) != 1 || got[0] != "GET /repos/acme/widgets/issues/7" {
		t.Fatalf("the App was asked %v, want the one read the redirect named", got)
	}
}

// TestARunThatReadARepositoryIsReadWhileAProjectItsPersonReadsMapsIt holds a GitHub read to R11: its
// answer is made from the repository alone, which the run's person may read while some project that
// they read has it as its default repository, as with a new read of it. COG and GEAR both map
// acme/widgets, and the read goes through COG. Once the person loses COG, the run goes on through
// GEAR: a new read answers, the lease is renewed, and the run and its conversation stay the person's.
// Once the person loses both, or both map another repository, a new read is refused, the renewal
// refuses the run as one whose person lost a source, and neither the run nor its conversation, with
// its words, nor the count of the conversations holds it any more. The control is the same reads
// before the change, which find the run and count its conversation. The run is held by the planner
// listener, as the server holds every command-bar run, and saves the model step that notes the read.
func TestARunThatReadARepositoryIsReadWhileAProjectItsPersonReadsMapsIt(t *testing.T) {
	t.Parallel()
	const words = "read the comments of acme/widgets issue 7"
	for _, tc := range []struct {
		name, change string
		readable     bool
	}{
		{"the person loses the project the read went through", `update projects set visibility = 'private' where key = 'COG'`, true},
		{"the person loses every project that maps the repository", `update projects set visibility = 'private' where key in ('COG', 'GEAR')`, false},
		{"the projects the person reads map another repository", `update projects set default_repo = 'acme/elsewhere' where key in ('COG', 'GEAR')`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newGitHubReadsRig(t)
			planner, err := (&going.Server{Server: rig.served.Server}).ListenPlannerAtItsDirectory("")
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, func() { planner.Close(clock.Real(), time.Now().Add(time.Second)) })
			rig.agent, rig.client = planner, agentwire.Client{Path: planner.Path(), Secret: planner.Secret()}
			widgets := refs.ExternalRepo("acme", "widgets")
			apitest.SeedExec(t, rig.db, "WIDGET maps no repository", `update projects set default_repo = null where key = 'WIDGET'`)
			for _, key := range []string{"COG", "GEAR"} {
				made := apitest.DispatchRequest(t, rig.mux, http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": key}, "bob")
				if made.Code != http.StatusCreated {
					t.Fatalf("create the project %s: %d %s", key, made.Code, made.Body)
				}
			}
			apitest.SeedExec(t, rig.db, "COG and GEAR map acme/widgets", `update projects set default_repo = $1 where key in ('COG', 'GEAR')`, widgets)
			run, token := rig.working(t, "alice", words)
			t.Cleanup(func() {
				apitest.SeedExec(t, rig.db, "alice reads COG and GEAR again, so the run can be stopped",
					`update projects p set visibility = kept.visibility, default_repo = $1 from projects kept
					where kept.key = 'TOKENLESS' and p.key in ('COG', 'GEAR')`, widgets)
			})
			read := func(call int) error {
				t.Helper()
				_, err := rig.client.Call(t.Context(), agentwire.CallRequest{Run: run, LeaseToken: token, Step: 1, Call: call,
					Kind: agentwire.KindGitHub, Path: "/repos/acme/widgets/issues/7/comments"})
				return err
			}
			renew := func(wait time.Duration) agentwire.RenewAnswer {
				t.Helper()
				waiting, cancel := context.WithTimeout(t.Context(), wait)
				defer cancel()
				answer, refusal := going.AgentListenerRenewForTest(rig.agent, waiting, agentwire.RenewRequest{Instance: "bar-reads",
					Leases: []agentwire.Lease{{Run: run, LeaseToken: token}}})
				if refusal != nil && waiting.Err() == nil {
					t.Fatalf("renew the lease: %v", refusal)
				}
				return answer
			}
			requireShown := func(when string, shown bool) {
				t.Helper()
				status := http.StatusNotFound
				if shown {
					status = http.StatusOK
				}
				apitest.RequireCommandStatus(t, when+" alice reads the run", apitest.DispatchRequest(t, rig.mux, http.MethodGet,
					apitest.CommandBarRuns+"/"+run, nil, "alice"), status)
				listed := apitest.DispatchRequest(t, rig.mux, http.MethodGet, apitest.GoingConversations, nil, "alice")
				apitest.RequireCommandStatus(t, when+" alice lists her conversations", listed, http.StatusOK)
				page := apitest.DecodeBody[struct {
					Items []struct {
						Title string `json:"title"`
					} `json:"items"`
					Total *int `json:"total"`
				}](t, listed)
				want := 0
				if shown {
					want = 1
				}
				if len(page.Items) != want || page.Total == nil || *page.Total != want || want == 1 && page.Items[0].Title != words {
					t.Fatalf("%s alice's conversations are %s; want %d of them, %q, and that count", when, listed.Body, want, words)
				}
			}
			if err := read(1); err != nil {
				t.Fatalf("a read of the mapped repository: %v", err)
			}
			if _, err := rig.client.Step(t.Context(), agentwire.StepRequest{Run: run, LeaseToken: token, Step: 2,
				Kind: agentwire.StepModel, Body: json.RawMessage(`{}`), Note: "Noted what was read"}); err != nil {
				t.Fatalf("save the model step that notes the read: %v", err)
			}
			if answer := renew(time.Second); len(answer.Refused) != 0 || len(answer.Renewed) != 1 {
				t.Fatalf("while COG maps acme/widgets the renewal answers %+v, want the lease renewed", answer)
			}
			requireShown("control: while alice reads COG and GEAR", true)
			apitest.SeedExec(t, rig.db, tc.name, tc.change)
			if tc.readable {
				if err := read(2); err != nil {
					t.Fatalf("once %s, a read of acme/widgets through GEAR: %v", tc.name, err)
				}
				if answer := renew(going.GoingRenewWaitForTest); len(answer.Refused) != 0 || len(answer.Renewed) != 1 {
					t.Fatalf("once %s the renewal answers %+v, want the lease renewed", tc.name, answer)
				}
				requireShown("once "+tc.name, true)
				return
			}
			apitest.RequireAgentCode(t, read(2), apicode.AgentRepositoryUnmapped.FrameName())
			refused := testwait.Until(t, "the renewal to refuse the run", func() ([]agentwire.RefusedRun, bool) {
				answer := renew(going.GoingRenewWaitForTest)
				return answer.Refused, len(answer.Refused) != 0
			})
			if len(refused) != 1 || refused[0].Run != run || refused[0].Error == nil ||
				refused[0].Error.Code != apicode.AgentGrantEnded.FrameName() || refused[0].Error.Reason != going.GoingGrantSourceLostForTest {
				t.Fatalf("once %s the renewal refuses %+v, want run %s refused %s for %s",
					tc.name, refused, run, apicode.AgentGrantEnded.FrameName(), going.GoingGrantSourceLostForTest)
			}
			requireShown("once "+tc.name, false)
		})
	}
}

// TestAGitHubRefusalCarriesNoWordOfGitHubs holds the GitHub read to the rule that a refusal is
// the server's own sentence: neither the words GitHub or the client answered nor GitHub's address
// reach the run, whether the installation token or the read itself failed.
func TestAGitHubRefusalCarriesNoWordOfGitHubs(t *testing.T) {
	t.Parallel()
	rig := newGitHubReadsRig(t)
	read := rig.reader(t)
	for _, path := range []string{"/repos/acme/tokenless/pulls/1", "/repos/acme/widgets/broken"} {
		_, err := read(t, path, "")
		apitest.RequireAgentCode(t, err, apicode.AgentGitHubUnavailable.FrameName())
		var refusal *agentwire.Error
		if !errors.As(err, &refusal) {
			t.Fatalf("the read of %s = %v, want a refusal", path, err)
		}
		for _, upstream := range []string{"UPSTREAM-MARKER", "malformed", rig.host, "127.0.0.1"} {
			if strings.Contains(refusal.Message, upstream) {
				t.Errorf("the refusal of %s says %q, which carries %q", path, refusal.Message, upstream)
			}
		}
	}
}

// TestAServerWithNoGitHubAppSaysItIsNotSetUp holds a GitHub read on a server that holds no GitHub
// App apart from a read GitHub does not answer: the run is told that nothing is set up, so the
// answer can say that an administrator can set it up, and its other reads keep answering. The
// control is the refusal above, of a server with an App, which stays GITHUB_UNAVAILABLE.
func TestAServerWithNoGitHubAppSaysItIsNotSetUp(t *testing.T) {
	t.Parallel()
	rig := newGoingReadsRigOn(t, testserver.TestServerOptions{})
	run, token := rig.working(t, "alice", "read the comments of acme/widgets issue 7")
	_, err := rig.client.Call(t.Context(), agentwire.CallRequest{Run: run, LeaseToken: token, Step: 1, Call: 1,
		Kind: agentwire.KindGitHub, Path: "/repos/acme/widgets/issues/7/comments"})
	apitest.RequireAgentCode(t, err, apicode.AgentGitHubUnset.FrameName())
	answer, err := rig.client.Call(t.Context(), agentwire.CallRequest{Run: run, LeaseToken: token, Step: 1, Call: 2,
		Kind: agentwire.KindRoute, Tool: agentwire.ToolDispatch, Arguments: apitest.ReadCall(t, "/api/v2/me")})
	if err != nil || answer.Status != http.StatusOK {
		t.Fatalf("a read after the GitHub read = %+v, %v; want the run to keep working", answer, err)
	}
}

// TestAnInProcessReadOfTheAgentIsJudgedAsTheRunsPerson: the reads the server makes for a run go
// through the route table as the person whose grant the run holds (R12), so a run of a person who
// may not read a record is refused it and a run of a person who may is answered, and the request
// line of each names that person. The control is the person's own request at the same route: the
// agent's read must answer what the person's own read answers, whichever way it goes, and the test
// fails where a fixture hides nothing.
func TestAnInProcessReadOfTheAgentIsJudgedAsTheRunsPerson(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	rig := newGoingReadsRigOn(t, testserver.TestServerOptions{Logger: logger})
	made := apitest.DispatchRequest(t, rig.mux, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": "VAULT", "name": "VAULT"}, "bob")
	if made.Code != http.StatusCreated {
		t.Fatalf("create the project bob owns: %d %s", made.Code, made.Body)
	}
	made = apitest.DispatchRequest(t, rig.mux, http.MethodPost, "/api/v1/issues",
		map[string]string{"project": "VAULT", "title": "Vault audit"}, "bob")
	if made.Code != http.StatusCreated {
		t.Fatalf("create the issue of the project bob owns: %d %s", made.Code, made.Body)
	}
	issue := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, made).Key
	apitest.SeedExec(t, rig.db, "the vault is private", `update projects set visibility = 'private' where key = 'VAULT'`)

	ownRead := func(t *testing.T, login string) int {
		t.Helper()
		return apitest.DispatchRequest(t, rig.mux, http.MethodGet, "/api/v2/issues/"+issue, nil, login).Code
	}
	hidden, shown := ownRead(t, "alice"), ownRead(t, "bob")
	if hidden == http.StatusOK {
		t.Fatalf("alice's own read of %s answered 200, so this fixture hides nothing and the test could not fail", issue)
	}
	if shown != http.StatusOK {
		t.Fatalf("bob's own read of %s answered %d, want 200", issue, shown)
	}

	inProcess, err := url.Parse(api.ServerDepsForTest(rig.served).Origins.Canonical())
	if err != nil {
		t.Fatal(err)
	}
	agentRead := func(t *testing.T, login string) int {
		t.Helper()
		run, token := rig.working(t, login, "what does "+issue+" say?")
		answer, err := rig.client.Call(t.Context(), agentwire.CallRequest{Run: run, LeaseToken: token, Step: 1, Call: 1,
			Kind: agentwire.KindRoute, Tool: agentwire.ToolDispatch, Arguments: apitest.ReadCall(t, "/api/v2/issues/"+issue)})
		if err != nil {
			t.Fatalf("the agent's read of %s for %s: %v", issue, login, err)
		}
		lines := apitest.AccessLines(t, logged)
		for at := len(lines) - 1; at >= 0; at-- {
			line := lines[at]
			if accesslogtest.Field(line, "host") != inProcess.Host || accesslogtest.Field(line, "route") != "/api/v2/issues/{key}" {
				continue
			}
			if kind, caller := accesslogtest.Field(line, "caller_kind"), accesslogtest.Field(line, "caller"); kind != accesslog.KindUser || caller != login {
				t.Errorf("the request line of the agent's read in a run of %s names caller_kind=%s caller=%s, want %s and %s: %s",
					login, kind, caller, accesslog.KindUser, login, line)
			}
			return answer.Status
		}
		t.Fatalf("the agent's read of %s in a run of %s wrote no request line of its own", issue, login)
		return 0
	}
	if got := agentRead(t, "alice"); got != hidden {
		t.Errorf("the agent's read of %s in a run of alice answered %d, and alice's own read answers %d", issue, got, hidden)
	}
	if got := agentRead(t, "bob"); got != shown {
		t.Errorf("the agent's read of %s in a run of bob answered %d, and bob's own read answers %d", issue, got, shown)
	}
}

func TestARunReadsAV2MemberOfTheReadOfManyRecordsAsItsPersonDoes(t *testing.T) {
	t.Parallel()
	rig := newGoingReadsRig(t)
	issue := testserver.CreateTestIssue(t, rig.mux, "TIDE", "Chart the spring tides")
	written := apitest.DispatchRequest(t, rig.mux, http.MethodPost, "/api/v1/projects/TIDE/artifacts",
		map[string]string{"name": "tide-tables.md", "content": "High water at six."}, "alice")
	apitest.RequireTaken(t, "write the document of TIDE", written, http.StatusCreated)
	slug := apitest.DecodeBody[struct{ Artifact struct{ Slug string } }](t, written).Artifact.Slug
	run, token := rig.working(t, "alice", "what do the tides say?")
	for call, member := range []struct{ read, says string }{
		{"/api/v2/issues/" + issue, "Chart the spring tides"},
		{"/api/v2/projects/TIDE/artifacts?issue=none&slug=" + slug, "tide-tables.md"},
	} {
		path := "/api/v2/reference-reads?read=" + url.QueryEscape(member.read)
		own := apitest.DispatchRequest(t, rig.mux, http.MethodGet, path, nil, "alice")
		if own.Code != http.StatusOK || !strings.Contains(own.Body.String(), member.says) {
			t.Fatalf("alice's own read of %s = %d %s, want the member that says %q", path, own.Code, own.Body, member.says)
		}
		answer, err := rig.client.Call(t.Context(), agentwire.CallRequest{Run: run, LeaseToken: token, Step: 1, Call: call + 1,
			Kind: agentwire.KindRoute, Tool: agentwire.ToolDispatch, Arguments: apitest.ReadCall(t, path)})
		if err != nil {
			t.Errorf("the run's read of %s: %v; alice's own read answers the member", path, err)
			continue
		}
		var page struct {
			Items []struct {
				Status int             `json:"status"`
				Body   json.RawMessage `json:"body"`
			} `json:"items"`
		}
		if answer.Status != http.StatusOK || json.Unmarshal(answer.Body, &page) != nil || len(page.Items) != 1 ||
			page.Items[0].Status != http.StatusOK || !strings.Contains(string(page.Items[0].Body), member.says) {
			t.Errorf("the run's read of %s = %d %s, want the member that alice's own read answers: %s", path, answer.Status, answer.Body, own.Body)
		}
	}
}
