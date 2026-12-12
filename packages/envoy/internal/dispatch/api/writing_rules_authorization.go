package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// writingRulesOperation selects only the actor-dependent arm of an ask write. Other write
// validation remains with the target handler. A v2 request uses the target's own decoded body.
func writingRulesOperation(r *http.Request, route apiRoute, body json.RawMessage) (string, error) {
	if route.Writing.Reader == readerAsk {
		if route.Version == apiV2 && v2Body[editAskV2Input](r).AskedOf != nil {
			return "asked_of", nil
		}
		return "reword", nil
	}
	if route.Writing.Reader != readerAskReply {
		return "", nil
	}
	if route.Version == apiV2 {
		switch input := v2BodyArm(r).(type) {
		case answerAskStateInput:
			return "answered", nil
		case declineAskStateInput:
			return "declined", nil
		case resolveAskStateInput:
			return input.State, nil
		}
		return "", fmt.Errorf("the ask target decoded no supported state")
	}
	switch {
	case strings.HasSuffix(route.Pattern, "/answer"):
		return "answered", nil
	case strings.HasSuffix(route.Pattern, "/decline"):
		return "declined", nil
	default:
		var input resolveAskInput
		if err := json.Unmarshal(body, &input); err != nil {
			return "", err
		}
		return strings.TrimSpace(input.Kind), nil
	}
}

// writingRulesActor uses the same actor resolvers as the target. A correction may be the
// person's own act without a body actor; an answer and a hand-on require the person scope.
func (s *server) writingRulesActor(w http.ResponseWriter, r *http.Request, route apiRoute, supplied *model.Actor, operation string) (model.Actor, bool) {
	if route.Auth == authBearer && !requireBearerCaller(w, r, apicode.ReplyForbidden, "reply requires an agent bearer token") {
		return model.Actor{}, false
	}
	if route.Version == apiV2 {
		id := r.PathValue("id")
		exists := true
		switch route.ProjectOf {
		case projectPathIssue:
			exists = s.requireIssueV2(w, r, r.PathValue("key"))
		case projectPathArtifact:
			exists = s.requireArtifactV2(w, r, id)
		case projectPathAsk:
			exists = s.requireAskV2(w, r, id)
		case projectPathComment:
			exists = s.requireCommentV2(w, r, id)
		case projectPathMessage:
			exists = s.requireMessageV2(w, r, id)
		case projectPathResult:
			exists = s.requireResultV2(w, r, id)
		default:
			if route.Writing.Reader == readerMessageReply {
				exists = s.requireMessageV2(w, r, id)
			}
		}
		if !exists {
			return model.Actor{}, false
		}
	}
	if route.Writing.Reader == readerCommentEdit || route.Writing.Reader == readerMessageEdit {
		return s.correctionActor(w, r, supplied)
	}
	person := slices.Contains(route.OAuthScopes, model.ScopePerson) ||
		operation == "answered" || operation == "declined" || operation == "asked_of" ||
		(operation == "reword" && s.callerHoldsScope(r, model.ScopePerson))
	if !person {
		return s.requireActor(w, r, supplied)
	}
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return model.Actor{}, false
	}
	if operation == "answered" || operation == "declined" || operation == "reword" || strings.HasSuffix(route.Pattern, "/reviews") {
		return actSessionFromBody(w, r, actor, supplied)
	}
	return actor, true
}

type rulesTargetKind string

const (
	rulesGatesOnly     rulesTargetKind = "gates"
	rulesNewIssue      rulesTargetKind = "new_issue"
	rulesNewAsk        rulesTargetKind = "new_ask"
	rulesResult        rulesTargetKind = "result"
	rulesComment       rulesTargetKind = "comment"
	rulesMessage       rulesTargetKind = "message"
	rulesCommentEdit   rulesTargetKind = "comment_edit"
	rulesMessageEdit   rulesTargetKind = "message_edit"
	rulesMessageReply  rulesTargetKind = "message_reply"
	rulesCommentReply  rulesTargetKind = "comment_reply"
	rulesAsk           rulesTargetKind = "ask"
	rulesAskReply      rulesTargetKind = "ask_reply"
	rulesIssuePatch    rulesTargetKind = "issue_patch"
	rulesCheckResult   rulesTargetKind = "check_result"
	rulesDocumentWrite rulesTargetKind = "document_write"
	rulesOpenDocument  rulesTargetKind = "open_document"
	rulesRebuild       rulesTargetKind = "rebuild"
	rulesIssueUpload   rulesTargetKind = "issue_upload"
)

