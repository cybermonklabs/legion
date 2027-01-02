package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
)

const fileAtCommit = "89abcdef0123456789abcdef0123456789abcdef"

type fileAtRequest struct {
	Query     string            `json:"query"`
	Variables map[string]string `json:"variables"`
	raw       string
}

func fileAtServer(t *testing.T, status int, body string, sent *[]string, requests *[]fileAtRequest) *Client {
	t.Helper()
	return branchServer(t, func(w http.ResponseWriter, r *http.Request) {
		*sent = append(*sent, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read the request: %v", err)
		}
		var request fileAtRequest
		if err := json.Unmarshal(raw, &request); err != nil {
			t.Errorf("decode the request %q: %v", raw, err)
		}
		request.raw = string(raw)
		*requests = append(*requests, request)
		w.WriteHeader(status)
		w.Write([]byte(body))
	})
}

func blobOf(commit, text string) map[string]any {
	return map[string]any{"oid": commit, "file": map[string]any{"object": map[string]any{
		"byteSize": len(text), "isBinary": false, "isTruncated": false, "text": text,
	}}}
}

func answerOf(t *testing.T, repository any, errs []any) string {
	t.Helper()
	if fields, found := repository.(map[string]any); found {
		if _, named := fields["databaseId"]; !named {
			fields["databaseId"] = 3130
		}
	}
	answer := map[string]any{"data": map[string]any{"repository": repository}}
	if errs != nil {
		answer["errors"] = errs
	}
	body, err := json.Marshal(answer)
	if err != nil {
		t.Fatalf("encode the answer: %v", err)
	}
	return string(body)
}

func notFoundFile(alias string) map[string]any {
	return map[string]any{
		"type": "NOT_FOUND", "path": []string{"repository", alias, "file"},
		"message": "Could not resolve file for path 'x'.",
	}
}

func TestFileAtRefsReadsEveryCandidateInOneRequest(t *testing.T) {
	const content = "package main\n"
	var sent []string
	var requests []fileAtRequest
	client := fileAtServer(t, http.StatusOK, answerOf(t, map[string]any{
		"c0": nil,
		"c1": blobOf(fileAtCommit, content),
		"c2": map[string]any{"oid": fileAtCommit, "file": nil},
	}, []any{notFoundFile("c2")}), &sent, &requests)

	candidates := []RefFile{
		{Ref: "feature", Path: "snippets/main.go"},
		{Ref: "feature/snippets", Path: "main.go"},
		{Ref: "feature/snippets/main.go", Path: ""},
	}
	found, err := client.FileAtRefs(context.Background(), InstallationCredential("ghs_installation"), "acme", "web", candidates)
	if err != nil || found.Candidate != 1 || found.Commit != fileAtCommit || found.Content != content {
		t.Fatalf("FileAtRefs = %+v, %v; want candidate 1 at %s holding %q", found, err, fileAtCommit, content)
	}
	if len(sent) != 1 || sent[0] != "POST /graphql Bearer ghs_installation" {
		t.Fatalf("FileAtRefs sent %q, want one POST /graphql under the installation token", sent)
	}
	want := map[string]string{
		"owner": "acme", "name": "web",
		"e0": "feature", "p0": "snippets/main.go",
		"e1": "feature/snippets", "p1": "main.go",
		"e2": "feature/snippets/main.go", "p2": "",
	}
	got := requests[0]
	if len(got.Variables) != len(want) {
		t.Errorf("the variables are %v, want %v", got.Variables, want)
	}
	for name, value := range want {
		if got.Variables[name] != value {
			t.Errorf("variable %s is %q, want %q", name, got.Variables[name], value)
		}
	}
	for _, field := range []string{"c0: object(expression: $e0)", "c1: object(expression: $e1)", "c2: object(expression: $e2)", "file(path: $p2)"} {
		if !strings.Contains(got.Query, field) {
			t.Errorf("the query %q holds no %q", got.Query, field)
		}
	}
	if strings.Contains(got.Query, "feature") {
		t.Errorf("the query %q writes a ref into its text, want every ref a variable", got.Query)
	}
}

