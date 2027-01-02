//go:build testhooks

package asks_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

var outsideApprovalOptions = []apitest.OutsideOption{
	{Label: "Approve", Description: "Approve this version of the document."},
	{Label: "Request changes", Description: "Say what must change before it can be approved."},
}

func TestFirstApprovalRequestsSentAtOnceOpenOneRequest(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	first, second := rig.backends(t)
	sessions := []string{"session-asks-first", "session-asks-second", "session-asks-third"}
	for index, versions := range [][3]string{{"v1", "v2", "v1"}, {"v2", "v1", "v2"}} {
		t.Run(versions[0]+", then "+versions[1], func(t *testing.T) {
			issue := apitest.CreateOutsideIssue(t, rig.handler, "ONCE", fmt.Sprintf("Approve at once %d", index), "A spec.\n")
			request := func(turn int) func(http.Handler) *httptest.ResponseRecorder {
				return func(handler http.Handler) *httptest.ResponseRecorder {
					return apitest.OutsideSession(sessions[turn]).Send(t, handler, http.MethodPost, apitest.ApprovalRequestsAt(versions[turn], issue.Spec), nil)
				}
			}

			answers := rig.queue(t, issue.Key, outsideWriter{backend: first, send: request(0)}, outsideWriter{backend: second, send: request(1)})
			answers = append(answers, request(2)(rig.handler))

			asks := apitest.OutsideAsksOf(t, rig.handler, issue.Key, "all")
			if len(asks) != 1 || asks[0].Kind != "approval" || asks[0].State != "open" {
				t.Fatalf("two first requests and a later one leave the asks %s, want one open request", apitest.AsJSON(t, asks))
			}
			if followers := asks[0].Followers(); !slices.Equal(followers, sessions) {
				t.Errorf("the sessions that follow the request = %v, want each that asked, %v", followers, sessions)
			}
			stated := make([]string, len(sessions))
			for index, session := range sessions {
				stated[index] = "followed_by session " + session
			}
			if edges := outsideReferences(t, rig.handler, asks[0], "followed_by"); !slices.Equal(edges, stated) {
				t.Errorf("the graph states the followers %q, want each session that asked, %q", edges, stated)
			}
			for turn, status := range []int{http.StatusCreated, http.StatusOK, http.StatusOK} {
				if answers[turn].Code != status {
					t.Fatalf("request %d: status=%d body=%s, want %d", turn+1, answers[turn].Code, answers[turn].Body.String(), status)
				}
				if read := apitest.DecodeBody[apitest.OutsideApprovalAnswer](t, answers[turn]); read.Ask == nil || read.Ask.ID != asks[0].ID {
					t.Errorf("request %d answers %s, want the one request %s", turn+1, answers[turn].Body.String(), asks[0].ID)
				}
			}
			line := func(event, actor, id, ask, session, by string) string {
				return fmt.Sprintf("%s: actor %q, id %q, ask_id %q, session_id %q, by %q", event, actor, id, ask, session, by)
			}
			var events []string
			for _, event := range outsideEventsOf(t, rig.handler, issue.Key) {
				events = append(events, line(event.Type, event.Actor.ID, event.Payload.ID, event.Payload.AskID, event.Payload.SessionID, event.Payload.By.ID))
			}
			if want := []string{
				line("issue.created", "alice", "", "", "", ""),
				line("ask.opened", sessions[0], asks[0].ID, "", "", ""),
				line("ask.follower_added", sessions[1], "", asks[0].ID, sessions[1], sessions[1]),
				line("ask.follower_added", sessions[2], "", asks[0].ID, sessions[2], sessions[2]),
			}; !slices.Equal(events, want) {
				t.Errorf("two first requests and a later one leave the events %q, want %q", events, want)
			}
		})
	}
}

