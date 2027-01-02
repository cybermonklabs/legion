//go:build testhooks

package artifacts_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func requireCarriedApproval(t *testing.T, ask apitest.CarriedAsk, review model.ArtifactReview) {
	t.Helper()
	carried := ask.Approval.Approved
	if carried == nil {
		t.Fatalf("approval = %#v, want approved", ask.Approval)
	}
	if carried.Version != review.Version {
		t.Fatalf("approved.version = %d, want %d", carried.Version, review.Version)
	}
	approvedAt, err := time.Parse(time.RFC3339, carried.At)
	if err != nil {
		t.Fatalf("approved.at %q is not RFC 3339: %v", carried.At, err)
	}
	if !approvedAt.Equal(review.CreatedAt) {
		t.Fatalf("approved.at = %s, want the review's created_at %s", approvedAt.Format(time.RFC3339Nano), review.CreatedAt.Format(time.RFC3339Nano))
	}
	if !reflect.DeepEqual(carried.By, review.Actor) {
		t.Fatalf("approved.by = %#v, want the approving actor %#v", carried.By, review.Actor)
	}
}

func TestARequestOnAnApprovedDocumentCarriesTheApproval(t *testing.T) {
	t.Parallel()
	handler := testserver.ApprovalCarryHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Approve me again", "A spec")
	review := apitest.ReviewDocument(t, handler, issue.PrimaryArtifactID, "alice", "approved", "")
	if review.Version != 1 || review.Actor.Kind != "user" || review.Actor.ID != "alice" {
		t.Fatalf("review = %#v, want alice's approval of version 1", review)
	}
	apitest.ReviseDocument(t, handler, issue.PrimaryArtifactID, "A spec", "A revised spec", 2)

	ask := apitest.RequestApproval(t, handler, issue.PrimaryArtifactID)
	if ask.Approval.Version != 2 || ask.Approval.RequestedVersion != 2 {
		t.Fatalf("request approval = %#v, want a request at version 2", ask.Approval)
	}
	requireCarriedApproval(t, ask, review)
	requireCarriedApproval(t, apitest.ReadCarriedAsk(t, handler, ask.ID), review)
}

func TestAFirstRequestCarriesNoEarlierApproval(t *testing.T) {
	t.Parallel()
	handler := testserver.ApprovalCarryHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Approve me", "A spec")
	requested := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/approval-requests", map[string]any{"actor": apitest.SessionActor()})
	if requested.Code != http.StatusCreated {
		t.Fatalf("request approval: status=%d body=%s", requested.Code, requested.Body.String())
	}
	approval := apitest.DecodeBody[struct {
		Ask struct {
			Approval map[string]json.RawMessage `json:"approval"`
		} `json:"ask"`
	}](t, requested).Ask.Approval
	if string(approval["version"]) != "1" || string(approval["requested_version"]) != "1" {
		t.Fatalf("approval = %s, want version and requested_version 1", requested.Body.String())
	}
	if raw, present := approval["approved"]; present {
		t.Fatalf("a first request carries approved = %s, want the key absent", raw)
	}
}

func TestARequestCarriesTheNewestApprovalWhoeverGaveIt(t *testing.T) {
	t.Parallel()
	handler := testserver.ApprovalCarryHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Approved twice", "A spec")
	alices := apitest.ReviewDocument(t, handler, issue.PrimaryArtifactID, "alice", "approved", "")
	apitest.ReviseDocument(t, handler, issue.PrimaryArtifactID, "A spec", "A second spec", 2)
	bobs := apitest.ReviewDocument(t, handler, issue.PrimaryArtifactID, "bob", "approved", "")
	if bobs.Version != 2 || bobs.Actor.ID != "bob" || bobs.Actor.ID == alices.Actor.ID {
		t.Fatalf("second review = %#v, want bob's approval of version 2", bobs)
	}
	apitest.ReviseDocument(t, handler, issue.PrimaryArtifactID, "A second spec", "A third spec", 3)

	requireCarriedApproval(t, apitest.RequestApproval(t, handler, issue.PrimaryArtifactID), bobs)

	changes := apitest.ReviewDocument(t, handler, issue.PrimaryArtifactID, "alice", "changes_requested", "Name the rollback path.")
	if changes.Version != 3 || changes.State != "changes_requested" {
		t.Fatalf("changes requested = %#v, want a changes_requested review of version 3", changes)
	}
	apitest.ReviseDocument(t, handler, issue.PrimaryArtifactID, "A third spec", "A fourth spec", 4)
	requireCarriedApproval(t, apitest.RequestApproval(t, handler, issue.PrimaryArtifactID), bobs)
}

func TestAVersionMoveKeepsTheCarriedApproval(t *testing.T) {
	t.Parallel()
	handler := testserver.ApprovalCarryHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Moving carried approval", "A spec")
	review := apitest.ReviewDocument(t, handler, issue.PrimaryArtifactID, "alice", "approved", "")
	apitest.ReviseDocument(t, handler, issue.PrimaryArtifactID, "A spec", "A revised spec", 2)
	ask := apitest.RequestApproval(t, handler, issue.PrimaryArtifactID)
	requireCarriedApproval(t, ask, review)

	apitest.ReviseDocument(t, handler, issue.PrimaryArtifactID, "A revised spec", "A twice revised spec", 3)
	moved := apitest.ReadCarriedAsk(t, handler, ask.ID)
	if moved.ID != ask.ID || moved.Approval.Version != 3 || moved.Approval.RequestedVersion != 2 {
		t.Fatalf("ask after the version move = %#v, want the same request at version 3, requested at version 2", moved)
	}
	requireCarriedApproval(t, moved, review)
}

