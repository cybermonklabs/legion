//go:build testhooks

package artifacts_test

import (
	"bytes"
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The display tree fill makes no tree of a document version, nor of another text past its 30 days, so
// the database and a restore of it hold such texts without one, and the first read of each builds it.
// The process keeps each tree it built, so a text shows this of the first database it is read from
// alone: the database and its restore each read a version, a current text and a broadcast first.
//
//nolint:paralleltest // it counts pmdoc.DisplayTreeBuilds, the whole process's count of display trees built, across its reads, and a parallel test's read moves that count too.
func TestAnOldTextWithoutATreeReadsTheSameFromARestore(t *testing.T) {
	ctx := context.Background()
	listener := envoytest.New(t, apitest.BroadcastSessions...)
	source, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	type oldText struct {
		name, target, treePath, text string
		mode                         pmdoc.DisplayMode
	}
	write := func(project string) []oldText {
		t.Helper()
		document := func(project, title, text string) (artifact, markdown string) {
			t.Helper()
			artifact = apitest.CreateInteractionIssue(t, source, project, title, apitest.UnshownText(text)).PrimaryArtifactID
			if err := database.Pool.QueryRow(ctx, `select markdown from artifact_versions where artifact_id = $1 and number = 1`,
				artifact).Scan(&markdown); err != nil {
				t.Fatalf("read the text of %s's version: %v", title, err)
			}
			return artifact, markdown
		}
		versioned, version := document(project+"V", "An old version", "# Head\n\nIts *own* text, of long ago.")
		current, text := document(project+"C", "An old document", "# Plan\n\nThe *current* text, of long ago.")
		body := apitest.UnshownText("The **freeze** of last month is over.")
		sent := apitest.PostBroadcast(t, source, map[string]any{"body": body, "delivery": "steer", "session_ids": []string{"planner"}}, "alice")
		if sent.Code != http.StatusCreated {
			t.Fatalf("send the broadcast: status=%d body=%s", sent.Code, sent.Body.String())
		}
		broadcast := apitest.DecodeBody[apitest.BroadcastResponse](t, sent).ID
		testserver.AwaitBroadcastDeliveries(t, source, broadcast)
		return []oldText{
			{"a document version", "/api/v2/artifacts/" + versioned + "/versions/1", "markdown_tree", version, pmdoc.DisplayVersion},
			{"a document's current text", "/api/v2/artifacts/" + current + "?include=text", "markdown_tree", text, pmdoc.DisplayLatest},
			{"a broadcast", "/api/v2/broadcasts/" + broadcast, "body_tree", body, pmdoc.DisplayBody},
		}
	}
	sourceFirst, restoreFirst := write("OLDSRC"), write("OLDRST")
	testserver.AwaitBackgroundWrites(t, served)
	for _, statement := range []string{
		`update artifact_versions set created_at = now() - interval '31 days'`,
		`update broadcasts set created_at = now() - interval '31 days'`,
		`delete from text_trees`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	restored, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Store: storetest.Restore(t, database)})

	for _, side := range []struct {
		first, second         string
		firstRead, secondRead http.Handler
		texts                 []oldText
	}{
		{"the database", "its restore", source, restored, sourceFirst},
		{"the restore", "its source", restored, source, restoreFirst},
	} {
		for _, old := range side.texts {
			want := apitest.SameShape(t, pmdoc.DisplayJSONUnder(pmdoc.ServedSchema(), pmdoc.TextSum(old.text), old.text, old.mode))
			builds := pmdoc.DisplayTreeBuilds()
			first := apitest.TreesRequest(t, side.firstRead, old.target, true)
			if built := pmdoc.DisplayTreeBuilds() - builds; built != 1 {
				t.Errorf("%s, read from %s, built %d display trees, want 1: neither holds one", old.name, side.first, built)
			}
			tree, _ := apitest.ValueAt(t, first, old.treePath)
			if old.mode == pmdoc.DisplayVersion {
				version := apitest.DecodeBody[versionTreeAnswer](t, first)
				ids := requireStableVersionIDs(t, side.firstRead, old.name, old.target)
				if version.Tree == nil {
					t.Fatalf("%s, read from %s, has no markdown_tree", old.name, side.first)
				}
				requireSameIDs(t, old.name+" on a repeated read", blockIDsByPath(version.Tree), ids)
				tree = apitest.WithoutBlockIDs(t, tree)
			}
			if !bytes.Equal(tree, want) {
				t.Errorf("%s, read from %s, has the %s\n\t%s\nwant the tree of %q\n\t%s", old.name, side.first, old.treePath, tree, old.text, want)
			}
			if second := apitest.TreesRequest(t, side.secondRead, old.target, true); !bytes.Equal(second.Body.Bytes(), first.Body.Bytes()) {
				t.Errorf("%s, read from %s, is\n\t%s\nwant what %s answers\n\t%s", old.name, side.second, second.Body.String(), side.first, first.Body.String())
			}
		}
	}
}
