package proxyreplay

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

const clientEnv = "PROXYREPLAY_TEST_URL"

type clientRequest struct {
	Method string
	Path   string
}

type clientSpec struct {
	Requests []clientRequest
	Exit     int
	Started  string
	Prefix   string
	Suffix   string
	Env      map[string]string
	Echo     bool
	Ready    bool
}

type clientAnswer struct {
	Status      int
	ContentType string
	Length      int64
	Body        []byte
}

// TestProxyClient is also the stand-in command, re-executed only with this exact
// -test.run selection. Without its argument marker it is an ordinary empty test;
// without this function a copy cannot recursively run the rest of the suite.
func TestProxyClient(t *testing.T) {
	separator := slices.Index(os.Args, "--")
	if separator < 0 || len(os.Args) != separator+3 || os.Args[separator+1] != "proxy-client" {
		return
	}
	var spec clientSpec
	if err := json.Unmarshal([]byte(os.Args[separator+2]), &spec); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(90)
	}
	os.Exit(runClient(spec))
}

func runClient(spec clientSpec) int {
	if spec.Started != "" {
		if err := os.WriteFile(spec.Started, []byte("started"), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 90
		}
	}
	for key, expected := range spec.Env {
		if os.Getenv(key) != expected {
			fmt.Fprintf(os.Stderr, "environment %s changed\n", key)
			return 90
		}
	}
	base := os.Getenv(clientEnv)
	if !strings.HasPrefix(base, spec.Prefix+"http://127.0.0.1:") || !strings.HasSuffix(base, spec.Suffix) {
		fmt.Fprintln(os.Stderr, "environment prefix, loopback URL or suffix missing")
		return 90
	}
	base = strings.TrimSuffix(strings.TrimPrefix(base, spec.Prefix), spec.Suffix)
	transport := baseTransport.Clone()
	transport.Proxy = nil
	transport.DisableCompression = true
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	if spec.Ready {
		spec.Requests = []clientRequest{{Method: "GET", Path: fmt.Sprintf("/ready?pid=%d&group=%d", os.Getpid(), syscall.Getpgrp())}}
	}
	encoder := json.NewEncoder(os.Stdout)
	for _, request := range spec.Requests {
		req, err := http.NewRequest(request.Method, base+request.Path, nil)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 91
		}
		response, err := client.Do(req)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 91
		}
		body, readErr := io.ReadAll(response.Body)
		closeErr := response.Body.Close()
		if readErr != nil || closeErr != nil {
			fmt.Fprintln(os.Stderr, readErr, closeErr)
			return 91
		}
		if err := encoder.Encode(clientAnswer{response.StatusCode, response.Header.Get("Content-Type"), response.ContentLength, body}); err != nil {
			return 92
		}
	}
	if spec.Ready {
		// The parent cancels after receiving /ready, not after a sleep.
		for {
			time.Sleep(time.Hour)
		}
	}
	if spec.Echo {
		if _, err := io.Copy(os.Stdout, os.Stdin); err != nil {
			return 92
		}
		fmt.Fprint(os.Stderr, "child stderr")
	}
	return spec.Exit
}

func clientCommand(t *testing.T, spec clientSpec) []string {
	t.Helper()
	if slices.Contains(os.Args, "proxy-client") {
		t.Fatal("a stand-in client cannot start another test copy")
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	return []string{program, "-test.run=^TestProxyClient$", "--", "proxy-client", string(data)}
}

func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func httpClient(t *testing.T) *http.Client {
	t.Helper()
	transport := baseTransport.Clone()
	transport.Proxy = nil
	transport.DisableCompression = true
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport, Timeout: 10 * time.Second}
}

func request(t *testing.T, client *http.Client, method, url string) clientAnswer {
	t.Helper()
	req, err := http.NewRequestWithContext(testContext(t), method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, readErr := io.ReadAll(response.Body)
	closeErr := response.Body.Close()
	if readErr != nil || closeErr != nil {
		t.Fatal(readErr, closeErr)
	}
	return clientAnswer{response.StatusCode, response.Header.Get("Content-Type"), response.ContentLength, body}
}

func responseFor(path string, status int, contentType string, body []byte) Response {
	return Response{Path: path, Status: status, ContentType: contentType, SHA256: fmt.Sprintf("%x", sha256.Sum256(body))}
}

func replayTree(t *testing.T, record Record, bodies map[string][]byte) (string, string) {
	t.Helper()
	dir := t.TempDir()
	bodyDir := filepath.Join(dir, "bodies")
	if err := os.Mkdir(bodyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for digest, body := range bodies {
		if err := os.WriteFile(filepath.Join(bodyDir, digest), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var encoded bytes.Buffer
	if err := WriteRecord(&encoded, record); err != nil {
		t.Fatal(err)
	}
	recordPath := filepath.Join(dir, "record.json")
	if err := os.WriteFile(recordPath, encoded.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return recordPath, bodyDir
}

func runReplay(t *testing.T, recordPath, bodyDir string, spec clientSpec) (int, string, string) {
	t.Helper()
	args := []string{"--record", recordPath, "--bodies", bodyDir, "--env", clientEnv, "--env-prefix", spec.Prefix, "--env-suffix", spec.Suffix, "--"}
	args = append(args, clientCommand(t, spec)...)
	var stdout, stderr bytes.Buffer
	status := ExecuteReplay(testContext(t), args, strings.NewReader("stdin bytes"), &stdout, &stderr)
	return status, stdout.String(), stderr.String()
}

func decodeAnswers(t *testing.T, output string) []clientAnswer {
	t.Helper()
	var answers []clientAnswer
	decoder := json.NewDecoder(strings.NewReader(output))
	for {
		var answer clientAnswer
		if err := decoder.Decode(&answer); err == io.EOF {
			return answers
		} else if err != nil {
			t.Fatal(err)
		}
		answers = append(answers, answer)
	}
}