func TestApprovalOfAnImageOrAFileIsRefusedAndOpensNoRequest(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	issue := apitest.CreateOutsideIssue(t, rig.handler, "FILES", "Files beside the spec", "A spec.\n")
	image := apitest.UploadImage(t, rig.handler, issue.Key, "shot.png", "pixels").Artifact
	stored := apitest.MultipartRequest(t, rig.handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{"name": "notes.txt"},
		"notes.txt", "text/plain", []byte("Plain notes.\n"), "alice")
	if stored.Code != http.StatusCreated {
		t.Fatalf("upload the file: status=%d body=%s", stored.Code, stored.Body.String())
	}
	file := apitest.DecodeBody[apitest.UploadedArtifact](t, stored).Artifact
	events := len(outsideEventsOf(t, rig.handler, issue.Key))

	for _, artifact := range []struct{ kind, id string }{{"image", image.ID}, {"file", file.ID}} {
		for _, version := range []string{"v1", "v2"} {
			for _, caller := range []apitest.OutsideCaller{apitest.OutsidePerson("alice"), apitest.OutsideSession("session-approves-a-file")} {
				response := caller.Send(t, rig.handler, http.MethodPost, apitest.ApprovalRequestsAt(version, artifact.id), map[string]any{})
				t.Run(version+" approval request of the "+artifact.kind+" by a "+caller.Actor().Kind, func(t *testing.T) {
					apitest.RequireRefused(t, response, http.StatusBadRequest, "NOT_DOCUMENT")
				})
			}
		}
	}

	if asks := apitest.OutsideAsksOf(t, rig.handler, issue.Key, "all"); len(asks) != 0 {
		t.Fatalf("the refused requests left the asks %s, want none", apitest.AsJSON(t, asks))
	}
	if after := len(outsideEventsOf(t, rig.handler, issue.Key)); after != events {
		t.Fatalf("the refused requests appended %d events, want none", after-events)
	}
}

func TestIncludeVerificationOnAProjectDocumentIsRefused(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	apitest.CreateOutsideIssue(t, rig.handler, "PDOC", "An issue of the project", "A spec.\n")
	document := testserver.CreateProjectDocument(t, rig.handler, "PDOC", "Design notes", "# Design notes\n").ID

	for _, version := range []string{"v1", "v2"} {
		response := apitest.OutsideSession("session-asks-for-both").Send(t, rig.handler, http.MethodPost, apitest.ApprovalRequestsAt(version, document),
			map[string]any{"include_verification": true})
		t.Run(version+" request that includes the Verification document of a project document", func(t *testing.T) {
			apitest.RequireRefused(t, response, http.StatusConflict, "NOT_SPEC_DOCUMENT")
		})
	}
	if asks := apitest.OutsideRead[apitest.OutsideAskPage](t, rig.handler, "/api/v2/artifacts/"+document+"/asks?state=all"); asks.Total != 0 {
		t.Fatalf("the refused requests left the asks %s, want none", apitest.AsJSON(t, asks))
	}
	alone := apitest.DecodeBody[apitest.OutsideApprovalAnswer](t, apitest.OutsideSession("session-asks-for-both").Must(t, rig.handler, http.MethodPost,
		apitest.ApprovalRequestsAt("v2", document), map[string]any{}, http.StatusCreated))
	if alone.Ask == nil || len(alone.Ask.Approval.Documents) != 1 || alone.Ask.Approval.Documents[0].ArtifactID != document {
		t.Fatalf("the request without the flag answers %s, want one that names the document alone", apitest.AsJSON(t, alone))
	}
}

