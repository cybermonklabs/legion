//go:build testhooks

package issuestate_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type storedWriter struct {
	database  *store.Store
	documents *docs.Service
	issue     string
}

func (w storedWriter) store(t *testing.T, document string, change func(blocks []*pmdoc.Node) []*pmdoc.Node) {
	t.Helper()
	if err := docs.AppendStoredChangeForTest(t.Context(), w.database, document, func(transaction *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		tree, err := pmdoc.ReadInTransaction(transaction, fragment)
		if err != nil {
			return err
		}
		tree.Children = change(tree.Children)
		return pmdoc.Update(transaction, fragment, tree)
	}); err != nil {
		t.Fatalf("store an edit of document %s: %v", document, err)
	}
	apitest.SeedExec(t, w.database, "the edit owes its settlement", `insert into doc_settlements_pending (artifact_id) values ($1) on conflict do nothing`, document)
}

func (w storedWriter) addParagraph(t *testing.T, document string) {
	t.Helper()
	added, err := pmdoc.Parse("Added later.\n")
	if err != nil {
		t.Fatal(err)
	}
	w.store(t, document, func(blocks []*pmdoc.Node) []*pmdoc.Node { return append(blocks, added.Children...) })
}

func (w storedWriter) dropParagraph(t *testing.T, document string) {
	t.Helper()
	w.store(t, document, func(blocks []*pmdoc.Node) []*pmdoc.Node { return blocks[:len(blocks)-1] })
}

func (w storedWriter) settle(t *testing.T, documents ...string) {
	t.Helper()
	apitest.SettleIssue(t, w.documents, w.issue)
	for _, document := range documents {
		if err := w.documents.Evict(t.Context(), document); err != nil {
			t.Fatal(err)
		}
	}
}

func (w storedWriter) rows(t *testing.T, query string, args ...any) []string {
	t.Helper()
	found, err := w.database.Pool.Query(context.Background(), query, args...)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	defer found.Close()
	var lines []string
	for found.Next() {
		var line string
		if err := found.Scan(&line); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		lines = append(lines, line)
	}
	if err := found.Err(); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return lines
}