const (
	regionAsk = ":::ask{#region urgency=\"low\" multiple=\"false\"}\nWhich region goes first?\n\n- East: The quiet one.\n- West: The busy one.\n:::\n"
)

func requireNoVersionPast(t *testing.T, handler http.Handler, database *store.Store, artifactID string, number int) {
	t.Helper()
	testserver.AwaitSettled(t, database, artifactID)
	versions := apitest.DocumentVersions(t, handler, artifactID)
	if latest := versions[len(versions)-1].Number; latest != number {
		t.Fatalf("latest version = %d, want %d: nothing since wrote a version", latest, number)
	}
}

func requireCarriedByTheAttributeCase(t *testing.T, handler http.Handler, artifactID, login string, from, number int) {
	t.Helper()
	read := apitest.ReadApproval(t, handler, artifactID)
	prefix := fmt.Sprintf("Carried forward from the approval of version %d: the server-owned attributes of its ask blocks", from)
	if read.Approval == nil || read.Approval.State != "approved" || read.Approval.LatestVersion != number ||
		read.Approval.Version == nil || *read.Approval.Version != number || read.Approval.By == nil || read.Approval.By.ID != login ||
		read.Approval.Reason == nil || !strings.HasPrefix(*read.Approval.Reason, prefix) {
		t.Fatalf("approval = %s, want approved by %s at version %d with a reason opening %q", apitest.DescribeApproval(read), login, number, prefix)
	}
}

func TestAnAnswerWritesOneVersionOfItsStateAndTheApprovalIsCarriedAcrossIt(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.SettlingCarryDocuments(t, 20*time.Millisecond)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "The approval stands through the answer",
		"# Plan\n\nThe service ships behind a flag.\n\n> Rollback is a flag flip.\n\n- Announce the dates.\n- Pick the regions.\n")
	artifactID := issue.PrimaryArtifactID
	apitest.ReviewDocument(t, handler, artifactID, "alice", "approved", "")
	asks := apitest.InsertDecisionBlocks(t, handler, issue.Key, artifactID, apitest.WaveAsk+"\n"+regionAsk, 2,
		map[string]string{"wave": "How many regions take the first wave?", "region": "Which region goes first?"})
	if got := apitest.ReadApproval(t, handler, artifactID); got.Approval.State != "stale" {
		t.Fatalf("approval after the block insert = %#v, want stale", got.Approval)
	}

	apitest.AnswerDecisionBlock(t, handler, asks["wave"], "alice", []string{"Two"}, "Two regions first.", nil)
	answered := testserver.RequireStateVersionsPast(t, handler, database, artifactID, 2, 1)
	apitest.RequireNoCarry(t, handler, artifactID, 1, "stale")

	apitest.ApproveVersion(t, handler, artifactID, "alice", answered)
	first := testserver.ReadBlockAsk(t, handler, asks["wave"])
	if first.State != "answered" || first.Answer == nil || first.Answer.User != "alice" {
		t.Fatalf("ask after the answer = state %q answer %#v, want alice's answer", first.State, first.Answer)
	}
	apitest.AnswerDecisionBlock(t, handler, asks["wave"], "alice", []string{"Five"}, "Half of them.", &first.Answer.At)
	if resolved := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/asks/"+asks["region"]+"/resolve", map[string]any{
		"kind": "resolved", "reason": "Decided in the kickoff.", "actor": apitest.SessionActor(),
	}); resolved.Code != http.StatusOK {
		t.Fatalf("resolve the second block: status=%d body=%s", resolved.Code, resolved.Body.String())
	}
	latest := testserver.RequireStateVersionsPast(t, handler, database, artifactID, answered, 0)
	requireCarriedByTheAttributeCase(t, handler, artifactID, "alice", answered, latest)
	if changed := testserver.ReadBlockAsk(t, handler, asks["wave"]); changed.Answer == nil || !reflect.DeepEqual(changed.Answer.Selected, []string{"Five"}) {
		t.Fatalf("ask after the change = %#v, want alice's answer Five", changed.Answer)
	}
	if region := testserver.ReadBlockAsk(t, handler, asks["region"]); region.State != "resolved" {
		t.Fatalf("second block's ask = %q, want resolved", region.State)
	}
	apitest.RequireNoAnswerAttributes(t, "version 2", testserver.VersionMarkdown(t, handler, artifactID, 2))
	for _, event := range apitest.CarryEvents(t, handler, issue.Key) {
		if event.Type == "ask.opened" && apitest.DecodePayload[struct {
			Kind string `json:"kind"`
		}](t, event).Kind == "approval" {
			t.Fatalf("the answers opened an approval request: %s", event.Payload)
		}
	}
}