func TestAJointApprovalRequestJoinsTheNewerOfTwoOpenRequests(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	session := apitest.OutsideSession("session-asks-jointly")
	for index, order := range [][2]string{{"spec.md", "verification.md"}, {"verification.md", "spec.md"}} {
		t.Run("the newer on "+order[1], func(t *testing.T) {
			issue := apitest.CreateOutsideIssue(t, rig.handler, "JOINT", fmt.Sprintf("Two requests %d", index), "A spec.\n")
			documents := map[string]string{
				"spec.md":         issue.Spec,
				"verification.md": apitest.UploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "verification.md", "# Verification\n\nOne.\n").Artifact.ID,
			}
			request := func(document string, body map[string]any) apitest.OutsideAsk {
				t.Helper()
				answer := apitest.DecodeBody[apitest.OutsideApprovalAnswer](t, session.Must(t, rig.handler, http.MethodPost, apitest.ApprovalRequestsAt("v2", documents[document]), body, http.StatusCreated))
				if answer.Ask == nil {
					t.Fatalf("the approval request of %s answers no ask", document)
				}
				return *answer.Ask
			}
			older, newer := request(order[0], nil), request(order[1], nil)
			for _, name := range []string{order[1], order[0]} {
				apitest.UploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, name, "# Revised\n\nTwo.\n")
				rig.Settle(t, documents[name])
			}
			for _, ask := range []apitest.OutsideAsk{older, newer} {
				if waits := outsideAskAt(t, rig.handler, ask.ID); waits.State != "open" || waits.WaitingOn != "agent" {
					t.Fatalf("after a new version the request %s is %s and waits on %q, want it open and waiting on the agent", waits.Question, waits.State, waits.WaitingOn)
				}
			}

			joint := request("spec.md", map[string]any{"include_verification": true})

			named := func(ask apitest.OutsideAsk) string {
				var documents []string
				for _, document := range ask.Approval.Documents {
					documents = append(documents, fmt.Sprintf("%s version %d", document.Name, document.Version))
				}
				return fmt.Sprint(documents)
			}
			if joint.ID != newer.ID || joint.WaitingOn != "human" || named(joint) != fmt.Sprintf("[%s version 2 %s version 2]", order[1], order[0]) {
				t.Fatalf("the joint request answers %s, want the newer request %s with %s added, waiting on the human", apitest.AsJSON(t, joint), newer.ID, order[0])
			}
			left := outsideAskAt(t, rig.handler, older.ID)
			if left.State != "open" || left.WaitingOn != "agent" || named(left) != fmt.Sprintf("[%s version 2]", order[0]) {
				t.Fatalf("the joint request leaves the older one as %s, want it open on %s alone, waiting on the agent", apitest.AsJSON(t, left), order[0])
			}
			if asks := apitest.OutsideAsksOf(t, rig.handler, issue.Key, "open"); len(asks) != 2 {
				t.Fatalf("the open asks after the joint request: %s, want the two", apitest.AsJSON(t, asks))
			}
		})
	}
}

func TestAnApprovalRequestedAgainStatesWhatItAsksAboutAndTellsItsFollowers(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	session, follower := apitest.OutsideSession("session-asks-again"), apitest.OutsideSession("session-follows-the-request")
	for _, names := range [][]string{{"spec.md"}, {"spec.md", "verification.md"}} {
		t.Run(fmt.Sprint(names), func(t *testing.T) {
			cited := apitest.CreateOutsideIssue(t, rig.handler, "AGAIN", fmt.Sprintf("Cited with %d", len(names)), "Cited.\n")
			issue := apitest.CreateOutsideIssue(t, rig.handler, "AGAIN", fmt.Sprintf("Asks about %d", len(names)), "A spec.\n")
			documents := map[string]string{"spec.md": issue.Spec}
			body := map[string]any{}
			if len(names) > 1 {
				documents["verification.md"] = apitest.UploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "verification.md", "# Verification\n\nOne.\n").Artifact.ID
				body["include_verification"] = true
			}
			request := func() string {
				t.Helper()
				return apitest.DecodeBody[apitest.OutsideApprovalAnswer](t, session.Must(t, rig.handler, http.MethodPost, apitest.ApprovalRequestsAt("v2", issue.Spec), body, http.StatusCreated)).Ask.ID
			}
			ask := request()
			follower.Must(t, rig.handler, http.MethodPut, "/api/v2/asks/"+ask+"/followers/"+follower.Actor().ID, nil, http.StatusOK)
			for _, name := range names {
				apitest.UploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, name, "# Revised\n\nTwo.\n")
				rig.Settle(t, documents[name])
			}

			body["summary"] = "It now follows dispatch://" + cited.Key + "."
			if again := request(); again != ask {
				t.Fatalf("the second request opened the ask %s, want the open one, %s, asked again", again, ask)
			}

			type editedEvent struct {
				ID      int64  `json:"id"`
				Type    string `json:"type"`
				Payload struct {
					Quiet    bool `json:"quiet"`
					Approval struct {
						RequestedVersion int                               `json:"requested_version"`
						Documents        []apitest.OutsideApprovalDocument `json:"documents"`
					} `json:"approval"`
				} `json:"payload"`
			}
			events := apitest.OutsideRead[[]editedEvent](t, rig.handler, "/api/v1/issues/"+issue.Key+"/events?limit=200")
			events = slices.DeleteFunc(events, func(event editedEvent) bool {
				return event.Type != "ask.edited"
			})
			edited := events[len(events)-1]
			if edited.Payload.Quiet {
				t.Errorf("the ask.edited of the second request is quiet, so nobody is told of its new summary")
			}
			told := destinationsOf(t, outbox.Deps{Store: rig.database}, edited.ID)
			if !slices.ContainsFunc(told[0].Items, func(item model.WriteRecipient) bool {
				return item.Kind == "session" && item.ID == follower.Actor().ID
			}) {
				t.Errorf("the ask.edited of the second request goes to %+v, want the follower %s among them", told[0].Items, follower.Actor().ID)
			}
			if edited.Payload.Approval.RequestedVersion != 2 || len(edited.Payload.Approval.Documents) != len(names) {
				t.Errorf("the ask.edited of the second request states %s, want version 2 of %v", apitest.AsJSON(t, edited.Payload.Approval), names)
			}
			for _, document := range edited.Payload.Approval.Documents {
				if document.Version != 2 || document.RequestedVersion != 2 {
					t.Errorf("the ask.edited of the second request asks about version %d of %s, which is at %d, want 2 and 2", document.RequestedVersion, document.Name, document.Version)
				}
			}
			var mentions []string
			for _, edge := range apitest.GraphEdges(t, rig.handler, url.Values{"to": {"dispatch://" + cited.Key}}).Edges {
				if edge.Node.Kind == "block" && strings.HasPrefix(edge.Node.ID, "ask/"+ask+"#") {
					mentions = append(mentions, fmt.Sprintf("%s at %s", edge.Kind, apitest.AsJSON(t, edge.SourceSeq)))
				}
			}
			if want := []string{fmt.Sprintf("mentions at %d", edited.ID)}; !slices.Equal(mentions, want) {
				t.Errorf("the issue that the new summary names is linked from the ask by %q, want %q, the ask.edited", mentions, want)
			}
		})
	}
}

