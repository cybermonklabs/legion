//go:build testhooks

package asks_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	askroutes "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type questionMapSnapshotHarness struct {
	srv   testserver.ConditionalQuestionMapServer
	hooks *refs.QuestionHooks
}

func newQuestionMapSnapshotHarness(t *testing.T) questionMapSnapshotHarness {
	t.Helper()
	hooks := &refs.QuestionHooks{}
	return questionMapSnapshotHarness{hooks: hooks, srv: testserver.NewConditionalQuestionMapServer(t, testserver.TestServerOptions{
		QuestionBlocksCache: refs.NewQuestionBlocksCache(),
		QuestionMapHooks:    hooks,
	})}
}

func (questionMapSnapshotHarness) pause(t *testing.T, hook *func(), read func() *httptest.ResponseRecorder, mutate func()) *httptest.ResponseRecorder {
	t.Helper()
	released, release := apitest.HeldUntilReleased(t)
	var reached atomic.Bool
	*hook = func() {
		if reached.CompareAndSwap(false, true) {
			<-released
		}
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- read() }()
	testwait.UntilBeforeAnswer(t, "the read to pause at its snapshot hook", "the read", answered, func() (bool, bool) {
		paused := reached.Load()
		return paused, paused
	})
	mutate()
	release()
	return testwait.Receive(t, "the paused read's answer", answered)
}

func (h questionMapSnapshotHarness) askList(t *testing.T, login, kind, id string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, h.srv.Handler, http.MethodGet, "/api/v2/asks?source="+url.QueryEscape(kind+":"+id), nil, login)
}

func requireAskListMap(t *testing.T, response *httptest.ResponseRecorder, want questionMapAnswer, what string) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s, want 200", what, response.Code, response.Body.String())
	}
	list := apitest.DecodeBody[askroutes.AskListV2](t, response)
	got := questionMapAnswer{Document: core.DerefForTest(list.Document)}
	for _, row := range list.Items {
		got.Questions = append(got.Questions, questionMapEntry{BlockID: row.QuestionBlockID, Ask: row.ID, Reference: row.Ref})
	}
	slices.SortFunc(got.Questions, func(left, right questionMapEntry) int {
		return strings.Compare(left.BlockID, right.BlockID)
	})
	requireQuestionMap(t, got, want, what)
	if list.Total != len(want.Questions) {
		t.Fatalf("%s: total=%d, want %d", what, list.Total, len(want.Questions))
	}
}

func seedMapAsk(t *testing.T, database *store.Store, issueKey, document, block string) string {
	t.Helper()
	ask := uuid.NewString()
	apitest.SeedExec(t, database, "the ask of block "+block, `
		insert into asks (id, issue_key, author, question, block_artifact_id, block_id)
		values ($1::uuid, $2, $3::jsonb, 'Which?', $4::uuid, $5)
	`, ask, issueKey, apitest.IdPrefixAuthor, document, block)
	apitest.SeedAskOpenedEvent(t, database, issueKey, ask)
	return ask
}

func seedMapMessage(t *testing.T, database *store.Store, issueKey string) string {
	t.Helper()
	message := uuid.NewString()
	apitest.SeedExec(t, database, "a message of "+issueKey, `
		insert into messages (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, 'A message.')
	`, message, issueKey, apitest.IdPrefixAuthor)
	return message
}

