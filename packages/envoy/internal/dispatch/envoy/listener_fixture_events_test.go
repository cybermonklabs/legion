package envoy

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	documentwire "github.com/sjawhar/envoy/dispatchwire/documents"
	wireevents "github.com/sjawhar/envoy/dispatchwire/events"
	issuewire "github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	frameForeign    = "ses_foreign_member"
	framePrivDaemon = "legion-daemon:PRIV"
)

func sessionActor(id, project string) model.Actor {
	actor := model.Actor{Kind: "session", ID: id}
	if project != "" {
		actor.Project = &project
	}
	return actor
}

func ownedByPriv(id string) model.Actor {
	actor := sessionActor(id, "PRIV")
	actor.Owner = new("private-owner")
	return actor
}

func aliceThrough(session string) model.Actor {
	person := framePerson
	person.Act = &model.ActorAct{Session: session, SessionProven: true, TokenName: "architect", Scopes: []string{"person"}}
	return person
}

func attributedWriters() (private, local model.Actor) {
	private = ownedByPriv("session-private-writer")
	private.Proven, private.Act = true, &model.ActorAct{Session: framePrivDaemon, SessionProven: true}
	local = sessionActor("session-source-writer", "PUB")
	local.Proven = true
	return private, local
}

func listenerActors(t *testing.T) map[string]string {
	t.Helper()
	private, local := attributedWriters()
	delegated := sessionActor("delegated-renewer", "PUB")
	delegated.Act = &model.ActorAct{Session: framePrivDaemon}
	actors := map[string]model.Actor{
		"session-private-writer of PRIV, through PRIV's daemon": private,
		"session-source-writer of PUB":                          local,
		"private-writer of PRIV":                                ownedByPriv("private-writer"),
		"private-renewer of PRIV":                               ownedByPriv("private-renewer"),
		"private-copied-follower of PRIV":                       sessionActor("private-copied-follower", "PRIV"),
		"delegated-renewer of PUB, through PRIV's daemon":       delegated,
		"a person of PRIV, through PRIV's daemon": {
			Kind: "user", ID: "person", Project: new("PRIV"), Act: &model.ActorAct{Session: framePrivDaemon},
		},
		frameSession + " of ALPHA": sessionActor(frameSession, "ALPHA"),
	}
	for _, id := range []string{frameSession, "ses_that_another_reader_owns", "unplaced-renewer", framePrivDaemon} {
		actors[id+" of no project"] = sessionActor(id, "")
	}
	for _, id := range []string{frameSession, frameForeign, "ses_asks", "ses_asks_other", "ses_expiry_acting"} {
		actors["alice, through "+id] = aliceThrough(id)
	}
	encoded := make(map[string]string, len(actors))
	for name, actor := range actors {
		encoded[name] = frameJSON(t, actor)
	}
	return encoded
}