func TestAV2ApprovalRequestAnswersItsAskItsApprovalAndItsCoverage(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	issue := apitest.CreateOutsideIssue(t, rig.handler, "V2APPROVE", "Approve on v2", apitest.TwoRequirements)
	apitest.UploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.CheckServing("k1", "dispatch://"+issue.Key+"/spec#b-r1"))
	session := apitest.OutsideSession("session-asks-on-v2")

	first := apitest.DecodeBody[apitest.OutsideApprovalAnswer](t, session.Must(t, rig.handler, http.MethodPost, apitest.ApprovalRequestsAt("v2", issue.Spec),
		map[string]any{"summary": "  A live sync replaces the export.\r\n"}, http.StatusCreated))

	if first.Ask == nil {
		t.Fatal("the v2 approval request answers no ask")
	}
	stored := outsideAskAt(t, rig.handler, first.Ask.ID)
	for where, ask := range map[string]apitest.OutsideAsk{"the answer": *first.Ask, "the stored ask": stored} {
		if ask.Kind != "approval" || ask.State != "open" || ask.WaitingOn != "human" || ask.Urgency != "high" || ask.Multiple || ask.Anchor != nil ||
			ask.Author != session.Actor() || ask.Question != "Approve spec.md (version 1)? A live sync replaces the export." ||
			apitest.AsJSON(t, ask.Options) != apitest.AsJSON(t, outsideApprovalOptions) ||
			apitest.AsJSON(t, ask.Approval.Documents) != apitest.AsJSON(t, []apitest.OutsideApprovalDocument{{ArtifactID: issue.Spec, Name: "spec.md", Version: 1, RequestedVersion: 1}}) {
			t.Errorf("%s of the v2 approval request = %s, want the open request of version 1", where, apitest.AsJSON(t, ask))
		}
	}
	if opened := outsideEventsOfType(outsideEventsOf(t, rig.handler, issue.Key), "ask.opened"); len(opened) != 1 || first.Ask.OpenedEventID != opened[0].ID {
		t.Errorf("opened_event_id = %d, want the id of the one ask.opened, %+v", first.Ask.OpenedEventID, opened)
	}
	if first.ArtifactID != issue.Spec || first.Version != 1 || !slices.Equal(first.Coverage, []string{"r2 has no check"}) {
		t.Errorf("the v2 approval request answers artifact %s version %d coverage %q, want %s, 1 and r2's missing check",
			first.ArtifactID, first.Version, first.Coverage, issue.Spec)
	}
	approval := first.Approval
	if approval.State != "awaiting" || approval.LatestVersion != 1 || approval.AskID != first.Ask.ID || approval.WaitingOn != "human" ||
		approval.RequestedBy == nil || *approval.RequestedBy != session.Actor() {
		t.Errorf("the v2 approval request answers the approval %s, want one awaiting the human on %s, requested by the session", apitest.AsJSON(t, approval), first.Ask.ID)
	}

	apitest.UploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "verification.md",
		apitest.CheckServing("k1", "dispatch://"+issue.Key+"/spec#b-r1")+"\n"+apitest.CheckServing("k2", "dispatch://"+issue.Key+"/spec#b-r2"))
	again := apitest.DecodeBody[apitest.OutsideApprovalAnswer](t, session.Must(t, rig.handler, http.MethodPost, apitest.ApprovalRequestsAt("v2", issue.Spec), nil, http.StatusOK))
	if again.Ask == nil || again.Ask.ID != first.Ask.ID || again.Coverage == nil || len(again.Coverage) != 0 {
		t.Errorf("a repeat, once each requirement has a check, answers %s, want the same request and an empty coverage", apitest.AsJSON(t, again))
	}

	apitest.OutsidePerson("alice").Must(t, rig.handler, http.MethodPut, "/api/v2/asks/"+first.Ask.ID+"/state",
		map[string]any{"state": "answered", "selected": []string{"Approve"}, "expected_edited_at": stored.EditedAt}, http.StatusOK)
	approved := apitest.DecodeBody[apitest.OutsideApprovalAnswer](t, session.Must(t, rig.handler, http.MethodPost, apitest.ApprovalRequestsAt("v2", issue.Spec), nil, http.StatusOK))
	if approved.Ask != nil || approved.Approval.State != "approved" {
		t.Errorf("a request of an approved version answers %s, want no ask and the approval that stands", apitest.AsJSON(t, approved))
	}
}

