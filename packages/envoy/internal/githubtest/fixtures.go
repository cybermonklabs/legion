package githubtest

import (
	"bufio"
	"bytes"
	"embed"
	"encoding/json"
	"io"
	"net/http"
	"os"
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

// NameCase gives a repository name and the verdict expected of the shared rule.
type NameCase struct {
	Raw     string `json:"raw"`
	Refused bool   `json:"refused"`
}

// NameCases reads the repository names used to test the shared rule and the proxy, the rows of
// testdata/github-names.json. Each accepted Raw there is written as the rule stores it, in lower
// case and with no ".git", because refs' test compares the owner and name the rule answers with Raw.
// Three accepted rows of that file are each the only accepted name of their kind in it or in refs'
// repository name table, so a rule that drops the kind fails on them: an "_" in a repository's own
// name, an owner that starts with a digit and a repository's own name that starts with a digit.
func NameCases(t testing.TB) []NameCase {
	t.Helper()
	const name = "github-names.json"
	var cases []NameCase
	if err := json.Unmarshal(ReadFixture(t, name), &cases); err != nil {
		t.Fatalf("parse GitHub fixture %q: %v", name, err)
	}
	return cases
}

// RepositoryName is one row of the repository name table that @legion/contracts'
// GITHUB_REPOSITORY_NAMES generates (refs/testdata/github-repository-names.json): a value as a
// person writes it, and the owner and name refs.ParseGitHubRepo answers for it as Dispatch stores
// them, nil where it refuses the value.
type RepositoryName struct {
	Value      string `json:"value"`
	Repository *struct {
		Owner string `json:"owner"`
		Name  string `json:"name"`
	} `json:"repository"`
}

// RepositoryNames decodes the repository name table at path, which the calling test names
// relative to its own package directory. It fails t where the file cannot be read or does not
// decode, where a row holds a column RepositoryName does not name, and where the table holds no
// accepted or no refused row, which proves nothing about one side of the rule.
func RepositoryNames(t testing.TB, path string) []RepositoryName {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the repository name table: %v", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var rows []RepositoryName
	if err := decoder.Decode(&rows); err != nil {
		t.Fatalf("parse the repository name table %s: %v", path, err)
	}
	accepted, refused := 0, 0
	for _, row := range rows {
		if row.Repository == nil {
			refused++
		} else {
			accepted++
		}
	}
	if accepted == 0 || refused == 0 {
		t.Fatalf("UNKNOWN: the repository name table %s holds %d accepted and %d refused rows, and needs at least one of each", path, accepted, refused)
	}
	return rows
}
