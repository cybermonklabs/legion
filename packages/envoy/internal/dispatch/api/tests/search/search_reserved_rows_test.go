//go:build testhooks

package search_test

import (
	"cmp"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type reservableRow struct{ kind, id, nodeKind, nodeID string }

func (w *vectorArmWorld) reservableRows(t *testing.T, name string, issueVector []float32) []reservableRow {
	t.Helper()
	title, spec := "The "+name+" marlinspike", "The "+name+" plan."
	w.embedder.Vectors[apitest.IssueEmbeddingText(title, spec)] = issueVector
	issue := apitest.DecodeBody[model.Issue](t, apitest.AsOfWrite(t, w.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": w.project, "title": title, "spec": spec}, "alice")).Key
	document := apitest.AsOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, name+".md", "# The "+name+" marlinspike\n\nThe "+name+" list.\n")
	ask := apitest.CreateSearchAsk(t, w.handler, w.issue, "Who holds the "+name+" marlinspike?", "The mate", "The bosun")
	apitest.AnswerSearchAsk(t, w.handler, ask, map[string]any{"text": "The mate."})
	comment := w.searchAtCutWorld.Comment(t, "The "+name+" marlinspike is bent.")
	message := w.Message(t, "The "+name+" marlinspike is lost.")
	return []reservableRow{
		{"issue", issue, graphstore.KindIssue, issue},
		{"document", document.ID, graphstore.KindArtifact, document.RefKey},
		{"ask", ask, graphstore.KindAsk, ask},
		{"comment", comment, graphstore.KindComment, comment},
		{"message", message, graphstore.KindMessage, message},
	}
}

// TestNoReadOfASearchShowsARowReservedForAnotherAuthor holds the test of visibility in each read of a
// search (refs.VisibleKindGated, VisibleEndGated and VisibleBlocksGated) for the kinds that a search
// answers: a row that alice reserved is shown to her and not to bob, by its words, by its meaning and
// by its key. The check for related items reads as nobody, so it offers such a row to neither. No
// server takes such a row (requestkit.IndexesSplittingReaders), and the reads hold no test of these
// kinds while none does, so this runs in a child process whose gate keeps them. A document's block is
// the one kind whose test every build keeps.
func TestNoReadOfASearchShowsARowReservedForAnotherAuthor(t *testing.T) {
	t.Parallel()
	kinds := append(slices.Clone(searchkit.SearchRowNodeKinds), refs.ItemComment.BlockKind(), refs.ItemMessage.BlockKind())
	if !testserver.InAProcessWhoseGateKeeps(t, 3*time.Minute, kinds...) {
		return
	}
	const project, other = "KEPT", "OTHR"
	w := newVectorArmWorldWith(t, project, testserver.TestServerOptions{ForceMeaningVectorWalk: true, RelatedBound: apitest.MeaningVerdictBound(t)})
	apitest.CreateInteractionIssue(t, w.handler, other, "Another subject", "Its text.")
	shared, reserved := w.reservableRows(t, "bronze", apitest.AngledVector(0.9, 30)), w.reservableRows(t, "steel", apitest.AngledVector(0.95, 31))
	strained := apitest.AsOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, "strained.md", "The tackle strains.\n")
	covering := []reservableRow{
		{kind: "comment", id: w.searchAtCutWorld.Comment(t, "The tackle creaks."), nodeKind: refs.ItemComment.BlockKind()},
		{kind: "message", id: w.Message(t, "The tackle holds."), nodeKind: refs.ItemMessage.BlockKind()},
		{kind: "document", id: strained.ID, nodeKind: refs.BlockNodeKind, nodeID: strained.RefKey},
	}
	testserver.WindowOwedOwners(t, (*api.ServerDepsForTest(w.served)))
	axis := 10
	for similarity, rows := range map[float64][]reservableRow{0.9: shared, 0.95: slices.Concat(reserved, covering)} {
		for _, row := range rows {
			if row.kind == "issue" {
				continue
			}
			axis++
			apitest.EmbedWindowsAs(t, w.database, w.embedder, searchMeaningArmKinds[row.kind], cutItem{kind: row.kind, id: row.id}.owner(), apitest.AngledVector(similarity, axis))
		}
	}
	apitest.ProcessAllPending(t, w.database, w.embedder)
	apitest.DrainSearchItems(t, t.Context(), w.database)
	graphs(t, w.database)
	w.prewarm(t, project, other)

	for _, row := range reserved {
		apitest.ReserveForItsAuthor(t, w.database, row.nodeKind, row.nodeID)
	}
	blocks := map[string]string{}
	if err := pgx.BeginFunc(t.Context(), w.database.Pool, func(tx pgx.Tx) error {
		for _, row := range covering {
			var block string
			owner := cutItem{kind: row.kind, id: row.id}.owner()
			if err := tx.QueryRow(t.Context(), `select covers[1] from embeddings where kind = $1 and split_part(id, '#', 1) = $2 and cardinality(covers) = 1`,
				searchMeaningArmKinds[row.kind], owner).Scan(&block); err != nil {
				return err
			}
			blocks[row.kind] = block
			if err := graphseedtest.SeedRow(t.Context(), tx, row.nodeKind, "block", graphstore.Node{ID: cmp.Or(row.nodeID, owner) + "#" + block,
				Visibility: graphstore.VisibilityAuthor, State: graphstore.StateLive, MadeAt: time.Now(), MadeBy: model.Actor{Kind: "user", ID: "alice"}, SourceEvent: graphstore.NoEvent}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("reserve a block of a comment, of a message and of a document for alice: %v", err)
	}

	search := func(t *testing.T, login string, query url.Values) searchAnswer {
		t.Helper()
		query.Set("limit", "50")
		target := "/api/v1/search/results?" + query.Encode()
		response := apitest.ServeSearch(w.handler, apitest.SearchAs(target, login, ""))
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s: status=%d body=%s", target, login, response.Code, response.Body.String())
		}
		answer := searchAnswer{SearchResponse: apitest.DecodeBody[displaymodel.SearchResponse](t, response)}
		if answer.Degraded != "" {
			t.Fatalf("GET %s as %s is degraded: %s", target, login, answer.Degraded)
		}
		return answer
	}
	byWords, byMeaning := url.Values{"q": {"marlinspike"}, "keywords_only": {"true"}}, url.Values{"q": {searchAtCutQuery}, "project": {project}}
	for _, read := range []struct {
		name    string
		query   url.Values
		oneList bool
		arms    core.MeaningVectorArms
		unread  []string
	}{
		{"by words, a list for each kind", byWords, false, core.MeaningVectorArmsAll, nil},
		{"by words, one list", byWords, true, core.MeaningVectorArmsAll, nil},
		{"by meaning, through the graphs", byMeaning, false, core.MeaningVectorArmsAll, nil},
		{"by meaning, through the graphs of every project", url.Values{"q": {searchAtCutQuery}}, true, core.MeaningVectorArmsAll, nil},
		{"by meaning, before the graphs", byMeaning, false, core.MeaningVectorArmsOff, []string{"document", "comment"}},
	} {
		t.Run(read.name, func(t *testing.T) {
			w.served.Deps.SearchOneKeywordList, w.served.Deps.MeaningVectorArms = read.oneList, read.arms
			for _, login := range []string{"alice", "bob"} {
				answer := search(t, login, read.query)
				for _, row := range shared {
					if answer.hit(row.kind, row.id) == nil && !slices.Contains(read.unread, row.kind) {
						t.Errorf("control: %s is not shown the %s that everybody may read", login, row.kind)
					}
				}
				for _, row := range reserved {
					if shown := answer.hit(row.kind, row.id) != nil; shown != (login == "alice") && !slices.Contains(read.unread, row.kind) {
						t.Errorf("%s is shown the %s that alice reserved: %t", login, row.kind, shown)
					}
				}
			}
		})
	}
	w.served.Deps.SearchOneKeywordList, w.served.Deps.MeaningVectorArms = false, core.MeaningVectorArmsAll

	t.Run("by its key", func(t *testing.T) {
		key, absent := issuesAlone(reserved[0].id), issuesAlone(project+"-999")
		requireAnsweredByKeyAlone(t, "the key of the issue that alice reserved, as alice,", searchForIssueKey(t, w.searchAtCutWorld, "alice", issueKeySearchPath, key), 1, reserved[0].id)
		his, never := searchForIssueKey(t, w.searchAtCutWorld, "bob", issueKeySearchPath, key), searchForIssueKey(t, w.searchAtCutWorld, "bob", issueKeySearchPath, absent)
		requireAnsweredByKeyAlone(t, "the key of the issue that alice reserved, as bob,", his, 0)
		if !reflect.DeepEqual(his.whole, never.whole) {
			t.Errorf("the key of the issue that alice reserved answers bob %v, want what the key of no issue answers, %v", his.whole, never.whole)
		}
	})
	t.Run("the blocks of a comment, of a message and of a document", func(t *testing.T) {
		message := covering[1]
		hers, his := search(t, "alice", byMeaning), search(t, "bob", byMeaning)
		for _, row := range covering {
			if hit := hers.hit(row.kind, row.id); hit == nil || hit.BlockID == nil || *hit.BlockID != blocks[row.kind] {
				t.Errorf("control: alice is not shown her %s by the block %s", row.kind, blocks[row.kind])
			}
		}
		for _, row := range []reservableRow{covering[0], covering[2]} {
			if his.hit(row.kind, row.id) != nil {
				t.Errorf("bob is shown a %s by the meaning of a block that alice reserved", row.kind)
			}
		}
		if hit := his.hit(message.kind, message.id); hit == nil || hit.BlockID != nil {
			t.Errorf("bob's result for the message is %+v, want one that names no block", hit)
		}
	})
	t.Run("the check for related items", func(t *testing.T) {
		for _, arms := range []core.MeaningVectorArms{core.MeaningVectorArmsOn, core.MeaningVectorArmsOff} {
			w.served.Deps.MeaningVectorArms = arms
			for _, check := range []struct {
				project string
				body    map[string]any
			}{
				{project, map[string]any{"title": searchAtCutQuery}},
				{project, map[string]any{"title": "marlinspike", "keywords_only": true}},
				{other, map[string]any{"title": searchAtCutQuery}},
			} {
				response := apitest.DispatchRequest(t, w.handler, http.MethodPost, "/api/v1/projects/"+check.project+"/related", check.body, "alice")
				if response.Code != http.StatusOK {
					t.Fatalf("the check of %s for %v: status=%d body=%s", check.project, check.body, response.Code, response.Body.String())
				}
				answer := apitest.DecodeBody[displaymodel.Suggestions](t, response)
				offered := answer.Related
				if check.project == other {
					offered = answer.OtherProjects
				}
				holds := func(rows []reservableRow) bool {
					return slices.ContainsFunc(rows, func(row reservableRow) bool {
						return slices.ContainsFunc(offered, func(item displaymodel.WriteSuggestion) bool { return item.ID == row.id })
					})
				}
				if !holds(shared) || holds(reserved) {
					t.Errorf("the check of %s for %v, with the vector arms %d, offers %+v, want a row that everybody may read and none that alice reserved", check.project, check.body, arms, offered)
				}
			}
		}
	})
}