func TestAV2ApprovalRequestIsRefusedAndChangesNothing(t *testing.T) {
	t.Parallel()
	type refused struct {
		name     string
		prepare  func(t *testing.T, rig outsideRig, issue apitest.OutsideIssue) string
		body     map[string]any
		code     string
		openAsks int
	}
	session := apitest.OutsideSession("session-refused-on-v2")
	spec := func(_ *testing.T, _ outsideRig, issue apitest.OutsideIssue) string { return issue.Spec }
	upload := func(name string) func(*testing.T, outsideRig, apitest.OutsideIssue) string {
		return func(t *testing.T, rig outsideRig, issue apitest.OutsideIssue) string {
			return apitest.UploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, name, "# A document\n\nIts text.\n").Artifact.ID
		}
	}
	rig := newOutsideRig(t)
	for index, row := range []refused{
		{name: "both, of a document that is not the spec", prepare: upload("notes.md"), body: map[string]any{"include_verification": true}, code: "NOT_SPEC_DOCUMENT"},
		{name: "both, of an issue with no Verification document", prepare: spec, body: map[string]any{"include_verification": true}, code: "NO_VERIFICATION_DOCUMENT"},
		{name: "a plan", prepare: upload("plan.md"), code: "PLAN_APPROVED_BY_REVIEW"},
		{name: "another summary while the human has the request", prepare: func(t *testing.T, rig outsideRig, issue apitest.OutsideIssue) string {
			session.Must(t, rig.handler, http.MethodPost, apitest.ApprovalRequestsAt("v2", issue.Spec), map[string]any{"summary": "As it stands."}, http.StatusCreated)
			return issue.Spec
		}, body: map[string]any{"summary": "As it stands now."}, code: "APPROVAL_WAITS_ON_HUMAN", openAsks: 1},
		{name: "a closed issue's spec", prepare: func(t *testing.T, rig outsideRig, issue apitest.OutsideIssue) string {
			apitest.OutsidePerson("alice").Must(t, rig.handler, http.MethodPatch, "/api/v2/issues/"+issue.Key, map[string]any{"status": "done"}, http.StatusOK)
			return issue.Spec
		}, code: "ISSUE_CLOSED"},
	} {
		t.Run(row.name, func(t *testing.T) {
			issue := apitest.CreateOutsideIssue(t, rig.handler, "REFUSED", fmt.Sprintf("Refusal %d", index), "A spec.\n")
			document := row.prepare(t, rig, issue)
			requireV2ApprovalRefusal(t, rig.handler, session, issue.Key, document, row.body, row.code, row.openAsks)
		})
	}
	t.Run("a spec that breaks the form", func(t *testing.T) {
		tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1"})
		fault := testserver.FormFaults[0]
		issue := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "A spec of three sentences", fault.Document(fault.Broken))
		requireV2ApprovalRefusal(t, tree.Handler, session, issue.Key, issue.PrimaryArtifactID, nil, "SPEC_FORM", 0)
	})
}

