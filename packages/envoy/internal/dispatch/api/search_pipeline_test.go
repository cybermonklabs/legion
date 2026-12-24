package api

import (
	"testing"

	searchroutes "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/sqltest"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// If this test fails because it is brittle, delete it.
func TestASearchRecordsThePipelineVersionOfItsServer(t *testing.T) {
	t.Parallel()
	const commit = "89abcdef0123456789abcdef0123456789abcdef"
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{buildCommit: commit, embedder: &sqltest.FakeEmbedder{}})
	createInteractionIssue(t, handler, "PIPE", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	id := searchIDOf(t, "a search on a stamped server", serveSearch(handler, searchAs("/api/v1/search?q=lighthouse", "alice", "")))
	served.detached.Wait()
	record := oneSearchRecord(t, database, "id = $1::uuid", id)
	want := searchroutes.PipelineVersion(searchroutes.PipelineInputs{BuildCommit: commit, EmbedderIdentity: embed.BedrockModel, EmbeddedTextVersion: refs.EmbeddedTextVersion})
	if record.PipelineVersion != want {
		t.Fatalf("the record names the pipeline version %q, want %q, the version of the server's commit, embedder and text", record.PipelineVersion, want)
	}
	if other := searchroutes.PipelineVersion(searchroutes.PipelineInputs{EmbeddedTextVersion: refs.EmbeddedTextVersion}); record.PipelineVersion == other {
		t.Fatalf("the record names %q, the version of an unstamped server with no embedder", other)
	}
}
