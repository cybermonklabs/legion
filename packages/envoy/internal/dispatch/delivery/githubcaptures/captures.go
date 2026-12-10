// Package githubcaptures serves answers captured from GitHub's REST API (Capture) to a test's
// stand-in GitHub, so a reader of GitHub is tested against what GitHub itself answered rather
// than against a shape a test wrote. commit_pulls/capture.sh holds the command that captured each
// answer. It is an ordinary package rather than a _test.go file so that the tests of delivery and
// of the API can both serve the same captures (Go cannot share test-only code across packages);
// it imports no package of this module, so delivery's own tests can import it, and only test
// files import it (internal/textcheck).
package githubcaptures

import (
	"bufio"
	"bytes"
	"embed"
	"encoding/json"
	"net/http"
	"net/textproto"
	"strconv"
	"strings"
	"testing"
)

// captures holds the answers commit_pulls/capture.sh saved from GitHub's REST API, each as
// `gh api -i` printed it.
//
//go:embed commit_pulls/*.http
var captures embed.FS

// Answer is one answer of GitHub's REST API as commit_pulls/capture.sh saved it: its status,
// its headers and its body. A stand-in GitHub serves it (Serve), so a reader is tested against
// what GitHub itself answered, not against a shape a test wrote.
type Answer struct {
	Status int
	Header http.Header
	Body   []byte
}

// Capture is the answer commit_pulls/<name> holds (capture.sh says what each one is), and fails
// t when there is no such file or it does not read as a status line, headers, a blank line and a
// body.
func Capture(t testing.TB, name string) Answer {
	t.Helper()
	raw, err := captures.ReadFile("commit_pulls/" + name)
	if err != nil {
		t.Fatalf("read the GitHub capture %s: %v", name, err)
	}
	reader := textproto.NewReader(bufio.NewReader(bytes.NewReader(raw)))
	statusLine, err := reader.ReadLine()
	if err != nil {
		t.Fatalf("read the status line of the GitHub capture %s: %v", name, err)
	}
	fields := strings.Fields(statusLine)
	if len(fields) < 2 || !strings.HasPrefix(fields[0], "HTTP/") {
		t.Fatalf("the GitHub capture %s begins %q, not a status line", name, statusLine)
	}
	status, err := strconv.Atoi(fields[1])
	if err != nil {
		t.Fatalf("the GitHub capture %s begins %q, whose status is no number", name, statusLine)
	}
	header, err := reader.ReadMIMEHeader()
	if err != nil {
		t.Fatalf("read the headers of the GitHub capture %s: %v", name, err)
	}
	var body bytes.Buffer
	if _, err := body.ReadFrom(reader.R); err != nil {
		t.Fatalf("read the body of the GitHub capture %s: %v", name, err)
	}
	return Answer{Status: status, Header: http.Header(header), Body: bytes.TrimSpace(body.Bytes())}
}

// servedHeaders are the headers of a capture that Serve answers with: what githubapp's client
// reads of an answer (its type, the next page's link and the rate limit's state).
var servedHeaders = []string{
	"Content-Type", "Link",
	"X-Ratelimit-Limit", "X-Ratelimit-Remaining", "X-Ratelimit-Reset", "X-Ratelimit-Resource", "X-Ratelimit-Used",
}

// Serve answers w with a's status, the headers of servedHeaders a holds, and its body.
func (a Answer) Serve(w http.ResponseWriter) {
	for _, name := range servedHeaders {
		for _, value := range a.Header.Values(name) {
			w.Header().Add(name, value)
		}
	}
	w.WriteHeader(a.Status)
	_, _ = w.Write(a.Body)
}

// Objects is a's body decoded as a JSON array of objects, such as a commit's pull requests, and
// fails t where it is not one. Each object is a fresh copy, so a test can set its fields (a
// pull request's number, head or state) to build an answer GitHub's own shape carries.
func (a Answer) Objects(t testing.TB) []map[string]any {
	t.Helper()
	var objects []map[string]any
	if err := json.Unmarshal(a.Body, &objects); err != nil {
		t.Fatalf("decode a GitHub capture's body as a list of objects: %v", err)
	}
	return objects
}

// Object is a's body decoded as one JSON object, such as a repository or a comparison, and fails
// t where it is not one.
func (a Answer) Object(t testing.TB) map[string]any {
	t.Helper()
	var object map[string]any
	if err := json.Unmarshal(a.Body, &object); err != nil {
		t.Fatalf("decode a GitHub capture's body as an object: %v", err)
	}
	return object
}

// WithBody is a with its body replaced by value encoded as JSON, its status and headers kept, and
// fails t where value does not encode.
func (a Answer) WithBody(t testing.TB, value any) Answer {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode a GitHub capture's new body: %v", err)
	}
	a.Body = body
	return a
}