func TestAnAnswerAResolveAndADeclineLeaveAnApprovalRequestWithThePerson(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.SettlingCarryDocuments(t, 20*time.Millisecond)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "The request stays with the person", "# Plan\n\nThe service ships behind a flag.\n")
	artifactID := issue.PrimaryArtifactID
	windowAsk := ":::ask{#window urgency=\"low\" multiple=\"false\"}\nWhich window takes the rollout?\n\n- Night: The quiet hours.\n- Day: The busy hours.\n:::\n"
	asks := apitest.InsertDecisionBlocks(t, handler, issue.Key, artifactID, apitest.WaveAsk+"\n"+regionAsk+"\n"+windowAsk, 2, map[string]string{
		"wave": "How many regions take the first wave?", "region": "Which region goes first?", "window": "Which window takes the rollout?",
	})
	testserver.AwaitSettled(t, database, artifactID)
	request := apitest.RequestApproval(t, handler, artifactID)
	named := request.Approval.Version
	if ask := testserver.ReadBlockAsk(t, handler, request.ID); ask.WaitingOn != "human" || request.Approval.RequestedVersion != named {
		t.Fatalf("the request reads waiting on %q at version %d requested at %d, want it waiting on the person", ask.WaitingOn, named, request.Approval.RequestedVersion)
	}
	for _, act := range []struct {
		what string
		make func(t *testing.T)
	}{
		{"an answer", func(t *testing.T) {
			apitest.AnswerDecisionBlock(t, handler, asks["wave"], "alice", []string{"Two"}, "Two regions first.", nil)
		}},
		{"a resolve", func(t *testing.T) {
			if resolved := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/asks/"+asks["region"]+"/resolve", map[string]any{
				"kind": "resolved", "reason": "Decided in the kickoff.", "actor": apitest.SessionActor(),
			}); resolved.Code != http.StatusOK {
				t.Fatalf("resolve the region ask: status=%d body=%s", resolved.Code, resolved.Body.String())
			}
		}},
		{"a decline", func(t *testing.T) {
			if declined := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+asks["window"]+"/decline",
				map[string]any{"note": "Not mine to say."}, "alice"); declined.Code != http.StatusOK {
				t.Fatalf("decline the window ask: status=%d body=%s", declined.Code, declined.Body.String())
			}
		}},
	} {
		seq := apitest.LatestIssueSeq(t, database, issue.Key)
		act.make(t)
		wrote := testserver.RequireStateVersionsPast(t, handler, database, artifactID, named, 1)
		moved := apitest.ReadCarriedAsk(t, handler, request.ID)
		if ask := testserver.ReadBlockAsk(t, handler, request.ID); ask.State != "open" || ask.WaitingOn != "human" ||
			moved.Approval.Version != wrote || moved.Approval.RequestedVersion != wrote {
			t.Errorf("the version %s wrote moved the approval request to its agent: the request reads %s waiting on %q at version %d requested at %d, want it waiting on the person at version %d requested at %d",
				act.what, ask.State, ask.WaitingOn, moved.Approval.Version, moved.Approval.RequestedVersion, wrote, wrote)
		}
		var edits []apitest.LoggedEvent
		for _, event := range apitest.IssueEventsAfter(t, database, issue.Key, seq) {
			if event.Kind == "ask.edited" && event.Id == request.ID {
				edits = append(edits, event)
			}
		}
		if len(edits) != 1 || !edits[0].Quiet || edits[0].Notify {
			t.Errorf("the move of the request to the version %s wrote = %+v, want one quiet ask.edited that notifies nobody", act.what, edits)
		}
		named = wrote
	}
	if read := apitest.ReadApproval(t, handler, artifactID); read.Approval == nil || read.Approval.State != "awaiting" || read.Approval.WaitingOn != "human" {
		t.Errorf("the spec's approval after the answer, the resolve and the decline = %s, want awaiting the person", apitest.DescribeApproval(read))
	}
}

func TestAnAgentEditBesideAnAnswerSupersedesTheApprovalAndItsVersionHoldsNoAnswer(t *testing.T) {
	t.Parallel()
	handler, _, documents := testserver.SettlingCarryDocuments(t, apitest.PastTheRun)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Answer beside an edit", "Context\n")
	apitest.InsertDecisionMarkdown(t, handler, issue.PrimaryArtifactID, apitest.WaveAsk+"\n"+regionAsk, 2)
	asks := apitest.SettledDecisionBlocks(t, handler, documents, issue.Key, issue.PrimaryArtifactID,
		map[string]string{"wave": "How many regions take the first wave?", "region": "Which region goes first?"})
	apitest.ApproveVersion(t, handler, issue.PrimaryArtifactID, "alice", 2)

	apitest.AnswerDecisionBlock(t, handler, asks["wave"], "alice", []string{"Two"}, "", nil)
	apitest.ReviseDocument(t, handler, issue.PrimaryArtifactID, "Which region goes first?", "Which cloud region goes first?", 3)
	markdown := testserver.VersionMarkdown(t, handler, issue.PrimaryArtifactID, 3)
	if !strings.Contains(markdown, "Which cloud region goes first?") {
		t.Fatalf("version 3 = %s, want it to hold the agent's edit", markdown)
	}
	apitest.RequireNoAnswerAttributes(t, "version 3", markdown)
	apitest.RequireNoCarry(t, handler, issue.PrimaryArtifactID, 1, "stale")
	if ask := testserver.ReadBlockAsk(t, handler, asks["wave"]); ask.State != "answered" || ask.Answer == nil || ask.Answer.User != "alice" {
		t.Fatalf("the answered block's ask = state %q answer %#v, want alice's answer on it", ask.State, ask.Answer)
	}
}

