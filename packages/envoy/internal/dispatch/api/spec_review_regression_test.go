package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestAChildSnapshotFollowsTheServedAncestorsWords(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	createDuplicateTestProject(t, r.handler, "CHD")
	child := requireCreatedIssue(t, r.asAlice(http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CHD", "parent": r.issue.Key, "title": "Check the parent",
	}))
	c := r
	c.issue.Key = child.Key
	requirement := requirementFrom(conversationSource(t, r, true))
	requirement["text"] = "Before the ancestor edit"
	target := createConversationNode(t, r, r.asAlice, requirement).Nodes[0]
	createConversationNode(t, c, c.asAlice, map[string]any{
		"op": "create", "kind": "check", "under": conversationSource(t, c, true), "text": "Check the ancestor's row count",
		"serves": []string{target.Address}, "fields": map[string]any{"negative_control": "Add a row"},
	})
	first := takeSpecSnapshot(t, c)
	if !strings.Contains(string(first.Payload), "Before the ancestor edit") {
		t.Fatalf("saved child has no visible ancestor: %s", first.Payload)
	}
	createConversationNode(t, r, r.asAlice, map[string]any{"op": "text", "node": target.Address, "text": "After the ancestor edit"})
	live := currentSpecification(t, c)
	if len(live.Checks) != 1 || len(live.Checks[0].Targets) != 1 || live.Checks[0].Targets[0].Text != "After the ancestor edit" {
		t.Fatalf("missing changed target in child: %+v", live)
	}
	second := takeSpecSnapshot(t, c)
	if live.Revision <= first.Revision || live.Revision != second.Revision || first.Digest != live.Digest ||
		!strings.Contains(string(second.Payload), "After the ancestor edit") {
		t.Fatalf("child revision reused after ancestor edit: first=%d live=%d saved=%d", first.Revision, live.Revision, second.Revision)
	}
	for rev, want := range map[int64]string{first.Revision: "Before the ancestor edit", second.Revision: "After the ancestor edit"} {
		resp := c.asAlice(http.MethodGet, "/api/v2/issues/"+child.Key+"/requirements?revision="+strconv.FormatInt(rev, 10), nil)
		if resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), want) {
			t.Fatalf("child revision %d: %d %s", rev, resp.Code, resp.Body)
		}
	}
}

func TestARequestOpenedBeforeMarkCannotApproveAnUnseenQuery(t *testing.T) {
	t.Parallel()
	for _, by := range []string{"ask", "review"} {
		t.Run(by, func(t *testing.T) {
			r := guardedSpecRig(t)
			artifact := r.issue.PrimaryArtifactID
			request := func() (string, string) {
				rsp := r.asFirst(http.MethodPost, "/api/v1/artifacts/"+artifact+"/approval-requests", map[string]any{})
				requireTaken(t, "open approval request", rsp, http.StatusCreated)
				ask := decodeBody[struct{ Ask struct{ ID, Question string } }](t, rsp).Ask
				return ask.ID, ask.Question
			}
			id, question := request()
			if id == "" || strings.Contains(question, "SHA-256") {
				t.Fatalf("expected a document request: %q %q", id, question)
			}
			announceSpecWriter(t, r, "new")
			addSpecWriter(t, r, "new", true)
			markAs(t, r, r.asAlice, http.StatusOK, `"requirements_as_nodes":true`)
			createConversationNode(t, r, r.asAlice, requirementFrom(conversationSource(t, r, true)))
			now := currentSpecification(t, r)
			path, body := "/api/v1/asks/"+id+"/answer", map[string]any{"selected": []string{"Approve"}}
			if by == "review" {
				path, body = "/api/v2/artifacts/"+artifact+"/reviews", map[string]any{"state": "approved", "query_revision": now.Revision}
			}
			response := r.asAlice(http.MethodPost, path, body)
			var n int
			if err := r.database.Pool.QueryRow(t.Context(), `select count(*) from artifact_reviews where artifact_id=$1`, artifact).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "SNAPSHOT_MOVED") || n != 0 {
				t.Fatalf("old request accepted without a reviewed query: status=%d rows=%d body=%s", response.Code, n, response.Body)
			}
			requireTaken(t, "withdraw the unchanged request", r.asFirst(http.MethodPost, "/api/v1/asks/"+id+"/resolve", map[string]any{
				"kind": "retracted", "reason": "Replace the document request with a specification review",
			}), http.StatusOK)
			fresh, displayed := request()
			if fresh == id || !strings.Contains(displayed, now.Digest) {
				t.Fatalf("new request did not show the digest: %s", displayed)
			}
			requireTaken(t, "approve the displayed query", r.asAlice(http.MethodPost, "/api/v1/asks/"+fresh+"/answer", map[string]any{"selected": []string{"Approve"}}), http.StatusOK)
			var revision int64
			var digest string
			if err := r.database.Pool.QueryRow(t.Context(), `select query_revision,content_sha256 from artifact_reviews where ask_id=$1`, fresh).Scan(&revision, &digest); err != nil || revision != now.Revision || digest != now.Digest {
				t.Fatalf("wrong approval after replacing old request: revision=%d digest=%s err=%v", revision, digest, err)
			}
		})
	}
}

