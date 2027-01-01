package upkeep_test

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/architecture"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs/refsindex"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/upkeep"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
)

const keptCounts = `select kind, sum(items)::bigint as items from (
	select kind, items from search_coverage_counts union all select kind, items from search_coverage_deltas
) full_counts group by kind`

func TestBesideTheKeptTriggersEachWriteIsAppliedOnce(t *testing.T) {
	f := openBeforeUpkeepSwitch(t)
	f.writeBesideTheKeptTriggers(t)
	const source = `select kind, count(*)::bigint as items from embeddings
		where kind in ('document_block', 'comment_block', 'message_block', 'ask_part') and text_snapshot ~ '[^[:space:]]' group by kind
	union all select 'issue', count(*) from issues where issue_embedding_text(title, issue_embedding_spec(key)) ~ '[^[:space:]]'
	union all select 'document_version', count(*) from artifact_versions
	union all select 'result', count(*) from check_results
	union all select 'handoff', count(*) from handoffs
	union all select 'component', count(*) from components`
	if difference := number(t, f, `select count(*) from (`+keptCounts+`) k full join (`+source+`) s using (kind)
		where coalesce(k.items, 0) <> coalesce(s.items, 0)`); difference != 0 {
		t.Fatalf("kept counts differ from their source in %d kinds", difference)
	}
}

func TestOnceSwitchedAWriteMovesTheHeadCountsAlone(t *testing.T) {
	t.Parallel()
	f := openFixture(t, false)
	f.writeBesideTheKeptTriggers(t)
	if n := number(t, f, `select count(*) from (`+keptCounts+`) k where items <> 0`); n != 0 {
		t.Fatalf("the writes after the switch moved the kept counts of %d kinds, want none", n)
	}
}

func (f *fixture) writeBesideTheKeptTriggers(t *testing.T) {
	t.Helper()
	reimport := serveArchitecture(t, f)
	w, _ := f.worker(t)
	must(t, w.Activate(t.Context()))
	issue := f.countedWrites(t, reimport)
	comment := f.createComment(t, issue.Key)
	tx := begin(t, f, pgx.ReadCommitted)
	written, err := refs.WriteItemWindows(t.Context(), tx, refs.ItemComment, comment.ID)
	must(t, err)
	if !written {
		t.Fatal("the comment's windows were not written")
	}
	must(t, tx.Commit(t.Context()))
	f.request(t, http.MethodDelete, "/api/v1/comments/"+comment.ID, nil, http.StatusOK)
	if n := number(t, f, `select count(*) from embedding_queue where kind = 'comment_block'`); n != 0 {
		t.Fatalf("tombstoning the comment left %d queue rows", n)
	}
	md := "Text in the current window."
	tx = begin(t, f, pgx.ReadCommitted)
	must(t, store.LockOwners(t.Context(), tx, store.IssueOwner(issue.Key)))
	must(t, refsindex.WriteDocumentWindows(t.Context(), tx, issue.PrimaryArtifactID, md,
		[]pmdoc.BlockOffset{{ID: "b1", Type: "paragraph", From: 0, To: len(md)}}))
	must(t, tx.Commit(t.Context()))
	drain(t, w, f)
	requireHeadCounts(t, f)
}