func TestARewordOfAnAnsweredBlockDoesNotCarryAndTheDecidedWordingWrittenBackDoes(t *testing.T) {
	t.Parallel()
	handler, _, documents := testserver.SettlingCarryDocuments(t, apitest.PastTheRun)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Reword under the answer", "Context\n\n"+regionAsk)
	asks := apitest.SettledDecisionBlocks(t, handler, documents, issue.Key, issue.PrimaryArtifactID, map[string]string{"region": "Which region goes first?"})
	apitest.AnswerDecisionBlock(t, handler, asks["region"], "alice", []string{"East"}, "", nil)
	apitest.InsertDecisionMarkdown(t, handler, issue.PrimaryArtifactID, apitest.WaveAsk, 2)
	for id, ask := range apitest.SettledDecisionBlocks(t, handler, documents, issue.Key, issue.PrimaryArtifactID, map[string]string{"wave": "How many regions take the first wave?"}) {
		asks[id] = ask
	}
	apitest.ApproveVersion(t, handler, issue.PrimaryArtifactID, "alice", 2)

	apitest.AnswerDecisionBlock(t, handler, asks["wave"], "alice", []string{"Two"}, "", nil)
	apitest.ReviseDocument(t, handler, issue.PrimaryArtifactID, "Which region goes first?", "Which region goes last?", 3)
	markdown := testserver.VersionMarkdown(t, handler, issue.PrimaryArtifactID, 3)
	if !strings.Contains(markdown, "Which region goes last?") {
		t.Fatalf("version 3 = %s, want it to hold the agent's reword", markdown)
	}
	apitest.RequireNoAnswerAttributes(t, "version 3", markdown)
	apitest.RequireNoCarry(t, handler, issue.PrimaryArtifactID, 1, "stale")

	apitest.SettledVersion(t, handler, documents, issue.PrimaryArtifactID, 4)
	if restored, approved := testserver.VersionMarkdown(t, handler, issue.PrimaryArtifactID, 4), testserver.VersionMarkdown(t, handler, issue.PrimaryArtifactID, 2); apitest.AskServerAttribute.ReplaceAllString(restored, "") != apitest.AskServerAttribute.ReplaceAllString(approved, "") || strings.Contains(restored, "goes last?") {
		t.Fatalf("version 4 = %s, want settlement to have written the decided wording back, giving the approved version 2's text %s but for its ask blocks' server-owned attributes", restored, approved)
	}
	apitest.RequireReviewCarriedWith(t, handler, issue.PrimaryArtifactID, 4, 2, apitest.AttributeRemovalSentence(2), nil)
}

func TestAForgedServerAttributeOnADecidedBlockCarriesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		attribute string
		forged    any
		rendered  string
	}{
		{"state", "resolved", `state="resolved"`},
		{"answered_by", "mallory", `answered_by="mallory"`},
		{"answered_at", "2026-01-01T00:00:00Z", `answered_at="2026-01-01T00:00:00Z"`},
		{"invalid", "forged", ""},
		{"copied_from", "00000000-0000-0000-0000-000000000000", `copied_from="00000000-0000-0000-0000-000000000000"`},
		{"copied_from_document", "dispatch://TEST/artifact/other", `copied_from_document="dispatch://TEST/artifact/other"`},
	} {
		t.Run(tc.attribute, func(t *testing.T) {
			handler, database, documents := testserver.SettlingCarryDocuments(t, apitest.PastTheRun)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Forged "+tc.attribute+" under the answer", "Context\n\n"+regionAsk)
			asks := apitest.SettledDecisionBlocks(t, handler, documents, issue.Key, issue.PrimaryArtifactID, map[string]string{"region": "Which region goes first?"})
			apitest.AnswerDecisionBlock(t, handler, asks["region"], "alice", []string{"East"}, "", nil)
			apitest.InsertDecisionMarkdown(t, handler, issue.PrimaryArtifactID, apitest.WaveAsk, 2)
			for id, ask := range apitest.SettledDecisionBlocks(t, handler, documents, issue.Key, issue.PrimaryArtifactID, map[string]string{"wave": "How many regions take the first wave?"}) {
				asks[id] = ask
			}
			apitest.ApproveVersion(t, handler, issue.PrimaryArtifactID, "alice", 2)

			apitest.AnswerDecisionBlock(t, handler, asks["wave"], "alice", []string{"Two"}, "", nil)
			apitest.SetLiveBlockAttributes(t, documents, issue.PrimaryArtifactID, "region", map[string]any{tc.attribute: tc.forged})
			named := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/versions", map[string]any{"summary": "Name the forged " + tc.attribute, "actor": apitest.SessionActor()})
			if named.Code != http.StatusCreated {
				t.Fatalf("name the version holding the forged %s: status=%d body=%s", tc.attribute, named.Code, named.Body.String())
			}
			apitest.WaitForArtifactVersion(t, handler, issue.PrimaryArtifactID, 3)
			markdown := testserver.VersionMarkdown(t, handler, issue.PrimaryArtifactID, 3)
			if !strings.Contains(markdown, "How many regions take the first wave?") {
				t.Fatalf("version 3 = %s, want it to hold the second block", markdown)
			}
			if tc.rendered != "" && !strings.Contains(markdown, tc.rendered) {
				t.Fatalf("version 3 = %s, want it to show the forged %s", markdown, tc.attribute)
			}
			apitest.RequireNoCarry(t, handler, issue.PrimaryArtifactID, 1, "stale")

			if tc.rendered == "" {
				settledWithoutVersion(t, database, documents, issue.PrimaryArtifactID)
				if latest := apitest.ReadApproval(t, handler, issue.PrimaryArtifactID).Approval.LatestVersion; latest != 3 {
					t.Fatalf("latest version = %d, want settlement's repair of %s to write none", latest, tc.attribute)
				}
				apitest.RequireNoCarry(t, handler, issue.PrimaryArtifactID, 1, "stale")
				return
			}
			apitest.SettledVersion(t, handler, documents, issue.PrimaryArtifactID, 4)
			if restored, approved := testserver.VersionMarkdown(t, handler, issue.PrimaryArtifactID, 4), testserver.VersionMarkdown(t, handler, issue.PrimaryArtifactID, 2); apitest.AskServerAttribute.ReplaceAllString(restored, "") != apitest.AskServerAttribute.ReplaceAllString(approved, "") || strings.Contains(restored, tc.rendered) {
				t.Fatalf("version 4 = %s, want settlement to have taken the forged %s off, giving the approved version 2's text %s but for the second block's kept state", restored, tc.attribute, approved)
			}
			apitest.RequireReviewCarriedWith(t, handler, issue.PrimaryArtifactID, 4, 2, apitest.AttributeRemovalSentence(2), nil)
		})
	}
}