func TestTheAskListOfASourceReadsItsQuestionMapInOneSnapshot(t *testing.T) {
	t.Parallel()
	harness := newQuestionMapSnapshotHarness(t)
	handler, db := harness.srv.Handler, harness.srv.Database

	t.Run("between scope and map: new version of document", func(t *testing.T) {
		issue := testserver.QmCreateIssue(t, handler, db, "SNAP2", "New version", "# Spec")
		spec := issue.PrimaryArtifactID
		apitest.QmInsertVersion(t, db, spec, "# V1\n\n"+apitest.QuestionBlockText("q1", "Q1?"))
		q1, q2 := seedMapAsk(t, db, issue.Key, spec, "q1"), seedMapAsk(t, db, issue.Key, spec, "q2")
		message := seedMapMessage(t, db, issue.Key)
		read := func() *httptest.ResponseRecorder { return harness.askList(t, "alice", "message", message) }

		paused := harness.pause(t, &harness.hooks.AfterScope, read, func() {
			apitest.QmInsertVersion(t, db, spec, "# V2\n\n"+apitest.QuestionBlockText("q1", "Q1?")+"\n"+apitest.QuestionBlockText("q2", "Q2?"))
		})
		requireAskListMap(t, paused, qmIssueMap(spec, issue.Key, "q1", q1), "paused before the new version")
		requireAskListMap(t, read(), qmIssueMap(spec, issue.Key, "q1", q1, "q2", q2), "after the new version")
	})

	for _, kind := range []string{"ask", "comment", "message"} {
		t.Run("between scope and map: document reserved under "+kind, func(t *testing.T) {
			issue := testserver.QmCreateIssue(t, handler, db, "SNAP2", "Reserved under "+kind, "# Spec")
			spec := issue.PrimaryArtifactID
			apitest.QmInsertVersion(t, db, spec, "# Spec\n\n"+apitest.QuestionBlockText("q1", "Q1?"))
			q1 := seedMapAsk(t, db, issue.Key, spec, "q1")
			sources := map[string]string{
				"ask": q1, "comment": replyChain(t, db, issue.Key, "", 0)[0], "message": seedMapMessage(t, db, issue.Key),
			}
			refKey := apitest.QmArtifactRefKey(t, db, spec)
			read := func() *httptest.ResponseRecorder { return harness.askList(t, "bob", kind, sources[kind]) }

			paused := harness.pause(t, &harness.hooks.AfterScope, read, func() {
				apitest.QmSetNodeVisibility(t, db, graphstore.KindArtifact, refKey, graphstore.VisibilityAuthor, apitest.IdPrefixAuthor)
			})
			requireAskListMap(t, paused, qmIssueMap(spec, issue.Key, "q1", q1), "paused before the reservation")
			fresh := read()
			if code, _ := testserver.RefusalOf(t, fresh); fresh.Code != http.StatusNotFound || code != "NOT_FOUND" {
				t.Fatalf("after the reservation: status=%d body=%s, want 404 NOT_FOUND", fresh.Code, fresh.Body.String())
			}
		})
	}

	t.Run("between scope and map: reply moved to another thread", func(t *testing.T) {
		issue := testserver.QmCreateIssue(t, handler, db, "SNAP2", "Moved reply", "# Spec")
		spec, other := issue.PrimaryArtifactID, qmNewDocument(t, handler, db, issue.Key, "other")
		apitest.QmInsertVersion(t, db, spec, "# Spec\n\n"+apitest.QuestionBlockText("q1", "Q1?"))
		apitest.QmInsertVersion(t, db, other, "# Other\n\n"+apitest.QuestionBlockText("o1", "O1?"))
		q1, o1 := seedMapAsk(t, db, issue.Key, spec, "q1"), seedMapAsk(t, db, issue.Key, other, "o1")
		reply := replyChain(t, db, issue.Key, "", 1)[1]
		otherRoot := replyChain(t, db, issue.Key, other, 0)[0]
		read := func() *httptest.ResponseRecorder { return harness.askList(t, "alice", "comment", reply) }

		paused := harness.pause(t, &harness.hooks.AfterScope, read, func() {
			apitest.SeedExec(t, db, "the reply moved to the other document's thread",
				`update comments set reply_to = $1::uuid where id = $2::uuid`, otherRoot, reply)
		})
		requireAskListMap(t, paused, qmIssueMap(spec, issue.Key, "q1", q1), "paused before the move")
		requireAskListMap(t, read(), qmIssueMap(other, issue.Key, "o1", o1), "after the move")
	})

	t.Run("between map and copy: source ask reserved", func(t *testing.T) {
		issue := testserver.QmCreateIssue(t, handler, db, "SNAP2", "Reserved copy", "# Spec")
		spec, copied := issue.PrimaryArtifactID, qmNewDocument(t, handler, db, issue.Key, "copy")
		apitest.QmInsertVersion(t, db, spec, "# Spec\n\n"+apitest.QuestionBlockText("s1", "S1?"))
		apitest.QmInsertVersion(t, db, copied, "# Copy\n\n"+apitest.QuestionBlockText("c1", "S1?")+"\n"+apitest.QuestionBlockText("c2", "S1?")+"\n"+apitest.QuestionBlockText("k1", "K1?"))
		source, own := seedMapAsk(t, db, issue.Key, spec, "s1"), seedMapAsk(t, db, issue.Key, copied, "k1")
		refKey := apitest.QmArtifactRefKey(t, db, copied)
		for _, block := range []string{"c1", "c2"} {
			qmSeedBlockAndCopyTuple(t, db, copied, block, "ask", refKey+"#"+block, source, true)
		}
		read := func() *httptest.ResponseRecorder { return harness.askList(t, "bob", "artifact", copied) }

		paused := harness.pause(t, &harness.hooks.BeforeCopy, read, func() {
			apitest.QmSetNodeVisibility(t, db, graphstore.KindAsk, source, graphstore.VisibilityAuthor, apitest.IdPrefixAuthor)
		})
		requireAskListMap(t, paused, qmIssueMap(copied, issue.Key, "c1", source, "c2", source, "k1", own), "paused before the reservation")
		requireAskListMap(t, read(), qmIssueMap(copied, issue.Key, "k1", own), "after the reservation")
	})

	t.Run("between scope and map: same-number rewrite with a concurrent cache reader", func(t *testing.T) {
		issue := testserver.QmCreateIssue(t, handler, db, "SNAP2", "Same number", "# Spec")
		spec := issue.PrimaryArtifactID
		number := apitest.QmInsertVersion(t, db, spec, "# V\n\n"+apitest.QuestionBlockText("q1", "Q1?"))
		q1, q2 := seedMapAsk(t, db, issue.Key, spec, "q1"), seedMapAsk(t, db, issue.Key, spec, "q2")
		comment := replyChain(t, db, issue.Key, "", 0)[0]
		read := func() *httptest.ResponseRecorder { return harness.askList(t, "alice", "comment", comment) }
		rewritten := qmIssueMap(spec, issue.Key, "q1", q1, "q2", q2)

		paused := harness.pause(t, &harness.hooks.AfterScope, read, func() {
			apitest.SeedExec(t, db, "the version rewritten at its number", `
				update artifact_versions set markdown = $1 where artifact_id = $2::uuid and number = $3
			`, "# V\n\n"+apitest.QuestionBlockText("q1", "Q1?")+"\n"+apitest.QuestionBlockText("q2", "Q2?"), spec, number)
			requireAskListMap(t, harness.askList(t, "alice", "artifact", spec), rewritten, "the cache reader after the rewrite")
		})
		requireAskListMap(t, paused, qmIssueMap(spec, issue.Key, "q1", q1), "paused before the rewrite")
		requireAskListMap(t, read(), rewritten, "after the paused read")
		requireAskListMap(t, harness.askList(t, "alice", "artifact", spec), rewritten, "the document after the paused read")
	})
}