func TestNoWriteDoesUpkeepInItsOwnTransactionWithoutTheKeptTriggers(t *testing.T) {
	f := openFixture(t, true)
	reimport := serveArchitecture(t, f)
	w, _ := f.worker(t)
	must(t, w.Activate(t.Context()))
	issue := f.countedWrites(t, reimport)
	comment := f.createComment(t, issue.Key)
	f.request(t, http.MethodDelete, "/api/v1/comments/"+comment.ID, nil, http.StatusOK)
	for _, source := range []string{"issue_text", "document_version", "component", "result", "handoff"} {
		if n := number(t, f, `select count(*) from search_upkeep_marks where source = any($1)
			and (source = $2 or kind = $2)`, upkeep.OwnSources, source); n == 0 {
			t.Errorf("none of the requests marked %s", source)
		}
	}
	const upkeepRows = `select xmin from embeddings union all select xmin from embedding_queue
		union all select xmin from search_upkeep_counts union all select xmin from search_upkeep_issues`
	if n := number(t, f, `select count(*) from (`+upkeepRows+`) u where
		u.xmin::text in (select xid::text from search_upkeep_marks where source = any($1))
		or u.xmin in (select xmin from events)`, upkeep.OwnSources); n != 0 {
		t.Fatalf("%d upkeep rows were written in an API write's transaction", n)
	}
	if n := number(t, f, `select count(*) from pg_class where relnamespace = 'public'::regnamespace
		and relname in ('search_coverage_counts', 'search_coverage_deltas', 'search_coverage_issues')`); n != 0 {
		t.Fatal("the dropped schema still has kept coverage tables")
	}
	drain(t, w, f)
	requireQueue(t, f, issue.Key, currentText(t, f, issue.Key))
	requireItemState(t, f, nil)
	requireHeadCounts(t, f)

	var message model.Message
	must(t, json.Unmarshal(f.request(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages",
		map[string]string{"body": "A message whose existing window must be removed."}, http.StatusCreated), &message))
	if message.ID == "" || message.DeletedAt != nil {
		t.Fatalf("the message was not created live: %+v", message)
	}
	tx := begin(t, f, pgx.ReadCommitted)
	written, err := refs.WriteItemWindows(t.Context(), tx, refs.ItemMessage, message.ID)
	must(t, err)
	if !written {
		t.Fatal("the message's windows were not written")
	}
	must(t, tx.Commit(t.Context()))
	drain(t, w, f)
	windows := number(t, f, `select count(*) from embedding_queue where kind='message_block'
		and id like $1 and text_snapshot ~ '[^[:space:]]'`, "message/"+message.ID+"#%")
	const messageCount = `select coalesce(sum(items), 0)::bigint from search_upkeep_counts where kind='message_block'`
	if counted := number(t, f, messageCount); windows == 0 || counted != windows {
		t.Fatalf("the live message has %d pending windows and %d counted windows, want the same nonzero count", windows, counted)
	}
	data := f.request(t, http.MethodDelete, "/api/v1/messages/"+message.ID, nil, http.StatusOK)
	var deleted model.Message
	must(t, json.Unmarshal(data, &deleted))
	if deleted.ID != message.ID || deleted.DeletedAt == nil || deleted.Body != "" {
		t.Fatalf("the message delete did not tombstone %s: %+v", message.ID, deleted)
	}
	const eventTransaction = `select xmin::text from events where type=$1 and payload->>'id'=$2`
	if n := number(t, f, `select count(*) from events where type='message.deleted' and payload->>'id'=$1`, message.ID); n != 1 {
		t.Fatalf("the message delete wrote %d matching events, want 1", n)
	}
	deletionXID := textAt(t, f, eventTransaction, "message.deleted", message.ID)
	if n := number(t, f, `select coalesce(sum(items), 0)::bigint from search_upkeep_marks
		where source='window' and kind='message_block' and xid::text=$1`, deletionXID); n != -windows {
		t.Fatalf("the message delete marked %d removed windows in transaction %s, want %d", n, deletionXID, -windows)
	}
	if n := number(t, f, `select count(*) from (`+upkeepRows+`) u where u.xmin::text=$1`, deletionXID); n != 0 {
		t.Fatalf("the message delete wrote %d upkeep rows in its own transaction %s", n, deletionXID)
	}
	if n := number(t, f, messageCount); n != windows {
		t.Fatalf("the message delete changed the window count to %d before the worker ran, want %d", n, windows)
	}
	if n := number(t, f, `select count(*) from (
		select kind, id from embeddings union all select kind, id from embedding_queue
	) e where kind='message_block' and id like $1`, "message/"+message.ID+"#%"); n != 0 {
		t.Fatalf("the message delete left %d windows", n)
	}
	drain(t, w, f)
	if n := number(t, f, messageCount); n != 0 {
		t.Fatalf("the worker left %d counted windows for the deleted message, want 0", n)
	}
	if n := number(t, f, `select count(*) from search_upkeep_counts
		where kind='message_block' and xmin::text<>$1`, deletionXID); n == 0 {
		t.Fatal("the worker did not apply the message's window deletion in another transaction")
	}
	requireItemState(t, f, nil)
	requireHeadCounts(t, f)

	const versionCount = `select count(*) from artifact_versions where artifact_id=$1`
	const pendingCount = `select count(*) from doc_settlements_pending where artifact_id=$1`
	const documentCount = `select coalesce(sum(items), 0)::bigint from search_upkeep_counts where kind='document_version'`
	pendDocument := func(markdown string) int {
		t.Helper()
		versions := number(t, f, versionCount, issue.PrimaryArtifactID)
		before := currentText(t, f, issue.Key)
		_, token, err := f.documents.TextWithToken(t.Context(), issue.PrimaryArtifactID)
		must(t, err)
		tx := begin(t, f, pgx.ReadCommitted)
		ctx, ledger := f.documents.Join(t.Context(), tx)
		defer ledger.Discard()
		_, err = f.documents.ReplaceText(ctx, issue.PrimaryArtifactID, markdown, model.Actor{Kind: "user", ID: "alice"}, &model.EditPrecondition{Document: token})
		must(t, err)
		must(t, ledger.Commit(t.Context()))
		if got, pending := number(t, f, versionCount, issue.PrimaryArtifactID), number(t, f, pendingCount, issue.PrimaryArtifactID); got != versions || pending != 1 {
			t.Fatalf("the pending edit left %d versions and %d pending settlements, want %d and 1", got, pending, versions)
		}
		if after := currentText(t, f, issue.Key); after != before {
			t.Fatalf("the pending edit changed the settled issue text from %q to %q", before, after)
		}
		return versions
	}
	requireVersionUpkeep := func(label, xid, queuedBefore string, versionsBefore, countedBefore int) {
		t.Helper()
		if n := number(t, f, versionCount, issue.PrimaryArtifactID); n != versionsBefore+1 {
			t.Fatalf("%s left %d document versions, want %d", label, n, versionsBefore+1)
		}
		versionID := textAt(t, f, `select id::text from artifact_versions where artifact_id=$1 order by number desc limit 1`, issue.PrimaryArtifactID)
		if got := textAt(t, f, `select xmin::text from artifact_versions where id=$1`, versionID); got != xid {
			t.Fatalf("%s wrote version %s in transaction %s, want %s", label, versionID, got, xid)
		}
		if n := number(t, f, `select count(*) from search_upkeep_marks where source='issue_text'
			and key=$1 and version_id=$2 and xid::text=$3`, issue.Key, versionID, xid); n != 1 {
			t.Fatalf("%s left %d issue-text marks for version %s in transaction %s, want 1", label, n, versionID, xid)
		}
		if n := number(t, f, `select coalesce(sum(items), 0)::bigint from search_upkeep_marks
			where source='count' and kind='document_version' and xid::text=$1`, xid); n != 1 {
			t.Fatalf("%s marked %d new document versions in transaction %s, want 1", label, n, xid)
		}
		if n := number(t, f, `select count(*) from (`+upkeepRows+`) u where u.xmin::text=$1`, xid); n != 0 {
			t.Fatalf("%s wrote %d upkeep rows in its own transaction %s", label, n, xid)
		}
		requireQueue(t, f, issue.Key, queuedBefore)
		if n := number(t, f, documentCount); n != countedBefore {
			t.Fatalf("%s changed the document count to %d before the worker ran, want %d", label, n, countedBefore)
		}
		if n := number(t, f, `select count(*) from search_upkeep_enqueues where write_xid::text=$1`, xid); n != 0 {
			t.Fatalf("%s applied %d enqueues before the worker ran", label, n)
		}
		drain(t, w, f)
		requireQueue(t, f, issue.Key, currentText(t, f, issue.Key))
		if n := number(t, f, `select count(*) from search_upkeep_enqueues
			where write_xid::text=$1 and kind='issue' and id=$2 and content_hash=$3
				and outcome='queued' and xmin::text<>$1`, xid, issue.Key, hash(currentText(t, f, issue.Key))); n != 1 {
			t.Fatalf("%s applied %d matching enqueues in another transaction, want 1", label, n)
		}
		if got := textAt(t, f, `select xmin::text from embedding_queue where kind='issue' and id=$1`, issue.Key); got == xid {
			t.Fatalf("%s queued its new text in its own transaction %s", label, xid)
		}
		if n := number(t, f, documentCount); n != countedBefore+1 {
			t.Fatalf("%s left %d counted document versions after the worker ran, want %d", label, n, countedBefore+1)
		}
		requireItemState(t, f, nil)
		requireHeadCounts(t, f)
	}

	queuedBefore := currentText(t, f, issue.Key)
	countedBefore := number(t, f, documentCount)
	versionsBefore := pendDocument("A primary document awaiting the anchored ask.\n")
	var anchored model.Ask
	must(t, json.Unmarshal(f.request(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Keep the pending primary text?",
		"anchor":   map[string]string{"artifact": "spec", "quote": "A primary document awaiting the anchored ask."},
	}, http.StatusCreated), &anchored))
	if anchored.ID == "" || anchored.State != "open" || anchored.Anchor == nil || anchored.Anchor.ArtifactID != issue.PrimaryArtifactID {
		t.Fatalf("the anchored ask was not created on the pending primary document: %+v", anchored)
	}
	if n := number(t, f, `select count(*) from events where type='ask.opened' and payload->>'id'=$1`, anchored.ID); n != 1 {
		t.Fatalf("the anchored ask wrote %d matching opening events, want 1", n)
	}
	creationXID := textAt(t, f, eventTransaction, "ask.opened", anchored.ID)
	if text := currentText(t, f, issue.Key); text == queuedBefore || !strings.Contains(text, "A primary document awaiting the anchored ask.") {
		t.Fatalf("the anchored ask did not snapshot the pending text: %q", text)
	}
	requireVersionUpkeep("the anchored ask's snapshot", creationXID, queuedBefore, versionsBefore, countedBefore)

	const blockID = "after-commit-answer"
	f.upload(t, issue.Key, "spec.md", "A primary document with an ask block.\n\n"+
		":::ask{#"+blockID+" urgency=\"med\" multiple=\"false\"}\nShould the pending edit stay?\n:::\n")
	must(t, f.documents.SettleIssueDocuments(t.Context(), issue.Key))
	drain(t, w, f)
	var asking struct{ Ask model.Ask }
	askID := textAt(t, f, `select id::text from asks where block_artifact_id=$1 and block_id=$2`, issue.PrimaryArtifactID, blockID)
	must(t, json.Unmarshal(f.request(t, http.MethodGet, "/api/v1/asks/"+askID, nil, http.StatusOK), &asking))
	if asking.Ask.ID != askID || asking.Ask.State != "open" || asking.Ask.BlockID == nil || *asking.Ask.BlockID != blockID {
		t.Fatalf("the document did not index the open block ask: %+v", asking.Ask)
	}
	markdown, _, err := f.documents.TextWithBlocks(t.Context(), issue.PrimaryArtifactID)
	must(t, err)
	queuedBefore = currentText(t, f, issue.Key)
	countedBefore = number(t, f, documentCount)
	versionsBefore = pendDocument(markdown + "\nText pending when the ask is answered.\n")
	var answered model.Ask
	must(t, json.Unmarshal(f.request(t, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
		"text": "Keep the pending edit.", "expected_edited_at": asking.Ask.EditedAt,
	}, http.StatusOK), &answered))
	if answered.ID != askID || answered.State != "answered" || answered.Answer == nil ||
		answered.Answer.Text == nil || *answered.Answer.Text != "Keep the pending edit." {
		t.Fatalf("the answer did not transition the pending document's ask: %+v", answered)
	}
	if n := number(t, f, `select count(*) from asks where id=$1 and state='answered' and answer->>'text'=$2`,
		askID, "Keep the pending edit."); n != 1 {
		t.Fatal("the answer transition was not persisted")
	}
	if n := number(t, f, `select count(*) from events where type='ask.answered' and payload->>'id'=$1`, askID); n != 1 {
		t.Fatalf("the answer wrote %d matching events, want 1", n)
	}
	answerXID := textAt(t, f, eventTransaction, "ask.answered", askID)
	if got, pending := number(t, f, versionCount, issue.PrimaryArtifactID), number(t, f, pendingCount, issue.PrimaryArtifactID); got != versionsBefore || pending != 1 {
		t.Fatalf("the API answer left %d versions and %d pending settlements, want %d and 1", got, pending, versionsBefore)
	}
	if n := number(t, f, `select count(*) from (`+upkeepRows+`) u where u.xmin::text=$1`, answerXID); n != 0 {
		t.Fatalf("the API answer wrote %d upkeep rows in its own transaction %s", n, answerXID)
	}
	requireQueue(t, f, issue.Key, queuedBefore)
	if n := number(t, f, documentCount); n != countedBefore {
		t.Fatalf("the API answer changed the document count to %d before settlement, want %d", n, countedBefore)
	}
	must(t, f.documents.SettleIssueDocuments(t.Context(), issue.Key))
	if n := number(t, f, pendingCount, issue.PrimaryArtifactID); n != 0 {
		t.Fatalf("the answered document still owes %d settlements, want 0", n)
	}
	settlementXID := textAt(t, f, `select xmin::text from artifact_versions where artifact_id=$1 order by number desc limit 1`, issue.PrimaryArtifactID)
	if settlementXID == answerXID {
		t.Fatalf("the deferred settlement reused the API answer's transaction %s", answerXID)
	}
	if n := number(t, f, `select count(*) from events where type='artifact.version' and payload->>'artifact_id'=$1::text
		and (payload->'version'->>'number')::int=(select max(number) from artifact_versions where artifact_id=$1::text::uuid)
		and xmin::text=$2`, issue.PrimaryArtifactID, settlementXID); n != 1 {
		t.Fatalf("the answered document's settlement wrote %d matching version events in transaction %s, want 1", n, settlementXID)
	}
	if text := currentText(t, f, issue.Key); !strings.Contains(text, "Text pending when the ask is answered.") ||
		!strings.Contains(text, `state="answered"`) || !strings.Contains(text, `answered_by="alice"`) {
		t.Fatalf("the settlement did not version both the pending edit and the answer: %q", text)
	}
	requireVersionUpkeep("the answered document's deferred settlement", settlementXID, queuedBefore, versionsBefore, countedBefore)
}

