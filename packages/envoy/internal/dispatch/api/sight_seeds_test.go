package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/testcleanup"
)

// sightHiddenDaemon is the address of a Legion daemon HIDDEN names, which samples nothing.
func sightHiddenDaemon(t *testing.T) string {
	daemon := httptest.NewServer(http.NotFoundHandler())
	testcleanup.Add(t, daemon.Close)
	return daemon.URL
}

// sightSnippetRepository is the repository HIDDEN names as its default (seedHiddenSnippet), and
// sightSnippetCommit and sightSnippetPath the commit and the file of it the walk reads.
const (
	sightSnippetRepository = "example-org/hidden-snippets"
	sightSnippetCommit     = "0123456789abcdef0123456789abcdef01234567"
	sightSnippetPath       = "notes.md"
)