func settledWithoutVersion(t *testing.T, database *store.Store, documents *docs.Service, artifactID string) {
	t.Helper()
	owed := func() bool {
		var pending bool
		if err := database.Pool.QueryRow(context.Background(), `select exists(select 1 from doc_settlements_pending where artifact_id = $1)`, artifactID).Scan(&pending); err != nil {
			t.Fatalf("read the document's pending settlement: %v", err)
		}
		return pending
	}
	if !owed() {
		t.Fatal("the document owes no settlement, want the live write's settlement still owed")
	}
	documents.SettleNow(artifactID)
	apitest.WaitUntil(t, "the document's settlement to commit (its pending-settlement row gone)", func() bool { return !owed() })
}

func TestAnUploadOfTheShapedPointersOfAnAnsweredAskAloneSupersedesTheApproval(t *testing.T) {
	t.Parallel()
	handler := testserver.ApprovalCarryHandler(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "TEST project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	const words = "Which store holds the corpus?"
	created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "TEST", "title": "The agent's upload of the pointers", "force": true, "actor": apitest.SessionActor(),
		"spec": "# Plan\n\n:::requirement{#r1}\nThe store holds the corpus.\n:::\n\n" +
			":::requirement{#r2}\nA reader names the database a reading came from.\n:::\n\n" +
			":::ask{#a1 urgency=\"med\" multiple=\"false\"}\n" + words + "\n\n- Postgres: The one we run\n- Files: A directory\n:::\n",
	})
	apitest.RequireAgentWrite(t, "the agent's issue", created, http.StatusCreated)
	issue := apitest.DecodeBody[model.Issue](t, created)
	asks := apitest.ReadingAsksOpened(t, handler, issue.Key, map[string]string{"a1": words})
	testserver.AgentEdit(t, handler, issue.PrimaryArtifactID, 2, map[string]string{
		"op": "insert", "after": "end", "markdown": "## Notes\n\nThe corpus stays in one place.",
	})
	apitest.AnswerDecisionBlock(t, handler, asks["a1"], "alice", []string{"Postgres"}, "Postgres, the database we back up.", nil)
	apitest.WaitForArtifactVersion(t, handler, issue.PrimaryArtifactID, 3)
	approval := apitest.ReviewDocument(t, handler, issue.PrimaryArtifactID, "alice", "approved", "")

	markdown := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID)
	const opener = `:::ask{#a1 urgency="med" multiple="false"`
	if !strings.Contains(markdown, opener) {
		t.Fatalf("the approved spec reads\n%s\nwant its ask opening %q", markdown, opener)
	}
	pointers := ` shaped="dispatch://` + issue.Key + `/spec#b-r1 dispatch://` + issue.Key + `/spec#b-r2"`
	written := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]any{
		"actor": apitest.SessionActor(), "name": "spec.md",
		"content":      strings.Replace(markdown, opener, opener+pointers, 1),
		"precondition": apitest.UploadBase(t, handler, issue.PrimaryArtifactID),
	})
	advice := testserver.AdviceFromResponse(t, written.Code, written.Body.String())
	apitest.WaitForArtifactVersion(t, handler, issue.PrimaryArtifactID, approval.Version+1)
	testserver.RequireSupersededByTheWrite(t, handler, apitest.ReadingFixture{IssueKey: issue.Key, ArtifactID: issue.PrimaryArtifactID, Approval: approval}, advice,
		"an agent's upload of the shaped pointers alone")
}

