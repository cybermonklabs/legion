//go:build unix

package github_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/intake/github"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// waitServed waits for keeper's first grant.
func waitServed(t *testing.T, keeper *github.Keeper) {
	t.Helper()
	if err := keeper.Served(testwait.Context(t)); err != nil {
		t.Fatalf("the grant was not served: %v", err)
	}
}

// callsMade is the calls of calls the processor made: each but the broker's own minting and
// giving back of the installation tokens its proxy puts on them (GET /app/installations, POST
// /app/installations/{id}/access_tokens, DELETE /installation/token).
func callsMade(calls []ciphertest.GitHubCall) []ciphertest.GitHubCall {
	return slices.DeleteFunc(slices.Clone(calls), func(call ciphertest.GitHubCall) bool {
		return strings.HasPrefix(call.Path, "/app/installations") || call.Path == "/installation/token"
	})
}

// grantClient is a GitHub client of the rig's GitHub through keeper's grant, as caller under auth.
func grantClient(t *testing.T, recorder *github.Recorder, keeper *github.Keeper, caller, auth string) *github.Client {
	t.Helper()
	client, err := github.NewClient(github.ClientConfig{Transport: recorder.Transport(keeper.Transport(), caller, auth), APIBase: rigAPI})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// Each GitHub call of the processor goes through Cipher's proxy under its two entries (R13): a
// read through the read entry's grant reaches the rig's GitHub with the installation token the
// proxy minted for the grant's account, and an App call through the App entry's grant with the
// App's own token, each recorded by the stand under that identity and each written as one call
// line. The rig's GitHub refuses a call that does not come through the proxy, so a call sent
// around it fails here.
func TestEveryGitHubCallOfTheProcessorGoesThroughCipher(t *testing.T) {
	rig := intakeRig(t, true, ciphertest.WithAirlockProxy(actionsRigFixtures(t)))
	cipher, _ := processorCipher(t, rig)
	log := &lineLog{}
	counts := github.NewMetrics(metrics.New())
	recorder := github.NewRecorder(github.RecorderConfig{AppID: "123456", Installations: rigInstallations, Logger: log.Logger(), Metrics: counts})
	reads := keeperOn(t, cipher, nil, readEntry, github.Target{Account: "acme", Repositories: []string{"acme/proofs"}}, clock.Real(), log, counts, nil)
	app := keeperOn(t, cipher, nil, appEntry, github.Target{}, clock.Real(), log, counts, nil)
	waitServed(t, reads)
	waitServed(t, app)
	before := len(rig.GitHubCalls())
	ctx := testwait.Context(t)
	read, err := grantClient(t, recorder, reads, github.CallRead, github.AuthInstallationToken).Get(ctx, "/repos/{owner}/{repo}", "acme", "/repos/acme/proofs")
	if err != nil || read.Status != http.StatusOK {
		t.Fatalf("the read through the read entry's grant answered %d, %v; want 200 from the rig's GitHub", read.Status, err)
	}
	appRead, err := grantClient(t, recorder, app, github.CallSweep, github.AuthAppJWT).Get(ctx, "/app", "", "/app")
	if err != nil || appRead.Status != http.StatusOK {
		t.Fatalf("the App call through the App entry's grant answered %d, %v; want 200 from the rig's GitHub", appRead.Status, err)
	}
	calls := callsMade(rig.GitHubCalls()[before:])
	if len(calls) != 2 {
		t.Fatalf("the rig's GitHub recorded %d calls, want the processor's 2: %+v", len(calls), calls)
	}
	if calls[0].Path != "/repos/acme/proofs" || calls[0].Status != http.StatusOK || calls[0].InstallationID != 1 || calls[0].AppID != "123456" {
		t.Errorf("the read reached GitHub as %+v, want acme's installation token minted by the proxy", calls[0])
	}
	if calls[1].Path != "/app" || calls[1].Status != http.StatusOK || calls[1].InstallationID != 0 || calls[1].AppID != "123456" {
		t.Errorf("the App call reached GitHub as %+v, want the App's own token put on it by the proxy", calls[1])
	}
	if lines := log.Lines(t, github.CallLine, ""); len(lines) != 2 {
		t.Errorf("wrote %d call lines for the 2 calls", len(lines))
	}

	// Preserve the original two-call assertions above; the added route walk uses exactly the
	// same tracked-repository installation grant, including each jobs page and a refused call.
	client := grantClient(t, recorder, reads, github.CallRead, github.AuthInstallationToken)
	routes := []struct {
		path   string
		status int
	}{
		{"/repos/acme/proofs/actions/runs?check_suite_id=129499110207&head_sha=head&per_page=100&page=1", 200},
		{"/repos/acme/proofs/actions/runs/47899819869", 200},
		{"/repos/acme/proofs/actions/runs/48818561962/attempts/1/jobs?per_page=100&page=1", 200},
		{"/repos/acme/proofs/actions/runs/48818561962/attempts/1/jobs?per_page=100&page=2", 200},
		{"/repos/acme/other/actions/runs/47899819869", 404},
		{"/repos/acme/proofs/actions/runs/48818561962/attempts/1/jobs?per_page=100&page=3", 403},
	}
	actionsBefore := len(rig.GitHubCalls())
	for _, route := range routes {
		path, _, _ := strings.Cut(route.path, "?")
		answer, err := client.Get(ctx, github.Template(path), "acme", route.path)
		if err != nil || answer.Status != route.status {
			t.Fatalf("scoped Actions route %s answered %d, %v, want %d", route.path, answer.Status, err, route.status)
		}
	}
	added := callsMade(rig.GitHubCalls()[actionsBefore:])
	if len(added) != len(routes) {
		t.Fatalf("Actions route calls=%d, want %d (no fallback/retry): %+v", len(added), len(routes), added)
	}
	for i, call := range added {
		path, _, _ := strings.Cut(routes[i].path, "?")
		if call.Path != path || call.InstallationID != 1 || call.AppID != "123456" || call.Status != routes[i].status {
			t.Errorf("Actions call escaped its scoped installation identity: %+v", call)
		}
	}
	lines := log.Lines(t, github.CallLine, "")
	if len(lines) != 2+len(routes) {
		t.Fatalf("call lines=%d, want %d", len(lines), 2+len(routes))
	}
	for _, line := range lines[2:] {
		if line["auth"] != github.AuthInstallationToken || line["installation"] != float64(1) || line["call"] != github.CallRead || line["template"] == github.Unknown {
			t.Errorf("Actions call changed auth/caller/route: %v", line)
		}
	}
}

// githubCredentialVars are the names a GitHub token or an App's key goes by in a process's
// environment.
var githubCredentialVars = []string{"GITHUB_TOKEN", "GH_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN", "GITHUB_APP_PRIVATE_KEY", "GITHUB_APP_PRIVATE_KEY_FILE", "GITHUB_PRIVATE_KEY"}

// environToken is the value each of githubCredentialVars holds in the row: no credential, and a
// GitHub token's shape, so a processor that sent it would be seen.
const environToken = "ghs_" + "intakeprocessorenvironmentsentinel"

// The processor holds no App key and no token in its environment or on its disk (R13). No row of
// its settings table is a GitHub credential, and ReadSettings, given each name a GitHub token or an
// App's key goes by, answers none of them to any dependency. With each of those names set in its
// process's environment, the processor's read through the read entry's grant reaches the rig's
// GitHub with the token the proxy minted, the environment's value reaches no call and no line,
// no line holds a placeholder of the grant, and the processor writes no file to its home or its
// temporary directory.
func TestTheProcessorHoldsNoGitHubCredential(t *testing.T) {
	for _, row := range processor.Settings() {
		if slices.Contains(githubCredentialVars, row.Name) || strings.Contains(row.Name, "PRIVATE_KEY") || strings.Contains(row.Name, "GITHUB_TOKEN") {
			t.Errorf("the processor's settings table names %s, a GitHub credential", row.Name)
		}
	}
	settings := proctest.ProgramSettings(t, "nats://127.0.0.1:4222")
	for _, name := range githubCredentialVars {
		settings[name] = environToken
	}
	values, err := processor.ReadSettings(proctest.Environ(settings))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range githubCredentialVars {
		if _, held := values.Lookup(name); held {
			t.Errorf("the processor's settings answer %s", name)
		}
	}

	rig := intakeRig(t, true)
	home, temporary := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("TMPDIR", temporary)
	for _, name := range githubCredentialVars {
		t.Setenv(name, environToken)
	}
	cipher, _ := processorCipher(t, rig)
	log := &lineLog{}
	counts := github.NewMetrics(metrics.New())
	recorder := github.NewRecorder(github.RecorderConfig{AppID: "123456", Installations: rigInstallations, Logger: log.Logger(), Metrics: counts})
	reads := keeperOn(t, cipher, nil, readEntry, github.Target{Account: "acme", Repositories: []string{"acme/proofs"}}, clock.Real(), log, counts, nil)
	waitServed(t, reads)
	before := len(rig.GitHubCalls())
	read, err := grantClient(t, recorder, reads, github.CallRead, github.AuthInstallationToken).Get(testwait.Context(t), "/repos/{owner}/{repo}", "acme", "/repos/acme/proofs")
	if err != nil || read.Status != http.StatusOK {
		t.Fatalf("the read answered %d, %v; want 200 from the rig's GitHub under the proxy's token", read.Status, err)
	}
	calls := callsMade(rig.GitHubCalls()[before:])
	if len(calls) != 1 || calls[0].InstallationID != 1 {
		t.Fatalf("the rig's GitHub recorded %+v, want one call under acme's minted installation token", calls)
	}
	recorded, err := json.Marshal(rig.GitHubCalls())
	if err != nil {
		t.Fatal(err)
	}
	for what, text := range map[string]string{"the processor's lines": log.Text(), "the rig's GitHub calls": string(recorded)} {
		if strings.Contains(text, environToken) {
			t.Errorf("%s hold the environment's GitHub token", what)
		}
		if strings.Contains(text, "agent-secrets-placeholder-") {
			t.Errorf("%s hold a placeholder of the grant", what)
		}
	}
	for _, dir := range []string{home, temporary} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Errorf("the processor wrote %d files to %s", len(entries), dir)
		}
	}
}