type rulesTargetCheck struct {
	kind   rulesTargetKind
	reason string
}

// writingRulesTargetChecks is the rules computation's decision for every route that names a
// reader: the checks inside its handler that the shared gates do not make. A route missing here is
// refused, so a new prose route gets no reader or rules until its checks are decided.
var writingRulesTargetChecks = map[string]rulesTargetCheck{
	"POST /api/v1/agents/{session_id}/artifacts":            {rulesGatesOnly, "the session gate decides who may upload; reader visibility is checked separately"},
	"POST /api/v2/agents/{session_id}/artifacts":            {rulesGatesOnly, "the session gate decides who may upload; reader visibility is checked separately"},
	"POST /api/v1/agents/{session_id}/messages":             {rulesGatesOnly, "the person scope authorizes a send to another session"},
	"POST /api/v2/agents/{session_id}/messages":             {rulesGatesOnly, "the person scope authorizes a send to another session"},
	"POST /api/v1/broadcasts":                               {rulesGatesOnly, "the person and deployment gates authorize a broadcast"},
	"POST /api/v2/broadcasts":                               {rulesGatesOnly, "the person and deployment gates authorize a broadcast"},
	"POST /api/v1/artifacts/{id}/approval-requests":         {rulesOpenDocument, ""},
	"POST /api/v2/artifacts/{id}/approval-requests":         {rulesOpenDocument, ""},
	"POST /api/v1/artifacts/{id}/asks":                      {rulesNewAsk, ""},
	"POST /api/v2/artifacts/{id}/asks":                      {rulesNewAsk, ""},
	"POST /api/v1/artifacts/{id}/comments":                  {rulesComment, ""},
	"POST /api/v2/artifacts/{id}/comments":                  {rulesComment, ""},
	"POST /api/v1/artifacts/{id}/edits":                     {rulesDocumentWrite, ""},
	"POST /api/v2/artifacts/{id}/edits":                     {rulesDocumentWrite, ""},
	"POST /api/v1/artifacts/{id}/versions":                  {rulesDocumentWrite, ""},
	"POST /api/v2/artifacts/{id}/versions":                  {rulesDocumentWrite, ""},
	"POST /api/v1/artifacts/{id}/rebuild":                   {rulesRebuild, ""},
	"POST /api/v2/artifacts/{id}/rebuilds":                  {rulesRebuild, ""},
	"POST /api/v1/artifacts/{id}/reviews":                   {rulesOpenDocument, ""},
	"POST /api/v2/artifacts/{id}/reviews":                   {rulesOpenDocument, ""},
	"POST /api/v1/artifacts/{id}/versions/{number}/reviews": {rulesOpenDocument, ""},
	"PATCH /api/v1/asks/{id}":                               {rulesAsk, ""},
	"PATCH /api/v2/asks/{id}":                               {rulesAsk, ""},
	"POST /api/v1/asks/{id}/answer":                         {rulesAskReply, ""},
	"POST /api/v1/asks/{id}/decline":                        {rulesAskReply, ""},
	"POST /api/v1/asks/{id}/resolve":                        {rulesAskReply, ""},
	"PUT /api/v2/asks/{id}/state":                           {rulesAskReply, ""},
	"PATCH /api/v1/comments/{id}":                           {rulesCommentEdit, ""},
	"PATCH /api/v2/comments/{id}":                           {rulesCommentEdit, ""},
	"PUT /api/v2/comments/{id}/body":                        {rulesCommentEdit, ""},
	"POST /api/v1/comments/{id}/reply":                      {rulesCommentReply, ""},
	"POST /api/v2/comments/{id}/replies":                    {rulesCommentReply, ""},
	"POST /api/v1/issues":                                   {rulesNewIssue, ""},
	"POST /api/v2/issues":                                   {rulesNewIssue, ""},
	"PATCH /api/v1/issues/{key}":                            {rulesIssuePatch, ""},
	"PATCH /api/v2/issues/{key}":                            {rulesIssuePatch, ""},
	"POST /api/v1/issues/{key}/artifacts":                   {rulesIssueUpload, ""},
	"POST /api/v2/issues/{key}/artifacts":                   {rulesIssueUpload, ""},
	"POST /api/v1/issues/{key}/artifacts/{slug}/edits":      {rulesDocumentWrite, ""},
	"POST /api/v1/issues/{key}/artifacts/{slug}/versions":   {rulesDocumentWrite, ""},
	"POST /api/v1/issues/{key}/asks":                        {rulesNewAsk, ""},
	"POST /api/v2/issues/{key}/asks":                        {rulesNewAsk, ""},
	"POST /api/v1/issues/{key}/comments":                    {rulesComment, ""},
	"POST /api/v2/issues/{key}/comments":                    {rulesComment, ""},
	"POST /api/v1/issues/{key}/messages":                    {rulesMessage, ""},
	"POST /api/v2/issues/{key}/messages":                    {rulesMessage, ""},
	"POST /api/v1/issues/{key}/results":                     {rulesCheckResult, ""},
	"POST /api/v2/issues/{key}/results":                     {rulesCheckResult, ""},
	"PATCH /api/v1/messages/{id}":                           {rulesMessageEdit, ""},
	"PATCH /api/v2/messages/{id}":                           {rulesMessageEdit, ""},
	"POST /api/v1/messages/{id}/reply":                      {rulesMessageReply, ""},
	"POST /api/v2/messages/{id}/replies":                    {rulesMessageReply, ""},
	"POST /api/v1/projects/{key}/artifacts":                 {rulesGatesOnly, "project documents have no issue's spec-writer or closed-owner check"},
	"POST /api/v2/projects/{key}/artifacts":                 {rulesGatesOnly, "project documents have no issue's spec-writer or closed-owner check"},
	"POST /api/v1/projects/{key}/artifacts/{slug}/edits":    {rulesDocumentWrite, ""},
	"POST /api/v1/projects/{key}/artifacts/{slug}/versions": {rulesDocumentWrite, ""},
	"POST /api/v1/results/{id}/retract":                     {rulesResult, ""},
	"PUT /api/v2/results/{id}/state":                        {rulesResult, ""},
}

