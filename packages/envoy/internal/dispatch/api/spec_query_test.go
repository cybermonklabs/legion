package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specquery"
	"github.com/sjawhar/envoy/internal/testwait"
)

func takeSpecSnapshot(t *testing.T, r settleRig) specquery.Snap {
	t.Helper()
	ctx := t.Context()
	tx, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	snap, err := specquery.Snapshot(ctx, tx, r.issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return snap
}

func TestAStoredSnapshotNeverChanges(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	source := conversationSource(t, r, true)
	node := createConversationNode(t, r, r.asAlice, requirementFrom(source)).Nodes[0]
	before := takeSpecSnapshot(t, r)
	if before.Revision < 1 || len(before.Record) == 0 || before.Digest != specquery.Digest(before.Record) || !bytes.Contains(before.Record, []byte("Retain ten rows after reload")) {
		t.Fatalf("missing settled record: %+v", before)
	}
	same := takeSpecSnapshot(t, r)
	if same.Revision != before.Revision || !same.TakenAt.Equal(before.TakenAt) || !bytes.Equal(same.Payload, before.Payload) {
		t.Fatal("taking the snapshot twice replaced it")
	}
	createConversationNode(t, r, r.asFirst, requirementFrom(source))
	proposal := takeSpecSnapshot(t, r)
	if proposal.Revision <= before.Revision || proposal.Digest != before.Digest || bytes.Equal(proposal.Payload, before.Payload) {
		t.Fatal("a proposal must change the answer while keeping the settled digest")
	}
	createConversationNode(t, r, r.asAlice, map[string]any{"op": "text", "node": node.Address, "text": "Retain eight rows"})
	after := takeSpecSnapshot(t, r)
	if after.Revision <= proposal.Revision || before.Digest == after.Digest || !bytes.Contains(after.Record, []byte("Retain eight rows")) {
		t.Fatalf("a settled edit did not advance the stored record: %+v", after)
	}
	old, err := specquery.Stored(t.Context(), r.database.Pool, r.issue.Key, before.Revision)
	if err != nil || old.Digest != before.Digest || !bytes.Equal(old.Record, before.Record) || !bytes.Equal(old.Payload, before.Payload) || !old.TakenAt.Equal(before.TakenAt) {
		t.Fatalf("the original snapshot changed: %+v, %v", old, err)
	}
}

func TestADelayedWriterCannotChangeARecordedSnapshot(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	ctx := t.Context()
	node := createConversationNode(t, r, r.asAlice, requirementFrom(conversationSource(t, r, true))).Nodes[0]
	before := takeSpecSnapshot(t, r)
	for _, commit := range []bool{false, true} {
		writer, err := r.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer writer.Rollback(ctx)
		if err := graphstore.Write(ctx, writer, nil, []graphstore.Tuple{{
			FromKind: "requirement", FromID: strings.TrimPrefix(node.Address, "dispatch://requirement/"), Kind: "text",
			ToKind: "value", ToID: "Retain seven rows", Asserted: true, At: time.Now(), Who: model.BrowserActor("alice"),
		}}); err != nil {
			t.Fatal(err)
		}
		reader, err := r.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Rollback(ctx)
		type result struct {
			snap specquery.Snap
			err  error
		}
		completed := make(chan result, 1)
		readerPID, writerPID := reader.Conn().PgConn().PID(), writer.Conn().PgConn().PID()
		go func() {
			saved, err := specquery.Snapshot(ctx, reader, r.issue.Key)
			completed <- result{saved, err}
		}()
		testwait.UntilBeforeAnswer(t, "snapshot to wait on the writer's head row", "snapshot", completed, func() (bool, bool) {
			var waits bool
			err := writer.QueryRow(ctx, `select $1::int=any(pg_blocking_pids($2))`, writerPID, readerPID).Scan(&waits)
			return waits, err == nil && waits
		})
		if commit {
			err = writer.Commit(ctx)
		} else {
			err = writer.Rollback(ctx)
		}
		if err != nil {
			t.Fatal(err)
		}
		got := testwait.Receive(t, "the blocked snapshot transaction to continue", completed)
		if got.err != nil {
			t.Fatal(got.err)
		}
		if err := reader.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		after := got.snap
		if !commit {
			if after.Revision != before.Revision || after.Digest != before.Digest {
				t.Fatalf("rollback changed the head: %+v", after)
			}
			continue
		}
		current, err := specquery.Read(ctx, r.database.Pool, r.issue.Key)
		if err != nil || after.Revision != before.Revision+1 || after.Digest == before.Digest || !bytes.Equal(after.Record, specquery.Record(current)) || !bytes.Contains(after.Record, []byte("Retain seven rows")) {
			t.Fatalf("post-commit snapshot missed its revision: %+v, %v", after, err)
		}
	}
}

func TestAHistoricalResponseKeepsEveryFieldAfterLaterChanges(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	issue := r.issue.Key
	comment := r.posted(t, "state the requirement", "/comments", r.asAlice, map[string]any{"body": "Keep the visible rows"})
	id := decodeBody[struct{ ID string }](t, comment).ID
	parent := "dispatch://" + issue + "/comment/" + id
	req := createConversationNode(t, r, r.asAlice, requirementFrom(parent)).Nodes[0]
	check := createConversationNode(t, r, r.asAlice, map[string]any{
		"op": "create", "kind": "check", "under": parent, "text": "Count rows", "serves": []string{req.Address},
		"fields": map[string]any{"negative_control": "Remove one saved row."},
	}).Nodes[0]
	decision := func(address string) {
		t.Helper()
		agentUploadAs(t, r.handler, issue, "choices.md", ":::decision{#rows shaped=\""+address+"\"}\nShow the count.\n:::\n", nil)
	}
	decision(req.Address)
	result := func(commit string) string {
		t.Helper()
		reply := recordResult(t, r.handler, issue, resultBody(check.Address, "pass", commit, nil))
		requireTaken(t, "record the count", reply, http.StatusCreated)
		return decodeBody[recordedResult](t, reply).Result.ID
	}
	original := result(headCommit)
	path := "/api/v2/issues/" + issue + "/requirements"
	get := func(suffix string) []byte {
		t.Helper()
		res := r.asAlice(http.MethodGet, path+suffix, nil)
		requireTaken(t, "read the requirements", res, http.StatusOK)
		return res.Body.Bytes()
	}
	missing := r.asAlice(http.MethodGet, path+"?revision=777", nil)
	if missing.Code != http.StatusNotFound || !strings.Contains(missing.Body.String(), "SNAPSHOT_NOT_STORED") {
		t.Fatalf("unknown revision: %d %s", missing.Code, missing.Body)
	}
	before := get("")
	for _, field := range []string{req.Address, check.Address, parent, `"alice"`, "Keep the visible rows", "Show the count.", original} {
		if !bytes.Contains(before, []byte(field)) {
			t.Fatalf("missing %q in %s", field, before)
		}
	}
	snap := takeSpecSnapshot(t, r)
	revision := "?revision=" + strconv.FormatInt(snap.Revision, 10)
	var expected any
	if err := json.Unmarshal(before, &expected); err != nil {
		t.Fatal(err)
	}
	verify := func() {
		t.Helper()
		var stored any
		if err := json.Unmarshal(get(revision), &stored); err != nil || !reflect.DeepEqual(stored, expected) {
			t.Fatalf("the reviewed answer changed: %v, %v", stored, err)
		}
	}
	verify()
	proposal := createConversationNode(t, r, r.asFirst, requirementFrom(parent)).Nodes[0]
	edit := r.asAlice(http.MethodPatch, "/api/v1/comments/"+id, map[string]any{"body": "Keep all rows"})
	requireTaken(t, "edit the parent", edit, http.StatusOK)
	decision(proposal.Address)
	latest := result(strings.Repeat("b", 40))
	now := get("")
	if !bytes.Contains(now, []byte(proposal.Address)) || !bytes.Contains(now, []byte("Keep all rows")) ||
		!bytes.Contains(now, []byte(latest)) || bytes.Contains(now, []byte(original)) || !bytes.Contains(now, []byte(snap.Digest)) {
		t.Fatalf("missing current inputs or new digest for changes outside the approved record: %s", now)
	}
	verify()
}

func currentSpecification(t *testing.T, r settleRig) specquery.Answer {
	t.Helper()
	response := r.asAlice(http.MethodGet, "/api/v2/issues/"+r.issue.Key+"/requirements", nil)
	requireTaken(t, "read the current specification", response, http.StatusOK)
	return decodeBody[specquery.Answer](t, response)
}

func TestParentWordsAloneChangeTheRequirementsRevision(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	comment := r.posted(t, "give the requirement a source", "/comments", r.asAlice, map[string]any{"body": "Before the edit"})
	id := decodeBody[struct{ ID string }](t, comment).ID
	createConversationNode(t, r, r.asAlice, requirementFrom("dispatch://"+r.issue.Key+"/comment/"+id))
	before := takeSpecSnapshot(t, r)
	edit := r.asAlice(http.MethodPatch, "/api/v1/comments/"+id, map[string]any{"body": "After the edit"})
	requireTaken(t, "edit just the parent", edit, http.StatusOK)
	now := currentSpecification(t, r)
	after := takeSpecSnapshot(t, r)
	if len(now.Requirements) != 1 || now.Requirements[0].Parent.Text != "After the edit" || !bytes.Contains(before.Payload, []byte("Before the edit")) {
		t.Fatalf("fixture did not change just the parent: %+v", now)
	}
	if now.Revision <= before.Revision || now.Revision != after.Revision || now.Digest != before.Digest || !bytes.Contains(after.Payload, []byte("After the edit")) {
		t.Fatalf("one revision named two answers: old %d live %d saved %d", before.Revision, now.Revision, after.Revision)
	}
}

func TestRequirementsPreserveTheCriterionAddress(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	criterion := createConversationNode(t, r, r.asAlice, map[string]any{
		"op": "create", "kind": "criterion", "under": conversationSource(t, r, true), "text": "Preserve row order",
	}).Nodes[0]
	createConversationNode(t, r, r.asFirst, requirementFrom(criterion.Address))
	saved := takeSpecSnapshot(t, r)
	for _, suffix := range []string{"", "?revision=" + strconv.FormatInt(saved.Revision, 10)} {
		response := r.asSecond(http.MethodGet, "/api/v2/issues/"+r.issue.Key+"/requirements"+suffix, nil)
		requireTaken(t, "reopen the criterion", response, http.StatusOK)
		rows := decodeBody[specquery.Answer](t, response).Requirements
		if len(rows) != 1 || rows[0].Parent.Ref != criterion.Address || rows[0].Parent.Text != "Preserve row order" {
			t.Errorf("criterion address %q lost on read %q: %+v", criterion.Address, suffix, rows)
		}
	}
}

func TestRequirementsShowAResultRetractionAtItsOwnRevision(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	check := writeAuthoredCheck(t, r.handler, r.issue.Key, nil)
	before := takeSpecSnapshot(t, r)
	posted := recordResult(t, r.handler, r.issue.Key, resultBody(check, "pass", headCommit, nil))
	requireTaken(t, "record a pass", posted, http.StatusCreated)
	id := decodeBody[recordedResult](t, posted).Result.ID
	passing := takeSpecSnapshot(t, r)
	const reason = "The run used the wrong input."
	requireTaken(t, "retract the pass", retractAsPerson(t, r.handler, id, reason), http.StatusCreated)
	now := r.asAlice(http.MethodGet, "/api/v2/issues/"+r.issue.Key+"/requirements", nil)
	requireTaken(t, "read the retraction", now, http.StatusOK)
	if !strings.Contains(now.Body.String(), id) || !strings.Contains(now.Body.String(), `"retracted":{`) || !strings.Contains(now.Body.String(), reason) {
		t.Errorf("a retracted pass still looks current: %s", now.Body)
	}
	after := takeSpecSnapshot(t, r)
	if before.Revision >= passing.Revision || passing.Revision >= after.Revision || before.Digest != after.Digest ||
		!bytes.Contains(passing.Payload, []byte(id)) || bytes.Contains(passing.Payload, []byte(reason)) || !bytes.Contains(after.Payload, []byte(reason)) {
		t.Errorf("result history collapsed: %d -> %d -> %d", before.Revision, passing.Revision, after.Revision)
	}
}

func TestRequirementsReadAnOlderWritersUnmarkedEdit(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	node := createConversationNode(t, r, r.asAlice, requirementFrom(conversationSource(t, r, true))).Nodes[0]
	before := takeSpecSnapshot(t, r)
	seedExec(t, r.database, "append a text fact as a build without spec heads", `insert into graph_tuples
		(from_kind,from_id,kind,to_kind,to_id,at,who,source_event,asserted)
		values ('requirement',$1,'text','value','Changed during rollback',clock_timestamp(),'{"kind":"user","id":"alice"}',0,true)`,
		strings.TrimPrefix(node.Address, "dispatch://requirement/"))
	after := currentSpecification(t, r)
	if len(after.Requirements) != 1 || after.Requirements[0].Text != "Changed during rollback" || after.Digest == before.Digest || after.Revision <= before.Revision {
		t.Fatalf("rollback edit missing from current revision: %+v", after)
	}
	stored := takeSpecSnapshot(t, r)
	if stored.Revision != after.Revision || stored.Digest != after.Digest || !bytes.Contains(stored.Payload, []byte("Changed during rollback")) {
		t.Fatalf("snapshot and current answer disagree after rollback: %+v", stored)
	}
}
