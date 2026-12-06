//go:build privacyharness

package testprivacy

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fixtureConfig(t *testing.T) Config {
	t.Helper()
	captures, err := filepath.Abs("testdata/captured")
	if err != nil {
		t.Fatal(err)
	}
	repositories, err := filepath.Abs("../../../contracts/fixtures/github-repository-read")
	if err != nil {
		t.Fatal(err)
	}
	refs, err := filepath.Abs("../../../daemon/internal/githubtest/testdata/captured")
	if err != nil {
		t.Fatal(err)
	}
	return Config{Root: t.TempDir(), Git: compiledGit(t), Captures: captures, RepositoryCaptures: repositories, RefCaptures: refs, Apps: []App{{Name: "implement", ID: 101, Slug: "fixture-app", BotID: 202, Installations: map[string]int64{"acme": 7, "other": 8}}}, Repositories: []Repository{{Name: "acme/widgets", ID: 303, DefaultBranch: "main"}, {Name: "other/gadgets", ID: 304, DefaultBranch: "main"}}}
}
func fixturePeer(t *testing.T) (*Peer, Config) {
	t.Helper()
	c := fixtureConfig(t)
	p, err := Start(c, Listeners{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p, c
}
func releaseFor(t *testing.T, p *Peer, owner, read string) release {
	t.Helper()
	var body bytes.Buffer
	if err := WriteRelease(&body, p.Ready().InventoryFile, "implement", owner, read); err != nil {
		t.Fatal(err)
	}
	var answer release
	if err := json.Unmarshal(body.Bytes(), &answer); err != nil {
		t.Fatal("invalid fixture release")
	}
	return answer
}
func tokenFor(t *testing.T, p *Peer, read string) string {
	t.Helper()
	return releaseFor(t, p, "acme", read).Installations["acme"].Token
}
func request(t *testing.T, client *http.Client, method, url, token, body string, status int) map[string]any {
	t.Helper()
	r, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	r.Header.Set("Content-Type", "application/json")
	response, err := client.Do(r)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer response.Body.Close()
	out, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != status {
		t.Fatalf("%s %s: status %d, want %d", method, url, response.StatusCode, status)
	}
	var answer map[string]any
	_ = json.Unmarshal(out, &answer)
	return answer
}
func jwtFor(t *testing.T, p *Peer) string {
	t.Helper()
	encode := func(v any) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(b)
	}
	unsigned := encode(map[string]string{"alg": "RS256", "typ": "JWT"}) + "." + encode(map[string]any{"iss": "101", "iat": time.Now().Unix(), "exp": time.Now().Add(time.Minute).Unix()})
	sum := sha256.Sum256([]byte(unsigned))
	sig, err := rsa.SignPKCS1v15(rand.Reader, p.keys["implement"], crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestTokenCommandReleasesActualInstallationsByOwnerAndAccess(t *testing.T) {
	p, _ := fixturePeer(t)
	all := releaseFor(t, p, "", "")
	if len(all.Installations) != 2 {
		t.Fatal("whole release did not list both installations")
	}
	write := releaseFor(t, p, "ACME", "")
	read := releaseFor(t, p, "acme", "1")
	if len(write.Installations) != 1 || len(read.Installations) != 1 || write.Installations["acme"].ID != 7 || write.Installations["acme"].Token == read.Installations["acme"].Token || !read.Installations["acme"].ExpiresAt.After(time.Now().Add(50*time.Minute)) {
		t.Fatal("release did not preserve owner, read scope, id or future expiry")
	}
	for _, flags := range [][2]string{{"unknown", ""}, {"acme", "true"}, {"../acme", ""}} {
		if err := WriteRelease(io.Discard, p.Ready().InventoryFile, "implement", flags[0], flags[1]); err == nil {
			t.Fatal("invalid token command request was accepted")
		}
	}
	for _, entry := range p.Ready().Environment {
		if strings.HasPrefix(entry, "LEGION_GITHUB_") {
			t.Fatal("fixture configuration would be stripped by tokencommand")
		}
	}
}

func TestRecordingPeerServesActualIdentityAndInstallationCalls(t *testing.T) {
	p, _ := fixturePeer(t)
	client := p.Client()
	defer client.CloseIdleConnections()
	token := tokenFor(t, p, "1")
	base := "https://api.github.com"
	viewer := request(t, client, "POST", base+"/graphql", token, `{"query":"{viewer{login}}"}`, 200)
	if viewer["data"].(map[string]any)["viewer"].(map[string]any)["login"] != "fixture-app[bot]" {
		t.Fatal("viewer identity differs")
	}
	app := request(t, client, "GET", base+"/apps/fixture-app", token, "", 200)
	if app["id"] != float64(101) {
		t.Fatal("App id differs")
	}
	bot := request(t, client, "GET", base+"/users/fixture-app%5Bbot%5D", token, "", 200)
	if bot["id"] != float64(202) {
		t.Fatal("bot id differs")
	}
	listed := request(t, client, "GET", base+"/installation/repositories?per_page=100&page=1", token, "", 200)
	if len(listed["repositories"].([]any)) != 1 {
		t.Fatal("installation crossed owner boundary")
	}
	jwt := jwtFor(t, p)
	request(t, client, "GET", base+"/repos/acme/widgets/installation", jwt, "", 200)
	minted := request(t, client, "POST", base+"/app/installations/7/access_tokens", jwt, `{"permissions":{"contents":"read","metadata":"read"}}`, 201)
	if minted["token"] != token {
		t.Fatal("installation mint did not release the actual read token")
	}
	request(t, client, "GET", base+"/repos/other/gadgets", token, "", 404)
	if err := p.Err(); err != nil {
		t.Fatal(err)
	}
	assertEvidenceSafe(t, p)
}

func credentialRunner(t *testing.T, p *Peer, read string) gitTestRunner {
	t.Helper()
	home := t.TempDir()
	helper := filepath.Join(home, "credential.sh")
	// Git reads this owner-only command's stdout over its credential pipe. The
	// token is neither an argv element nor output of a test command.
	script := "#!/bin/sh\nif [ \"$1\" = get ]; then printf '%s\\n' 'username=x-access-token' 'password=" + tokenFor(t, p, read) + "'; fi\n"
	if err := os.WriteFile(helper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	run := isolatedGitRunner(t, home).With(p.Ready().Environment...)
	return run.With("GIT_ALLOW_PROTOCOL=https", "GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=credential.helper", "GIT_CONFIG_VALUE_0=!"+helper, "GIT_CONFIG_KEY_1=credential.useHttpPath", "GIT_CONFIG_VALUE_1=true")
}

func TestRecordingPeerClonesFetchesPushesAndReadsBackRealRefs(t *testing.T) {
	p, _ := fixturePeer(t)
	read := credentialRunner(t, p, "1")
	write := credentialRunner(t, p, "")
	work := t.TempDir()
	checkout := filepath.Join(work, "retained")
	read.Run(work, p.config.Git, "clone", "--quiet", "https://github.com/acme/widgets.git", checkout)
	client := p.Client()
	defer client.CloseIdleConnections()
	repo := request(t, client, "GET", "https://api.github.com/repos/acme/widgets", tokenFor(t, p, "1"), "", 200)
	if repo["id"] != float64(303) {
		t.Fatal("repository capture did not preserve fixture id")
	}
	refs, err := p.refs(p.repositories["acme/widgets"])
	if err != nil {
		t.Fatal(err)
	}
	initial := refs["refs/heads/main"]
	request(t, client, "POST", "https://api.github.com/repos/acme/widgets/git/refs", tokenFor(t, p, ""), `{"ref":"refs/heads/work","sha":"`+initial+`"}`, 201)
	read.Run(checkout, p.config.Git, "fetch", "--quiet", "origin")
	write.Run(checkout, p.config.Git, "checkout", "--quiet", "-b", "work", "origin/work")
	write.Run(checkout, p.config.Git, "-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid", "commit", "--quiet", "--allow-empty", "-m", "retained workspace work")
	head := write.Run(checkout, p.config.Git, "rev-parse", "HEAD")
	write.Run(checkout, p.config.Git, "push", "--quiet", "origin", "HEAD:refs/heads/work")
	remote := read.Run(checkout, p.config.Git, "ls-remote", "origin", "refs/heads/work")
	if !strings.HasPrefix(remote, head+"\t") {
		t.Fatal("smart receive-pack did not move the remote ref")
	}
	request(t, client, "GET", "https://api.github.com/repos/acme/widgets/git/ref/heads/work", tokenFor(t, p, "1"), "", 200)
	commit := request(t, client, "GET", "https://api.github.com/repos/acme/widgets/commits/"+head, tokenFor(t, p, "1"), "", 200)
	if commit["sha"] != head {
		t.Fatal("commit API is disconnected from smart git")
	}
	pull := request(t, client, "POST", "https://api.github.com/repos/acme/widgets/pulls", tokenFor(t, p, ""), `{"title":"retained work","head":"work","base":"main"}`, 201)
	if pull["head"].(map[string]any)["sha"] != head {
		t.Fatal("pull does not name pushed work")
	}
	request(t, client, "GET", "https://api.github.com/repos/acme/widgets/pulls/1", tokenFor(t, p, "1"), "", 200)
	if _, err = read.Try(checkout, p.config.Git, "push", "--quiet", "origin", "HEAD:refs/heads/not-writable"); err == nil {
		t.Fatal("read-only installation pushed")
	}
	after, err := p.refs(p.repositories["acme/widgets"])
	if err != nil {
		t.Fatal(err)
	}
	if after["refs/heads/not-writable"] != "" || after["refs/heads/work"] != head {
		t.Fatal("read-only push changed refs")
	}
	if err = p.Err(); err != nil {
		t.Fatal(err)
	}
	assertEvidenceSafe(t, p)
	body, err := os.ReadFile(p.Ready().EvidenceFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, required := range []string{`"kind":"refs"`, `git-receive-pack`, `git-upload-pack`, `installation-write`, `installation-read`, `/pulls`} {
		if !bytes.Contains(body, []byte(required)) {
			t.Fatalf("evidence missed %s", required)
		}
	}
}

func TestRepositoryOverridesSurvivePeerAndDispatchLifetimes(t *testing.T) {
	p, c := fixturePeer(t)
	control := controlClient(t)
	request(t, control, "POST", p.Ready().ControlURL+"/repositories", "", `{"repository":"acme/widgets","repository_id":999,"unavailable":true}`, 200)
	p.Close()
	p, err := Start(c, Listeners{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	client := p.Client()
	defer client.CloseIdleConnections()
	request(t, client, "GET", "https://api.github.com/repos/acme/widgets", tokenFor(t, p, "1"), "", 503)
	request(t, control, "POST", p.Ready().ControlURL+"/repositories", "", `{"repository":"acme/widgets","unavailable":false}`, 200)
	answer := request(t, client, "GET", "https://api.github.com/repos/acme/widgets", tokenFor(t, p, "1"), "", 200)
	if answer["id"] != float64(999) {
		t.Fatal("repository id override was lost at restart")
	}
	if err = p.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestRecordingPeerRejectsUnknownCallsAndOutsideOrigins(t *testing.T) {
	t.Run("unknown API", func(t *testing.T) {
		p, _ := fixturePeer(t)
		client := p.Client()
		defer client.CloseIdleConnections()
		request(t, client, "GET", "https://api.github.com/unregistered", tokenFor(t, p, "1"), "", 501)
		if p.Err() == nil {
			t.Fatal("unknown call did not fail the case")
		}
	})
	t.Run("no network fallback", func(t *testing.T) {
		p, _ := fixturePeer(t)
		client := p.Client()
		defer client.CloseIdleConnections()
		r, err := http.NewRequest("GET", "https://not-github.invalid/", nil)
		if err != nil {
			t.Fatal(err)
		}
		if response, err := client.Do(r); err == nil {
			response.Body.Close()
			t.Fatal("outside origin was reached")
		}
		if p.Err() == nil {
			t.Fatal("outside destination did not fail the case")
		}
		assertEvidenceSafe(t, p)
	})
	t.Run("plaintext fails", func(t *testing.T) {
		p, _ := fixturePeer(t)
		client := p.Client()
		defer client.CloseIdleConnections()
		request(t, client, "GET", "http://api.github.com/repos/acme/widgets", "", "", 403)
		if p.Err() == nil {
			t.Fatal("plaintext destination was accepted")
		}
	})
}

func TestRecordingPeerKeepsSuppliedSocketsHeld(t *testing.T) {
	c := fixtureConfig(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	p, err := Start(c, Listeners{API: listener})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if p.Ready().APIAddress != address {
		t.Fatal("held API socket was rebound")
	}
}

func assertEvidenceSafe(t *testing.T, p *Peer) {
	t.Helper()
	body, err := os.ReadFile(p.Ready().EvidenceFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range p.credentials() {
		if bytes.Contains(body, []byte(c.Token)) {
			t.Fatal("evidence contains a generated credential")
		}
	}
	if bytes.Contains(body, []byte("Authorization")) {
		t.Fatal("evidence records an Authorization value")
	}
}

func controlClient(t *testing.T) *http.Client {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{Proxy: nil}}
	t.Cleanup(client.CloseIdleConnections)
	return client
}
