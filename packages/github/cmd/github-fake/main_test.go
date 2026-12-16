package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTheCommandServesItsFixtureOnTheAppsKey(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(dir, "app.pem")
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}), 0o600); err != nil {
		t.Fatal(err)
	}
	fixtureFile := filepath.Join(dir, "fixture.json")
	if err := os.WriteFile(fixtureFile, []byte(`{
		"installations": [{"id": 7, "account": "acme", "permissions": {"contents": "read"}}],
		"repositories": [{"owner": "acme", "name": "widgets", "id": 42, "private": true}]
	}`), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	stdout, writer := io.Pipe()
	var stderr bytes.Buffer
	exit := make(chan int, 1)
	go func() {
		exit <- run(ctx, []string{"-app-id", "99", "-app-key-file", keyFile, "-fixture", fixtureFile}, writer, &stderr)
		writer.Close()
	}()
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		cancel()
		t.Fatalf("the command printed no line (%v); stderr: %s", err, stderr.String())
	}
	url, ok := strings.CutPrefix(strings.TrimSpace(line), "github-fake: listening on ")
	if !ok {
		cancel()
		t.Fatalf("the command printed %q, want its address", line)
	}
	go func() { _, _ = io.Copy(io.Discard, stdout) }()

	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 30 * time.Second}
	req, err := http.NewRequest(http.MethodGet, url+"/app/installations", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+jwt(t, key, "99"))
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	var installations []struct {
		ID      int64 `json:"id"`
		Account struct {
			Login string `json:"login"`
		} `json:"account"`
	}
	if res.StatusCode != http.StatusOK || json.Unmarshal(body, &installations) != nil || len(installations) != 1 || installations[0].ID != 7 || installations[0].Account.Login != "acme" {
		t.Fatalf("the installations listing on the App's key answered %d %s, want installation 7 of acme", res.StatusCode, body)
	}

	cancel()
	select {
	case code := <-exit:
		if code != 0 {
			t.Fatalf("the command exited %d after its context ended, want 0; stderr: %s", code, stderr.String())
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the command did not return within 30 s of its context's end")
	}
}

func TestTheCommandRefusesARunWithoutTheAppsKey(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"-listen", "127.0.0.1:0"}, &stdout, &stderr); code != 2 {
		t.Fatalf("a run without -app-key-file exited %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "-app-key-file") {
		t.Fatalf("the refusal says %q, want it to name -app-key-file", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("a refused run printed %q", stdout.String())
	}
}

func jwt(t *testing.T, key *rsa.PrivateKey, issuer string) string {
	t.Helper()
	now := time.Now()
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, err := json.Marshal(map[string]any{"iss": issuer, "iat": now.Add(-time.Minute).Unix(), "exp": now.Add(9 * time.Minute).Unix()})
	if err != nil {
		t.Fatal(err)
	}
	signing := header + "." + base64.RawURLEncoding.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signing))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return signing + "." + base64.RawURLEncoding.EncodeToString(signature)
}