// grantRefusedLine is the line a Keeper writes at ERROR for the first refusal since its last
// grant served.
const grantRefusedLine = "intake grant refused; the loops that need it wait, and it is asked again"

// A loop that needs a grant starts only once its grant is served (R13): while the rig's store holds
// no App for the App entry, Cipher refuses each request; the loop waiting on the grant does not
// start, each refusal is counted in envoy_intake_grant_refusals_total{entry}, the refusal is logged
// at ERROR once, and each request after a refusal comes after a wait of at most 5 minutes on the
// processor's clock, which doubles up to that bound and never stops. Once the App is stored, the
// next request is served and the loop starts.
func TestALoopWaitsForItsGrantAndCountsEachRefusal(t *testing.T) {
	rig := intakeRig(t, false)
	cipher, wire := processorCipher(t, rig)
	clk := clocktest.New(time.Now())
	log := &lineLog{}
	registry := metrics.New()
	counts := github.NewMetrics(registry)
	keeper := keeperOn(t, cipher, nil, appEntry, github.Target{}, clk, log, counts, nil)
	started := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		if keeper.Served(ctx) == nil {
			close(started)
		}
	}()
	refusals := `{entry="` + appEntry + `"}`
	var gaps []time.Duration
	for refusal := 1; refusal <= 8; refusal++ {
		armed := clk.AwaitArmed(t, "the wait before the next request", 1)
		gap := armed[0].Sub(clk.Now())
		if gap <= 0 || gap > github.MaxRetry {
			t.Fatalf("refusal %d waits %s before the next request, want at most %s", refusal, gap, github.MaxRetry)
		}
		gaps = append(gaps, gap)
		if n := counted(t, registry, github.GrantRefusalsMetric)[refusals]; n != refusal {
			t.Fatalf("after %d refusals %s counts %d", refusal, refusals, n)
		}
		select {
		case <-started:
			t.Fatalf("the loop started after refusal %d, with no grant served", refusal)
		default:
		}
		if refusal < 8 {
			clk.Advance(gap)
		}
	}
	if gaps[6] != github.MaxRetry || gaps[7] != github.MaxRetry {
		t.Errorf("the waits are %v, want them doubling up to %s", gaps, github.MaxRetry)
	}
	if n := wire.Count(http.MethodPost + " /v1/requests"); n != 8 {
		t.Errorf("sent %d requests for 8 refusals", n)
	}
	errorLines := 0
	for _, line := range log.Lines(t, grantRefusedLine, "") {
		if line["level"] == "ERROR" {
			errorLines++
		}
	}
	if errorLines != 1 {
		t.Errorf("logged the refusal at ERROR %d times, want once", errorLines)
	}
	if answers := log.Lines(t, github.GrantLine, github.KindAnswer); len(answers) != 8 {
		t.Errorf("wrote %d answer lines for the 8 refused requests", len(answers))
	}

	putApp(t, rig, 0)
	clk.Advance(gaps[7])
	select {
	case <-started:
	case <-testwait.Context(t).Done():
		t.Fatal("the loop did not start once the grant was served")
	}
	if n := counted(t, registry, github.GrantRefusalsMetric)[refusals]; n != 8 {
		t.Errorf("the served request counted a refusal: %d", n)
	}
}