func TestTheMapOfADocumentReadsTheAccessAndTheRowsInOneStatement(t *testing.T) {
	t.Parallel()
	for _, read := range []struct {
		name   string
		target func(documents []string) string
	}{
		{"one map", func(documents []string) string { return questionMapTarget("artifact", documents[0]) }},
		{"a bundle of maps", func(documents []string) string {
			reads := url.Values{}
			for _, document := range documents {
				reads.Add("read", questionMapTarget("artifact", document))
			}
			return "/api/v1/reference-reads?" + reads.Encode()
		}},
	} {
		t.Run(read.name, func(t *testing.T) {
			t.Parallel()
			harness := newQuestionMapSnapshotHarness(t)
			handler, db := harness.srv.Handler, harness.srv.Database
			issue := testserver.QmCreateIssue(t, handler, db, "ONEST", "One statement", "# Spec")
			documents := []string{issue.PrimaryArtifactID, qmNewDocument(t, handler, db, issue.Key, "other")}
			for _, document := range documents {
				apitest.QmInsertVersion(t, db, document, "# V1\n\n"+apitest.QuestionBlockText("q1", "Q1?"))
				seedMapAsk(t, db, issue.Key, document, "q1")
			}
			answer := func(login string) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, handler, http.MethodGet, read.target(documents), nil, login)
			}
			var later []string
			paused := harness.pause(t, &harness.hooks.BeforeDocument, func() *httptest.ResponseRecorder { return answer("bob") }, func() {
				apitest.SeedExec(t, db, "the project of one person", `update projects set visibility = 'private', owner = 'alice' where key = 'ONEST'`)
				for _, document := range documents {
					later = append(later, seedMapAsk(t, db, issue.Key, document, "q2"))
					apitest.QmInsertVersion(t, db, document, "# V2\n\n"+apitest.QuestionBlockText("q1", "Q1?")+"\n"+apitest.QuestionBlockText("q2", "Q2?"))
				}
			})
			if paused.Code != http.StatusOK {
				t.Fatalf("the paused read: status=%d body=%s, want 200", paused.Code, paused.Body.String())
			}
			for _, ask := range later {
				if strings.Contains(paused.Body.String(), ask) {
					t.Errorf("the access and the rows of the map are from two statements: %s", paused.Body.String())
				}
			}
			if owner := answer("alice"); !strings.Contains(owner.Body.String(), later[0]) {
				t.Errorf("the owner's map: status=%d body=%s, want the question %s", owner.Code, owner.Body.String(), later[0])
			}
		})
	}
}
