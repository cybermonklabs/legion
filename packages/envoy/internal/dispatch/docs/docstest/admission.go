package docstest

import (
	"net/url"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ExpectedScope predicts the authentication scope of a page with permission to edit its document.
func ExpectedScope(t testing.TB, db store.Queryer, document string, query url.Values) string {
	t.Helper()
	ctx := t.Context()
	rows, err := db.Query(ctx, `select update from doc_updates where artifact_id = $1 order by version`, document)
	if err != nil {
		t.Fatalf("read document %s updates for admission: %v", document, err)
	}
	updates, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil || len(updates) == 0 {
		t.Fatalf("document %s has %d stored updates for admission: %v", document, len(updates), err)
	}
	doc, err := docspeer.AnswerDoc(updates)
	if err != nil {
		t.Fatalf("decode document %s for admission: %v", document, err)
	}
	tree, err := pmdoc.Read(doc.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatalf("read document %s tree for admission: %v", document, err)
	}
	version, versionErr := strconv.Atoi(query.Get("schema_version"))
	creatable := 1
	var creatableErr error
	if query.Has("schema_creatable") {
		creatable, creatableErr = strconv.Atoi(query.Get("schema_creatable"))
	}
	installedVersion, installedCreatable := pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()
	live, err := processes.Live(ctx, db)
	if err != nil {
		t.Fatalf("read live schema registry for document %s: %v", document, err)
	}
	lowestReader, highestWriter := installedVersion, installedCreatable
	for _, server := range live {
		t.Logf("live schema registry row %s for %s: %d/%d",
			server.ID, server.Commit, server.SchemaVersion, server.SchemaCreatable)
		lowestReader = min(lowestReader, server.SchemaVersion)
		highestWriter = max(highestWriter, server.SchemaCreatable)
	}
	since := pmdoc.DocumentSince(tree)
	scope := "readonly"
	if versionErr == nil && creatableErr == nil && creatable >= 1 && creatable <= lowestReader && creatable <= highestWriter && version >= highestWriter && version >= since {
		scope = "read-write"
	}
	t.Logf("admission prediction for document %s, page %s: installed schema %d/%d, fleet readers >= %d, writers <= %d (%d registry rows), document since %d, want Authenticated %s",
		document, query.Encode(), installedVersion, installedCreatable, lowestReader, highestWriter, len(live), since, scope)
	return scope
}
