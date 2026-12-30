package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specquery"
)

type bindingRig struct {
	nodeOperationsRig
	spec string
}

func newBindingRig(t *testing.T) bindingRig {
	t.Helper()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "TREE", "A conversation tree", "The quick brown fox jumps.\n")
	return bindingRig{nodeOperationsRig{t: t, handler: handler, database: database, issue: issue.Key}, issue.PrimaryArtifactID}
}

// requestApprovalOf opens an approval request of the document artifact and answers the ask and
// the documents its entry names.
func (r bindingRig) requestApprovalOf(artifact string, body map[string]any) (string, []model.AskApprovalDocument) {
	r.t.Helper()
	body["actor"] = sessionActor()
	requested := sessionRequest(r.t, r.handler, http.MethodPost, "/api/v1/artifacts/"+artifact+"/approval-requests", body)
	if requested.Code != http.StatusCreated {
		r.t.Fatalf("request approval of %s: status=%d body=%s", artifact, requested.Code, requested.Body.String())
	}
	ask := decodeBody[struct {
		Ask struct {
			ID       string            `json:"id"`
			Approval model.AskApproval `json:"approval"`
		} `json:"ask"`
	}](r.t, requested).Ask
	return ask.ID, ask.Approval.Documents
}

func (r bindingRig) answer(askID string, selected, text string) {
	r.t.Helper()
	body := map[string]any{"selected": []string{selected}}
	if text != "" {
		body["text"] = text
	}
	answered := dispatchRequest(r.t, r.handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", body, "alice")
	requireSucceeded(r.t, "answer "+selected, answered.Code, answered.Body.String())
}

func (r bindingRig) approve(artifact string) {
	r.t.Helper()
	askID, _ := r.requestApprovalOf(artifact, map[string]any{})
	r.answer(askID, "Approve", "")
}

type boundApproval struct {
	State         string  `json:"state"`
	Version       *int    `json:"version"`
	QueryRevision *int64  `json:"query_revision"`
	CurrentSHA256 *string `json:"current_sha256"`
	DigestOwed    *bool   `json:"digest_owed"`
}

func (r bindingRig) approval() boundApproval {
	r.t.Helper()
	response := dispatchRequest(r.t, r.handler, http.MethodGet, "/api/v1/artifacts/"+r.spec, nil, "alice")
	if response.Code != http.StatusOK {
		r.t.Fatalf("read the spec: status=%d body=%s", response.Code, response.Body.String())
	}
	return decodeBody[struct {
		Approval boundApproval `json:"approval"`
	}](r.t, response).Approval
}

// requireBoundAt fails unless approval reads state, bound to revision with the head's digest
// current and digest_owed false.
func requireBoundAt(t *testing.T, step string, approval boundApproval, state string, revision int64, current string) {
	t.Helper()
	if approval.State != state || approval.QueryRevision == nil || *approval.QueryRevision != revision ||
		approval.CurrentSHA256 == nil || *approval.CurrentSHA256 != current || approval.DigestOwed == nil || *approval.DigestOwed {
		got, _ := json.Marshal(approval)
		t.Fatalf("%s: the approval reads %s, want %s bound to revision %d with current_sha256 %s and digest_owed false",
			step, got, state, revision, current)
	}
}

func digestEventsOf(t *testing.T, r nodeOperationsRig, issue string) []model.ArtifactDigestEventPayload {
	t.Helper()
	rows, err := r.database.Pool.Query(context.Background(), `
		select payload from events where issue_key = $1 and type = $2 order by seq
	`, issue, model.ArtifactDigestEventType)
	if err != nil {
		t.Fatalf("read the artifact.digest events of %s: %v", issue, err)
	}
	defer rows.Close()
	var payloads []model.ArtifactDigestEventPayload
	for rows.Next() {
		var raw []byte
		var payload model.ArtifactDigestEventPayload
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("read an artifact.digest event of %s: %v", issue, err)
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("decode the artifact.digest event %s: %v", raw, err)
		}
		payloads = append(payloads, payload)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the artifact.digest events of %s: %v", issue, err)
	}
	return payloads
}

// requireDigestEvents fails unless the issue holds want artifact.digest events, and answers them.
func (r bindingRig) requireDigestEvents(step string, want int) []model.ArtifactDigestEventPayload {
	r.t.Helper()
	payloads := digestEventsOf(r.t, r.nodeOperationsRig, r.issue)
	if len(payloads) != want {
		r.t.Fatalf("%s: the issue holds %d artifact.digest events %+v, want %d", step, len(payloads), payloads, want)
	}
	return payloads
}