func TestAParagraphEditBeforeTheAnswerDoesNotCarry(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.SettlingCarryDocuments(t, 20*time.Millisecond)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Paragraph changed", "The service ships behind a flag.\n")
	asks := apitest.InsertDecisionBlocks(t, handler, issue.Key, issue.PrimaryArtifactID, apitest.WaveAsk, 2, map[string]string{"wave": "How many regions take the first wave?"})
	apitest.ApproveVersion(t, handler, issue.PrimaryArtifactID, "alice", 2)
	apitest.ReviseDocument(t, handler, issue.PrimaryArtifactID, "behind a flag.", "behind a flag and a canary.", 3)

	apitest.AnswerDecisionBlock(t, handler, asks["wave"], "alice", []string{"Two"}, "", nil)
	testserver.RequireStateVersionsPast(t, handler, database, issue.PrimaryArtifactID, 3, 1)
	apitest.RequireNoCarry(t, handler, issue.PrimaryArtifactID, 1, "stale")
}

func TestAnswersByHumansOtherThanTheApproverWriteTheirStatesVersionsAndTheApprovalIsCarried(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.SettlingCarryDocuments(t, 20*time.Millisecond)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Approved by another", "Context\n\n"+apitest.WaveAsk+"\n"+regionAsk)
	asks := apitest.IndexedDecisionBlocks(t, handler, issue.Key, issue.PrimaryArtifactID,
		map[string]string{"wave": "How many regions take the first wave?", "region": "Which region goes first?"})
	apitest.ApproveVersion(t, handler, issue.PrimaryArtifactID, "bob", 1)

	apitest.AnswerDecisionBlock(t, handler, asks["wave"], "alice", []string{"Two"}, "", nil)
	apitest.AnswerDecisionBlock(t, handler, asks["region"], "bob", []string{"East"}, "", nil)
	latest := testserver.RequireStateVersionsPast(t, handler, database, issue.PrimaryArtifactID, 1, 0)
	requireCarriedByTheAttributeCase(t, handler, issue.PrimaryArtifactID, "bob", 1, latest)
	for block, answerer := range map[string]string{"wave": "alice", "region": "bob"} {
		if ask := testserver.ReadBlockAsk(t, handler, asks[block]); ask.State != "answered" || ask.Answer == nil || ask.Answer.User != answerer {
			t.Fatalf("the %s block's ask = state %q answer %#v, want %s's answer", block, ask.State, ask.Answer, answerer)
		}
	}
}

func TestAnAnswerByAHumanWhoseLatestReviewRequestsChangesDoesNotCarry(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.SettlingCarryDocuments(t, 20*time.Millisecond)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Answerer requested changes", "Context\n")
	apitest.ReviewDocument(t, handler, issue.PrimaryArtifactID, "alice", "approved", "")
	asks := apitest.InsertDecisionBlocks(t, handler, issue.Key, issue.PrimaryArtifactID, apitest.WaveAsk, 2, map[string]string{"wave": "How many regions take the first wave?"})
	apitest.ReviewDocument(t, handler, issue.PrimaryArtifactID, "alice", "changes_requested", "Name the rollback path.")

	apitest.AnswerDecisionBlock(t, handler, asks["wave"], "alice", []string{"Two"}, "", nil)
	testserver.RequireStateVersionsPast(t, handler, database, issue.PrimaryArtifactID, 2, 1)
	apitest.RequireNoCarry(t, handler, issue.PrimaryArtifactID, 2, "changes_requested")
}

func TestAnAnswerAfterAnotherHumanRequestedChangesDoesNotCarry(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.SettlingCarryDocuments(t, 20*time.Millisecond)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Another requested changes", "Context\n")
	apitest.ReviewDocument(t, handler, issue.PrimaryArtifactID, "alice", "approved", "")
	asks := apitest.InsertDecisionBlocks(t, handler, issue.Key, issue.PrimaryArtifactID, apitest.WaveAsk, 2, map[string]string{"wave": "How many regions take the first wave?"})
	apitest.ReviewDocument(t, handler, issue.PrimaryArtifactID, "bob", "changes_requested", "Name the rollback path.")

	apitest.AnswerDecisionBlock(t, handler, asks["wave"], "alice", []string{"Two"}, "", nil)
	testserver.RequireStateVersionsPast(t, handler, database, issue.PrimaryArtifactID, 2, 1)
	apitest.RequireNoCarry(t, handler, issue.PrimaryArtifactID, 2, "changes_requested")
}

