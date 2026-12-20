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

// ReadHTTPFixture reads an HTTP answer, ignoring its optional leading comment.
func ReadHTTPFixture(t testing.TB, name string) (int, http.Header, []byte) {
	t.Helper()
	wire := ReadFixture(t, name)
	if bytes.HasPrefix(wire, []byte("#")) {
		_, wire, _ = bytes.Cut(wire, []byte("\n"))
	}
	answer, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(wire)), nil)
	if err != nil {
		t.Fatalf("parse GitHub fixture %q: %v", name, err)
	}
	body, err := io.ReadAll(answer.Body)
	_ = answer.Body.Close()
	if err != nil {
		t.Fatalf("read GitHub fixture %q body: %v", name, err)
	}
	return answer.StatusCode, answer.Header, body
}

// NameCase gives a repository name as a reader writes it and the verdict expected of the shared
// rule. Stored is the name the rule answers for an accepted Raw where it differs from Raw, such as
// Raw in another letter case: the rule stores names in lower case, and the proxy forwards a name as
// it was written.
type NameCase struct {
	Raw     string `json:"raw"`
	Refused bool   `json:"refused"`
	Stored  string `json:"stored,omitempty"`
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
