package githubtest

import (
	"crypto/sha1"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

// BlobID is the id that Git gives a blob that holds content.
func BlobID(content string) string {
	return fmt.Sprintf("%x", sha1.Sum(fmt.Appendf(nil, "blob %d\x00%s", len(content), content)))
}

// FindBlob is the content of the file of files whose Git blob id is id.
func FindBlob(files map[string]string, id string) (content string, found bool) {
	for _, file := range files {
		if BlobID(file) == id {
			return file, true
		}
	}
	return "", false
}

// BlobQuery is a GraphQL query for blobs of the repository Owner/Name. IDs holds the blob id that
// each of its aliases asks for.
type BlobQuery struct {
	Owner, Name string
	IDs         map[string]string
}

var blobField = regexp.MustCompile(`(\w+): object\(oid: \$(\w+)\)`)

// ReadBlobQuery reads the query for blobs that r carries.
func ReadBlobQuery(t testing.TB, r *http.Request) BlobQuery {
	t.Helper()
	var request struct {
		Query     string            `json:"query"`
		Variables map[string]string `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		t.Errorf("decode the query for blobs: %v", err)
	}
	asked := BlobQuery{Owner: request.Variables["owner"], Name: request.Variables["name"], IDs: map[string]string{}}
	for _, field := range blobField.FindAllStringSubmatch(request.Query, -1) {
		asked.IDs[field[1]] = request.Variables[field[2]]
	}
	if len(asked.IDs) == 0 {
		t.Errorf("the query %q asks for no blob by its id", request.Query)
	}
	return asked
}

// Texts is what GitHub answers for each alias of the query, where content finds the content of a
// blob by its id: null for a blob that the repository does not have, and no text for a binary one.
func (q BlobQuery) Texts(content func(id string) (string, bool)) map[string]any {
	texts := map[string]any{}
	for alias, id := range q.IDs {
		held, ok := content(id)
		if !ok {
			texts[alias] = nil
			continue
		}
		blob := map[string]any{"isTruncated": false, "text": held}
		if strings.ContainsRune(held, 0) {
			blob["text"] = nil
		}
		texts[alias] = blob
	}
	return texts
}

// WriteTexts answers a query for blobs with texts.
func WriteTexts(t testing.TB, w http.ResponseWriter, texts map[string]any) {
	t.Helper()
	if err := json.NewEncoder(w).Encode(map[string]any{
		"data": map[string]any{"repository": texts, "rateLimit": map[string]any{"cost": 1}},
	}); err != nil {
		t.Errorf("encode the texts of blobs: %v", err)
	}
}
