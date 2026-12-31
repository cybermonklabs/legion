//go:build testhooks

package legion_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const gapParagraph = "The browser's marked paragraph."
const gapBlock = "browser-gap-block"
const gapCommentMark = "gap-comment-mark"
const gapAskMark = "gap-ask-mark"
const gapUnsavedBlock = "browser-unsaved-block"
const gapUnsavedText = "Reworded and never saved."
const gapUnsavedCut = "The browser's marked"
const gapSummary = "The version queued behind the failed commit"

type gapOutcome struct {
	name, commitState string
}

func (o gapOutcome) roomFails() bool { return o.commitState == gapOutcomeUnknown }

const gapOutcomeUnknown = pgerrcode.DiskFull

var gapOutcomes = []gapOutcome{
	{name: "refused"},
	{name: "refused at COMMIT", commitState: pgerrcode.RaiseException},
	{name: "failed", commitState: gapOutcomeUnknown},
}

func requireGapRoom(t *testing.T, rig *refusedWriteRig, failed bool) {
	t.Helper()
	if !failed {
		rig.requireNoRoomFailed(t, "once PostgreSQL proved that nothing was stored")
	} else if rig.failedRooms() == "" {
		t.Error("the room did not fail, so the request queued behind no failed room")
	}
}

func holdGapRoom(t *testing.T, room string) (func(string), <-chan struct{}, func()) {
	t.Helper()
	reached, held := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	testcleanup.Add(t, release)
	var once sync.Once
	return func(name string) {
		if name == room {
			once.Do(func() { close(reached); <-held })
		}
	}, reached, release
}

func gapRequest(t *testing.T, issue, artifact, kind string) *http.Request {
	t.Helper()
	path := "/api/v1/issues/" + issue + "/" + kind + "s"
	var body any
	switch kind {
	case "comment":
		body = map[string]any{"body": "The queued comment remains readable.", "anchor": map[string]any{"artifact": artifact, "mark_id": gapCommentMark}}
	case "ask":
		body = map[string]any{"question": "Does the queued ask remain readable?", "anchor": map[string]any{"artifact": artifact, "mark_id": gapAskMark}}
	case "version":
		path = "/api/v1/artifacts/" + artifact + "/versions"
		body = map[string]any{"summary": gapSummary}
	default:
		t.Fatalf("unknown queued request %q", kind)
	}
	return apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, path, body, "", ""), apitest.BrokerTestPerson)
}

func gapMarkedParagraph(text string, id pmdoc.Attr[string]) (*pmdoc.Node, error) {
	paragraph, err := pmdoc.Parse(text + "\n")
	if err != nil {
		return nil, err
	}
	block := paragraph.Children[0]
	block.Attrs.BlockID = id
	block.Children[0].Marks = []pmdoc.Mark{
		{Type: string(docs.MarkComment), Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some(gapCommentMark), By: pmdoc.Some("user:alice")}}},
		{Type: string(docs.MarkAsk), Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some(gapAskMark), By: pmdoc.Some("user:alice")}}},
	}
	return block, nil
}

func typeGapParagraph(t *testing.T, rig *refusedWriteRig, peer *apitest.SyncedPeer, withID bool) {
	t.Helper()
	peer.Edit(t, func(tree *pmdoc.Node) error {
		id := pmdoc.Attr[string]{}
		if withID {
			id = pmdoc.Some(gapBlock)
		}
		block, err := gapMarkedParagraph(gapParagraph, id)
		if err != nil {
			return err
		}
		tree.Children = append(tree.Children, block)
		return nil
	})
	if !withID {
		peer.Barrier(t)
		return
	}
	testwait.Eventually(t, "the browser's edit to reach its held append", func() bool {
		figures := rig.documents.RoomFigures()
		return figures.PendingUpdates == 0 && figures.DurableAppends > 0
	})
}

func holdGapPersistence(t *testing.T, rig *refusedWriteRig, artifact string) func() {
	t.Helper()
	apitest.RunDocumentRoomSync(t, rig.Database, rig.documents)
	if err := rig.documents.HoldRoomPersistenceUntilFlush(artifact, time.Hour); err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(func() {
		payload, err := json.Marshal(map[string]string{"id": artifact, "s": "gap-test", "room": artifact, "kind": "flush"})
		if err != nil {
			t.Fatal(err)
		}
		apitest.SeedExec(t, rig.Database, "release the held browser append", `select pg_notify('dispatch_doc_query', $1)`, string(payload))
		testwait.Eventually(t, "the room query to release the browser append", func() bool {
			counters, err := rig.documents.RoomCounters(artifact)
			if err != nil {
				t.Fatal(err)
			}
			return counters.FlushReleasedHolds > 0
		})
	})
	testcleanup.Add(t, release)
	return release
}

