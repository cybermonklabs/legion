package api

import (
	"bytes"
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The display tree fill makes no tree of a document version, nor of another text past its 30 days, so
// the database and a restore of it hold such texts without one, and the first read of each builds it.
// The process keeps each tree it built, so a text shows this of the first database it is read from
// alone: the database and its restore each read a version and a broadcast first.
//
//nolint:paralleltest // it counts pmdoc.DisplayTreeBuilds, the whole process's count of display trees built, across its reads, and a parallel test's read moves that count too.
func TestAnOldTextWithoutATreeReadsTheSameFromARestore(t *testing.T) {
	ctx := context.Background()
	listener, _ := newBroadcastListener(t, broadcastSessions)
	source, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
	type oldText struct {
		name, target, treePath, text string
		mode                         pmdoc.DisplayMode
	}
	write := func(project string) []oldText {
		t.Helper()
		issue := createInteractionIssue(t, source, project, "An old version", unshownText("# Head\n\nIts *own* text, of long ago."))
		var markdown string
		if err := database.Pool.QueryRow(ctx, `select markdown from artifact_versions where artifact_id = $1 and number = 1`,
			issue.PrimaryArtifactID).Scan(&markdown); err != nil {
			t.Fatalf("read the document version's text: %v", err)
		}
		body := unshownText("The **freeze** of last month is over.")
		sent := postBroadcast(t, source, map[string]any{"body": body, "delivery": "steer", "session_ids": []string{"planner"}}, "alice")
		if sent.Code != http.StatusCreated {
			t.Fatalf("send the broadcast: status=%d body=%s", sent.Code, sent.Body.String())
		}
		broadcast := decodeBody[broadcastResponse](t, sent).ID
		awaitBroadcastDeliveries(t, source, broadcast)
		return []oldText{
			{"a document version", "/api/v1/artifacts/" + issue.PrimaryArtifactID + "/versions/1", "markdown_tree", markdown, pmdoc.DisplayVersion},
			{"a broadcast", "/api/v1/broadcasts/" + broadcast, "body_tree", body, pmdoc.DisplayBody},
		}
	}
	sourceFirst, restoreFirst := write("OLDSRC"), write("OLDRST")
	awaitBackgroundWrites(t, served)
	for _, statement := range []string{
		`update artifact_versions set created_at = now() - interval '31 days'`,
		`update broadcasts set created_at = now() - interval '31 days'`,
		`delete from text_trees`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	restored, _, _, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL, store: storetest.Restore(t, database)})

	for _, side := range []struct {
		first, second         string
		firstRead, secondRead http.Handler
		texts                 []oldText
	}{
		{"the database", "its restore", source, restored, sourceFirst},
		{"the restore", "its source", restored, source, restoreFirst},
	} {
		for _, old := range side.texts {
			want := sameShape(t, pmdoc.DisplayTreeToStore(old.text, old.mode))
			builds := pmdoc.DisplayTreeBuilds()
			first := treesRequest(t, side.firstRead, old.target, true)
			if built := pmdoc.DisplayTreeBuilds() - builds; built != 1 {
				t.Errorf("%s, read from %s, built %d display trees, want 1: neither holds one", old.name, side.first, built)
			}
			tree, _ := valueAt(t, first, old.treePath)
			if old.mode == pmdoc.DisplayVersion {
				version := decodeBody[versionTreeAnswer](t, first)
				ids := requireStableVersionIDs(t, side.firstRead, old.name, old.target)
				if version.Tree == nil {
					t.Fatalf("%s, read from %s, has no markdown_tree", old.name, side.first)
				}
				requireSameIDs(t, old.name+" on a repeated read", blockIDsByPath(version.Tree), ids)
				tree = withoutBlockIDs(t, tree)
			}
			if !bytes.Equal(tree, want) {
				t.Errorf("%s, read from %s, has the %s\n\t%s\nwant the tree of %q\n\t%s", old.name, side.first, old.treePath, tree, old.text, want)
			}
			if second := treesRequest(t, side.secondRead, old.target, true); !bytes.Equal(second.Body.Bytes(), first.Body.Bytes()) {
				t.Errorf("%s, read from %s, is\n\t%s\nwant what %s answers\n\t%s", old.name, side.second, second.Body.String(), side.first, first.Body.String())
			}
		}
	}
}