func projectFrames(t *testing.T) map[string]string {
	t.Helper()
	own := contracts.LegacyAgentSubject(frameSession)
	frames := map[string]string{}
	for project, events := range map[string][][]string{
		"INFRA": {{"INFRA", "PRIV"}, {"INFRA"}, {"INFRA", "PUB"}, {"", "INFRA"}, nil},
		"PRIV":  {{"OTHER", "PRIV"}, {"PRIV"}, {"", "PRIV"}, nil},
	} {
		for _, projects := range events {
			frames[fmt.Sprintf("role.undelivered on %s-1, of an event of %q", project, projects)] = routedFrame(t,
				frameIssueEvent(project, model.RoleUndeliveredEventType, model.RoleUndeliveredEventPayload{EventID: 7, EventProjects: projects}),
				contracts.DispatchIssueSubject(project, project+"-1", model.RoleUndeliveredEventType), "", "")
		}
	}
	state := model.PassStandsYes
	for _, projects := range [][]string{{"INFRA", "PRIV"}, {"INFRA", "PUB"}, {"INFRA", "INFRA"}, nil} {
		payload := model.CheckStateChangedEventPayload{
			Issue: "INFRA-1", State: &state, Roles: []string{"tester", "reviewer"}, Results: []string{"r-seen", "r-other"},
		}
		for i, project := range projects {
			payload.ResultSources = append(payload.ResultSources, contracts.DispatchCheckResultSource{Project: project, Role: payload.Roles[i]})
		}
		frames[fmt.Sprintf("check.state_changed on INFRA-1, with results of %q", projects)] = routedFrame(t,
			frameIssueEvent("INFRA", model.CheckStateChangedEventType, payload),
			contracts.DispatchIssueSubject("INFRA", "INFRA-1", model.CheckStateChangedEventType), "", "")
	}
	for _, row := range []struct{ kind, project, issue string }{
		{"result.recorded", "PRIV", "OTHER-2"}, {"result.recorded", "PRIV", "PRIV-2"},
		{"result.retracted", "PRIV", "OTHER-2"}, {"result.retracted", "PRIV", "PRIV-2"},
		{"result.recorded", "INFRA", "PRIV-1"}, {"result.recorded", "INFRA", "INFRA-2"},
	} {
		key := row.project + "-1"
		frames[row.kind+" on "+key+", naming the issue "+row.issue] = routedFrame(t,
			frameIssueEvent(row.project, row.kind, map[string]string{"issue": row.issue}), contracts.DispatchIssueSubject(row.project, key, row.kind), "", "")
	}

	const reason = "The words of this reason belong to one issue."
	for number, kind := range []string{"issue.closed", "issue.updated"} {
		subject := contracts.DispatchIssueSubject("ALPHA", "ALPHA-1", kind)
		for _, named := range []string{"PRIV-2", "ALPHA-2"} {
			frames[kind+" on ALPHA-1 for a reason, caused by "+named] = routedFrame(t, frameIssueEvent("ALPHA", kind, model.IssueEventPayload{
				Issue:  model.Issue{Key: "ALPHA-1", Title: "The reader's issue", Status: "todo"},
				Reason: new(reason), Cause: &model.IssueEventCause{Kind: model.IssueEventCauseStatus, Issue: named},
			}), subject, "", "")
		}
		signedIn := framePerson
		signedIn.Proven = true
		payload := model.IssueEventPayload{
			Issue: model.Issue{
				Key: "ALPHA-1", Project: "ALPHA", Number: 1, Title: "Public child", Status: "done", Rank: "U",
				Labels: []string{}, Parent: new("PRIV-2"), BlockedBy: []string{}, Needs: []string{},
				IssueEligibility: model.NewIssueEligibility(nil), Advances: []model.IssueAdvance{}, Assignee: &signedIn.ID,
				Components: model.IssueComponents{Mode: "inherit", IDs: []string{}, Unknown: []string{}}, ExternalLinks: []model.ExternalLink{},
				CreatedBy: &signedIn, CreatedAt: frameCreated, UpdatedAt: frameCreated, ClosedAt: &frameCreated,
				PrimaryArtifact: issuewire.PrimaryArtifact{PrimaryArtifactID: frameDocument}, LastSeq: 7, RankRevision: new(int64(1)),
			},
			Changed: []string{}, Ancestors: []string{"PRIV-2"}, ClosedByPerson: true,
			Reason: new(reason), Cause: &model.IssueEventCause{Kind: model.IssueEventCauseStatus, Issue: "PRIV-2"},
		}
		if kind == "issue.closed" {
			payload.Changed = []string{"status", "closed_at"}
			payload.Close = &model.IssueCloseMark{Disposition: model.IssueCloseOrdinary, Actor: signedIn}
		}
		closed := frameIssueEvent("ALPHA", kind, payload)
		closed.Actor = signedIn
		closed.ID += int64(number)
		frames[kind+" on ALPHA-1, closed for a reason with its parent PRIV-2"] = numberedFrame(t, closed, subject)
	}

	written := frameMessagePayload("", "Readable message", "session:"+frameSession)
	written.Author = ownedByPriv("private-writer")
	message := frameAPIEvent("", "message.created", written)
	message.Actor = written.Author
	frames["a direct message written by a session of PRIV"] = sentFrame(t, message, map[string]any{"attempt": 1, "mode": "steer"}, "m-1:steer", "")
	renewer := ownedByPriv("private-renewer")
	for _, kind := range []string{"ask.follower_added", "ask.follower_removed"} {
		frames[kind+" on PUB-1, sent to one session"] = sentFrame(t, frameIssueEvent("PUB", kind, model.AskFollowerEventPayload{
			AskID: "readable-ask", SessionID: renewer.ID, By: renewer,
		}), map[string]any{"attempt": 1, "mode": "steer"}, "follower:steer", "")
	}

	private, local := attributedWriters()
	version := model.Version{Number: 7, Named: true, Authors: []model.Actor{private, local, framePerson}, CreatedAt: frameCreated}
	artifact := model.Artifact{
		ArtifactLookup: documentwire.ArtifactLookup{ID: frameDocument, Project: "PUB", Slug: "readable-document", Name: "Readable document"},
		CreatedBy:      private, CreatedAt: frameCreated, Versions: []model.Version{version},
	}
	document := map[string]any{"artifact": artifact, "previous_name": "Old title", "detail": "Readable detail"}
	review := map[string]any{"artifact_id": frameDocument, "version": 7, "actor": private, "reason": "Readable review"}
	work := map[string]any{"detail": "Readable detail"}
	ask := map[string]any{"id": "readable-approval", "kind": "approval", "author": private, "question": "Readable request"}
	for kind, payload := range map[string]map[string]any{
		"artifact.created": document, "artifact.renamed": document, "artifact.removed": document,
		"artifact.version":  {"artifact_id": frameDocument, "version": version, "diff": "Readable change"},
		"artifact.approved": review, "artifact.changes_requested": review,
		"document.retired": {"artifact_id": frameDocument, "reason": "Readable retirement",
			"superseded_approval": map[string]any{"review_id": "review", "approved_version": 7, "approved_by": private}},
		"workflow.task.changed": work, "workflow.report.accepted": work, "handoff.recorded": work, "step.recorded": work, "plan.recorded": work,
		"ask.opened": ask, "ask.answered": ask, "ask.edited": ask, "ask.resolved": ask, "ask.handed_back": ask, "ask.asked_of": ask, "ask.anchor_refreshed": ask,
	} {
		event := frameIssueEvent("PUB", kind, payload)
		event.Actor = private
		frames[kind+" on PUB-1, attributed to a session of PRIV"] = routedFrame(t, event, own, "", "")
	}
	return frames
}