func TestFileAtRefsTellsEachAnswerWithNoLinesApart(t *testing.T) {
	directory := map[string]any{"oid": fileAtCommit, "file": map[string]any{"object": map[string]any{}}}
	binary := blobOf(fileAtCommit, "")
	binary["file"].(map[string]any)["object"].(map[string]any)["isBinary"] = true
	binary["file"].(map[string]any)["object"].(map[string]any)["text"] = nil
	truncated := blobOf(fileAtCommit, "part")
	truncated["file"].(map[string]any)["object"].(map[string]any)["isTruncated"] = true
	oversize := blobOf(fileAtCommit, "")
	oversize["file"].(map[string]any)["object"].(map[string]any)["byteSize"] = notes.MaxFileSize + 1
	oversize["file"].(map[string]any)["object"].(map[string]any)["text"] = nil
	notItsBytes := blobOf(fileAtCommit, "part")
	notItsBytes["file"].(map[string]any)["object"].(map[string]any)["byteSize"] = 10

	for _, row := range []struct {
		name     string
		status   int
		body     string
		want     error
		atCommit bool
		missing  bool
	}{
		{"no ref names a commit", http.StatusOK, answerOf(t, map[string]any{"c0": nil}, nil), ErrNoBranch, false, false},
		{"no file at the path", http.StatusOK, answerOf(t, map[string]any{"c0": map[string]any{"oid": fileAtCommit, "file": nil}}, []any{notFoundFile("c0")}), ErrRepositoryUnreadable, false, true},
		{"a directory at the path", http.StatusOK, answerOf(t, map[string]any{"c0": directory}, nil), ErrRepositoryUnreadable, false, true},
		{"no repository", http.StatusOK, answerOf(t, nil, []any{map[string]any{"type": "NOT_FOUND", "path": []string{"repository"}, "message": "Could not resolve to a Repository"}}), ErrRepositoryUnreadable, false, false},
		{"no repository and no error entry", http.StatusOK, answerOf(t, nil, nil), ErrRepositoryUnreadable, false, false},
		{"no repository and another error entry", http.StatusOK, answerOf(t, nil, []any{map[string]any{"type": "INTERNAL", "path": []string{"repository"}, "message": "Something went wrong while executing your query."}}), nil, false, false},
		{"no repository and a NOT_FOUND of something else", http.StatusOK, answerOf(t, nil, []any{map[string]any{"type": "NOT_FOUND", "path": []string{"repository", "c0"}, "message": "Could not resolve to a Commit"}}), nil, false, false},
		{"a file over the bound", http.StatusOK, answerOf(t, map[string]any{"c0": oversize}, nil), notes.ErrFileTooLarge, true, false},
		{"a binary file", http.StatusOK, answerOf(t, map[string]any{"c0": binary}, nil), ErrNotText, true, false},
		{"a file cut short", http.StatusOK, answerOf(t, map[string]any{"c0": truncated}, nil), ErrNotText, true, false},
		{"a text that is not the file's bytes", http.StatusOK, answerOf(t, map[string]any{"c0": notItsBytes}, nil), ErrNotText, true, false},
		{"another error entry", http.StatusOK, answerOf(t, map[string]any{"c0": nil}, []any{map[string]any{"type": "FORBIDDEN", "path": []string{"repository", "c0"}, "message": "no"}}), nil, false, false},
		{"a status but 200", http.StatusBadGateway, `{"message":"Server Error"}`, nil, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			var sent []string
			var requests []fileAtRequest
			client := fileAtServer(t, row.status, row.body, &sent, &requests)
			found, err := client.FileAtRefs(context.Background(), InstallationCredential("ghs_installation"), "acme", "web", []RefFile{{Ref: "main", Path: "main.go"}})
			switch {
			case err == nil:
				t.Fatalf("FileAtRefs = %+v, want an error", found)
			case row.want != nil && !errors.Is(err, row.want):
				t.Fatalf("FileAtRefs: %v, want %v", err, row.want)
			case row.want == nil && (errors.Is(err, ErrNoBranch) || errors.Is(err, ErrRepositoryUnreadable)):
				t.Fatalf("FileAtRefs: %v, want an error that is neither ErrNoBranch nor ErrRepositoryUnreadable", err)
			}
			if commit := found.Commit; (commit == fileAtCommit) != row.atCommit {
				t.Errorf("FileAtRefs named commit %q, want the commit set: %v", commit, row.atCommit)
			}
			var noFile *NoFileError
			switch named := errors.As(err, &noFile); {
			case named != row.missing:
				t.Errorf("FileAtRefs: %v; a *NoFileError: %v, want %v", err, named, row.missing)
			case named && (len(noFile.Missing) != 1 || noFile.Missing[0] != (MissingFile{Commit: fileAtCommit, Path: "main.go"})):
				t.Errorf("the missing files are %+v, want main.go at %s", noFile.Missing, fileAtCommit)
			}
		})
	}
}

