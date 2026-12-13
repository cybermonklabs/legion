package api

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// settleDocumentVersion versions a live document as settlement does: inside a transaction joined
// with Docs.Join, the only way a document write runs (replaceDocumentText). Over a document
// nobody typed in it writes nothing, and says so in the result it answers.
func settleDocumentVersion(database *store.Store, documents docs.API, artifactID string, actor model.Actor) (docs.VersionResult, error) {
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return docs.VersionResult{}, err
	}
	defer tx.Rollback(ctx)
	joined, ledger := documents.Join(ctx, tx)
	defer ledger.Discard()
	version, err := documents.SnapshotVersion(joined, artifactID, actor)
	if err != nil {
		return version, err
	}
	return version, ledger.Commit(ctx)
}

type sourceWriterFixture struct {
	handler   http.Handler
	database  *store.Store
	documents *docs.Service
	broken    *invalidLoadOnceStore
	issueKey  string
	id        string
	name      string
	markdown  string
	anchor    model.Anchor
}

func newSourceWriter(t *testing.T, withDocument, withComment bool) sourceWriterFixture {
	t.Helper()
	var f sourceWriterFixture
	handler, database, deps := newTestServer(t, testServerOptions{
		settle: pastTheRun, documentSocket: true,
		persistence: func(database *store.Store) docs.VersionedStore {
			f.broken = &invalidLoadOnceStore{VersionedStore: docs.NewPgVersioned(database), invalid: make(map[string]bool)}
			return f.broken
		},
	})
	f.handler, f.database, f.documents = handler, database, deps.Docs.(*docs.Service)
	f.markdown = unshownText("A "+sourceReadQuote+" feeds here.") + "\n"
	issue := createInteractionIssue(t, f.handler, "TEST", "Version source writer", f.markdown)
	f.issueKey, f.id, f.name = issue.Key, issue.PrimaryArtifactID, "writer.md"
	if withDocument {
		f.id = createIssueDocument(t, f.handler, f.issueKey, f.name, f.markdown).ID
	}
	if withComment {
		f.anchor = sourceComment(t, f.handler, f.issueKey, f.id, sourceReadQuote)
	}
	return f
}

func (f sourceWriterFixture) versionCount(t *testing.T) (versions int, recordNumber *int, record []byte) {
	t.Helper()
	if err := f.database.Pool.QueryRow(t.Context(), `
		select (select count(*) from artifact_versions where artifact_id = $1),
		       (select number from artifact_version_sources where artifact_id = $1),
		       (select sources from artifact_version_sources where artifact_id = $1)
	`, f.id).Scan(&versions, &recordNumber, &record); err != nil {
		t.Fatalf("count versions and read their live record: %v", err)
	}
	return
}

func (f sourceWriterFixture) browserEdit(t *testing.T) {
	t.Helper()
	peer := connectBrowserPeer(t, f.documents, f.id)
	peer.appendParagraph(t, "The browser added one paragraph.")
	peer.barrier(t)
	settledSourceWork(t, f.documents)
}