func requireV2ApprovalRefusal(
	t *testing.T, handler http.Handler, session apitest.OutsideCaller, issue, document string, body map[string]any, code string, openAsks int,
) {
	t.Helper()
	asks, events := apitest.AsJSON(t, apitest.OutsideAsksOf(t, handler, issue, "all")), len(outsideEventsOf(t, handler, issue))
	apitest.RequireRefused(t, session.Send(t, handler, http.MethodPost, apitest.ApprovalRequestsAt("v2", document), body), http.StatusConflict, code)
	after := apitest.OutsideAsksOf(t, handler, issue, "all")
	if apitest.AsJSON(t, after) != asks || len(after) != openAsks {
		t.Fatalf("the refusal leaves the asks %s, want the %d of before it: %s", apitest.AsJSON(t, after), openAsks, asks)
	}
	if appended := len(outsideEventsOf(t, handler, issue)) - events; appended != 0 {
		t.Fatalf("the refusal appended %d events, want none", appended)
	}
}

func TestAWriteThatWaitedBehindTheRemovalOfItsDocumentFindsItRemoved(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	first, second := rig.backends(t)
	alice, session := apitest.OutsidePerson("alice"), apitest.OutsideSession("session-behind-a-removal")
	for _, write := range []struct {
		name, route string
		caller      apitest.OutsideCaller
		body        map[string]any
	}{
		{name: "a review", route: "reviews", caller: alice, body: map[string]any{"state": "approved"}},
		{name: "an approval request", route: "approval-requests", caller: session},
	} {
		for _, version := range []string{"v1", "v2"} {
			t.Run(write.name+" on "+version, func(t *testing.T) {
				issue := apitest.CreateOutsideIssue(t, rig.handler, "BEHIND", "Behind a removal: "+write.name+" on "+version, "A spec.\n")
				document := apitest.EmptyDocument(t, rig.handler, issue.Key, "notes.md").ID
				at := "/api/" + version + "/artifacts/" + document

				answers := rig.queue(t, issue.Key,
					outsideWriter{backend: first, send: func(handler http.Handler) *httptest.ResponseRecorder {
						return alice.Send(t, handler, http.MethodDelete, at, nil)
					}},
					outsideWriter{backend: second, send: func(handler http.Handler) *httptest.ResponseRecorder {
						return write.caller.Send(t, handler, http.MethodPost, at+"/"+write.route, write.body)
					}})

				if answers[0].Code != http.StatusNoContent {
					t.Fatalf("the removal: status=%d body=%s, want 204", answers[0].Code, answers[0].Body.String())
				}
				apitest.RequireRefused(t, answers[1], http.StatusNotFound, "ARTIFACT_NOT_FOUND")
				after := write.caller.Send(t, rig.handler, http.MethodPost, at+"/"+write.route, write.body)
				apitest.RequireRefused(t, after, http.StatusNotFound, "ARTIFACT_NOT_FOUND")
				if asks := apitest.OutsideAsksOf(t, rig.handler, issue.Key, "all"); len(asks) != 0 {
					t.Errorf("the refusal leaves the asks %s, want none", apitest.AsJSON(t, asks))
				}
				if events := outsideEventsOf(t, rig.handler, issue.Key); events[len(events)-1].Type != "artifact.removed" {
					t.Errorf("the last event of the issue is %s, want the removal's: the refusal writes none", events[len(events)-1].Type)
				}
			})
		}
	}
}