func failGapCommit(t *testing.T, database *store.Store, artifact string, server serverIdentity, state string) {
	t.Helper()
	apitest.SeedExec(t, database, "create the failed backend control", `create table gap_failed_backend (pid integer primary key)`)
	apitest.SeedExec(t, database, "install the deferred commit failure", `
		create function fail_gap_commit() returns trigger language plpgsql as $$
		begin
			if new.artifact_id::text = TG_ARGV[0]
				and (TG_ARGV[2] <> '' and right(current_setting('application_name'), 36) = TG_ARGV[2]
					or exists (select from gap_failed_backend where pid = pg_backend_pid())) then
				raise exception 'the served gap test fails this commit' using errcode = TG_ARGV[1];
			end if;
			return new;
		end $$`)
	apitest.SeedExec(t, database, "arm the deferred commit failure", fmt.Sprintf(`
		create constraint trigger fail_gap_commit after insert on doc_updates
		deferrable initially deferred for each row execute function fail_gap_commit('%s', '%s', '%s')`, artifact, state, server))
}

func gapStoredTreeAt(t *testing.T, database *store.Store, artifact string, head int64) *pmdoc.Node {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select update from doc_updates where artifact_id = $1 and version <= $2 order by version`, artifact, head)
	if err != nil {
		t.Fatal(err)
	}
	updates, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatal(err)
	}
	document := crdt.New()
	for _, update := range updates {
		if err := crdt.ApplyUpdateV1(document, update, nil); err != nil {
			t.Fatal(err)
		}
	}
	return documentTree(t, document)
}

func gapIDs(tree *pmdoc.Node) map[string]bool {
	ids := map[string]bool{}
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if id := node.ID(); id != "" {
			ids[id] = true
		}
		return true
	})
	return ids
}

func requireGapRecords(t *testing.T, rig *refusedWriteRig, issue, artifact, kind string, answer *httptest.ResponseRecorder) {
	t.Helper()
	stored := apitest.LoadStoredDocument(t, rig.Database, artifact)
	text := apitest.RenderDocument(t, stored)
	if !strings.Contains(text, "Stored before the commit.") || strings.Contains(text, "Only the failed live write.") {
		t.Errorf("stored document reads %q, want the original text and none of the failed live write", text)
	}
	ids := gapIDs(documentTree(t, stored))
	for _, table := range []string{"comments", "asks"} {
		rows, err := rig.Database.Pool.Query(context.Background(), `select id::text, anchor from `+table+` where issue_key = $1 and anchor is not null`, issue)
		if err != nil {
			t.Fatal(err)
		}
		type anchoredRow struct {
			id     string
			anchor []byte
		}
		records, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (anchoredRow, error) {
			var record anchoredRow
			err := row.Scan(&record.id, &record.anchor)
			return record, err
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, record := range records {
			var anchor model.Anchor
			if err := json.Unmarshal(record.anchor, &anchor); err != nil {
				t.Fatal(err)
			}
			if anchor.Quote != gapParagraph {
				t.Errorf("stored %s quote=%q, want %q", table, anchor.Quote, gapParagraph)
			}
			var head int64
			if err := rig.Database.Pool.QueryRow(context.Background(), `select coalesce(doc_update_version, 0) from artifact_versions where artifact_id=$1 and number=$2`, artifact, anchor.Version).Scan(&head); err != nil {
				t.Fatal(err)
			}
			historyIDs := gapIDs(gapStoredTreeAt(t, rig.Database, artifact, head))
			if anchor.BlockID != nil && (!ids[*anchor.BlockID] || !historyIDs[*anchor.BlockID]) {
				t.Errorf("STORED_UNSTORED_ID %s %s stores block %q absent from stored history at update %d", table, record.id, *anchor.BlockID, head)
			}
			read := rig.AsPerson(t, http.MethodGet, "/api/v1/"+table+"/"+record.id, nil)
			if read.Code != http.StatusOK || !strings.Contains(read.Body.String(), "queued") {
				t.Errorf("read stored %s %s: status=%d body=%s", table, record.id, read.Code, read.Body.String())
			}
			t.Logf("stored %s %s anchor=%s", table, record.id, record.anchor)
		}
		if kind+"s" == table && answer.Code == http.StatusCreated && len(records) != 1 {
			t.Errorf("created %s has %d stored rows, want one", kind, len(records))
		}
		if answer.Code == http.StatusServiceUnavailable && len(records) != 0 {
			t.Errorf("refused %s left %d stored %s rows", kind, len(records), table)
		}
	}
	links, err := rig.Database.Pool.Query(context.Background(), `
		select e.from_kind, e.from_id, e.to_id
		from graph_edges e join artifacts a on split_part(e.to_id, '#', 1) = a.ref_key
		where e.to_kind = 'block' and a.id = $1`, artifact)
	if err != nil {
		t.Fatal(err)
	}
	type blockLink struct{ kind, from, to string }
	blockLinks, err := pgx.CollectRows(links, func(row pgx.CollectableRow) (blockLink, error) {
		var link blockLink
		err := row.Scan(&link.kind, &link.from, &link.to)
		return link, err
	})
	if err != nil {
		t.Fatal(err)
	}
	blocks, err := rig.Database.Pool.Query(context.Background(), `select block_id, changed_version from document_blocks where artifact_id = $1`, artifact)
	if err != nil {
		t.Fatal(err)
	}
	type indexedBlock struct {
		id      string
		version int
	}
	blockIDs, err := pgx.CollectRows(blocks, func(row pgx.CollectableRow) (indexedBlock, error) {
		var block indexedBlock
		err := row.Scan(&block.id, &block.version)
		return block, err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, block := range blockIDs {
		if !ids[block.id] {
			t.Errorf("STORED_UNSTORED_ID version %d indexes block %q absent from stored document", block.version, block.id)
		}
	}
	for _, link := range blockLinks {
		_, block, _ := strings.Cut(link.to, "#")
		if !ids[block] {
			t.Errorf("STORED_UNSTORED_ID link %s %s names block %q absent from stored document", link.kind, link.from, block)
		}
	}
	rows, err := rig.Database.Pool.Query(context.Background(), `select number, markdown, summary, coalesce(doc_update_version, 0) from artifact_versions where artifact_id = $1 order by number`, artifact)
	if err != nil {
		t.Fatal(err)
	}
	type versionRow struct {
		number   int
		markdown string
		summary  *string
		head     int64
	}
	versions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (versionRow, error) {
		var version versionRow
		err := row.Scan(&version.number, &version.markdown, &version.summary, &version.head)
		return version, err
	})
	if err != nil {
		t.Fatal(err)
	}
	named := 0
	for _, version := range versions {
		if version.summary == nil || *version.summary != gapSummary {
			continue
		}
		named++
		historyIDs := gapIDs(gapStoredTreeAt(t, rig.Database, artifact, version.head))
		minted := 0
		const mintedPrefix = "gap-test-minted-"
		tree, err := pmdoc.ParseWithBlockIDs(version.markdown, func() string {
			minted++
			return fmt.Sprintf("%s%d", mintedPrefix, minted)
		})
		if err != nil {
			t.Fatal(err)
		}
		for id := range gapIDs(tree) {
			if !strings.HasPrefix(id, mintedPrefix) && !historyIDs[id] {
				t.Errorf("STORED_UNSTORED_ID version %d stores block %q absent from stored history at update %d", version.number, id, version.head)
			}
		}
		read := rig.AsPerson(t, http.MethodGet, fmt.Sprintf("/api/v1/artifacts/%s/versions/%d", artifact, version.number), nil)
		if read.Code != http.StatusOK || !strings.Contains(read.Body.String(), "Stored before the commit.") {
			t.Errorf("read stored version %d: status=%d body=%s", version.number, read.Code, read.Body.String())
		}
		t.Logf("stored version %d markdown=%q", version.number, version.markdown)
	}
	if kind == "version" && answer.Code == http.StatusCreated && named != 1 {
		t.Errorf("created named version has %d stored rows, want one", named)
	}
	if answer.Code == http.StatusServiceUnavailable && named != 0 {
		t.Errorf("refused %s left %d stored named versions", kind, named)
	}
	t.Logf("queued %s answered %d %s; stored document=%q", kind, answer.Code, answer.Body.String(), text)
}

func TestServedRequestsQueuedBehindAFailedLiveWriteKeepStoredBlockIDs(t *testing.T) {
	t.Parallel()
	for _, outcome := range gapOutcomes {
		for _, kind := range []string{"comment", "ask", "version"} {
			t.Run(outcome.name+"/"+kind, func(t *testing.T) {
				rig := newRefusedWriteRig(t)
				issue := rig.issues[fenceTestProject]
				artifact := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue, "gap.md", "Stored before the commit.\n").Artifact.ID
				afterHook, atFailure, resumeFailure := holdGapRoom(t, artifact)
				evictionHook, _, reload := holdGapRoom(t, artifact)
				rig.documents.AfterCommitFailedForTest(afterHook)
				rig.documents.BeforeFailedEvictionForTest(evictionHook)
				peer := apitest.ConnectBrowserPeer(t, rig.documents, artifact)
				testcleanup.Add(t, peer.Close)
				releasePersistence := holdGapPersistence(t, rig, artifact)
				typeGapParagraph(t, rig, peer, true)
				writer, writerBackend := rig.oneConnectionServer(t)
				waiting, waitingBackend := rig.oneConnectionServer(t)
				if outcome.commitState != "" {
					failGapCommit(t, rig.Database, artifact, writerBackend, outcome.commitState)
				}
				if err := rig.documents.ArmLiveWritePause(artifact, docs.PauseAfterFirstAppend); err != nil {
					t.Fatal(err)
				}
				releaseWrite := sync.OnceFunc(func() { _, _ = rig.documents.ReleaseLiveWritePause(artifact, docs.PauseAfterFirstAppend) })
				testcleanup.Add(t, releaseWrite)
				ended := writerBackend.pid(t, rig.Database)
				apitest.SeedExec(t, rig.Database, "end the writer's backend", `select pg_terminate_backend($1)`, int32(ended))
				t.Logf("PROBE ended backend %d", ended)
				failed := sentThrough(writer, rig.daemonWrite(t, http.MethodPost, "/api/v1/artifacts/"+artifact+"/edits", 2, map[string]any{
					"ops":   []model.EditOp{{Op: "insert", Markdown: "Only the failed live write.", After: "Stored before the commit."}},
					"actor": apitest.DaemonSessionOf(fenceTestProject),
				}))
				if err := rig.documents.AwaitLiveWriteParked(testwait.Context(t), artifact, docs.PauseAfterFirstAppend); err != nil {
					t.Fatal(err)
				}
				queued := sentThrough(waiting, gapRequest(t, issue, artifact, kind))
				awaitFenceLockWait(t, rig.Database, waitingBackend, store.OwnerLockNamespace, "the queued "+kind, queued)
				if outcome.commitState == "" {
					requireFenceAnswer(t, "raise before the live write's commit", rig.Serve(rig.raiseBy(t, fenceTestProject, 3)), fenceTestProject, 3)
				}
				releaseWrite()
				testwait.Receive(t, "the failed live write to release its room state", atFailure)
				answer := gapResumeRequest(t, rig, artifact, waitingBackend, queued, resumeFailure, true, nil)
				writeAnswer := testwait.Receive(t, "the failed live write", failed)
				if outcome.commitState == "" {
					requireFenceRefusal(t, "the live write", writeAnswer, http.StatusConflict, contracts.StaleEpochCode, "")
				} else if writeAnswer.Code < 500 {
					t.Errorf("failed live write: status=%d body=%s", writeAnswer.Code, writeAnswer.Body.String())
				}
				requireGapRoom(t, rig, outcome.roomFails())
				requireGapRecords(t, rig, issue, artifact, kind, answer)
				releasePersistence()
				reload()
			})
		}
	}
}

func TestServedRequestsQueuedBehindAFailedSettlementKeepStoredBlockIDs(t *testing.T) {
	t.Parallel()
	for _, outcome := range gapOutcomes {
		for _, kind := range []string{"comment", "ask", "version"} {
			t.Run(outcome.name+"/"+kind, func(t *testing.T) {
				rig := newRefusedWriteRig(t)
				issue := rig.issues[fenceTestProject]
				artifact := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue, "gap.md", "Stored before the commit.\n").Artifact.ID
				peer := apitest.ConnectBrowserPeer(t, rig.documents, artifact)
				testcleanup.Add(t, peer.Close)
				before := rig.history(t, artifact, issue)
				typeGapParagraph(t, rig, peer, false)
				rig.awaitStored(t, artifact, issue, before, "the marked paragraph without its block id")
				if repairs := pmdoc.BlockIDRepairCount(documentTree(t, apitest.LoadStoredDocument(t, rig.Database, artifact))); repairs == 0 {
					t.Fatal("the stored document needs no block id, so the settlement cannot leave an unstored id")
				}
				if outcome.commitState != "" {
					failGapCommit(t, rig.Database, artifact, "", outcome.commitState)
				}
				afterHook, atFailure, resumeFailure := holdGapRoom(t, artifact)
				evictionHook, _, reload := holdGapRoom(t, artifact)
				rig.documents.AfterCommitFailedForTest(afterHook)
				rig.documents.BeforeFailedEvictionForTest(evictionHook)
				testserver.AwaitBackgroundWrites(t, rig.Served)
				rig.watched.Store(&artifact)
				failed := rig.sent(rig.closeAt(t, issue, 2))
				testwait.Receive(t, "the close settlement to queue its version", rig.atVersion)
				waiting, waitingBackend := rig.oneConnectionServer(t)
				queued := sentThrough(waiting, gapRequest(t, issue, artifact, kind))
				awaitFenceLockWait(t, rig.Database, waitingBackend, store.OwnerLockNamespace, "the queued "+kind, queued)
				if outcome.commitState != "" {
					apitest.SeedExec(t, rig.Database, "select the failed settlement backend", `insert into gap_failed_backend select unnest(pg_blocking_pids($1))`, waitingBackend.pid(t, rig.Database))
				} else {
					requireFenceAnswer(t, "raise before the settlement's commit", rig.Serve(rig.raiseBy(t, fenceTestProject, 3)), fenceTestProject, 3)
				}
				rig.resume()
				testwait.Receive(t, "the failed settlement to release its room state", atFailure)
				answer := gapResumeRequest(t, rig, artifact, waitingBackend, queued, resumeFailure, false, nil)
				writeAnswer := testwait.Receive(t, "the failed close", failed)
				if outcome.commitState == "" {
					requireFenceRefusal(t, "the close", writeAnswer, http.StatusConflict, contracts.StaleEpochCode, "")
				} else if writeAnswer.Code != http.StatusOK {
					t.Errorf("close after the failed settlement: status=%d body=%s", writeAnswer.Code, writeAnswer.Body.String())
				}
				requireGapRoom(t, rig, true)
				requireGapRecords(t, rig, issue, artifact, kind, answer)
				reload()
			})
		}
	}
}

func holdTriggerLock(t *testing.T, database *store.Store, number int) func() {
	t.Helper()
	holder, err := database.Pool.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	const namespace = 7307
	if _, err := holder.Exec(context.Background(), `select pg_advisory_lock($1, $2)`, namespace, number); err != nil {
		holder.Release()
		t.Fatal(err)
	}
	release := sync.OnceFunc(func() {
		_, _ = holder.Exec(context.Background(), `select pg_advisory_unlock($1, $2)`, namespace, number)
		holder.Release()
	})
	testcleanup.Add(t, release)
	return release
}

func holdGapInsert(t *testing.T, database *store.Store, artifact string, server serverIdentity) func() {
	t.Helper()
	release := holdTriggerLock(t, database, 1)
	apitest.SeedExec(t, database, "install the insert hold", `
		create function hold_gap_insert() returns trigger language plpgsql as $$
		begin
			if new.artifact_id::text = TG_ARGV[0] and TG_ARGV[1] in ('', right(current_setting('application_name'), 36)) then
				perform pg_advisory_xact_lock(7307, 1);
			end if;
			return new;
		end $$`)
	apitest.SeedExec(t, database, "arm the insert hold", fmt.Sprintf(`
		create trigger hold_gap_insert before insert on doc_updates
		for each row execute function hold_gap_insert('%s', '%s')`, artifact, server))
	return release
}

func gapAnswerPastDrop(t *testing.T, rig *refusedWriteRig, artifact string, queued <-chan *httptest.ResponseRecorder, resume, dropEdit func()) *httptest.ResponseRecorder {
	t.Helper()
	hook, read, flush := holdGapRoom(t, artifact)
	rig.documents.OnReadPointDrainForTest(hook)
	resume()
	select {
	case answered := <-queued:
		return answered
	case <-read:
	case <-testwait.Context(t).Done():
		t.Fatal("the queued request neither answered nor read the document")
	}
	rig.documents.OnReadPointDrainForTest(nil)
	dropEdit()
	t.Log("the browser's edit was dropped between the queued request's read and its flush")
	flush()
	return testwait.Receive(t, "the queued request", queued)
}

func awaitGapDrop(t *testing.T, rig *refusedWriteRig) {
	t.Helper()
	testwait.Eventually(t, "the failed room to drop the browser's edit", func() bool {
		return rig.documents.RoomFigures().DurableAppends == 0
	})
}

func gapResumeRequest(t *testing.T, rig *refusedWriteRig, artifact string, waiter fenceBackend, queued <-chan *httptest.ResponseRecorder, resume func(), live bool, dropEdit func()) *httptest.ResponseRecorder {
	t.Helper()
	var answered *httptest.ResponseRecorder
	testwait.Eventually(t, "the queued request to answer or reach the failed commit's barrier", func() bool {
		select {
		case answered = <-queued:
			return true
		default:
		}
		var holds bool
		if err := rig.Database.Pool.QueryRow(context.Background(), `
			select exists(select from pg_locks where pid=$1 and granted and locktype='advisory'
				and classid=$2::integer::oid and objsubid=2
				and database=(select oid from pg_database where datname=current_database()))
			and ($3 or exists(select from pg_stat_activity where pid=$1 and datname=current_database()
				and state='idle in transaction' and query like '%select h.latest, h.oldest%'))`,
			waiter.pid(t, rig.Database), store.OwnerLockNamespace, live).Scan(&holds); err != nil {
			t.Fatal(err)
		}
		return holds
	})
	if answered == nil && dropEdit != nil {
		answered = gapAnswerPastDrop(t, rig, artifact, queued, resume, dropEdit)
	}
	resume()
	if answered == nil {
		answered = testwait.Receive(t, "the queued request", queued)
	}
	if answered.Code != http.StatusServiceUnavailable && answered.Code != http.StatusCreated {
		t.Errorf("queued request: status=%d body=%s", answered.Code, answered.Body.String())
	}
	return answered
}

func TestServedRequestsQueuedBehindAFailedBrowserFlushKeepStoredBlockIDs(t *testing.T) {
	t.Parallel()
	for _, outcome := range gapOutcomes {
		for _, kind := range []string{"comment", "ask", "version"} {
			t.Run(outcome.name+"/"+kind, func(t *testing.T) {
				rig := newRefusedWriteRig(t)
				issue := rig.issues[fenceTestProject]
				artifact := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue, "gap.md", "Stored before the commit.\n").Artifact.ID
				afterHook, atFailure, resumeFailure := holdGapRoom(t, artifact)
				evictionHook, _, reload := holdGapRoom(t, artifact)
				rig.documents.AfterCommitFailedForTest(afterHook)
				rig.documents.BeforeFailedEvictionForTest(evictionHook)
				peer := apitest.ConnectBrowserPeer(t, rig.documents, artifact)
				testcleanup.Add(t, peer.Close)
				releasePersistence := holdGapPersistence(t, rig, artifact)
				typeGapParagraph(t, rig, peer, true)
				writer, writerBackend := rig.oneConnectionServer(t)
				waiting, waitingBackend := rig.oneConnectionServer(t)
				if outcome.commitState != "" {
					failGapCommit(t, rig.Database, artifact, writerBackend, outcome.commitState)
				}
				release := holdGapInsert(t, rig.Database, artifact, writerBackend)
				ended := writerBackend.pid(t, rig.Database)
				apitest.SeedExec(t, rig.Database, "end the writer's backend", `select pg_terminate_backend($1)`, int32(ended))
				t.Logf("PROBE ended backend %d", ended)
				failed := sentThrough(writer, rig.daemonWrite(t, http.MethodPost, "/api/v1/artifacts/"+artifact+"/versions", 2, map[string]any{
					"summary": "The version whose commit fails", "actor": apitest.DaemonSessionOf(fenceTestProject),
				}))
				awaitFenceLockWait(t, rig.Database, writerBackend, 7307, "the version flushing the browser's edit", failed)
				queued := sentThrough(waiting, gapRequest(t, issue, artifact, kind))
				awaitFenceLockWait(t, rig.Database, waitingBackend, store.OwnerLockNamespace, "the queued "+kind, queued)
				if outcome.commitState == "" {
					requireFenceAnswer(t, "raise before the browser flush's commit", rig.Serve(rig.raiseBy(t, fenceTestProject, 3)), fenceTestProject, 3)
				}
				release()
				testwait.Receive(t, "the failed browser flush to release its room state", atFailure)
				var dropEdit func()
				if outcome.roomFails() {
					dropEdit = func() {
						releasePersistence()
						awaitGapDrop(t, rig)
					}
				}
				answer := gapResumeRequest(t, rig, artifact, waitingBackend, queued, resumeFailure, false, dropEdit)
				writeAnswer := testwait.Receive(t, "the failed browser flush", failed)
				if outcome.commitState == "" {
					requireFenceRefusal(t, "the browser flush", writeAnswer, http.StatusConflict, contracts.StaleEpochCode, "")
				} else if writeAnswer.Code < 500 {
					t.Errorf("failed browser flush: status=%d body=%s", writeAnswer.Code, writeAnswer.Body.String())
				}
				requireGapRoom(t, rig, outcome.roomFails())
				requireGapRecords(t, rig, issue, artifact, kind, answer)
				releasePersistence()
				reload()
			})
		}
	}
}

func holdFailingGapSave(t *testing.T, rig *refusedWriteRig, artifact string, edit func()) (uint32, func()) {
	t.Helper()
	failGapCommit(t, rig.Database, artifact, "", gapOutcomeUnknown)
	commit := holdGapInsert(t, rig.Database, artifact, "")
	edit()
	save := testwait.Until(t, "the browser's save to hold the document's lock", func() (uint32, bool) {
		var pid uint32
		if err := rig.Database.Pool.QueryRow(context.Background(), `
			select coalesce(min(pid), 0) from pg_locks
			where locktype = 'advisory' and not granted and classid = 7307 and objsubid = 2
				and database = (select oid from pg_database where datname = current_database())`).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		return pid, pid != 0
	})
	apitest.SeedExec(t, rig.Database, "select the browser save's backend", `insert into gap_failed_backend values ($1)`, save)
	return save, commit
}

func TestServedRequestsThatWaitForAFailedBrowserSaveKeepStoredBlockIDs(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"comment", "ask", "version"} {
		t.Run(kind, func(t *testing.T) {
			rig := newRefusedWriteRig(t)
			issue := rig.issues[fenceTestProject]
			artifact := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue, "gap.md", "Stored before the commit.\n").Artifact.ID
			evictionHook, _, reload := holdGapRoom(t, artifact)
			rig.documents.BeforeFailedEvictionForTest(evictionHook)
			peer := apitest.ConnectBrowserPeer(t, rig.documents, artifact)
			testcleanup.Add(t, peer.Close)
			save, commit := holdFailingGapSave(t, rig, artifact, func() { typeGapParagraph(t, rig, peer, true) })
			waiting, waitingBackend := rig.oneConnectionServer(t)
			queued := sentThrough(waiting, gapRequest(t, issue, artifact, kind))
			testwait.UntilBeforeAnswer(t, "the browser's save to block the request", "the queued "+kind, queued, func() (bool, bool) {
				var blocked bool
				if err := rig.Database.Pool.QueryRow(context.Background(), `select $1 = any(pg_blocking_pids($2))`, save, waitingBackend.pid(t, rig.Database)).Scan(&blocked); err != nil {
					t.Fatal(err)
				}
				return blocked, blocked
			})
			answer := gapAnswerPastDrop(t, rig, artifact, queued, commit, func() { awaitGapDrop(t, rig) })
			if answer.Code != http.StatusServiceUnavailable {
				t.Errorf("%s behind the failed browser save: status=%d body=%s", kind, answer.Code, answer.Body.String())
			}
			requireGapRecords(t, rig, issue, artifact, kind, answer)
			reload()
		})
	}
}

type gapJoinDocs struct {
	docs.API
	beforeJoin func(room string)
}

func (d gapJoinDocs) JoinMark(ctx context.Context, artifactID string, kind docs.MarkKind, id string, verified docs.Anchored) (docs.Anchored, error) {
	d.beforeJoin(artifactID)
	return d.API.JoinMark(ctx, artifactID, kind, id, verified)
}

func gapAnswerJoinedAfterDrop(t *testing.T, rig *refusedWriteRig, issue, artifact, kind string, commit func()) *httptest.ResponseRecorder {
	t.Helper()
	beforeJoin, read, join := holdGapRoom(t, artifact)
	deps := rig.Deps
	deps.Docs = gapJoinDocs{API: rig.documents, beforeJoin: beforeJoin}
	paused, _ := rig.oneConnectionServerOn(t, deps)
	queued := sentThrough(paused, gapRequest(t, issue, artifact, kind))
	testwait.UntilBeforeAnswer(t, "the request to read its mark in the open document", "the "+kind, queued, func() (bool, bool) {
		select {
		case <-read:
			return true, true
		default:
			return false, false
		}
	})
	commit()
	testwait.Eventually(t, "the failed room to close completely", func() bool {
		return rig.failedRooms() != "" && !slices.Contains(rig.documents.ResidentRooms(), artifact)
	})
	if err := rig.documents.IdleForTest(testwait.Context(t)); err != nil {
		t.Fatalf("the failed room's work did not end: %v", err)
	}
	join()
	return testwait.Receive(t, "the "+kind, queued)
}

func TestServedAnchorsReadBeforeAFailedSaveClosesTheRoomKeepStoredBlockIDs(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"comment", "ask"} {
		t.Run(kind, func(t *testing.T) {
			rig := newRefusedWriteRig(t)
			issue := rig.issues[fenceTestProject]
			artifact := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue, "gap.md", "Stored before the commit.\n").Artifact.ID
			peer := apitest.ConnectBrowserPeer(t, rig.documents, artifact)
			testcleanup.Add(t, peer.Close)
			_, commit := holdFailingGapSave(t, rig, artifact, func() { typeGapParagraph(t, rig, peer, true) })
			answer := gapAnswerJoinedAfterDrop(t, rig, issue, artifact, kind, commit)
			if answer.Code != http.StatusServiceUnavailable {
				t.Errorf("%s on a mark that no save stored: status=%d body=%s", kind, answer.Code, answer.Body.String())
			}
			requireGapRecords(t, rig, issue, artifact, kind, answer)
		})
	}
}

func TestServedAnchorsOnAStoredMarkThatAFailedSaveChangedKeepWhatIsStored(t *testing.T) {
	t.Parallel()
	replaceLast := func(tree *pmdoc.Node, blocks ...*pmdoc.Node) {
		tree.Children = append(tree.Children[:len(tree.Children)-1], blocks...)
	}
	for _, change := range []struct {
		name string
		edit func(*pmdoc.Node) error
	}{
		{"moved to a new block", func(tree *pmdoc.Node) error {
			left, err := pmdoc.Parse("What stays in the first block.\n")
			if err != nil {
				return err
			}
			left.Children[0].Attrs.BlockID = pmdoc.Some(gapBlock)
			moved, err := gapMarkedParagraph(gapParagraph, pmdoc.Some(gapUnsavedBlock))
			if err != nil {
				return err
			}
			replaceLast(tree, left.Children[0], moved)
			return nil
		}},
		{"reworded", func(tree *pmdoc.Node) error {
			reworded, err := gapMarkedParagraph(gapUnsavedText, pmdoc.Some(gapBlock))
			if err != nil {
				return err
			}
			replaceLast(tree, reworded)
			return nil
		}},
		{"shortened by a deletion alone", func(tree *pmdoc.Node) error {
			text := tree.Children[len(tree.Children)-1].Children[0]
			if text.Text != gapParagraph {
				return fmt.Errorf("the marked text is %q, want %q", text.Text, gapParagraph)
			}
			text.Text = gapUnsavedCut
			return nil
		}},
	} {
		for _, kind := range []string{"comment", "ask"} {
			t.Run(change.name+"/"+kind, func(t *testing.T) {
				rig := newRefusedWriteRig(t)
				issue := rig.issues[fenceTestProject]
				artifact := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue, "gap.md", "Stored before the commit.\n").Artifact.ID
				peer := apitest.ConnectBrowserPeer(t, rig.documents, artifact)
				testcleanup.Add(t, peer.Close)
				peer.Edit(t, func(tree *pmdoc.Node) error {
					block, err := gapMarkedParagraph(gapParagraph, pmdoc.Some(gapBlock))
					if err != nil {
						return err
					}
					tree.Children = append(tree.Children, block)
					return nil
				})
				stored := func() map[string]bool {
					return gapIDs(documentTree(t, apitest.LoadStoredDocument(t, rig.Database, artifact)))
				}
				testwait.Eventually(t, "the marked paragraph to be stored", func() bool {
					return stored()[gapBlock] && rig.documents.RoomFigures().DurableAppends == 0
				})
				_, commit := holdFailingGapSave(t, rig, artifact, func() { peer.Edit(t, change.edit) })
				markKind, mark := docs.MarkComment, gapCommentMark
				if kind == "ask" {
					markKind, mark = docs.MarkAsk, gapAskMark
				}
				open, err := rig.documents.VerifyMark(testwait.Context(t), artifact, markKind, mark)
				if err != nil {
					t.Fatal(err)
				}
				if open.Quote == gapParagraph && open.BlockID == gapBlock {
					t.Fatal("the open document reads as the stored one, so the case proves nothing")
				}
				answer := gapAnswerJoinedAfterDrop(t, rig, issue, artifact, kind, commit)
				if answer.Code != http.StatusCreated {
					t.Fatalf("%s on a stored mark: status=%d body=%s", kind, answer.Code, answer.Body.String())
				}
				if ids := stored(); ids[gapUnsavedBlock] || !ids[gapBlock] {
					t.Fatalf("the stored block ids are %v, so the save did not fail", ids)
				}
				requireGapRecords(t, rig, issue, artifact, kind, answer)
				var raw []byte
				if err := rig.Database.Pool.QueryRow(context.Background(), `select anchor from `+kind+`s where issue_key = $1 and anchor is not null`, issue).Scan(&raw); err != nil {
					t.Fatal(err)
				}
				var anchor model.Anchor
				if err := json.Unmarshal(raw, &anchor); err != nil {
					t.Fatal(err)
				}
				if anchor.BlockID == nil || *anchor.BlockID != gapBlock || anchor.Quote != gapParagraph {
					t.Errorf("the %s is on %s, want block %q and quote %q", kind, raw, gapBlock, gapParagraph)
				}
				var refreshed int
				if err := rig.Database.Pool.QueryRow(context.Background(), `select count(*) from events where type = $1`, kind+".anchor_refreshed").Scan(&refreshed); err != nil {
					t.Fatal(err)
				}
				if refreshed != 0 {
					t.Errorf("the %s's anchor was refreshed %d times, want none: the change it read was never saved", kind, refreshed)
				}
			})
		}
	}
}

func TestServedAnchorsOnAnUnsavedMarkBehindTheStoredHeadSucceedOnceTheRoomCatchesUp(t *testing.T) {
	t.Parallel()
	const written = "Written through another process."
	for _, kind := range []string{"comment", "ask"} {
		t.Run(kind, func(t *testing.T) {
			rig := newRefusedWriteRig(t)
			issue := rig.issues[fenceTestProject]
			artifact := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue, "gap.md", "Stored before the commit.\n").Artifact.ID
			peer := apitest.ConnectBrowserPeer(t, rig.documents, artifact)
			testcleanup.Add(t, peer.Close)
			if err := rig.documents.HoldRoomPersistenceUntilFlush(artifact, time.Hour); err != nil {
				t.Fatal(err)
			}
			typeGapParagraph(t, rig, peer, true)
			elsewhere := docs.New(docs.Deps{Store: rig.Database, Settle: time.Hour})
			testcleanup.Add(t, func() {
				if err := docstest.Shutdown(t, testwait.Context(t), elsewhere); err != nil {
					t.Errorf("shut the other process's document service down: %v", err)
				}
			})
			deps := rig.Deps
			deps.Docs = elsewhere
			other, _ := rig.oneConnectionServerOn(t, deps)
			edited := testwait.Receive(t, "the other process's edit", sentThrough(other, apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, "/api/v1/artifacts/"+artifact+"/edits", map[string]any{
				"ops": []map[string]any{{"op": "insert", "after": "Stored before the commit.", "markdown": written}},
			}, "", ""), apitest.BrokerTestPerson)))
			if edited.Code != http.StatusOK {
				t.Fatalf("the other process's edit: status=%d body=%s", edited.Code, edited.Body.String())
			}
			send := func() *httptest.ResponseRecorder {
				request := gapRequest(t, issue, artifact, kind)
				request.Header.Set("Idempotency-Key", "an-unsaved-mark-behind-the-head-"+kind)
				return rig.Serve(request)
			}

			early := send()
			if early.Code != http.StatusServiceUnavailable {
				t.Errorf("%s on a mark that no save stored yet: status=%d body=%s", kind, early.Code, early.Body.String())
			}
			requireGapRecords(t, rig, issue, artifact, kind, early)

			apitest.RunDocumentRoomSync(t, rig.Database, rig.documents)
			if err := rig.documents.ReleaseRoomPersistenceHold(artifact); err != nil {
				t.Fatal(err)
			}
			testwait.Eventually(t, "the room to save the browser's paragraph and to take the other process's edit", func() bool {
				return rig.documents.RoomFigures().DurableAppends == 0 && strings.Contains(rig.liveText(t, artifact), written)
			})
			repeat := send()
			if repeat.Code != http.StatusCreated {
				t.Errorf("the same %s under the same key once the room has caught up: status=%d body=%s", kind, repeat.Code, repeat.Body.String())
			}
			requireGapRecords(t, rig, issue, artifact, kind, repeat)
			rig.requireNoRoomFailed(t, "after both requests")
		})
	}
}