func TestEveryVersionWriterStoresItsLiveRecord(t *testing.T) {
	// Not parallel: the render and display build counters are process-wide.
	rows := []struct {
		caller      string
		name        string
		document    bool
		comment     bool
		keepsMark   bool
		unstamped   bool
		wantVersion int
		write       func(*testing.T, sourceWriterFixture)
	}{
		{
			caller: "docs.(*Service).recordLiveOperation", name: "anchor operation writes no version", document: true,
			write: func(t *testing.T, f sourceWriterFixture) {
				before, beforeNumber, beforeRecord := f.versionCount(t)
				sourceComment(t, f.handler, f.issueKey, f.id, sourceReadQuote)
				after, afterNumber, afterRecord := f.versionCount(t)
				changed := !bytes.Equal(beforeRecord, afterRecord) || !intPointersEqual(beforeNumber, afterNumber)
				if before != 1 || after != before || changed {
					t.Errorf("anchor operation left %d versions from %d and changed its live record: %t; want one unchanged version and record", after, before, changed)
				}
			},
		},
		{
			caller: "docs.(*Service).snapshotVersion", name: "snapshot", document: true, comment: true, keepsMark: true, wantVersion: 2,
			write: func(t *testing.T, f sourceWriterFixture) {
				f.browserEdit(t)
				result, err := settleDocumentVersion(f.database, f.documents, f.id, model.Actor{Kind: "user", ID: "alice"})
				if err != nil || !result.Wrote || result.Version.Number != 2 {
					t.Fatalf("snapshot wrote=%t version=%d error=%v, want version 2", result.Wrote, result.Version.Number, err)
				}
			},
		},
		{
			caller: "docs.(*Service).NamedVersion", name: "named version", document: true, comment: true, keepsMark: true, wantVersion: 2,
			write: func(t *testing.T, f sourceWriterFixture) { sourceNamedVersion(t, f.handler, f.id) },
		},
		{
			caller: "docs.(*settlement).commitVersion", name: "browser settlement", document: true, comment: true, keepsMark: true, wantVersion: 2,
			write: func(t *testing.T, f sourceWriterFixture) {
				f.browserEdit(t)
				settledVersion(t, f.handler, f.documents, f.id, 2)
			},
		},
		{
			caller: "docs.(*Service).RebuildDocument", name: "rebuild changed markdown", document: true, comment: true, wantVersion: 2,
			write: func(t *testing.T, f sourceWriterFixture) {
				if err := f.documents.Evict(t.Context(), f.id); err != nil {
					t.Fatal(err)
				}
				settledSourceWork(t, f.documents)
				f.broken.failNextLoad(f.id)
				response := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/artifacts/"+f.id+"/rebuild", map[string]string{"markdown": unshownText("The rebuilt document holds other words.")}, "alice")
				if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"source_version":2`) {
					t.Fatalf("rebuild changed markdown: status=%d body=%s", response.Code, response.Body.String())
				}
			},
		},
		{caller: "docs.WriteDocumentText", name: "created document", document: true, wantVersion: 1},
		{
			caller: "docs.WriteDocumentText", name: "changed upload", document: true, comment: true, keepsMark: true, wantVersion: 2,
			write: func(t *testing.T, f sourceWriterFixture) {
				uploadIssueDocument(t, f.handler, f.issueKey, f.name, f.markdown+"\nAnother paragraph in the upload.\n")
			},
		},
		{
			caller: "docs.WriteDocumentText", name: "unchanged upload", document: true, comment: true, keepsMark: true, unstamped: true, wantVersion: 2,
			write: func(t *testing.T, f sourceWriterFixture) {
				uploadIssueDocument(t, f.handler, f.issueKey, f.name, f.markdown)
			},
		},
		{caller: "api.(*server).createIssueFrom", name: "first issue spec", wantVersion: 1},
	}
	covered := make(map[string]bool)
	for _, row := range rows {
		covered[row.caller] = true
	}
	for _, caller := range sourceVersionWriters(t) {
		if !covered[caller] {
			t.Errorf("version writer %s has no live-record fixture", caller)
		}
		delete(covered, caller)
	}
	for caller := range covered {
		t.Errorf("live-record fixture names %s, which no longer calls a version writer", caller)
	}

	watch := watchSourceReadWork(t)
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			f := newSourceWriter(t, row.document, row.comment)
			if row.write != nil {
				row.write(t, f)
			}
			if row.wantVersion == 0 {
				return
			}
			p := connectBrowserPeer(t, f.documents, f.id)
			settledSourceWork(t, f.documents)
			ids := sourceLiveIDs(t, p)
			markdown, token := requireStoredSourceRows(t, f.database, f.id, row.wantVersion, !row.unstamped)
			if row.unstamped {
				// An unstamped version has no live record, so its read takes the live document's
				// rendering. The resident room keeps the rendering its load or its upload made
				// (docs/resident_read.go), so neither read renders the document again.
				before := len(watch.rendered())
				readSourceText(t, f.handler, f.id, false, false)
				if renders := len(watch.rendered()) - before; renders != 0 {
					t.Errorf("unstamped version read without trees renders %d times, want 0: the room keeps its rendering", renders)
				}
			}
			read := watch.read(t, "first text read with trees", f.handler, f.id, 0, 0)
			if read.Markdown != markdown {
				t.Errorf("read answered %q, want stored markdown %q", read.Markdown, markdown)
			}
			if token != nil {
				_, liveToken, _, err := f.documents.TextWithTokenAndBlocks(t.Context(), f.id)
				if err != nil || liveToken == "" || *token != liveToken || read.Token != liveToken {
					t.Errorf("stored token %q, served token %q, live token %q (%v); want all three to match", *token, read.Token, liveToken, err)
				}
			}
			requireSourceIDs(t, read.Tree, ids)
			var marks map[string]string
			if row.keepsMark {
				marks = map[string]string{f.anchor.MarkID: sourceReadQuote}
			}
			requireSourceMarks(t, read.Tree, marks)
		})
	}
}

// sourceVersionWriters reads the production sources instead of a Git index so the inventory
// also runs from an archive. Each distinct calling function needs a live-record fixture. The
// directories are relative to this package's own, the test's working directory under go test
// and its runfiles directory under Bazel, where api_test's data (the package's all_files and
// //packages/envoy:go_tree) holds the non-test Go files of both.
func sourceVersionWriters(t *testing.T) []string {
	t.Helper()
	var callers []string
	for _, source := range []struct{ pkg, dir string }{{"api", "."}, {"docs", "../docs"}} {
		pkg, dir := source.pkg, source.dir
		files, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range files {
			name := entry.Name()
			if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			source, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, name), nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			for _, decl := range source.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				ast.Inspect(fn.Body, func(node ast.Node) bool {
					call, ok := node.(*ast.CallExpr)
					if !ok {
						return true
					}
					var target string
					switch expr := call.Fun.(type) {
					case *ast.SelectorExpr:
						target = expr.Sel.Name
					case *ast.Ident:
						target = expr.Name
					}
					if target == "QueueVersion" || target == "writeVersionTx" {
						caller := fn.Name.Name
						if fn.Recv != nil {
							caller = "(" + sourceWriterReceiver(fn.Recv.List[0].Type) + ")." + caller
						}
						callers = append(callers, pkg+"."+caller)
					}
					return true
				})
			}
		}
	}
	return callers
}

func sourceWriterReceiver(expr ast.Expr) string {
	switch recv := expr.(type) {
	case *ast.Ident:
		return recv.Name
	case *ast.StarExpr:
		return "*" + sourceWriterReceiver(recv.X)
	default:
		return fmt.Sprintf("%T", expr)
	}
}
