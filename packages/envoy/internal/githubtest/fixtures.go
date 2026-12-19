package githubtest

import (
	"bufio"
	"bytes"
	"embed"
	"encoding/json"
	"io"
	"net/http"
	"testing"
)

//go:embed testdata/*
var fixtures embed.FS

// ReadFixture reads a file from the shared testdata directory, independent of the test's working directory.
func ReadFixture(t testing.TB, name string) []byte {
	t.Helper()
	data, err := fixtures.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatalf("read GitHub fixture %q: %v", name, err)
	}
	return data
}

// ReadHTTPFixture reads an HTTP answer, ignoring its optional leading comment. A fixture records
// GitHub's answer to a GET, and its head names no length and no transfer coding, so its body is
// the rest of the file after the head, read here from the file itself: this package is a test
// helper of internal/redact's own tests, so it reads no answer through that package.
func ReadHTTPFixture(t testing.TB, name string) (int, http.Header, []byte) {
	t.Helper()
	wire := ReadFixture(t, name)
	if bytes.HasPrefix(wire, []byte("#")) {
		_, wire, _ = bytes.Cut(wire, []byte("\n"))
	}
	reader := bufio.NewReader(bytes.NewReader(wire))
	answer, err := http.ReadResponse(reader, &http.Request{Method: http.MethodGet})
	if err != nil {
		t.Fatalf("parse GitHub fixture %q: %v", name, err)
	}
	body, err := io.ReadAll(reader)
	_ = answer.Body.Close()
	if err != nil {
		t.Fatalf("read GitHub fixture %q body: %v", name, err)
	}
	return answer.StatusCode, answer.Header, body
}

// NameCase gives a repository name and the verdict expected of the shared rule.
type NameCase struct {
	Raw     string `json:"raw"`
	Refused bool   `json:"refused"`
}

// NameCases reads the repository names used to test the shared rule and the proxy.
func NameCases(t testing.TB) []NameCase {
	t.Helper()
	const name = "github-names.json"
	var cases []NameCase
	if err := json.Unmarshal(ReadFixture(t, name), &cases); err != nil {
		t.Fatalf("parse GitHub fixture %q: %v", name, err)
	}
	return cases
}