func reopenMovesApprovals(t *testing.T, route closeRoute) {
	t.Helper()
	const (
		requested       = "requested"
		approved        = "approved text written back"
		approvedChanged = "approved and changed"
		changed         = "changed"
		owing           = "requested and still owing"
		deleted         = "approved text written back and deleted"
		untouched       = "untouched"
	)
	handler, database, documents := testserver.ClosedSettlementHandlerSettlingAfter(t, time.Hour)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A reopen with approvals", apitest.CloseDecision)
	w := storedWriter{database: database, documents: documents, issue: issue.Key}
	verification := testserver.UploadIssueDocument(t, handler, issue.Key, "verification.md", "Context\n").ID
	cases := map[string]string{}
	names := []string{requested, approved, approvedChanged, changed, owing, deleted, untouched}
	for index, name := range names {
		cases[name] = testserver.UploadIssueDocument(t, handler, issue.Key, fmt.Sprintf("document-%d.md", index), "Context\n").ID
	}
	all := append([]string{issue.PrimaryArtifactID, verification}, func() (ids []string) {
		for _, name := range names {
			ids = append(ids, cases[name])
		}
		return ids
	}()...)
	w.settle(t, all...)
	both := apitest.RequestApprovalWithVerification(t, handler, issue.PrimaryArtifactID).ID
	asked := map[string]string{}
	for _, name := range []string{requested, owing} {
		asked[name] = apitest.RequestApproval(t, handler, cases[name]).ID
	}
	for _, name := range []string{approved, approvedChanged, deleted} {
		apitest.ReviewDocument(t, handler, cases[name], "alice", "approved", "")
	}
	for _, name := range []string{approved, deleted} {
		w.addParagraph(t, cases[name])
	}
	w.settle(t, all...)

	apitest.RequireTaken(t, "close", route.send(t, handler, issue.Key, "done"), http.StatusOK)
	w.settle(t, all...)
	for _, name := range []string{requested, approvedChanged, changed} {
		w.addParagraph(t, cases[name])
	}
	w.addParagraph(t, verification)
	for _, name := range []string{approved, deleted} {
		w.dropParagraph(t, cases[name])
	}
	w.settle(t, all...)
	w.addParagraph(t, cases[owing])
	apitest.SeedExec(t, database, "delete a document", `insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count) values ($1::uuid, now(), '{"kind":"user","id":"alice"}', 1)`, cases[deleted])

	if versions, want := w.versionsOf(t, all), []string{"2", "2", "2", "3", "2", "2", "1", "3", "1"}; !slices.Equal(versions, want) {
		t.Fatalf("before the reopen the versions of the spec, the Verification and %q are %v, want %v", names, versions, want)
	}
	seq := apitest.LatestIssueSeq(t, database, issue.Key)
	apitest.RequireTaken(t, "reopen", route.send(t, handler, issue.Key, "in_progress"), http.StatusOK)

	decision := apitest.RequireBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "close-decision")
	restored := []string{decision, both, asked[requested], asked[owing]}
	slices.Sort(restored)
	var events []string
	for _, ask := range restored {
		events = append(events, "ask.opened "+ask+" by alice")
	}
	moves := map[string]string{
		cases[requested]: "ask.edited " + asked[requested] + " by document-settlement",
		verification:     "ask.edited " + both + " by document-settlement",
		cases[approved]:  "artifact.approved " + cases[approved] + " by alice",
	}
	for _, document := range slices.Sorted(maps.Keys(moves)) {
		events = append(events, moves[document])
	}
	events = append(events, "issue.updated  by alice")
	if got := w.rows(t, `select type || ' ' || coalesce(payload->>'artifact_id', payload->>'id', '') || ' by ' || (actor->>'id')
		from events where issue_key = $1 and seq > $2 order by seq`, issue.Key, seq); !slices.Equal(got, events) {
		t.Errorf("the reopen appended\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(events, "\n"))
	}
	requests := slices.Sorted(maps.Keys(map[string]struct{}{
		both + " open " + issue.PrimaryArtifactID + "@1/1": {}, both + " open " + verification + "@2/1": {},
		asked[requested] + " open " + cases[requested] + "@2/1": {}, asked[owing] + " open " + cases[owing] + "@1/1": {},
	}))
	if got := w.rows(t, `select a.id::text || ' ' || a.state || ' ' || (d->>'artifact_id') || '@' || (d->>'version') || '/' || (d->>'requested_version')
		from asks a, jsonb_array_elements(a.approval->'documents') d where a.issue_key = $1`, issue.Key); !slices.Equal(slices.Sorted(slices.Values(got)), requests) {
		t.Errorf("after the reopen the approval requests name, as document@version/requested,\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(requests, "\n"))
	}
	for name, want := range map[string][]string{approved: {"approved 1", "approved 3"}, approvedChanged: {"approved 1"}, deleted: {"approved 1"}, changed: nil} {
		if got := w.rows(t, `select state || ' ' || version from artifact_reviews where artifact_id = $1 order by version`, cases[name]); !slices.Equal(got, want) {
			t.Errorf("after the reopen the document %q has the reviews %q, want %q", name, got, want)
		}
	}
}

func (w storedWriter) versionsOf(t *testing.T, documents []string) []string {
	t.Helper()
	return w.rows(t, `select max(v.number)::text from unnest($1::uuid[]) with ordinality as d(id, place) join artifact_versions v on v.artifact_id = d.id group by d.place order by d.place`, documents)
}

func TestAReopenMovesTheApprovalsOfItsDocuments(t *testing.T) {
	t.Parallel()
	reopenMovesApprovals(t, patchRoute)
}

func TestAReopenMovesTheApprovalsOfItsDocumentsThroughTheStateRoute(t *testing.T) {
	t.Parallel()
	reopenMovesApprovals(t, stateRoute)
}

func TestAReopenReadsOnlyTheVersionsThatItNeeds(t *testing.T) {
	t.Parallel()
	handler, database, documents := testserver.ClosedSettlementHandlerSettlingAfter(t, time.Hour)
	for index, c := range []struct {
		name    string
		concern func(t *testing.T, document string)
		want    int
	}{
		{"no request and no approval", func(*testing.T, string) {}, http.StatusOK},
		{"a request", func(t *testing.T, document string) { apitest.RequestApproval(t, handler, document) }, http.StatusInternalServerError},
		{"an approval", func(t *testing.T, document string) {
			apitest.ReviewDocument(t, handler, document, "alice", "approved", "")
		}, http.StatusInternalServerError},
	} {
		t.Run(c.name, func(t *testing.T) {
			issue := apitest.CreateInteractionIssue(t, handler, fmt.Sprintf("TEST%d", index), "A document whose latest version is no text", "Context\n")
			w := storedWriter{database: database, documents: documents, issue: issue.Key}
			notes := testserver.UploadIssueDocument(t, handler, issue.Key, "notes.md", "Context\n").ID
			w.settle(t, issue.PrimaryArtifactID, notes)
			c.concern(t, notes)
			apitest.RequireTaken(t, "close", patchRoute.send(t, handler, issue.Key, "done"), http.StatusOK)
			w.settle(t, issue.PrimaryArtifactID, notes)
			apitest.SeedExec(t, database, "a latest version that holds no text", `insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors, doc_update_version)
				values ($1, 2, 'x', 'text/plain', 1, encode(sha256('x'), 'hex'), '[]', (select coalesce(max(version), 0) from doc_updates where artifact_id = $1))`, notes)
			if response := patchRoute.send(t, handler, issue.Key, "in_progress"); response.Code != c.want {
				t.Errorf("the reopen answers %d %s, want %d", response.Code, response.Body, c.want)
			}
		})
	}
}

func TestRepairMovesARequestThatStayedOpenToTheVersionOfItsClosedIssue(t *testing.T) {
	t.Parallel()
	f := newRepairFixture(t)
	issue := apitest.CreateInteractionIssue(t, f.Handler, "TEST", "A request that no close withdrew", "Context\n")
	w := storedWriter{database: f.Database, documents: f.Documents, issue: issue.Key}
	w.settle(t, issue.PrimaryArtifactID)
	withdrawn := apitest.CreateSessionAsk(t, f.Handler, issue.Key, "Which region?")
	apitest.RequireTaken(t, "close", patchRoute.send(t, f.Handler, issue.Key, "done"), http.StatusOK)
	w.settle(t, issue.PrimaryArtifactID)
	reopener := apitest.RepairActor("session-reopener")
	testserver.ReopenWithoutRestoring(t, f, issue.Key, "in_progress", reopener)
	stayed := apitest.RequestApproval(t, f.Handler, issue.PrimaryArtifactID).ID
	closeWithoutWithdrawing(t, f, issue.Key, &reopener, time.Now())
	w.addParagraph(t, issue.PrimaryArtifactID)
	w.settle(t, issue.PrimaryArtifactID)
	testserver.ReopenWithoutRestoring(t, f, issue.Key, "in_progress", reopener)
	if before := apitest.ReadCarriedAsk(t, f.Handler, stayed).Approval; before.Version != 1 {
		t.Fatalf("before the repair the request names version %d, want version 1, from before the close", before.Version)
	}

	if repair := testserver.RepairNow(t, f); repair.Restored != 1 || repair.LeftResolved != 0 {
		t.Fatalf("repair = %+v, want one question restored", repair)
	}
	if state := testserver.ReadBlockAsk(t, f.Handler, withdrawn).State; state != "open" {
		t.Errorf("the question is %s after the repair, want open", state)
	}
	if after := apitest.ReadCarriedAsk(t, f.Handler, stayed).Approval; after.Version != 2 || after.RequestedVersion != 1 {
		t.Errorf("after the repair the request names version %d and asks about %d, want version 2, which its closed issue saved, and 1", after.Version, after.RequestedVersion)
	}
	if edits := apitest.AskEventCount(t, f.Database, stayed, "ask.edited"); edits != 1 {
		t.Errorf("the request has %d ask.edited events after the repair, want one", edits)
	}
}
