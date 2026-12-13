package github_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/intake/github"
	"github.com/sjawhar/envoy/internal/redirects"
)

// The profile entries of the processor's rig: a read entry of two accounts' installation tokens
// and the configured App's entry of its JSON Web Token, both proxied, both sourced from the rig's
// one App (policytest's), as one configured App serves both in an installation.
const (
	readEntry = "INTAKE_READ"
	appEntry  = "INTAKE_APP"
	rigApp    = "RIG_APP"
	rigAPI    = "https://api.github.test"
)

// intakeProfiles is the rig's profiles file: GitHub's host behind the airlock, GET and HEAD alone,
// and the two entries.
const intakeProfiles = `{
  "kinds": [{"name":"github","hosts":["api.github.test"],"ways":["mint"],
    "allow":[{"method":"GET","pathPrefix":"/"},{"method":"HEAD","pathPrefix":"/"}]}],
  "profiles": [
    {"name":"` + readEntry + `","source":"` + rigApp + `","github":{"accounts":["acme","ada"],
      "permissions":{"contents":"read","metadata":"read","actions":"read"},"value":"token"}},
    {"name":"` + appEntry + `","source":"` + rigApp + `","github":{"accounts":["acme"],
      "permissions":{"metadata":"read"},"value":"app"}}
  ]
}`

// rigInstallations is the stand's installations of the rig's App by account (the hook list's
// installations of the configured App).
var rigInstallations = map[string]string{"acme": "1", "ada": "2"}

// intakeRig is Cipher's rig with the airlock's proxy, its GitHub stand and the processor's two
// entries; withSecret puts the entries' App in the store, as an installation holds it.
func intakeRig(t *testing.T, withSecret bool, options ...ciphertest.Option) *ciphertest.Rig {
	t.Helper()
	options = append([]ciphertest.Option{ciphertest.WithProfiles(intakeProfiles), ciphertest.WithAirlockProxy("")}, options...)
	rig := ciphertest.NewRig(t, options...)
	if withSecret {
		putApp(t, rig, 0)
	}
	return rig
}

// putApp puts the entries' App in the rig's store, tagged with maxGrant as its max-grant where that
// is above 0, which bounds each entry's grants to it, and has the policy read it.
func putApp(t *testing.T, rig *ciphertest.Rig, maxGrant time.Duration) {
	t.Helper()
	app := policytest.Proxied(policytest.TypeSecret(rigApp, rig.Operator, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)), "github")
	if maxGrant > 0 {
		app.Tags[policy.TagMaxGrant] = maxGrant.String()
	}
	rig.Secrets.Put(app)
	if err := rig.Policy.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// sessionWire records each call of the processor's session client: its method and path, and the
// signed request object of each request.
type sessionWire struct {
	base http.RoundTripper
	mu   sync.Mutex
	// calls is each call, "<method> <path>"; requests the locations each request's signed object
	// named; inFlight and most the reads of the live grants at once, now and at most.
	calls          []string
	requests       [][]string
	inFlight, most int
}

func (w *sessionWire) RoundTrip(request *http.Request) (*http.Response, error) {
	self := request.Method == http.MethodGet && request.URL.Path == "/v1/enrollments/self"
	w.mu.Lock()
	w.calls = append(w.calls, request.Method+" "+request.URL.Path)
	if self {
		w.inFlight++
		w.most = max(w.most, w.inFlight)
	}
	w.mu.Unlock()
	if request.Method == http.MethodPost && request.URL.Path == "/v1/requests" && request.Body != nil {
		body, err := io.ReadAll(request.Body)
		if err != nil {
			return nil, err
		}
		request.Body = io.NopCloser(bytes.NewReader(body))
		var created struct {
			Request string `json:"request"`
		}
		var locations []string
		if json.Unmarshal(body, &created) == nil {
			locations, _ = record.SignedLocations(created.Request)
		}
		w.mu.Lock()
		w.requests = append(w.requests, locations)
		w.mu.Unlock()
	}
	response, err := w.base.RoundTrip(request)
	if self {
		w.mu.Lock()
		w.inFlight--
		w.mu.Unlock()
	}
	return response, err
}

// Requests is the locations of each request sent so far.
func (w *sessionWire) Requests() [][]string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([][]string(nil), w.requests...)
}

// Count is how many calls "<method> <path>" were sent so far.
func (w *sessionWire) Count(call string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, sent := range w.calls {
		if sent == call {
			n++
		}
	}
	return n
}