func TestDigestIgnoresAFormerParentsReview(t *testing.T) {
	t.Parallel()
	r := markedSpecRig(t)
	node := createConversationNode(t, r, r.asAlice, requirementFrom(conversationSource(t, r, true))).Nodes[0]
	current := currentSpecification(t, r)
	artifact := r.issue.PrimaryArtifactID
	requireTaken(t, "record a person's review", r.asAlice(http.MethodPost, "/api/v2/artifacts/"+artifact+"/reviews", map[string]any{
		"state": "approved", "query_revision": current.Revision,
	}), http.StatusCreated)
	seedExec(t, r.database, "retain a more recent review made for a former parent", `insert into artifact_reviews
		(artifact_id,version,state,kind,actor,parent_issue_key,event_seq)
		select artifact_id,version,'approved','parent_owner','{"kind":"session","id":"architect","proven":true}', 'OLD-1',event_seq+1
		from artifact_reviews where artifact_id=$1 and kind='person'`, artifact)
	for _, text := range []string{"A different requirement", "Retain ten rows after reload"} {
		createConversationNode(t, r, r.asAlice, map[string]any{"op": "text", "node": node.Address, "text": text})
	}
	approval := readApproval(t, r.handler, artifact).Approval
	if approval == nil || approval.State != "approved" || currentSpecification(t, r).Digest != current.Digest {
		t.Fatalf("reverted query no longer has a current person approval: %+v", approval)
	}
	var payload json.RawMessage
	for _, e := range issueEvents(t, r.handler, r.issue.Key) {
		if e.Type == "artifact.digest" {
			var value map[string]any
			if err := json.Unmarshal(e.Payload, &value); err != nil {
				t.Fatal(err)
			}
			if value["content_sha256"] == current.Digest && value["approved_version"] != nil {
				payload = e.Payload
			}
		}
	}
	var data map[string]any
	if len(payload) == 0 || json.Unmarshal(payload, &data) != nil || data["approval_current"] != true || data["approved_sha256"] != current.Digest {
		t.Fatalf("digest disagrees with current review after reparenting: %s", payload)
	}
}

func TestDigestIsKnownToTheEventReader(t *testing.T) {
	t.Parallel()
	r := markedSpecRig(t)
	createConversationNode(t, r, r.asAlice, requirementFrom(conversationSource(t, r, true)))
	for _, e := range issueEvents(t, r.handler, r.issue.Key) {
		if e.Type != "artifact.digest" {
			continue
		}
		if !slices.Contains(contracts.DispatchEventTypes, e.Type) || slices.Contains(contracts.DispatchTextEventTypes, e.Type) {
			t.Fatalf("reader cannot classify the non-text event %s: %s", e.Type, e.Payload)
		}
		t.Logf("observed digest payload %s", e.Payload)
		return
	}
	t.Fatal("no digest was emitted")
}

func TestMarkedResultsClearOnlyTheVerificationID(t *testing.T) {
	t.Parallel()
	r := guardedSpecRig(t)
	issue := r.issue.Key
	legacy := uploadDocument(t, r.handler, "/api/v1/issues/"+issue, "verification.md", "A retained memo.\n").Artifact.ID
	if legacy == "" {
		t.Fatal("missing legacy document")
	}
	check := func(want string) {
		t.Helper()
		for _, path := range []string{"/api/v1/issues/" + issue + "/results", "/api/v2/issues/" + issue + "/checks"} {
			res := r.asAlice(http.MethodGet, path, nil)
			requireTaken(t, "read check results", res, http.StatusOK)
			body := decodeBody[struct{ ID *string `json:"verification_artifact_id"` }](t, res)
			if body.ID == nil || *body.ID != want {
				t.Errorf("unexpected verification ID on %s, want %q: %s", path, want, res.Body)
			}
		}
	}
	check(legacy)
	announceSpecWriter(t, r, "new")
	addSpecWriter(t, r, "new", true)
	markAs(t, r, r.asAlice, http.StatusOK, `"requirements_as_nodes":true`)
	check("")
	for _, version := range []string{"v1", "v2"} {
		resp := r.asAlice(http.MethodGet, "/api/"+version+"/issues/"+issue, nil)
		requireTaken(t, "read the marked issue", resp, http.StatusOK)
		if got := decodeBody[struct { ID string `json:"verification_artifact_id"` }](t, resp).ID; got != legacy {
			t.Errorf("issue %s lost its verification ID: %v", version, got)
		}
	}
}