func numberedFrame(t *testing.T, event model.Event, destination string) string {
	t.Helper()
	var item contracts.Envelope
	if err := json.Unmarshal([]byte(routedFrame(t, event, destination, "", "")), &item); err != nil {
		t.Fatal(err)
	}
	number := strconv.FormatInt(event.ID, 10)
	item.EventID, item.SourceEventID = "dispatch-"+number, number
	item.DedupeKey, item.TraceID = item.EventID, item.EventID
	return frameJSON(t, item)
}

func eventPayloadTypes() map[string]reflect.Type {
	comment, message := reflect.TypeFor[model.CommentEventPayload](), reflect.TypeFor[model.MessageEventPayload]()
	ask, issue := reflect.TypeFor[model.AskEventPayload](), reflect.TypeFor[model.IssueEventPayload]()
	return map[string]reflect.Type{
		"access_group.changed": reflect.TypeFor[model.AccessGroupEventPayload](), "artifact.approved": reflect.TypeFor[model.ArtifactReviewEventPayload](),
		"artifact.changes_requested": reflect.TypeFor[model.ArtifactReviewEventPayload](), "artifact.human_edited": reflect.TypeFor[model.ArtifactHumanEditedEventPayload](),
		"ask.anchor_refreshed": ask, "ask.asked_of": ask, "ask.handed_back": ask, "ask.opened": ask, "ask.resolved": ask,
		"ask.answered": reflect.TypeFor[model.AskAnsweredEventPayload](), "ask.edited": reflect.TypeFor[model.AskEditEventPayload](),
		"ask.follower_added": reflect.TypeFor[model.AskFollowerEventPayload](), "ask.follower_removed": reflect.TypeFor[model.AskFollowerEventPayload](),
		"ask.rewriting": reflect.TypeFor[model.AskRewriteEventPayload](), "ask.rewrite_failed": reflect.TypeFor[model.AskRewriteEventPayload](),
		"block.invalid": reflect.TypeFor[model.BlockInvalidEventPayload](), "block.repaired": reflect.TypeFor[model.BlockRepairedEventPayload](),
		"check.state_changed":      reflect.TypeFor[model.CheckStateChangedEventPayload](),
		"check_in.changed":         reflect.TypeFor[model.CheckInChangedPayload](),
		"check_in.reminded":        reflect.TypeFor[model.CheckInRemindedPayload](),
		"comment.accepted":         reflect.TypeFor[model.CommentAcceptedEventPayload](),
		"comment.withdrawn":        reflect.TypeFor[model.CommentWithdrawnEventPayload](),
		"comment.anchor_refreshed": comment, "comment.answered": comment, "comment.created": comment, "comment.deleted": comment, "comment.edited": comment,
		"comment.reopened": comment, "comment.resolved": comment, "suggestion.accepted": comment, "suggestion.rejected": comment,
		"comment.delivery": reflect.TypeFor[model.CommentDeliveryEventPayload](), "controller.feed": reflect.TypeFor[model.ControllerFeedEventPayload](),
		"document.retired": reflect.TypeFor[model.DocumentRetiredEventPayload](), "github_repository.invalidated": reflect.TypeFor[wireevents.GitHubRepositoryInvalidatedEventPayload](),
		"handoff.recorded": reflect.TypeFor[model.HandoffRecordedEventPayload](), "issue.claimed": reflect.TypeFor[model.IssueClaimEventPayload](),
		"issue.closed": issue, "issue.created": issue, "issue.updated": issue, "issue.eligibility_changed": reflect.TypeFor[model.IssueEligibilityChangedEventPayload](),
		"issue.role_failed": reflect.TypeFor[model.IssueRoleFailedEventPayload](),
		"message.accepted":  reflect.TypeFor[model.MessageAcceptedEventPayload](), "message.answered": message, "message.created": message, "message.deleted": message,
		"message.delivery": reflect.TypeFor[model.MessageDeliveryEventPayload](), "message.edited": message, "message.withdrawn": reflect.TypeFor[model.MessageWithdrawnEventPayload](),
		model.MilestoneRecordedEventType: reflect.TypeFor[model.MilestoneRecordedEventPayload](),
		"plan.recorded":                  reflect.TypeFor[model.PlanRecordedEventPayload](), "priority.updated": reflect.TypeFor[model.PriorityEventPayload](),
		"project.access_changed": reflect.TypeFor[model.ProjectAccessEventPayload](), "project.created": reflect.TypeFor[model.ProjectCreatedPayload](),
		"references.published": reflect.TypeFor[model.ReferencesPublishedEventPayload](), "result.recorded": reflect.TypeFor[model.CheckResultEventPayload](),
		"result.retracted": reflect.TypeFor[model.CheckResultRetractedEventPayload](), "role.undelivered": reflect.TypeFor[model.RoleUndeliveredEventPayload](),
		"step.recorded": reflect.TypeFor[model.StepRecordedEventPayload](), "thread.follower_added": reflect.TypeFor[model.ThreadFollowerEventPayload](),
		"thread.follower_removed": reflect.TypeFor[model.ThreadFollowerEventPayload](), "user_agent_state.updated": reflect.TypeFor[model.UserAgentStateEventPayload](),
		"user_thread_state.updated": reflect.TypeFor[model.UserThreadStateEventPayload](), "workflow.report.accepted": reflect.TypeFor[report.Wake](),
		"node.changed":          reflect.TypeFor[model.NodeChangedEventPayload](),
		"workflow.task.changed": reflect.TypeFor[report.TaskChanged](), "workflow.task.github_readiness.changed": reflect.TypeFor[report.TaskGitHubReadinessWake](),
	}
}