func TestAWriteWhoseDocumentIsRemovedBeforeItsLockFindsNoVersion(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	alice, session := apitest.OutsidePerson("alice"), apitest.OutsideSession("session-after-a-removal")
	for _, write := range []struct {
		name, route, words string
		caller             apitest.OutsideCaller
		body               map[string]any
	}{
		{name: "a review", route: "reviews", words: "the document has no settled version to review yet",
			caller: alice, body: map[string]any{"state": "approved"}},
		{name: "an approval request", route: "approval-requests", words: "the document has no settled version to approve yet",
			caller: session},
	} {
		for _, version := range []string{"v1", "v2"} {
			t.Run(write.name+" on "+version, func(t *testing.T) {
				issue := apitest.CreateOutsideIssue(t, rig.handler, "AFTER", "After a removal: "+write.name+" on "+version, "A spec.\n")
				document := apitest.EmptyDocument(t, rig.handler, issue.Key, "notes.md").ID
				at := "/api/" + version + "/artifacts/" + document
				before := len(outsideEventsOf(t, rig.handler, issue.Key))

				var removed *httptest.ResponseRecorder
				remove := sync.OnceFunc(func() { removed = alice.Send(t, rig.handler, http.MethodDelete, at, nil) })
				config := rig.database.Pool.Config()
				config.ConnConfig.Tracer = testserver.BatchStatementHook(func(sql string) {
					if strings.Contains(sql, "owner_lock(") {
						remove()
					}
				})
				_, handler, _ := testserver.OneConnectionServerOn(t, rig.deps, config)

				refused := write.caller.Send(t, handler, http.MethodPost, at+"/"+write.route, write.body)

				if removed == nil {
					t.Fatalf("%s took no owner lock: status=%d body=%s", write.name, refused.Code, refused.Body.String())
				}
				if removed.Code != http.StatusNoContent {
					t.Fatalf("the removal: status=%d body=%s, want 204", removed.Code, removed.Body.String())
				}
				apitest.RequireRefused(t, refused, http.StatusConflict, "NO_VERSION")
				if words := apitest.DecodeBody[apitest.RefusalAnswer](t, refused).Error; words != write.words {
					t.Errorf("%s is refused with the words %q, want %q", write.name, words, write.words)
				}
				if asks := apitest.OutsideAsksOf(t, rig.handler, issue.Key, "all"); len(asks) != 0 {
					t.Errorf("the refusal leaves the asks %s, want none", apitest.AsJSON(t, asks))
				}
				if events := outsideEventsOf(t, rig.handler, issue.Key)[before:]; len(events) != 1 || events[0].Type != "artifact.removed" {
					t.Errorf("the two requests wrote the events %s, want the removal's alone", apitest.AsJSON(t, events))
				}
			})
		}
	}
}

func TestAnApprovalIsCarriedWhereTheGraphAloneHoldsTheAnswer(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	alice := apitest.OutsidePerson("alice")
	issue := apitest.CreateOutsideIssue(t, rig.handler, "SHOWN", "An answered question", "A spec.\n\n"+apitest.OutsideAskBlock("way", "Which way?"))
	rig.Settle(t, issue.Spec)
	ask := apitest.OutsideAskOfBlock(t, apitest.OutsideAsksOf(t, rig.handler, issue.Key, "open"), "way").ID
	copied := apitest.UploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "copy.md", testserver.DocumentMarkdown(t, rig.handler, issue.Spec)).Artifact.ID
	alice.Must(t, rig.handler, http.MethodPut, "/api/v2/asks/"+ask+"/state",
		map[string]any{"state": "answered", "text": "West.", "expected_edited_at": nil}, http.StatusOK)
	documents := []struct{ name, id string }{{"the document of the question", issue.Spec}, {"a copy of it", copied}}
	approved := make([]int, len(documents))
	for index, document := range documents {
		rig.Settle(t, document.id)
		approved[index] = apitest.ReviewDocument(t, rig.handler, document.id, "alice", "approved", "").Version
	}
	facts.LetRowsDiffer(t, rig.database.Pool)
	apitest.SeedExec(t, rig.database, "the question open in its row alone", `update asks set state = 'open', answer = null where id = $1`, ask)

	for index, document := range documents {
		t.Run(document.name, func(t *testing.T) {
			before := approved[index]
			apitest.ReviseDocument(t, rig.handler, document.id, "A spec.", "Another spec.", before+1)
			apitest.ReviseDocument(t, rig.handler, document.id, "Another spec.", "A spec.", before+2)

			if state := apitest.ServedAskState(t, rig.handler, document.id, "way"); state != "answered" {
				t.Fatalf("the document gives its question the state %q, want answered, which the graph alone still holds", state)
			}
			apitest.RequireCarriedTo(t, rig.handler, document.id, before, before+2, "with the approved text back")
		})
	}
}