func TestFileAtRefsReadsAFileAtTheBoundWhoseTextEscapesSixfold(t *testing.T) {
	content := strings.Repeat("\x01", notes.MaxFileSize)
	candidates := []RefFile{{Ref: "v1", Path: "fix/main.go"}, {Ref: "v1/fix", Path: "main.go"}}
	body := answerOf(t, map[string]any{
		"c0": blobOf(fileAtCommit, content),
		"c1": blobOf(fileAtCommit, content),
	}, nil)
	if one := fileAtRefsResponseLimit(candidates[:1]); int64(len(body)) <= one || len(body) <= blobResponseLimit {
		t.Fatalf("the answer is %d bytes, want over one candidate's bound, %d, and over %d", len(body), one, blobResponseLimit)
	}
	var sent []string
	var requests []fileAtRequest
	client := fileAtServer(t, http.StatusOK, body, &sent, &requests)
	found, err := client.FileAtRefs(context.Background(), InstallationCredential("ghs_installation"), "acme", "web", candidates)
	if err != nil || found.Candidate != 0 || found.Commit != fileAtCommit || found.Content != content {
		t.Fatalf("FileAtRefs = candidate %d at %s, %d bytes, %v; want candidate 0 at %s holding %d bytes",
			found.Candidate, found.Commit, len(found.Content), err, fileAtCommit, len(content))
	}
}

func TestFileAtRefsRefusesAnAnswerPastItsBound(t *testing.T) {
	candidates := []RefFile{{Ref: "main", Path: "main.go"}}
	limit := fileAtRefsResponseLimit(candidates)
	answer := answerOf(t, map[string]any{"c0": blobOf(fileAtCommit, "package main\n")}, nil)
	var sent []string
	var requests []fileAtRequest
	client := fileAtServer(t, http.StatusOK, answer+strings.Repeat(" ", int(limit)+1-len(answer)), &sent, &requests)
	_, err := client.FileAtRefs(context.Background(), InstallationCredential("ghs_installation"), "acme", "web", candidates)
	var tooLarge *ResponseTooLargeError
	if !errors.As(err, &tooLarge) {
		t.Fatalf("FileAtRefs read an answer of %d bytes: %v, want a *ResponseTooLargeError", limit+1, err)
	}
}

func TestFileAtRefsSendsEveryCandidateInItsExactBody(t *testing.T) {
	t.Parallel()
	read := func(candidates []RefFile) string {
		t.Helper()
		last := len(candidates) - 1
		var sent []string
		var requests []fileAtRequest
		client := fileAtServer(t, http.StatusOK, answerOf(t, map[string]any{"c" + strconv.Itoa(last): blobOf(fileAtCommit, "x\n")}, nil), &sent, &requests)
		found, err := client.FileAtRefs(t.Context(), InstallationCredential("ghs_installation"), "acme", "web", candidates)
		if err != nil || found.Candidate != last || len(requests) != 1 {
			t.Fatalf("FileAtRefs = %+v, %v over %d requests; want candidate %d in one", found, err, len(requests), last)
		}
		return requests[0].raw
	}
	const one = `{"query":"query GitHubSnippet($owner: String!, $name: String!, $e0: String!, $p0: String!) { repository(owner: $owner, name: $name) { databaseId visibility c0: object(expression: $e0) { ... on Commit { oid file(path: $p0) { object { ... on Blob { byteSize isBinary isTruncated text } } } } } } }","variables":{"e0":"feature","name":"web","owner":"acme","p0":"a\u003cb\u003e\u0026c.go"}}`
	if got := read([]RefFile{{Ref: "feature", Path: "a<b>&c.go"}}); got != one {
		t.Errorf("FileAtRefs of one candidate sent %s, want exactly %s", got, one)
	}
	const twelve = `{"e0":"r0","e1":"r1","e10":"r10","e11":"r11","e2":"r2","e3":"r3","e4":"r4","e5":"r5","e6":"r6","e7":"r7","e8":"r8","e9":"r9","name":"web","owner":"acme","p0":"f0","p1":"f1","p10":"f10","p11":"","p2":"f2","p3":"f3","p4":"f4","p5":"f5","p6":"f6","p7":"f7","p8":"f8","p9":"f9"}}`
	body := read([]RefFile{
		{Ref: "r0", Path: "f0"},
		{Ref: "r1", Path: "f1"},
		{Ref: "r2", Path: "f2"},
		{Ref: "r3", Path: "f3"},
		{Ref: "r4", Path: "f4"},
		{Ref: "r5", Path: "f5"},
		{Ref: "r6", Path: "f6"},
		{Ref: "r7", Path: "f7"},
		{Ref: "r8", Path: "f8"},
		{Ref: "r9", Path: "f9"},
		{Ref: "r10", Path: "f10"},
		{Ref: "r11", Path: ""},
	})
	if _, got, _ := strings.Cut(body, `,"variables":`); got != twelve {
		t.Errorf("FileAtRefs of twelve candidates sent the variables %s, want exactly %s", got, twelve)
	}
}