func fillSessions(value reflect.Value, member string, depth int) {
	if depth == 0 {
		return
	}
	switch value.Kind() {
	case reflect.Pointer:
		value.Set(reflect.New(value.Type().Elem()))
		fillSessions(value.Elem(), member, depth-1)
	case reflect.String:
		switch {
		case member == "suppressed_route":
			value.SetString("session:" + frameForeign)
		case member == "target":
			value.SetString("role:reviewer")
		case member == "kind":
			value.SetString("issue")
		case member == "issue" || member == "issue_key":
			value.SetString("PUB-1")
		case member == "reference":
			value.SetString("dispatch://PUB-1/artifact/plan#b-work")
		case strings.Contains(member, "session"):
			value.SetString(frameForeign)
		}
	case reflect.Slice:
		if value.Type().Elem().Kind() == reflect.Uint8 {
			return
		}
		value.Set(reflect.MakeSlice(value.Type(), 1, 1))
		fillSessions(value.Index(0), member, depth-1)
	case reflect.Struct:
		switch value.Type() {
		case reflect.TypeFor[time.Time]():
			return
		case reflect.TypeFor[model.Actor]():
			value.Set(reflect.ValueOf(aliceThrough(frameForeign)))
			return
		}
		for index := range value.NumField() {
			field := value.Type().Field(index)
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			if field.IsExported() && name != "-" {
				fillSessions(value.Field(index), name, depth-1)
			}
		}
	}
}

func listenerPayloads(t *testing.T) (types, payloads map[string]string) {
	t.Helper()
	types, payloads = map[string]string{}, map[string]string{
		"an ask's follower ses_v, by alice": frameJSON(t, model.AskFollowerEventPayload{AskID: "readable-ask", SessionID: frameSession, By: framePerson}),
	}
	for kind, of := range eventPayloadTypes() {
		if !slices.Contains(contracts.DispatchEventTypes, kind) {
			t.Errorf("%s is no type of a Dispatch event", kind)
		}
		types[kind] = of.String()
		if _, written := payloads[of.String()]; written {
			continue
		}
		filled := reflect.New(of).Elem()
		fillSessions(filled, "", 8)
		payloads[of.String()] = frameJSON(t, filled.Interface())
	}
	return types, payloads
}