// requireStaleDigest fails unless event says the spec's approval of approved no longer stands at
// the head's digest current.
func (r bindingRig) requireStaleDigest(step string, event model.ArtifactDigestEventPayload, current, approved string) {
	r.t.Helper()
	if event.ArtifactID != r.spec || event.Name != "spec.md" || event.Version != 1 || event.ContentSHA256 != current ||
		event.ApprovalCurrent || event.ApprovedVersion == nil || *event.ApprovedVersion != 1 ||
		event.ApprovedSHA256 == nil || *event.ApprovedSHA256 != approved {
		r.t.Fatalf("%s: artifact.digest says %+v, want the spec at version 1 with content_sha256 %s, approval_current false and approved_sha256 %s",
			step, event, current, approved)
	}
}

func TestAnApprovalBindsTheSnapshotThePersonReviewed(t *testing.T) {
	t.Parallel()
	rig := newBindingRig(t)
	comment := rig.comment("alice", map[string]any{"body": "Writes keep their order."})
	rig.requirement("alice", comment)
	proposal := rig.requirement(nodeOperationsAgent, comment)
	uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue, "verification.md", twoChecks)

	askID, documents := rig.requestApprovalOf(rig.spec, map[string]any{"include_verification": true})
	requested := readSpecHead(t, rig.database, rig.issue)
	if len(documents) != 1 || documents[0].ArtifactID != rig.spec || documents[0].QueryRevision == nil || *documents[0].QueryRevision != requested.revision {
		got, _ := json.Marshal(documents)
		t.Fatalf("the request names %s, want the spec alone at the head's revision %d", got, requested.revision)
	}

	rig.write("alice settles the proposal before answering", "alice", nodeOp("settle", proposal))
	settled := readSpecHead(t, rig.database, rig.issue)
	if settled.digest == requested.digest {
		t.Fatalf("the settle left the digest at %s", settled.digest)
	}
	rig.answer(askID, "Approve", "")
	requireBoundAt(t, "the answer after a settle", rig.approval(), "stale", requested.revision, settled.digest)
	if stored := countRows(t, rig.database, `select query_revision from artifact_reviews where artifact_id = $1::uuid`, rig.spec); stored != requested.revision {
		t.Fatalf("the review stores revision %d, want the request's %d", stored, requested.revision)
	}
	events := rig.requireDigestEvents("the answer after a settle", 1)
	rig.requireStaleDigest("the answer after a settle", events[0], settled.digest, requested.digest)
	var order []string
	rows, err := rig.database.Pool.Query(context.Background(), `
		select type from events where issue_key = $1 and type in ('artifact.approved', $2) order by seq
	`, rig.issue, model.ArtifactDigestEventType)
	if err != nil {
		t.Fatalf("read the order of the review's events: %v", err)
	}
	for rows.Next() {
		var kind string
		if err := rows.Scan(&kind); err != nil {
			t.Fatalf("read the order of the review's events: %v", err)
		}
		order = append(order, kind)
	}
	if rows.Close(); !slices.Equal(order, []string{"artifact.approved", model.ArtifactDigestEventType}) {
		t.Fatalf("the review appended %v, want artifact.approved and then artifact.digest", order)
	}

	header := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+rig.spec+"/reviews", map[string]any{"state": "approved"}, "alice")
	requireSucceeded(t, "approve at the head", header.Code, header.Body.String())
	if review := decodeBody[model.ArtifactReview](t, header); review.QueryRevision == nil || *review.QueryRevision != settled.revision {
		t.Fatalf("the review with no request open binds %v, want the head's revision %d", review.QueryRevision, settled.revision)
	}
	requireBoundAt(t, "the approval at the head", rig.approval(), "approved", settled.revision, settled.digest)
	rig.requireDigestEvents("the approval at the head", 1)
}

func TestARequestForChangesAfterAnApprovalStaysAtTheSameDigest(t *testing.T) {
	t.Parallel()
	rig := newBindingRig(t)
	rig.requirement("alice", rig.comment("alice", map[string]any{"body": "Writes keep their order."}))
	rig.approve(rig.spec)
	head := readSpecHead(t, rig.database, rig.issue)
	requireBoundAt(t, "the approval", rig.approval(), "approved", head.revision, head.digest)

	changes := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+rig.spec+"/reviews",
		map[string]any{"state": "changes_requested", "reason": "Name the retry limit."}, "alice")
	requireSucceeded(t, "request changes", changes.Code, changes.Body.String())
	if after := readSpecHead(t, rig.database, rig.issue); after.digest != head.digest {
		t.Fatalf("the request for changes moved the digest from %s to %s", head.digest, after.digest)
	}
	requireBoundAt(t, "the request for changes at the approved digest", rig.approval(), "changes_requested", head.revision, head.digest)

	askID, _ := rig.requestApprovalOf(rig.spec, map[string]any{})
	rig.answer(askID, "Approve", "")
	requireBoundAt(t, "the approval again", rig.approval(), "approved", head.revision, head.digest)
	askID, _ = rig.requestApprovalOf(rig.spec, map[string]any{"summary": "Asks once more."})
	rig.answer(askID, "Request changes", "Cap the retries too.")
	requireBoundAt(t, "the request for changes by the request's answer", rig.approval(), "changes_requested", head.revision, head.digest)
	rig.requireDigestEvents("reviews at one digest", 0)
}