// writingRulesAuthorization performs the target's remaining read-only access checks. It never
// calls a target handler, a document edit, a delivery acknowledgement or a write transaction.
func (s *server) writingRulesAuthorization(r *http.Request, route apiRoute, actor model.Actor, body json.RawMessage, fields any, operation string) error {
	decision, found := writingRulesTargetChecks[route.Method+" "+route.Pattern]
	if !found {
		return errorf(apicode.InvalidBody, "route %q has no writing-rules access decision", route.Method+" "+route.Pattern)
	}
	if decision.kind == rulesGatesOnly {
		return nil
	}
	pool, err := s.readyPool()
	if err != nil {
		return err
	}
	ctx := r.Context()
	switch decision.kind {
	case rulesNewIssue:
		input, _ := fields.(createIssueInput)
		return s.writingRulesIssueCreate(r, actor, input)
	case rulesNewAsk:
		owner := issueOwner(r.PathValue("key"))
		if r.PathValue("key") == "" {
			var err error
			_, owner, err = s.documentOwnerFromRequest(ctx, pool, r)
			if err != nil {
				return err
			}
		}
		return s.refuseOwnerBeforeResolving(ctx, owner, refusedWhenClosed)
	case rulesResult:
		person := s.callerHoldsScope(r, model.ScopePerson)
		result, err := readRetractedResult(ctx, pool, r.PathValue("id"))
		if err != nil {
			return err
		}
		callerProject, _ := s.callerProject(r)
		if err := refuseRetractionOfUncoveredCheck(ctx, pool, callerProject, result.CheckIssueKey); err != nil {
			return err
		}
		return s.refuseRetractionBy(ctx, pool, actor, person, result)
	case rulesComment:
		input, _ := fields.(commentInput)
		owner := issueOwner(r.PathValue("key"))
		if r.PathValue("key") == "" {
			var err error
			_, owner, err = s.documentOwnerFromRequest(ctx, pool, r)
			if err != nil {
				return err
			}
		}
		if _, err := s.readCommentThreadTarget(ctx, pool, actor, owner, input); err != nil || input.Suggestion == nil {
			return err
		}
		return s.refuseOwnerBeforeResolving(ctx, owner, refusedWhenClosed)
	case rulesMessage:
		input, _ := fields.(createMessageInput)
		key := r.PathValue("key")
		_, err := loadMessageReplyParent(ctx, pool, &key, input.Target, input.InReplyTo)
		return err
	case rulesCommentEdit:
		comment, err := s.loadComment(ctx, pool, r.PathValue("id"))
		if err != nil {
			return err
		}
		return commentCorrectionRefusal(&comment, actor, "edit")
	case rulesMessageEdit:
		message, err := s.loadMessage(ctx, pool, "", r.PathValue("id"))
		if err != nil {
			return err
		}
		return messageCorrectionRefusal(&message, actor, "edit", "edited")
	case rulesMessageReply:
		var input messageReplyInput
		if err := json.Unmarshal(body, &input); err != nil {
			return err
		}
		return s.writingRulesMessageReply(r, actor, input)
	case rulesCommentReply:
		var input commentReplyInput
		if err := json.Unmarshal(body, &input); err != nil {
			return err
		}
		return s.writingRulesCommentReply(r, actor, input)
	case rulesAsk:
		ask, err := s.loadAsk(ctx, pool, r.PathValue("id"))
		if err != nil {
			return err
		}
		if err := s.refuseOwnerBeforeResolving(ctx, ownerOf(ask.IssueKey, ask.ArtifactID), refusedWhenClosed); err != nil || operation == "asked_of" {
			return err
		}
		if _, err := askRewordActor(&ask, actor, nil); err != nil {
			return err
		}
		if ask.BlockID == nil {
			return nil
		}
		artifact, err := blockArtifactOf(ask)
		if err != nil {
			return err
		}
		return refuseSpecWriterOfDocuments(ctx, pool, s.specWriterOf(r, actor), artifact)
	case rulesAskReply:
		ask, err := s.loadAsk(ctx, pool, r.PathValue("id"))
		if err != nil {
			return err
		}
		if err := s.refuseOwnerBeforeResolving(ctx, ownerOf(ask.IssueKey, ask.ArtifactID), refusedWhenClosed); err != nil {
			return err
		}
		switch operation {
		case "answered":
			if err := approveOnlyAnswerRefusal(approveOnlyRequest(r), ask.Kind); err != nil {
				return err
			}
			if err := approvalAnswerRefusal(ask, actor); err != nil {
				return err
			}
			if ask.State == "answered" && ask.Kind != "approval" {
				return answererRefusal(ask.Answer, actor)
			}
			return nil
		case "resolved", "retracted":
			writer := s.specWriterOf(r, actor)
			if err := approvalResolutionRefusal(&ask, actor, writer.person); err != nil {
				return err
			}
			return s.refuseSpecWriterOfAskCopies(ctx, pool, writer, ask, s.deps.Docs.ReadCopiesOf)
		default:
			// Declines are the person's act. Their scope was checked by writingRulesActor.
			return nil
		}
	case rulesIssuePatch:
		if route.Version == apiV2 {
			input := v2Body[patchIssueV2Input](r)
			if input.isStatusChange() {
				return s.writingRulesStatusChange(r, input)
			}
			return s.writingRulesIssuePatch(r, &input.updateIssueInput)
		}
		var input updateIssueInput
		if err := json.Unmarshal(body, &input); err != nil {
			return err
		}
		return s.writingRulesIssuePatch(r, &input)
	case rulesCheckResult:
		caller, scoped := s.callerProject(r)
		if !scoped {
			return nil
		}
		var input checkResultInput
		if err := json.Unmarshal(body, &input); err != nil {
			return err
		}
		check, err := s.resolveCheck(ctx, pool, r.PathValue("key"), caller, input.Check)
		if err != nil {
			return err
		}
		return refuseUncoveredCheck(ctx, pool, caller, check.IssueKey, input.Check)
	case rulesDocumentWrite:
		artifact, err := s.loadArtifactForRequest(ctx, pool, r)
		if err != nil {
			return err
		}
		if err := refuseSpecWriterOfDocument(ctx, pool, s.specWriterOf(r, actor), artifact); err != nil {
			return err
		}
		return s.refuseOwnerBeforeResolving(ctx, ownerForArtifact(artifact), refusedWhenClosed)
	case rulesOpenDocument:
		artifact, err := s.loadArtifactForRequest(ctx, pool, r)
		if err != nil {
			return err
		}
		return s.refuseOwnerBeforeResolving(ctx, ownerForArtifact(artifact), refusedWhenClosed)
	case rulesRebuild:
		var input rebuildArtifactInput
		if err := json.Unmarshal(body, &input); err != nil || input.Markdown == nil {
			return err
		}
		artifact, err := s.loadArtifactForRequest(ctx, pool, r)
		if err != nil {
			return err
		}
		return s.refuseOwnerBeforeResolving(ctx, ownerForArtifact(artifact), refusedWhenClosed)
	case rulesIssueUpload:
		var input struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(body, &input); err != nil {
			return err
		}
		// jsonUploadInput trims this name before the target looks up its artifact. Decode
		// only the name here, without copying the document content into an upload.
		input.Name = strings.TrimSpace(input.Name)
		key := r.PathValue("key")
		target := artifactTarget{IssueKey: &key}
		artifact, err := lookupArtifactByNameOrSlug(ctx, pool, target, input.Name)
		if errors.Is(err, pgx.ErrNoRows) {
			slug, err := s.nextArtifactSlug(ctx, pool, target, input.Name)
			if err != nil {
				return err
			}
			artifact = model.Artifact{IssueKey: &key, Slug: slug, Name: input.Name, Kind: "doc"}
			if role := documentRole(target, "doc", slug); role != nil {
				artifact.Role = *role
			}
		} else if err != nil {
			return err
		}
		return refuseSpecWriterOfDocument(ctx, pool, s.specWriterOf(r, actor), artifact)
	}
	return errorf(apicode.InvalidBody, "route %q has an unsupported writing-rules access decision", route.Method+" "+route.Pattern)
}