func TestADeletedAndRestoredAnsweredBlockIsApprovedOnceItsTextIsTheApprovedText(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.SettlingCarryDocuments(t, 20*time.Millisecond)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Answered block restored", "Context\n\n"+regionAsk)
	asks := apitest.IndexedDecisionBlocks(t, handler, issue.Key, issue.PrimaryArtifactID, map[string]string{"region": "Which region goes first?"})
	apitest.AnswerDecisionBlock(t, handler, asks["region"], "alice", []string{"East"}, "", nil)
	answered := testserver.RequireStateVersionsPast(t, handler, database, issue.PrimaryArtifactID, 1, 1)
	apitest.ApproveVersion(t, handler, issue.PrimaryArtifactID, "alice", answered)
	deleteRegion := map[string]any{
		"actor":        apitest.SessionActor(),
		"ops":          []map[string]string{{"op": "delete", "block": "region"}},
		"precondition": apitest.UploadBase(t, handler, issue.PrimaryArtifactID),
	}
	if refused := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", deleteRegion); refused.Code != http.StatusConflict ||
		apitest.DecodeBody[apitest.RefusalAnswer](t, refused).Code != apicode.AnsweredAskKept.Name() {
		t.Fatalf("the agent deletes the answered block: status=%d body=%s, want 409 %s", refused.Code, refused.Body.String(), apicode.AnsweredAskKept.Name())
	}
	requireNoVersionPast(t, handler, database, issue.PrimaryArtifactID, answered)
	deleted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", deleteRegion, "alice")
	if deleted.Code != http.StatusOK {
		t.Fatalf("delete the answered block: status=%d body=%s", deleted.Code, deleted.Body.String())
	}
	apitest.WaitForArtifactVersion(t, handler, issue.PrimaryArtifactID, answered+1)
	apitest.RequireNoCarry(t, handler, issue.PrimaryArtifactID, 1, "stale")

	restored := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"actor": apitest.SessionActor(),
		"ops":   []map[string]string{{"op": "insert", "after": "end", "markdown": regionAsk}},
	})
	if restored.Code != http.StatusOK {
		t.Fatalf("insert the answered block again: status=%d body=%s", restored.Code, restored.Body.String())
	}
	inserted := answered + 2
	apitest.WaitForArtifactVersion(t, handler, issue.PrimaryArtifactID, inserted)
	latest := testserver.RequireStateVersionsPast(t, handler, database, issue.PrimaryArtifactID, inserted, 1)
	if restoredText, approvedText := testserver.VersionMarkdown(t, handler, issue.PrimaryArtifactID, latest), testserver.VersionMarkdown(t, handler, issue.PrimaryArtifactID, answered); restoredText != approvedText {
		t.Fatalf("version %d = %s, want the approved version %d's text, %s", latest, restoredText, answered, approvedText)
	}
	if ask := testserver.ReadBlockAsk(t, handler, asks["region"]); ask.State != "answered" || ask.Answer == nil || ask.Answer.User != "alice" {
		t.Fatalf("the block's ask after the delete and the insert = state %q answer %#v, want alice's answer kept", ask.State, ask.Answer)
	}
	apitest.AwaitTextShows(t, handler, issue.PrimaryArtifactID, "the row's answer on the restored block",
		apitest.Contains(`:::ask{#region urgency="low" multiple="false"}`, `#region state="answered" answered_by="alice"`), nil)
	apitest.RequireReviewCarriedWith(t, handler, issue.PrimaryArtifactID, latest, answered, apitest.RestoreSentence(answered), nil)
	if read := apitest.ReadApproval(t, handler, issue.PrimaryArtifactID); read.Approval == nil || read.Approval.By == nil || read.Approval.By.ID != "alice" ||
		read.Approval.Reason == nil || *read.Approval.Reason != apitest.RestoreSentence(answered) {
		t.Fatalf("approval = %s, want approved by alice at version %d with the reason %q", apitest.DescribeApproval(read), latest, apitest.RestoreSentence(answered))
	}
	reviews := apitest.DocumentReviews(t, handler, issue.PrimaryArtifactID)
	for _, review := range reviews {
		if review.Version == answered+1 {
			t.Fatalf("reviews = %+v, want none at version %d: the delete's version carried nothing", reviews, answered+1)
		}
	}
}

func TestAnAnswerThroughACopysSourceWritesOneStateVersionOfEachDocumentAndCarriesBothApprovals(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.SettlingCarryDocuments(t, 20*time.Millisecond)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Copied block", "Context\n\n"+apitest.WaveAsk)
	asks := apitest.IndexedDecisionBlocks(t, handler, issue.Key, issue.PrimaryArtifactID, map[string]string{"wave": "How many regions take the first wave?"})
	uploaded := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]any{
		"actor": apitest.SessionActor(), "name": "spec-record.md", "content": testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID),
	})
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the record copy: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	copied := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact.ID
	apitest.AwaitTextShows(t, handler, copied, "its open source", apitest.Contains(`state="open" copied_from="`+asks["wave"]+`"`), nil)
	testserver.AwaitSettled(t, database, copied)
	copyVersions := apitest.DocumentVersions(t, handler, copied)
	copyLatest := copyVersions[len(copyVersions)-1].Number
	apitest.RequireNoAnswerAttributes(t, "the copy's latest version", testserver.VersionMarkdown(t, handler, copied, copyLatest))
	apitest.ApproveVersion(t, handler, copied, "alice", copyLatest)
	apitest.ApproveVersion(t, handler, issue.PrimaryArtifactID, "alice", 1)

	apitest.AnswerDecisionBlock(t, handler, asks["wave"], "alice", []string{"Two"}, "", nil)
	apitest.AwaitTextShows(t, handler, copied, "its source's answer", apitest.Contains(`state="answered" answered_by="alice"`, `copied_from="`+asks["wave"]+`"`), nil)
	specLatest := testserver.RequireStateVersionsPast(t, handler, database, issue.PrimaryArtifactID, 1, 1)
	copyAnswered := testserver.RequireStateVersionsPast(t, handler, database, copied, copyLatest, 1)
	requireCarriedByTheAttributeCase(t, handler, issue.PrimaryArtifactID, "alice", 1, specLatest)
	requireCarriedByTheAttributeCase(t, handler, copied, "alice", copyLatest, copyAnswered)
}