func TestADigestChangingWriteAppendsArtifactDigest(t *testing.T) {
	t.Parallel()
	rig := newBindingRig(t)
	comment := rig.comment("alice", map[string]any{"body": "Writes keep their order."})
	accepted := rig.requirement("alice", comment)
	proposal := rig.requirement(nodeOperationsAgent, comment)
	rig.approve(rig.spec)
	approved := readSpecHead(t, rig.database, rig.issue)
	rig.requireDigestEvents("the approval of the head", 0)

	settled := rig.write("alice settles the proposal", "alice", nodeOp("settle", proposal))[0]
	head := readSpecHead(t, rig.database, rig.issue)
	rig.requireStaleDigest("the settle", rig.requireDigestEvents("the settle", 1)[0], head.digest, approved.digest)
	rig.write("alice edits a settled requirement", "alice", nodeOp("text", accepted, "text", "Writes keep the order they were sent in."))
	head = readSpecHead(t, rig.database, rig.issue)
	rig.requireStaleDigest("alice's edit", rig.requireDigestEvents("alice's edit", 2)[1], head.digest, approved.digest)
	rig.write("alice deletes a settled requirement", "alice", nodeOp("delete", settled))
	head = readSpecHead(t, rig.database, rig.issue)
	rig.requireStaleDigest("the deletion", rig.requireDigestEvents("the deletion", 3)[2], head.digest, approved.digest)

	rig.requirement(nodeOperationsAgent, comment)
	rig.requireDigestEvents("a new proposal", 3)
	uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue, "verification.md", twoChecks)
	if recorded := recordResult(t, rig.handler, rig.issue, resultBody("k1", "pass", headCommit, nil)); recorded.Code != http.StatusCreated {
		t.Fatalf("record a result: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	rig.requireDigestEvents("a recorded result", 3)
	if after := readSpecHead(t, rig.database, rig.issue); after.digest != head.digest {
		t.Fatalf("a proposal and a result moved the digest from %s to %s", head.digest, after.digest)
	}

	// A head a release before the producer left behind: the approval reads it as approved until
	// the reconcile brings the head to the nodes, in the issue's transaction, and appends there.
	rig.approve(rig.spec)
	current := readSpecHead(t, rig.database, rig.issue)
	requireBoundAt(t, "the approval of the current head", rig.approval(), "approved", current.revision, current.digest)
	rig.write("alice settles a new proposal", "alice", nodeOp("settle", rig.requirement(nodeOperationsAgent, comment)))
	moved := readSpecHead(t, rig.database, rig.issue)
	if _, err := rig.database.Pool.Exec(context.Background(), `
		update spec_query_heads set revision = $2, digest = $3 where issue_key = $1
	`, rig.issue, current.revision, current.digest); err != nil {
		t.Fatalf("leave the head behind the nodes: %v", err)
	}
	before := len(rig.requireDigestEvents("the settle", 4))
	requireBoundAt(t, "the head left behind", rig.approval(), "approved", current.revision, current.digest)
	reconciled, err := specquery.Reconcile(context.Background(), rig.database.Pool)
	if err != nil || !slices.Contains(reconciled, rig.issue) {
		t.Fatalf("the reconcile reconciled %v (%v), want %s", reconciled, err, rig.issue)
	}
	if after := readSpecHead(t, rig.database, rig.issue); after.digest != moved.digest {
		t.Fatalf("the reconcile left the digest at %s, want the nodes' %s", after.digest, moved.digest)
	}
	rig.requireStaleDigest("the reconcile of a head left behind", rig.requireDigestEvents("the reconcile", before+1)[before], moved.digest, current.digest)
	requireBoundAt(t, "the reconciled head", rig.approval(), "stale", current.revision, moved.digest)

	other := createInteractionIssue(t, rig.handler, "UNB", "Approved by its version", "A spec\n")
	rig.approve(other.PrimaryArtifactID)
	under := "dispatch://" + other.Key + "/comment/" + rig.item("comment", "/api/v1/issues/"+other.Key+"/comments", map[string]any{"body": "Writes keep their order."}, "alice")
	create := func(login string) nodeOperationAnswer {
		t.Helper()
		response := rig.sendTo(other.Key, login, map[string]any{"op": "create", "kind": "requirement", "text": "Writes keep their order.", "under": under})
		requireSucceeded(t, "write a requirement on the unbound issue", response.Code, response.Body.String())
		return decodeBody[nodeOperationsAnswer](t, response).Nodes[0]
	}
	create("alice")
	unboundHead := readSpecHead(t, rig.database, other.Key)
	settledUnbound := rig.sendTo(other.Key, "alice", nodeOp("settle", create(nodeOperationsAgent)))
	requireSucceeded(t, "settle on the unbound issue", settledUnbound.Code, settledUnbound.Body.String())
	if after := readSpecHead(t, rig.database, other.Key); after.digest == unboundHead.digest {
		t.Fatalf("the settle on the unbound issue left its digest at %s", after.digest)
	}
	if events := digestEventsOf(t, rig.nodeOperationsRig, other.Key); len(events) != 0 {
		t.Fatalf("the issue whose approval binds no snapshot holds artifact.digest %+v, want none", events)
	}
}

func TestAnIssueWithAHeadAndNoBoundApprovalAnswersTheBytesItAnsweredWithout(t *testing.T) {
	t.Parallel()
	rig := newBindingRig(t)
	rig.approve(rig.spec)
	reads := []string{"/api/v1/artifacts/" + rig.spec, "/api/v2/artifacts/" + rig.spec, "/api/v1/artifacts/" + rig.spec + "/reviews"}
	answers := func() [][]byte {
		t.Helper()
		var bodies [][]byte
		for _, path := range reads {
			response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("read %s: status=%d body=%s", path, response.Code, response.Body.String())
			}
			bodies = append(bodies, response.Body.Bytes())
		}
		return bodies
	}
	if heads := countRows(t, rig.database, `select count(*) from spec_query_heads where issue_key = $1`, rig.issue); heads != 0 {
		t.Fatalf("the issue has %d spec query heads before any node, want none", heads)
	}
	before := answers()

	rig.requirement("alice", rig.comment("alice", map[string]any{"body": "Writes keep their order."}))
	readSpecHead(t, rig.database, rig.issue)
	for index, after := range answers() {
		if !bytes.Equal(after, before[index]) {
			t.Fatalf("%s answers\n%s\nwith a head row, and answered\n%s\nwithout one", reads[index], after, before[index])
		}
	}
}