// writingRulesIssueCreate keeps the create's access checks ahead of external resolution. An
// already-imported issue creates nothing, so only a new issue needs P0 and spec-writer authority.
func (s *server) writingRulesIssueCreate(r *http.Request, actor model.Actor, input createIssueInput) error {
	writer, err := s.requestWriter(r, input.Actor)
	if err != nil {
		return err
	}
	if err := refuseIssueCreateWithoutScope(s.deps.IssueCreateScope, writer); err != nil {
		return err
	}
	blockers, err := normalizeIssueBlockers(input.BlockedBy)
	if err != nil {
		return err
	}
	if _, err := normalizeIssueAdvances(input.Advances); err != nil {
		return err
	}
	if input.Unassigned {
		assignee, _, err := s.parseIssueAssignee(r.Context(), input.Assignee)
		if err != nil {
			return err
		}
		if assignee != nil {
			return errorf(apicode.InvalidIssue, "unassigned cannot be combined with a non-null assignee")
		}
	}
	project := strings.TrimSpace(input.Project)
	parent := ""
	if input.Parent != nil {
		parent = strings.TrimSpace(*input.Parent)
	}
	if input.External != "" {
		if project == "" {
			return errorf(apicode.InvalidIssue, "project is required when external is set")
		}
		if _, _, err := externalRef(input.External); err != nil {
			return err
		}
	}
	ctx, pool := r.Context(), s.deps.Store.Pool
	if writer.callerProject != "" {
		if err := checkIssueCreateAccess(ctx, pool, writer.callerProject, project, parent, blockers); err != nil {
			return err
		}
	}
	if input.External != "" {
		existingKey, err := s.resolveIssueRef(ctx, input.External)
		if err == nil {
			var existingProject string
			if err := pool.QueryRow(ctx, `select project_key from issues where key = $1`, existingKey).Scan(&existingProject); err != nil {
				return err
			}
			if existingProject != project {
				return errorf(apicode.ExternalProjectMismatch,
					"%s is already linked to %s of project %s, so it cannot be imported into project %s",
					input.External, existingKey, existingProject, project)
			}
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
	}
	priority, _, err := parseIssuePriority(input.Priority)
	if err != nil {
		return err
	}
	if _, err := refuseP0WithoutScope(ctx, pool, writer, project, priority, nil); err != nil {
		return err
	}
	if parent != "" && priority == nil {
		if _, err := refuseNewChildP0WithoutScope(ctx, pool, writer, project, parent); err != nil {
			return err
		}
	}
	if parent != "" {
		if _, _, err := readCreateParent(ctx, pool, writer.callerProject, parent); err != nil {
			return err
		}
		labels, err := normalizeIssueLabels(input.Labels)
		if err != nil {
			return err
		}
		return refuseSpecWriter(ctx, pool, s.specWriterOf(r, actor), specWrite{
			act: specWriteCreate, under: parent, labels: labels, project: project,
		})
	}
	return nil
}

func (s *server) writingRulesIssuePatch(r *http.Request, input *updateIssueInput) error {
	ctx, pool := r.Context(), s.deps.Store.Pool
	writer, err := s.requestWriter(r, input.Actor)
	if err != nil {
		return err
	}
	parent, parentProvided, err := parseIssueParent(input.Parent)
	if err != nil {
		return err
	}
	var blockers []string
	if input.BlockedBy != nil {
		blockers, err = normalizeIssueBlockers(*input.BlockedBy)
		if err != nil {
			return err
		}
	}
	parentKey := ""
	if parent != nil {
		parentKey = *parent
	}
	if writer.callerProject != "" && (parentKey != "" || len(blockers) != 0) {
		if _, err := foreignDependencyTargets(ctx, pool, writer.callerProject, writer.callerProject, blockers, parentKey); err != nil {
			return err
		}
	}
	priority, priorityProvided, err := parseIssuePriority(input.Priority)
	if err != nil {
		return err
	}
	p0 := p0Write{priority: priority, namesPriority: priorityProvided, parent: parent, namesParent: parentProvided}
	if err := s.refuseP0BeforeSettlement(ctx, writer, r.PathValue("key"), p0); err != nil {
		return err
	}
	before, err := s.loadIssue(ctx, pool, r.PathValue("key"))
	if err != nil {
		return err
	}
	status := input.Status
	if status != nil {
		normalized := strings.TrimSpace(*status)
		status = &normalized
	}
	var additions []string
	if input.LabelsAdd != nil {
		additions, err = normalizeIssueLabels(*input.LabelsAdd)
		if err != nil {
			return err
		}
	}
	labels, err := issueLabelsAfterPatch(&before, input, additions)
	if err != nil && input.Labels != nil {
		return err
	}
	plan := issueWritePlanOfPatch(before, status, parentProvided, parent, labels)
	if err := refuseLegionStatusWrite(ctx, pool, s.deps.LegionStatusScope, writer, plan); err != nil {
		return err
	}
	return refuseSpecWriterOfIssueWrite(ctx, pool, writer.specWriter(), plan.steps[0])
}

// writingRulesStatusChange uses the target's decoded options and read-only plan checks. The
// target alone takes the plan's locks, judges its conflict and executes its steps.
func (s *server) writingRulesStatusChange(r *http.Request, body patchIssueV2Input) error {
	input, err := body.statusChangeInput()
	if err != nil {
		return err
	}
	writer, err := s.requestWriter(r, input.Actor)
	if err != nil {
		return err
	}
	change, err := parseStatusChange(input)
	if err != nil {
		return err
	}
	ctx, pool := r.Context(), s.deps.Store.Pool
	read, err := readStatusChange(ctx, pool, r.PathValue("key"), change)
	if err != nil {
		return err
	}
	var credential access.Credential
	if writer.callerProject != "" {
		credential = access.Credential{Listed: []string{writer.callerProject}}
	}
	_, err = s.checkStatusChangeSteps(ctx, pool, writer, change, read, read.steps(change), credential)
	return err
}

func (s *server) writingRulesMessageReply(r *http.Request, actor model.Actor, input messageReplyInput) error {
	if err := deliveryReplyActorRefusal(actor, input.Attempt, input.Body, input.Error); err != nil {
		return err
	}
	if _, err := uuid.Parse(r.PathValue("id")); err != nil {
		return errorf(apicode.MessageNotFound, "message not found")
	}
	ctx, pool := r.Context(), s.deps.Store.Pool
	if requestAPIVersion(r) == apiV1 {
		var writer, question string
		err := pool.QueryRow(ctx, `select coalesce(writer, ''), coalesce(agent_question, '') from definitions where id = $1::uuid`, r.PathValue("id")).Scan(&writer, &question)
		if err == nil {
			return definitionReplyWriterRefusal(actor, writer, question)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
	}
	role, err := s.messageReplyHolder(r, actor, input)
	if err != nil {
		return err
	}
	message, err := s.loadMessage(ctx, pool, "", r.PathValue("id"))
	if err != nil {
		return errorf(apicode.MessageNotFound, "message not found")
	}
	if message.DeletedAt != nil {
		return deletedPostError(refs.ItemMessage)
	}
	if !fitsIntegerColumn(input.Attempt) {
		return errorf(apicode.MessageNotFound, "message delivery not found")
	}
	attempt, err := scanMessageDelivery(pool.QueryRow(ctx, `select `+messageDeliveryColumns+` from message_deliveries where message_id = $1 and attempt = $2`, message.ID, input.Attempt))
	if err != nil {
		return errorf(apicode.MessageNotFound, "message delivery not found")
	}
	return messageReplyRecipientRefusal(actor, &message, &attempt, role, input.CommandOutcome)
}

func (s *server) writingRulesCommentReply(r *http.Request, actor model.Actor, input commentReplyInput) error {
	if err := deliveryReplyActorRefusal(actor, input.Attempt, input.Body, input.Error); err != nil {
		return err
	}
	role, err := s.commentReplyHolder(r, actor, input)
	if err != nil {
		return err
	}
	ctx, pool := r.Context(), s.deps.Store.Pool
	comment, err := s.loadComment(ctx, pool, r.PathValue("id"))
	if errors.Is(err, pgx.ErrNoRows) {
		return errorf(apicode.CommentNotFound, "comment not found")
	}
	if err != nil {
		return err
	}
	if comment.DeletedAt != nil {
		return deletedPostError(refs.ItemComment)
	}
	rows, err := pool.Query(ctx, `select target from comment_mentions where comment_id = $1 order by target`, comment.ID)
	if err != nil {
		return err
	}
	targets, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	target, err := commentReplyTarget(targets, input.Target)
	if err != nil {
		return err
	}
	if !fitsIntegerColumn(input.Attempt) {
		return errorf(apicode.CommentNotFound, "comment delivery not found")
	}
	attempt, err := scanCommentDelivery(pool.QueryRow(ctx, `select `+commentDeliveryColumns+` from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3`, comment.ID, target, input.Attempt))
	if err != nil {
		return errorf(apicode.CommentNotFound, "comment delivery not found")
	}
	return commentReplyRecipientRefusal(actor, &attempt, role)
}
