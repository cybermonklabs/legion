package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testport"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

const (
	testDispatchSubject = "system:serviceaccount:loadtest:default"
	testRunnerSubject   = "system:serviceaccount:loadtest:loadgen-runner"
	testStrangerSubject = "system:serviceaccount:loadtest:stranger"
	testMintAudience    = "envoy-listener-loadtest"
)

type issuerManifest struct {
	data      map[string]string
	mountPath string
	exec      string
}

func readIssuerManifest(t *testing.T) issuerManifest {
	t.Helper()
	f, err := os.Open(filepath.Join("cluster", "manifests", "oidc-issuer.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var m issuerManifest
	decoder := yaml.NewDecoder(f)
	for {
		var doc struct {
			Kind     string                `yaml:"kind"`
			Metadata struct{ Name string } `yaml:"metadata"`
			Data     map[string]string     `yaml:"data"`
			Spec     struct {
				Template struct {
					Spec struct {
						Containers []struct {
							Args         []string `yaml:"args"`
							VolumeMounts []struct {
								Name      string `yaml:"name"`
								MountPath string `yaml:"mountPath"`
							} `yaml:"volumeMounts"`
						} `yaml:"containers"`
						Volumes []struct {
							Name      string `yaml:"name"`
							ConfigMap struct {
								Name string `yaml:"name"`
							} `yaml:"configMap"`
						} `yaml:"volumes"`
					} `yaml:"spec"`
				} `yaml:"template"`
			} `yaml:"spec"`
		}
		if err := decoder.Decode(&doc); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatalf("oidc-issuer.yaml: %v", err)
		}
		switch doc.Kind {
		case "ConfigMap":
			m.data = doc.Data
		case "Deployment":
			pod := doc.Spec.Template.Spec
			if len(pod.Containers) != 1 || len(pod.Volumes) != 1 || pod.Volumes[0].ConfigMap.Name != doc.Metadata.Name {
				t.Fatalf("oidc-issuer.yaml's Deployment does not run one container over the ConfigMap %s: %+v", doc.Metadata.Name, pod)
			}
			for _, mount := range pod.Containers[0].VolumeMounts {
				if mount.Name == pod.Volumes[0].Name {
					m.mountPath = mount.MountPath
				}
			}
			if args := pod.Containers[0].Args; len(args) > 0 {
				m.exec = args[len(args)-1]
			}
		}
	}
	if m.data["serve.sh"] == "" || m.mountPath == "" {
		t.Fatalf("oidc-issuer.yaml holds no serve.sh or no mount of its ConfigMap: %+v", m)
	}
	return m
}

type minted struct {
	key     oidcMintKey
	tokens  map[string]string
	private *ecdsa.PrivateKey
}

func mintWithKey(t *testing.T, private *ecdsa.PrivateKey, issuer string, subjects ...string) minted {
	t.Helper()
	opts := oidcMintOptions{issuer: issuer, audience: testMintAudience, lifetime: time.Hour}
	for _, subject := range subjects {
		opts.subjects = append(opts.subjects, oidcMintSubject{subject: subject})
	}
	key, tokens, err := mintOIDCWith(private, opts, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	m := minted{key: key, tokens: map[string]string{}, private: private}
	for i, subject := range subjects {
		m.tokens[subject] = tokens[i]
	}
	return m
}

func mintSubjects(t *testing.T, issuer string, subjects ...string) minted {
	t.Helper()
	dir := t.TempDir()
	args := []string{"-issuer", issuer, "-audience", testMintAudience, "-lifetime", "1h"}
	for i, subject := range subjects {
		args = append(args, "-sub", fmt.Sprintf("%s=%s/token-%d", subject, dir, i))
	}
	var stdout bytes.Buffer
	if err := oidcMintTo(args, &stdout); err != nil {
		t.Fatalf("oidc-mint %v: %v", args, err)
	}
	m := minted{tokens: map[string]string{}}
	if err := json.Unmarshal(stdout.Bytes(), &m.key); err != nil {
		t.Fatalf("oidc-mint printed %q, not the key's public half: %v", stdout.String(), err)
	}
	for i, subject := range subjects {
		token, err := os.ReadFile(fmt.Sprintf("%s/token-%d", dir, i))
		if err != nil {
			t.Fatal(err)
		}
		m.tokens[subject] = string(token)
	}
	return m
}

func startCopyIssuer(t *testing.T, subjects ...string) (string, minted) {
	t.Helper()
	m := readIssuerManifest(t)
	if want := "EXEC:/bin/sh " + m.mountPath + "/serve.sh"; m.exec != want {
		t.Fatalf("oidc-issuer.yaml's socat runs %q, not %q, so this test serves another script than the pod does", m.exec, want)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	issuer := "http://" + listener.Addr().String()
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	run := mintWithKey(t, private, issuer, subjects...)
	dir := t.TempDir()
	fill := strings.NewReplacer("__OIDC_ISSUER__", issuer, "__OIDC_KEY_ID__", run.key.KeyID,
		"__OIDC_KEY_X__", run.key.X, "__OIDC_KEY_Y__", run.key.Y)
	for name, value := range m.data {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(fill.Replace(value)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				cmd := exec.Command("sh", filepath.Join(dir, "serve.sh"))
				cmd.Stdin, cmd.Stdout, cmd.Stderr = conn, conn, os.Stderr
				cmd.WaitDelay = time.Second
				_ = cmd.Run()
			}()
		}
	}()
	return issuer, run
}

func TestTheCopysIssuerServesTheKeyEveryMintedSubjectVerifiesUnder(t *testing.T) {
	issuer, run := startCopyIssuer(t, testDispatchSubject, testRunnerSubject)
	ctx := testwait.Context(t)

	verifier := oidc.NewLazyVerifier(issuer, testMintAudience, oidc.WithWaitArm(testwait.BoundArm(t)))
	issuerRead(t, "the listener's verifier to discover the copy's issuer", func() error { return verifier.Discover(ctx) })
	for _, subject := range []string{testDispatchSubject, testRunnerSubject} {
		claims, err := issuerAnswered(t, "the copy's issuer to answer the verify of "+subject+"'s token", func() (oidc.Claims, error) {
			return verifier.Verify(ctx, run.tokens[subject])
		})
		if err != nil {
			t.Fatalf("the listener's verifier refused %s's token: %v", subject, err)
		}
		if claims.Subject != subject {
			t.Errorf("%s's token verifies as %q", subject, claims.Subject)
		}
	}

	other := mintSubjects(t, issuer, testDispatchSubject)
	if _, err := issuerAnswered(t, "the copy's issuer to answer the verify of a token of another run's key", func() (oidc.Claims, error) {
		return verifier.Verify(ctx, other.tokens[testDispatchSubject])
	}); !errors.Is(err, oidc.ErrSignature) {
		t.Errorf("a token of a key the issuer does not serve was answered %v, not a signature failure", err)
	}
	elsewhere := oidc.NewLazyVerifier(issuer, "another-audience", oidc.WithWaitArm(testwait.BoundArm(t)))
	issuerRead(t, "a verifier of another audience to discover the copy's issuer", func() error { return elsewhere.Discover(ctx) })
	if _, err := issuerAnswered(t, "the copy's issuer to answer the verify at a verifier of another audience", func() (oidc.Claims, error) {
		return elsewhere.Verify(ctx, run.tokens[testDispatchSubject])
	}); !errors.Is(err, oidc.ErrAudience) {
		t.Errorf("a minted token at a verifier of another audience was answered %v, not an audience failure", err)
	}
}

type issuerAnswer[T any] struct {
	Value T
	Err   error
}

func issuerAnswered[T any](t *testing.T, what string, read func() (T, error)) (T, error) {
	t.Helper()
	got := testwait.Until(t, what, func() (issuerAnswer[T], bool) {
		var a issuerAnswer[T]
		a.Value, a.Err = read()
		var unanswered *url.Error
		return a, endedByItsOwnDeadline(a.Err) || !errors.As(a.Err, &unanswered)
	})
	if endedByItsOwnDeadline(got.Err) {
		t.Fatalf("%s: the read's own deadline ended it, which is no answer of the issuer: %v", what, got.Err)
	}
	return got.Value, got.Err
}

func endedByItsOwnDeadline(err error) bool {
	var op *net.OpError
	return errors.Is(err, context.DeadlineExceeded) && (!errors.As(err, &op) || op.Op != "dial")
}

func issuerRead(t *testing.T, what string, read func() error) {
	t.Helper()
	if _, err := issuerAnswered(t, what, func() (struct{}, error) { return struct{}{}, read() }); err != nil {
		t.Fatalf("%s: the issuer answered with a fault: %v", what, err)
	}
}

const identityProbeBody = `{"message":"identity probe","role":"-identity-probe"}`

func startCopysListener(t *testing.T, what, binary, issuer, accounts string) (*cmdtest.Process, int) {
	t.Helper()
	_, natsURL := testnats.Start(t)
	bustest.ProvisionURL(t, natsURL, 1)
	held := cmdtest.HoldPort(t)
	cmd := exec.Command(binary)
	cmd.Env = []string{
		"PORT=" + strconv.Itoa(held.Port),
		"ENVOY_LISTEN_HOST=127.0.0.1",
		"ENVOY_MACHINE_ID=loadtest",
		"NATS_URLS=" + natsURL,
		"ENVOY_API_TOKEN=listener-token-not-a-secret",
		"ENVOY_OIDC_ISSUER=" + issuer,
		"ENVOY_OIDC_AUDIENCE=" + testMintAudience,
		"ENVOY_OIDC_ACCOUNTS=" + accounts,
		"ENVOY_DISPATCH_PRINCIPAL=" + testDispatchSubject,
	}
	held.Pass(cmd, "ENVOY_LISTEN_FD")
	return cmdtest.Start(t, what, cmd), held.Port
}

type healthRead struct {
	Status int
	Health map[string]any
	Err    error
	Output string
}

func healthyAt(t *testing.T, what string, p *cmdtest.Process, base string) map[string]any {
	t.Helper()
	ctx := testwait.Context(t)
	var last healthRead
	read := testwait.Until(t, what+" to answer /healthz healthy", func() (healthRead, bool) {
		select {
		case <-p.Exited:
			t.Fatalf("%s exited before it was healthy:\n%s", what, p.Output.String())
		default:
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/healthz", nil)
		if err != nil {
			t.Fatalf("build the /healthz request of %s: %v", what, err)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			return healthRead{Status: last.Status, Health: last.Health, Err: err, Output: p.Output.String()}, false
		}
		health := map[string]any{}
		_ = json.NewDecoder(response.Body).Decode(&health)
		_ = response.Body.Close()
		answer := healthRead{Status: response.StatusCode, Health: health}
		last = answer
		if health["status"] != "healthy" {
			answer.Output = p.Output.String()
			return answer, false
		}
		return answer, true
	})
	return read.Health
}

func TestTheCopysListenerTakesTheSubjectsItListsUnderTheMintedKeyAndRefusesTheRest(t *testing.T) {
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-listener", Target: "../cmd/listener"})
	armed := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-listener", Target: "../cmd/listener", Flags: []string{"-ldflags", "-X main.identityGiveUpBuild=none"}})
	issuer, run := startCopyIssuer(t, testDispatchSubject, testRunnerSubject, testStrangerSubject)
	listener, port := startCopysListener(t, "the copy's listener", armed, issuer, testDispatchSubject+","+testRunnerSubject)
	strandedIssuer := "http://" + testport.Refused(t)
	stranded, strandedPort := startCopysListener(t, "the listener given an unreachable issuer", binary, strandedIssuer, testDispatchSubject)
	base := "http://127.0.0.1:" + strconv.Itoa(port)
	healthyAt(t, "the copy's listener", listener, base)

	send := func(token string) (int, string) {
		t.Helper()
		request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, base+"/v1/messages/send", strings.NewReader(identityProbeBody))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Content-Type", "application/json")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		return response.StatusCode, string(body)
	}
	if status, body := send(run.tokens[testDispatchSubject]); status != http.StatusBadRequest || !strings.Contains(body, `\"-identity-probe\" is no role a claim can name`) {
		t.Errorf("Dispatch's minted token was answered %d %s, not the 400 naming the role that says the mark was taken from it", status, body)
	}
	if status, body := send(run.tokens[testRunnerSubject]); status != http.StatusForbidden || !strings.Contains(body, "proves "+testRunnerSubject) {
		t.Errorf("the runner's minted token was answered %d %s, not the 403 that says it was verified as the runner", status, body)
	}
	if status, body := send(run.tokens[testStrangerSubject]); status != http.StatusUnauthorized {
		t.Errorf("a minted token whose subject the listener does not list was answered %d %s, not 401", status, body)
	}
	listener.WaitForOutput(t, "not_listed", testStrangerSubject)
	elsewhere := mintWithKey(t, run.private, issuer+"/elsewhere", testDispatchSubject)
	if elsewhere.key.KeyID != run.key.KeyID {
		t.Fatalf("the token of another issuer names key %s, not the served %s", elsewhere.key.KeyID, run.key.KeyID)
	}
	if status, body := send(elsewhere.tokens[testDispatchSubject]); status != http.StatusUnauthorized {
		t.Errorf("Dispatch's token signed by the served key with iss %s/elsewhere was answered %d %s, not 401", issuer, status, body)
	}
	listener.WaitForOutput(t, `"reason":"issuer"`)

	strandedBase := "http://127.0.0.1:" + strconv.Itoa(strandedPort)
	health := healthyAt(t, "the listener given an unreachable issuer", stranded, strandedBase)
	if health["oidc"] != false {
		t.Errorf("the listener given an unreachable issuer reports oidc %v on /healthz, not false", health["oidc"])
	}
	request, err := http.NewRequest(http.MethodPost, strandedBase+"/v1/messages/send", strings.NewReader(identityProbeBody))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+mintWithKey(t, run.private, strandedIssuer, testDispatchSubject).tokens[testDispatchSubject])
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusServiceUnavailable || response.Header.Get("Retry-After") != "1" {
		t.Errorf("Dispatch's token for the issuer the listener cannot reach was answered %d %s (Retry-After %q), not 503 with Retry-After 1", response.StatusCode, body, response.Header.Get("Retry-After"))
	}
	stranded.WaitForOutput(t, "oidc: discover the issuer; retrying in the background", strandedIssuer)
}
