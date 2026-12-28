package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func sightHiddenDaemon(t *testing.T) string {
	daemon := httptest.NewServer(http.NotFoundHandler())
	testcleanup.Add(t, daemon.Close)
	return daemon.URL
}

const (
	sightSnippetRepository = "example-org/hidden-snippets"
	sightSnippetCommit     = "0123456789abcdef0123456789abcdef01234567"
	sightSnippetPath       = "notes.md"
)