func TestACarryOverACopiedQuestionIsJudgedForWhoAnsweredItInTheGraph(t *testing.T) {
	t.Parallel()
	const statement = "Dispatch reads UNSEEN-1."
	rig := newOutsideRig(t, func(options *testserver.TestServerOptions) { options.SpecRoots = "ACME-1" })
	tree := testserver.SeedSpecFormTree(t, rig.handler, rig.database, rig.deps)
	testserver.SeedMember(t, rig.database, rig.deps, apitest.AccessRestricted, "restricted", "ACME")
	alice := apitest.OutsidePerson("alice")
	alice.Must(t, rig.handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": "UNSEEN", "name": "Unseen"}, http.StatusCreated)
	apitest.SeedExec(t, rig.database, "the project only its members see", `update projects set visibility = 'private' where key = 'UNSEEN'`)

	for _, answer := range []struct{ node, row, state string }{
		{node: apitest.AccessRestricted, row: "alice", state: "approved"},
		{node: "alice", row: apitest.AccessRestricted, state: "stale"},
	} {
		t.Run("answered by "+answer.node, func(t *testing.T) {
			issue := apitest.CreateFormIssue(t, rig.handler, tree.Outside, "A question for "+answer.node, apitest.CarrySpec("Dispatch keeps each message.")+"\n"+apitest.CarryBlock(statement))
			rig.Settle(t, issue.PrimaryArtifactID)
			ask := apitest.OutsideAskOfBlock(t, apitest.OutsideAsksOf(t, rig.handler, issue.Key, "open"), "which").ID
			copied := testserver.UploadFormDocument(t, rig.handler, issue.Key, "verification.md",
				"# Verification\n\n:::check{#person}\n"+statement+"\n:::\n\n"+testserver.DocumentMarkdown(t, rig.handler, issue.PrimaryArtifactID)).ID
			rig.Settle(t, copied)
			apitest.ReviewDocument(t, rig.handler, copied, "alice", "approved", "")
			apitest.ReparentFormIssue(t, rig.handler, issue.Key, tree.Root)
			apitest.OutsidePerson(answer.node).Must(t, rig.handler, http.MethodPut, "/api/v2/asks/"+ask+"/state",
				map[string]any{"state": "answered", "selected": []string{"Keep it"}, "expected_edited_at": nil}, http.StatusOK)
			apitest.SeedExec(t, rig.database, "another person's answer in the row", `update asks set answer = jsonb_set(answer, '{user}', to_jsonb($2::text)) where id = $1`, ask, answer.row)

			approved := testserver.DocumentMarkdown(t, rig.handler, copied)
			rerun := strings.Replace(approved, ":::check{#person", `:::check{#person run="Read the queue."`, 1)
			if rerun == approved {
				t.Fatalf("the copy holds no check person: %s", approved)
			}
			testserver.UploadFormDocument(t, rig.handler, issue.Key, "verification.md", rerun)
			rig.Settle(t, copied)

			if approval := apitest.ReadApproval(t, rig.handler, copied).Approval; approval == nil || approval.LatestVersion != 2 || approval.State != answer.state {
				t.Errorf("the approval of the copy is %+v, want version 2, which changes a check's run alone, %s: the graph says that %s answered", approval, answer.state, answer.node)
			}
		})
	}
}

func destinationsOf(t *testing.T, deps outbox.Deps, event int64) []model.WriteEventDestinations {
	t.Helper()
	var told []model.WriteEventDestinations
	var err error
	switch read := any(outbox.SelectWriteDestinations).(type) {
	case func(context.Context, outbox.Deps, []int64) ([]model.WriteEventDestinations, error):
		told, err = read(t.Context(), deps, []int64{event})
	case func(context.Context, func() context.Context, outbox.Deps, []int64) ([]model.WriteEventDestinations, error):
		told, err = read(t.Context(), t.Context, deps, []int64{event})
	default:
		t.Fatalf("outbox.SelectWriteDestinations is a %T, which this test does not know how to call", read)
	}
	if err != nil {
		t.Fatalf("read whom the event %d goes to: %v", event, err)
	}
	return told
}
