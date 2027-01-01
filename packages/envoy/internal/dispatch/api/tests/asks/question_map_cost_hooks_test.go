//go:build testhooks

package asks_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

func questionMapReadShapeOf(kind string, copied, visible bool) questionMapReadShape {
	switch {
	case kind == "artifact" && copied && visible:
		return questionMapReadShape{data: 5, control: 2, trips: 5, acquires: 3}
	case kind == "artifact":
		return questionMapReadShape{data: 2, control: 0, trips: 2, acquires: 2}
	case !visible:
		return questionMapReadShape{data: 3, control: 2, trips: 4, acquires: 2}
	case copied:
		return questionMapReadShape{data: 5, control: 2, trips: 5, acquires: 2}
	default:
		return questionMapReadShape{data: 4, control: 2, trips: 5, acquires: 2}
	}
}

type questionMapInventoryDocument struct {
	name, issue, spec, markdown, ask string
	copied                           bool
	questions                        []questionMapEntry
	sources                          map[string][]questionMapInventorySource
}

type questionMapInventorySource struct {
	depth int
	id    string
}

func TestQuestionMapBatchingCoversEverySourceKind(t *testing.T) {
	t.Parallel()
	server := newSentQuestionMapServer(t)
	handler, db := server.handler, server.database
	plain := testserver.QmCreateIssue(t, handler, db, "QINV", "No copy", "# No copy")
	copying := testserver.QmCreateIssue(t, handler, db, "QINV", "A copy", "# A copy")
	q1, q2, k1 := uuid.NewString(), uuid.NewString(), uuid.NewString()
	entry := func(block, issue, ask string) questionMapEntry {
		return questionMapEntry{BlockID: block, Ask: ask, Reference: "dispatch://" + issue + "/ask/" + ask}
	}
	documents := []*questionMapInventoryDocument{
		{
			name: "a document holding no copy", issue: plain.Key, spec: plain.PrimaryArtifactID, ask: q1,
			markdown:  "# No copy\n\n" + apitest.QuestionBlockText("q1", "Q1?") + "\n" + apitest.QuestionBlockText("q2", "Q2?"),
			questions: []questionMapEntry{entry("q1", plain.Key, q1), entry("q2", plain.Key, q2)},
		},
		{
			name: "a document holding a copy", issue: copying.Key, spec: copying.PrimaryArtifactID, ask: k1, copied: true,
			markdown:  "# A copy\n\n" + apitest.QuestionBlockText("c1", "Q1?") + "\n" + apitest.QuestionBlockText("k1", "K1?"),
			questions: []questionMapEntry{entry("c1", plain.Key, q1), entry("k1", copying.Key, k1)},
		},
	}
	for _, document := range documents {
		apitest.QmInsertVersion(t, db, document.spec, document.markdown)
	}
	for _, ask := range []struct{ id, issue, document, block string }{
		{q1, plain.Key, plain.PrimaryArtifactID, "q1"},
		{q2, plain.Key, plain.PrimaryArtifactID, "q2"},
		{k1, copying.Key, copying.PrimaryArtifactID, "k1"},
	} {
		apitest.SeedExec(t, db, "the ask of block "+ask.block, `
			insert into asks (id, issue_key, author, question, block_artifact_id, block_id)
			values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Which?', $3::uuid, $4)
		`, ask.id, ask.issue, ask.document, ask.block)
	}
	qmSeedBlockAndCopyTuple(t, db, copying.PrimaryArtifactID, "c1", "ask", apitest.QmArtifactRefKey(t, db, copying.PrimaryArtifactID)+"#c1", q1, true)
	for _, document := range documents {
		chain := replyChain(t, db, document.issue, "", 50)
		message := seedMapMessage(t, db, document.issue)
		document.sources = map[string][]questionMapInventorySource{
			"artifact": {{id: document.spec}},
			"ask":      {{id: document.ask}},
			"comment":  {{depth: 1, id: chain[1]}, {depth: 5, id: chain[5]}, {depth: 50, id: chain[50]}},
			"message":  {{id: message}},
		}
		for kind := range document.sources {
			if !slices.Contains(refs.QuestionSourceKinds, kind) {
				t.Fatalf("the inventory holds a source of kind %q, which the route does not read (%v)", kind, refs.QuestionSourceKinds)
			}
		}
		apitest.QmSetNodeVisibility(t, db, graphstore.KindArtifact, apitest.QmArtifactRefKey(t, db, document.spec), graphstore.VisibilityAuthor, `{"kind":"user","id":"alice"}`)
	}

	for _, document := range documents {
		for _, kind := range refs.QuestionSourceKinds {
			sources := document.sources[kind]
			if len(sources) == 0 {
				t.Fatalf("the inventory holds no source of kind %q on %s, which the route reads", kind, document.name)
			}
			for _, source := range sources {
				for _, reader := range []struct {
					login   string
					visible bool
				}{{"alice", true}, {"bob", false}} {
					name := fmt.Sprintf("%s of %s read by %s", kind, document.name, reader.login)
					if source.depth > 0 {
						name = fmt.Sprintf("%s at depth %d of %s read by %s", kind, source.depth, document.name, reader.login)
					}
					t.Run(name, func(t *testing.T) {
						want := questionMapReadShapeOf(kind, document.copied, reader.visible)
						var responses [2]*httptest.ResponseRecorder
						var rowBytes [2]int
						apitest.QmInsertVersion(t, db, document.spec, document.markdown)
						for index, warmth := range []string{"cold", "warm"} {
							response, cost := server.readCost(t, reader.login, kind, source.id)
							responses[index], rowBytes[index] = response, resultBytes(cost.data)
							what := "the " + warmth + " read"
							t.Logf("%s: %d data statements, %d begins and ends, %d round trips running them and %d preparing, %d connections, %d bytes of rows",
								what, len(cost.data), cost.control, cost.trips, cost.prepares, cost.acquires, rowBytes[index])
							if got := cost.shape(); got != want {
								t.Errorf("%s cost %+v, want %+v: %q", what, got, want, cost.dataSQL())
							}
							requireInventoryAnswer(t, what, response, kind, document, reader.visible)
						}
						cold, warm := rowBytes[0], rowBytes[1]
						if markdown := reader.visible && responses[0].Code == http.StatusOK; markdown && cold < warm+len(document.markdown) {
							t.Errorf("the read's rows were %d bytes cold and %d warm, want the %d bytes of the version's markdown read cold alone", cold, warm, len(document.markdown))
						} else if !markdown && cold != warm {
							t.Errorf("the read's rows were %d bytes cold and %d warm, want the same, since it reads no markdown", cold, warm)
						}
						if tag := responses[1].Header().Get("ETag"); tag != "" {
							if polled, _ := apitest.CountedMapRequest(context.Background(), server.counted, reader.login, questionMapTarget(kind, source.id), tag); polled.Code != http.StatusNotModified {
								t.Errorf("a poll holding the read's tag answered %d %s, want 304", polled.Code, polled.Body.String())
							}
						}
					})
				}
			}
		}
	}
}

func requireInventoryAnswer(t *testing.T, what string, response *httptest.ResponseRecorder, kind string, document *questionMapInventoryDocument, visible bool) {
	t.Helper()
	tag := response.Header().Get("ETag")
	if !visible && kind != "artifact" {
		if response.Code != http.StatusNotFound || tag != "" {
			t.Errorf("%s answered %d with ETag %q: %s, want 404 with none", what, response.Code, tag, response.Body.String())
		}
		return
	}
	if response.Code != http.StatusOK {
		t.Fatalf("%s answered %d: %s, want 200", what, response.Code, response.Body.String())
	}
	want := document.questions
	if !visible {
		want = []questionMapEntry{}
	}
	if answer := apitest.DecodeBody[questionMapAnswer](t, response); answer.Document != document.spec || !slices.Equal(answer.Questions, want) {
		t.Errorf("%s answered %+v, want document %s with questions %+v", what, answer, document.spec, want)
	}
	if (tag != "") != visible {
		t.Errorf("%s answered ETag %q, want one only where the reader may see the document", what, tag)
	}
}