// Most is the most reads of the live grants that were in flight at once.
func (w *sessionWire) Most() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.most
}

// processorCipher is the processor's route to the rig's broker: a session of the rig's operator
// standing in for the enrollment the processor's pod makes, signed by its own key, over a session
// client whose calls wire records.
func processorCipher(t *testing.T, rig *ciphertest.Rig) (*github.Cipher, *sessionWire) {
	t.Helper()
	enrollment, key := rig.NewSession(t, rig.Operator)
	wire := &sessionWire{base: http.DefaultTransport}
	session := cipherclient.NewSessionClient(cipheraddr.New(rig.URL), redirects.Refused(&http.Client{Timeout: time.Minute, Transport: wire}))
	return &github.Cipher{Session: session, Signer: &cipherclient.KeySigner{Key: key, EnrollmentID: enrollment}, Enrollment: enrollment, Instance: github.ThisInstance()}, wire
}

// lineLog is a JSON log of the lines a test reads back.
type lineLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lineLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// Logger writes JSON lines into the log.
func (l *lineLog) Logger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(l, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// Text is every line written so far.
func (l *lineLog) Text() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// Lines is each line written so far whose msg is msg, decoded, and with kind where kind is not
// "", in order.
func (l *lineLog) Lines(t testing.TB, msg, kind string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	scanner := bufio.NewScanner(strings.NewReader(l.Text()))
	scanner.Buffer(make([]byte, 1<<20), 1<<24)
	for scanner.Scan() {
		var line map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
			t.Fatalf("a line is not JSON: %v: %s", err, scanner.Text())
		}
		if line["msg"] == msg && (kind == "" || line["kind"] == kind) {
			lines = append(lines, line)
		}
	}
	return lines
}

// readCapture reads a captured GitHub answer of testdata: its status line, headers and body.
func readCapture(t testing.TB, name string) *http.Response {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(data)), nil)
	if err != nil {
		t.Fatalf("read the capture %s: %v", name, err)
	}
	return response
}

// keeperOn runs a Keeper of entry and target on cipher until the test ends, with clk, log and
// metrics, and answers it.
func keeperOn(t *testing.T, cipher *github.Cipher, live *github.Live, entry string, target github.Target, clk clock.Clock, log *lineLog, counts *github.Metrics, uncovered func(string)) *github.Keeper {
	t.Helper()
	keeper, err := github.NewKeeper(github.KeeperConfig{
		Cipher: cipher, Entry: entry, Target: target, Reason: "webhook intake's processor's test grant", Live: live,
		Clock: clk, Logger: log.Logger(), Metrics: counts, Uncovered: uncovered,
	})
	if err != nil {
		t.Fatal(err)
	}
	run(t, keeper.Run)
	return keeper
}

// run runs loop until the test ends, and waits for it to return.
func run(t *testing.T, loop func(context.Context)) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		loop(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

// actionsRigFixtures reuses captured public response bytes. Only route identity is synthetic:
// acme/proofs is the rig's tracked repository. Page three's 403 is a labelled refusal control,
// not a real-grant permission proof (that proof belongs to deployment).
func actionsRigFixtures(t *testing.T) string {
	t.Helper()
	directory := t.TempDir()
	var routes []map[string]any
	for _, route := range []struct {
		path, query, file string
		status            int
	}{
		{"/repos/acme/proofs/actions/runs", "check_suite_id=129499110207&head_sha=head&per_page=100&page=1", "lookup-stuck.txt", 200},
		{"/repos/acme/proofs/actions/runs/47899819869", "", "run-stuck.txt", 200},
		{"/repos/acme/proofs/actions/runs/48818561962/attempts/1/jobs", "per_page=100&page=1", "jobs-page1.txt", 200},
		{"/repos/acme/proofs/actions/runs/48818561962/attempts/1/jobs", "per_page=100&page=2", "jobs-page2.txt", 200},
		{"/repos/acme/other/actions/runs/47899819869", "", "run-stuck.txt", 200},
		{"/repos/acme/proofs/actions/runs/48818561962/attempts/1/jobs", "per_page=100&page=3", "jobs-page2.txt", 403},
	} {
		file, err := filepath.Abs(filepath.Join("testdata", "actions", route.file))
		if err != nil {
			t.Fatal(err)
		}
		routes = append(routes, map[string]any{"method": "GET", "path": route.path, "query": route.query, "file": file, "status": route.status})
	}
	data, err := json.Marshal(routes)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "routes.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	return directory
}