func TestTheCarrysAnswerAndTheRequestsMoveTakeARevisionEach(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.SettlingCarryDocuments(t, 20*time.Millisecond)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Request moved and answered at once", "Context\n")
	apitest.ReviewDocument(t, handler, issue.PrimaryArtifactID, "alice", "approved", "")
	apitest.ReviseDocument(t, handler, issue.PrimaryArtifactID, "Context", "Context, revised", 2)
	request := apitest.RequestApproval(t, handler, issue.PrimaryArtifactID)
	if request.Approval.Version != 2 {
		t.Fatalf("request = %#v, want one at version 2", request.Approval)
	}
	apitest.RequireAskParts(t, database, request.ID, "the request", "b1@1 b2@1 b3@1", 1)

	apitest.ReviseDocument(t, handler, issue.PrimaryArtifactID, "Context, revised", "Context", 3)
	answered := testserver.ReadBlockAsk(t, handler, request.ID)
	if answered.State != "answered" || answered.Approval == nil || answered.Approval.Version != 3 {
		t.Fatalf("request after the carry = state %q approval %#v, want it answered at version 3", answered.State, answered.Approval)
	}
	apitest.RequireAskParts(t, database, request.ID, "the carry", "b1@2 b2@1 b3@1 b4@3", 3)
	if answered.EditedAt == nil {
		t.Fatal("the request carries no edited_at after the move")
	}
	edited, err := time.Parse(time.RFC3339Nano, *answered.EditedAt)
	if err != nil {
		t.Fatalf("read the request's edited_at %q: %v", *answered.EditedAt, err)
	}
	if changed := askPartChangedAt(t, database, request.ID, "b1"); !changed.Equal(edited) {
		t.Fatalf("the question part changed at %v, want the rewording's own time %v", changed, edited)
	}
}

func TestACarryOnOneDocumentOfATwoDocumentRequestLeavesItOpen(t *testing.T) {
	t.Parallel()
	handler := testserver.ApprovalCarryHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Carry one of two", "Context\n")
	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", "# Verification\n\nOne.\n")
	apitest.ReviewDocument(t, handler, issue.PrimaryArtifactID, "alice", "approved", "")
	apitest.ReviseDocument(t, handler, issue.PrimaryArtifactID, "Context", "Context, revised", 2)
	request := apitest.RequestApprovalWithVerification(t, handler, issue.PrimaryArtifactID)
	if request.Approval.Version != 2 || request.Approval.Approved == nil || request.Approval.Approved.Version != 1 {
		t.Fatalf("request = %#v, want one at spec version 2 following the approval of version 1", request.Approval)
	}

	apitest.ReviseDocument(t, handler, issue.PrimaryArtifactID, "Context, revised", "Context", 3)
	apitest.RequireReviewCarriedWith(t, handler, issue.PrimaryArtifactID, 3, 1, apitest.RestoreSentence(1), &request.ID)
	if still := testserver.ReadBlockAsk(t, handler, request.ID); still.State != "open" {
		t.Fatalf("request after the carry = %q, want it still open for the Verification document", still.State)
	}
	apitest.RequireNoCarry(t, handler, verification.Artifact.ID, 0, "awaiting")

	apitest.ReviewDocument(t, handler, verification.Artifact.ID, "alice", "approved", "")
	answered := testserver.ReadBlockAsk(t, handler, request.ID)
	if answered.State != "answered" {
		t.Fatalf("request after the Verification document's approval = %q, want answered", answered.State)
	}
	for _, both := range []struct {
		artifactID string
		version    int
	}{{issue.PrimaryArtifactID, 3}, {verification.Artifact.ID, 1}} {
		got := apitest.ReadApproval(t, handler, both.artifactID)
		if got.Approval == nil || got.Approval.State != "approved" || got.Approval.Version == nil || *got.Approval.Version != both.version {
			t.Fatalf("approval of %s = %#v, want approved at version %d", both.artifactID, got.Approval, both.version)
		}
	}
}

func TestACarryOnTheVerificationDocumentAnswersTheRequestWhenTheSpecStandsApproved(t *testing.T) {
	t.Parallel()
	handler := testserver.ApprovalCarryHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Carry the verification", "Context\n")
	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", "# Verification\n\nOne.\n")
	apitest.ReviewDocument(t, handler, issue.PrimaryArtifactID, "alice", "approved", "")
	apitest.ReviewDocument(t, handler, verification.Artifact.ID, "alice", "approved", "")
	apitest.ReviseDocument(t, handler, verification.Artifact.ID, "One.", "One, revised.", 2)
	request := apitest.RequestApprovalWithVerification(t, handler, issue.PrimaryArtifactID)
	if request.Approval.Version != 1 {
		t.Fatalf("request = %#v, want one at spec version 1", request.Approval)
	}

	apitest.ReviseDocument(t, handler, verification.Artifact.ID, "One, revised.", "One.", 3)
	apitest.RequireReviewCarriedWith(t, handler, verification.Artifact.ID, 3, 1, apitest.RestoreSentence(1), &request.ID)
	answered := testserver.ReadBlockAsk(t, handler, request.ID)
	if answered.State != "answered" || answered.Answer == nil || answered.Answer.User != "alice" ||
		!reflect.DeepEqual(answered.Answer.Selected, []string{"Approve"}) {
		t.Fatalf("request after the carry = state %q answer %#v, want Approve by alice", answered.State, answered.Answer)
	}
}
