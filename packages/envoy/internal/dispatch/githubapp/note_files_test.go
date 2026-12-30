package githubapp

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestANoteWhoseTextIsLongestInJSONIsReadByTheQuery(t *testing.T) {
	t.Parallel()
	content := strings.Repeat("\x01", notes.MaxFileSize)
	var asked []string
	client := branchServer(t, func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.Method+" "+r.URL.Path)
		if r.URL.Path != "/graphql" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		githubtest.WriteTexts(t, w, githubtest.ReadBlobQuery(t, r).Texts(func(id string) (string, bool) {
			return content, id == githubtest.BlobID(content)
		}))
	})

	files, err := client.NoteFiles(t.Context(), "ghs_installation", "acme", "widgets", Dir{SHA: "tree", Files: []DirFile{
		{Name: "a.md", Path: "notes/a.md", SHA: githubtest.BlobID(content), Size: notes.MaxFileSize},
	}})
	if err != nil {
		t.Fatalf("read the note: %v", err)
	}
	if string(files["a.md"]) != content {
		t.Errorf("the read answers %d bytes; want the %d of the note", len(files["a.md"]), len(content))
	}
	if len(asked) != 1 {
		t.Errorf("the read sent %q; want one query", asked)
	}
}