func TestAnAnswerWithoutTheRepositorysIDConfirmsNoRepository(t *testing.T) {
	t.Parallel()
	as := InstallationCredential("ghs_installation")
	fileAt := func(c *Client) (Repository, error) {
		found, err := c.FileAtRefs(t.Context(), as, "acme", "web", []RefFile{{Ref: "main", Path: "main.go"}})
		return found.Repository, err
	}
	authority := func(c *Client) (Repository, error) { return c.RepositoryAuthority(t.Context(), as, "acme", "web") }
	for _, row := range []struct {
		name, body string
		read       func(*Client) (Repository, error)
	}{
		{"FileAtRefs", answerOf(t, map[string]any{"databaseId": nil, "visibility": "PUBLIC", "c0": blobOf(fileAtCommit, "package main\n")}, nil), fileAt},
		{"FileAtRefs beside an error", answerOf(t, map[string]any{"databaseId": nil, "visibility": "PRIVATE"}, []any{map[string]any{"type": "FORBIDDEN"}}), fileAt},
		{"RepositoryAuthority", `{"data":{"repository":{"databaseId":null,"visibility":"PUBLIC"}}}`, authority},
		{"RepositoryAuthority beside an error", `{"data":{"repository":{"databaseId":null,"visibility":"PRIVATE"}},"errors":[{"type":"FORBIDDEN"}]}`, authority},
		{"RepositoryAuthorityREST", `{"visibility":"public"}`,
			func(c *Client) (Repository, error) { return c.RepositoryAuthorityREST(t.Context(), as, "acme", "web") }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client := branchServer(t, func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, row.body) })
			if got, err := row.read(client); !errors.Is(err, ErrNoRepositoryID) || !errors.Is(err, ErrRepositoryUnreadable) {
				t.Errorf("%s = %+v, %v; want ErrNoRepositoryID, which is an ErrRepositoryUnreadable", row.name, got, err)
			}
		})
	}
}

func TestRepositoryAuthoritySendsItsExactBody(t *testing.T) {
	t.Parallel()
	var sent []string
	var requests []fileAtRequest
	client := fileAtServer(t, http.StatusOK, `{"data":{"repository":{"databaseId":3130,"visibility":"PUBLIC"}}}`, &sent, &requests)
	got, err := client.RepositoryAuthority(t.Context(), InstallationCredential("ghs_installation"), "acme", "widgets")
	if err != nil || got != (Repository{ID: 3130, Visibility: "PUBLIC"}) || len(requests) != 1 {
		t.Fatalf("RepositoryAuthority = %+v, %v over %d requests; want public repository 3130 in one", got, err, len(requests))
	}
	const want = `{"query":"query GitHubSnippetAuthority($owner: String!, $name: String!) { repository(owner: $owner, name: $name) { databaseId visibility } }","variables":{"name":"widgets","owner":"acme"}}`
	if requests[0].raw != want {
		t.Errorf("RepositoryAuthority sent %s, want exactly %s", requests[0].raw, want)
	}
}