func TestAReviewNamingAnotherRevisionOfTheSpecQueryIsRefusedWithNothingWritten(t *testing.T) {
	t.Parallel()
	rig := newBindingRig(t)
	rig.requirement("alice", rig.comment("alice", map[string]any{"body": "Writes keep their order."}))
	head := readSpecHead(t, rig.database, rig.issue)
	review := func(artifact string, revision int64) *bytes.Buffer {
		t.Helper()
		response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/artifacts/"+artifact+"/reviews",
			map[string]any{"state": "approved", "version": 1, "query_revision": revision}, "alice")
		if response.Code == http.StatusCreated {
			return response.Body
		}
		rig.refused("a review naming another revision", response, http.StatusConflict, "SNAPSHOT_MOVED")
		return nil
	}
	reviews := func() int64 {
		return countRows(t, rig.database, `select count(*) from artifact_reviews`)
	}

	if review(rig.spec, head.revision+1) != nil {
		t.Fatalf("a review naming revision %d, past the head's %d, was recorded", head.revision+1, head.revision)
	}
	if written := reviews(); written != 0 {
		t.Fatalf("the refused review wrote %d reviews", written)
	}
	other := createInteractionIssue(t, rig.handler, "UNB", "No nodes", "A spec\n")
	if review(other.PrimaryArtifactID, 1) != nil {
		t.Fatal("a review naming a revision on an issue with no requirement or check nodes was recorded")
	}
	if written := reviews(); written != 0 {
		t.Fatalf("the refused reviews wrote %d reviews", written)
	}
	recorded := review(rig.spec, head.revision)
	if recorded == nil {
		t.Fatalf("the review naming the head's revision %d was refused", head.revision)
	}
	var written model.ArtifactReview
	if err := json.Unmarshal(recorded.Bytes(), &written); err != nil || written.QueryRevision == nil || *written.QueryRevision != head.revision {
		t.Fatalf("the review answered %s (%v), want query_revision %d", recorded, err, head.revision)
	}
}
