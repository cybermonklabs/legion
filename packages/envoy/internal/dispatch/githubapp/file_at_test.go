package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
)

// fileAtCommit is the commit the refs below name.
const fileAtCommit = "89abcdef0123456789abcdef0123456789abcdef"

// fileAtRequest is a GraphQL request as FileAtRefs sends it.
type fileAtRequest struct {
	Query     string            `json:"query"`
	Variables map[string]string `json:"variables"`
}

// fileAtServer is a client whose GitHub answers every GraphQL request with status and body,
// keeping each request it was sent in sent, with its method, path and Authorization header.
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
		*requests = append(*requests, request)
		w.WriteHeader(status)
		w.Write([]byte(body))
	})
}

// blobOf is a candidate's answer: the commit it names, with the file at its path, of text.
func blobOf(commit, text string) map[string]any {
	return map[string]any{"oid": commit, "file": map[string]any{"object": map[string]any{
		"byteSize": len(text), "isBinary": false, "isTruncated": false, "text": text,
	}}}
}

// answerOf is GitHub's GraphQL answer of repository and errors (none where nil).
func answerOf(t *testing.T, repository any, errs []any) string {
	t.Helper()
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

// notFoundFile is GitHub's error entry for a path the commit of alias holds no file at.
func notFoundFile(alias string) map[string]any {
	return map[string]any{
		"type": "NOT_FOUND", "path": []string{"repository", alias, "file"},
		"message": "Could not resolve file for path 'x'.",
	}
}

// FileAtRefs reads every candidate in one GraphQL request under the installation token, each ref
// and path a variable of its own beside the repository's owner and name, and answers the first
// candidate whose ref names a commit holding its path as a file: here the second, since the first
// ref names no commit and the second's commit holds no file at the third's path.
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

// Each answer that holds no lines is an error a caller tells apart: no ref that names a commit is
// ErrNoBranch; a commit that holds no file at the path, or a directory there, is a *NoFileError
// naming that commit and path, a fact a caller may keep, and a repository GitHub answers none of,
// with no error entry but its NOT_FOUND of the repository itself, is ErrRepositoryUnreadable
// alone, which may change; a file GitHub names larger than notes.MaxFileSize is
// notes.ErrFileTooLarge, and a binary or cut-short one, or one whose text is not as long as the
// byteSize GitHub names, ErrNotText, each with the commit it is at; and any other error entry,
// beside a repository or beside none (a GraphQL failure that left it null), or a status but 200,
// is an error of neither kind.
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

// A file within notes.MaxFileSize reads whole however GitHub escapes its text, and so do two
// candidates that both name one: here a tag v1 whose commit holds fix/main.go and a branch v1/fix
// whose commit holds main.go, each a file of notes.MaxFileSize control characters, which GitHub's
// JSON spells in six bytes each (\u0001). The answer, two texts of 6 MiB, is over the 2 MiB a
// file's REST read takes and over what one candidate's bound would hold, and FileAtRefs answers the
// first.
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

// The bound is finite: an answer one byte past fileAtRefsResponseLimit is a
// *ResponseTooLargeError, which FileAtRefs reads no further than that byte.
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