func TestOldAnnouncementsRemainInTheMarkDecision(t *testing.T) {
	t.Parallel()
	r := guardedSpecRig(t)
	announceSpecWriter(t, r, "without-heads")
	announceSpecWriter(t, r, "new")
	addSpecWriter(t, r, "new", true)
	markAs(t, r, r.asAlice, http.StatusServiceUnavailable, "BUILDS_ROLLING")
	var n int
	if err := r.database.Pool.QueryRow(t.Context(), `select count(*) from server_build_announcements`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("lost the earlier agreement: rows=%d err=%v", n, err)
	}
}

func crossingSpecIssues(t *testing.T) (settleRig, settleRig, string) {
	t.Helper()
	parent := guardedSpecRig(t)
	createDuplicateTestProject(t, parent.handler, "CHD")
	child := parent
	created := requireCreatedIssue(t, parent.asAlice(http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CHD", "parent": parent.issue.Key, "title": "Check an unmarked parent's requirement",
	}))
	child.issue.Key = created.Key
	child.issue.PrimaryArtifactID = ""
	node := createConversationNode(t, parent, parent.asAlice, requirementFrom(conversationSource(t, parent, true))).Nodes[0]
	createConversationNode(t, child, child.asAlice, map[string]any{
		"op": "create", "kind": "check", "under": conversationSource(t, child, true), "text": "Count rows above",
		"serves": []string{node.Address}, "fields": map[string]any{"negative_control": "Add a row"},
	})
	return parent, child, node.Address
}

func checkCrossingRevision(t *testing.T, parent, child settleRig, before int64, digest, want string) {
	t.Helper()
	live := currentSpecification(t, child)
	ancestor := currentSpecification(t, parent)
	if len(ancestor.Requirements) != 1 || ancestor.Requirements[0].Text != want ||
		len(live.Checks) != 1 || len(live.Checks[0].Targets) != 1 || live.Checks[0].Targets[0].Text != want {
		t.Fatalf("legacy writer did not update both visible answers: %+v %+v", ancestor, live)
	}
	saved := takeSpecSnapshot(t, child)
	if live.Revision <= before || saved.Revision != live.Revision || saved.Digest != digest ||
		live.Digest != digest || !strings.Contains(string(saved.Payload), want) {
		t.Fatalf("marked child reused a revision after legacy ancestor write: before=%d live=%d saved=%d, want %q", before, live.Revision, saved.Revision, want)
	}
	read := "/api/v2/issues/" + child.issue.Key + "/requirements?revision="
	for revision, text := range map[int64]string{before: "Retain ten rows after reload", saved.Revision: want} {
		res := child.asAlice(http.MethodGet, read+strconv.FormatInt(revision, 10), nil)
		if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), text) {
			t.Errorf("stored child answer at %d: %d %s", revision, res.Code, res.Body)
		}
	}
}

func TestALegacyAppendToAnUnmarkedParentAdvancesTheMarkedChild(t *testing.T) {
	t.Parallel()
	parent, child, address := crossingSpecIssues(t)
	announceSpecWriter(t, child, "new")
	addSpecWriter(t, child, "new", true)
	markAs(t, child, child.asAlice, http.StatusOK, `"requirements_as_nodes":true`)
	before := takeSpecSnapshot(t, child)
	id := strings.TrimPrefix(address, "dispatch://requirement/")
	ctx := t.Context()
	tx, err := parent.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, oldSpecAppend, id, "Rolled back ancestor edit"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if after := takeSpecSnapshot(t, child); after.Revision != before.Revision || string(after.Payload) != string(before.Payload) {
		t.Fatal("aborted edit changed the child's snapshot")
	}
	const text = "Changed through an unmarked ancestor"
	seedExec(t, parent.database, "append a legacy value on the unmarked ancestor", oldSpecAppend, id, text)
	checkCrossingRevision(t, parent, child, before.Revision, before.Digest, text)
}