func TestTruncateReclassifiesIssuesFromSourceText(t *testing.T) {
	f := openFixture(t, true)
	f.api(t)
	w, _ := f.worker(t)
	must(t, w.Activate(t.Context()))
	issue := f.create(t, "Surviving title", "This spec will be truncated.")
	drain(t, w, f)
	exec(t, f.Pool, `update issues set created_at = '2020-01-01' where key = $1`, issue.Key)
	exec(t, f.Pool, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, pending_since)
		values ('issue', $1, 'Stored text is stale', 'stale', $2, 'model-from-vector', $3::text::vector, '2021-02-03')`,
		issue.Key, hash("Surviving title"), vector)
	exec(t, f.Pool, `update embedding_queue set dead = true, pending_since = '2022-03-04' where kind = 'issue' and id = $1`, issue.Key)
	exec(t, f.Pool, `truncate artifact_versions cascade`)
	var hasText, matched, dead bool
	var model, since string
	must(t, f.Pool.QueryRow(t.Context(), `select has_text, matched, dead, model, waited_since::date::text
		from search_upkeep_issues where key = $1`, issue.Key).Scan(&hasText, &matched, &dead, &model, &since))
	if !hasText || !matched || dead || model != "model-from-vector" || since != "2021-02-03" {
		t.Fatalf("class from the surviving source = (%t, %t, %t, %q, %q)", hasText, matched, dead, model, since)
	}
	drain(t, w, f)
	requireHeadCounts(t, f)
}

func requireHeadCounts(t *testing.T, f *fixture) {
	t.Helper()
	if difference := headCountDifferences(t, f); difference != 0 {
		t.Fatalf("head counts differ from their source in %d classes", difference)
	}
}

func headCountDifferences(t *testing.T, f *fixture) int {
	t.Helper()
	const source = `with input as (
		select i.key, i.created_at, issue_embedding_text(i.title, issue_embedding_spec(i.key)) as body from issues i
	), issue_rows as (
		select key, encode(sha256(convert_to(body, 'UTF8')), 'hex') as hash from input where body ~ '[^[:space:]]'
	), embeddings_items as (
		select 'issue'::text as kind, e.model, coalesce(e.embedding is not null and e.embedded_hash = i.hash, false) as matched,
			coalesce(q.dead, false) as dead
		from issue_rows i left join embeddings e on e.kind = 'issue' and e.id = i.key
		left join embedding_queue q on q.kind = 'issue' and q.id = i.key and q.content_hash = i.hash
		union all select coalesce(e.kind, q.kind), e.model,
			coalesce(e.embedding is not null and e.embedded_hash = coalesce(q.content_hash, e.content_hash), false), coalesce(q.dead, false)
		from embeddings e full join embedding_queue q using (kind, id)
		where coalesce(e.kind, q.kind) in ('comment_block', 'message_block', 'ask_part', 'document_block')
		and coalesce(q.text_snapshot, e.text_snapshot) ~ '[^[:space:]]'
	)
	select kind, case when matched then coalesce(model, '') else '' end as model, matched, dead, count(*) as items
	from embeddings_items group by 1, 2, 3, 4
	union all select 'document_version', '', false, false, count(*) from artifact_versions
	union all select 'result', '', false, false, count(*) from check_results
	union all select 'handoff', '', false, false, count(*) from handoffs
	union all select 'component', '', false, false, count(*) from components`
	return number(t, f, `select count(*) from search_upkeep_counts b full join (`+source+`) s
		using (kind, model, matched, dead) where coalesce(b.items, 0) <> coalesce(s.items, 0)`)
}

func (f *fixture) createComment(t *testing.T, key string) model.Comment {
	t.Helper()
	data := f.request(t, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "A comment with a window."}, http.StatusCreated)
	var comment model.Comment
	must(t, json.Unmarshal(data, &comment))
	if comment.ID == "" {
		t.Fatalf("the comment response has no id: %s", data)
	}
	return comment
}

func (f *fixture) countedWrites(t *testing.T, reimport func()) model.Issue {
	t.Helper()
	issue := f.create(t, "Count the mixed writes", "An initial specification.")
	f.title(t, issue.Key, "An edited issue in the mixed run")
	f.upload(t, issue.Key, "spec.md", "An updated primary document.")
	f.named(t, issue)
	const verification = ":::check{#k1 surface=\"cli\" run=\"go test\"}\nA check with a stored result.\n:::\n"
	f.upload(t, issue.Key, "verification.md", verification)
	data := f.request(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts",
		map[string]any{"name": "temporary.md", "content": ""}, http.StatusCreated)
	var upload struct{ Artifact model.Artifact }
	must(t, json.Unmarshal(data, &upload))
	f.request(t, http.MethodDelete, "/api/v1/artifacts/"+upload.Artifact.ID, nil, http.StatusNoContent)
	f.request(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/results", map[string]any{
		"check": "k1", "verdict": "pass", "commit": strings.Repeat("1", 40), "surface": "cli",
		"negative_control": "Dropped the counted write and saw the run fail.",
	}, http.StatusCreated)
	f.request(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/handoffs/implement", map[string]any{
		"actor": map[string]string{"kind": "session", "id": "fixture-worker"}, "body": `{"what":"A complete handoff"}`,
	}, http.StatusCreated)
	f.request(t, http.MethodPut, "/api/v2/projects/UP/architecture-sources/example/repo", map[string]string{"branch": "main"}, http.StatusOK)
	sync := func() {
		t.Helper()
		f.request(t, http.MethodPost, "/api/v2/projects/UP/architecture-syncs", map[string]any{"repos": []string{"example/repo"}}, http.StatusOK)
	}
	sync()
	if n := number(t, f, `select count(*) from components where project_key = 'UP' and title = 'Initial'`); n != 1 {
		t.Fatal("the first architecture sync did not project its component")
	}
	reimport()
	sync()
	if n := number(t, f, `select count(*) from components where project_key = 'UP' and title = 'Reimported'`); n != 1 {
		t.Fatal("the architecture reimport did not project its new component")
	}
	return issue
}

func serveArchitecture(t *testing.T, f *fixture) func() {
	t.Helper()
	var second atomic.Bool
	const repo = "/repos/example/repo"
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		sha, title := strings.Repeat("1", 40), "Initial"
		if second.Load() {
			sha, title = strings.Repeat("2", 40), "Reimported"
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET " + repo + "/installation":
			fmt.Fprint(w, `{"id":77,"permissions":{"contents":"read"}}`)
		case "POST /app/installations/77/access_tokens":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"token":"ghs_fixture","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
		case "GET " + repo:
			fmt.Fprint(w, `{}`)
		case "GET " + repo + "/git/ref/heads/main":
			fmt.Fprintf(w, `{"ref":"refs/heads/main","object":{"type":"commit","sha":%q}}`, sha)
		case "GET " + repo + "/commits/main":
			if r.Header.Get("Accept") == "application/vnd.github.sha" {
				fmt.Fprint(w, sha)
			} else {
				fmt.Fprintf(w, `{"sha":%q}`, sha)
			}
		case "GET " + repo + "/git/trees/" + sha + ":.dispatch":
			fmt.Fprintf(w, `{"sha":%q,"tree":[{"path":"architecture","mode":"040000","type":"tree","sha":%q}]}`, "dispatch-"+sha, "tree-"+sha)
		case "GET " + repo + "/git/trees/" + sha + ":" + architecture.SourceDir:
			fmt.Fprintf(w, `{"sha":%q,"tree":[{"path":"service.md","mode":"100644","type":"blob","sha":%q}]}`, "tree-"+sha, "blob-"+sha)
		case "GET " + repo + "/git/blobs/blob-" + sha:
			content := base64.StdEncoding.EncodeToString([]byte("---\ntitle: " + title + "\n---\nA component.\n"))
			fmt.Fprintf(w, `{"encoding":"base64","content":%q}`, content)
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	must(t, err)
	f.api(t, func(input *api.DepsInput) {
		input.GitHubAPIBase = base
		input.App = &auth.AppConfig{ClientID: "Iv1.test", PEM: string(pem.EncodeToMemory(&pem.Block{
			Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key),
		}))}
	})
	return func() { second.Store(true) }
}
