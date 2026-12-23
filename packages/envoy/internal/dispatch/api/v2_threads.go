package api

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

var (
	commentMissingRefusal   = apicode.Refusal{Condition: apicode.CommentMissing, Code: apicode.CommentNotFound}
	messageMissingRefusal   = apicode.Refusal{Condition: apicode.MessageMissing, Code: apicode.MessageNotFound}
	deliveryMissingRefusal  = apicode.Refusal{Condition: apicode.DeliveryMissing, Code: apicode.DeliveryNotFound}
	broadcastMissingRefusal = apicode.Refusal{Condition: apicode.BroadcastMissing, Code: apicode.BroadcastNotFound}
	handoffMissingRefusal   = apicode.Refusal{Condition: apicode.HandoffMissing, Code: apicode.HandoffNotFound}
)

var notAuthorRefusal = apicode.Refusal{Condition: apicode.NotTheAuthor, Code: apicode.NotAuthor}

var (
	commentInvalidRefusal     = apicode.Refusal{Condition: apicode.CommentInvalid, Code: apicode.InvalidComment}
	bodyDecisionBlockRefusal  = apicode.Refusal{Condition: apicode.BodyHoldsDecisionBlock, Code: apicode.DecisionBlockInBody}
	messageInvalidRefusal     = apicode.Refusal{Condition: apicode.MessageInvalid, Code: apicode.InvalidMessage}
	messageInputRefusal       = apicode.Refusal{Condition: apicode.MessageInputRefused, Code: apicode.MessageInput}
	mentionInvalidRefusal     = apicode.Refusal{Condition: apicode.MentionInvalid, Code: apicode.MentionInput}
	deleteRacedSendRefusal    = apicode.Refusal{Condition: apicode.DeleteRacedSend, Code: apicode.DeleteContended}
	replyNotRecipientRefusal  = apicode.Refusal{Condition: apicode.ReplyNotTheRecipient, Code: apicode.ReplyForbidden}
	correctionOfDirectRefusal = apicode.Refusal{Condition: apicode.CorrectionOfDirectMessage, Code: apicode.NotAnIssueMessage}
)

var (
	directThreadNoSessionRefusal = apicode.Refusal{Condition: apicode.DirectThreadWithoutSession, Code: apicode.SessionRequired}
	directThreadOutsideRefusal   = apicode.Refusal{Condition: apicode.DirectThreadOfAnotherSession, Code: apicode.ThreadForbidden}
	handoffInputRefusal          = apicode.Refusal{Condition: apicode.HandoffInputInvalid, Code: apicode.HandoffInput}
)

func commentWriteRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(anchorRefusals([]apicode.Refusal{
		undeclaredKeyRefusal, commentInvalidRefusal, valuePastBoundRefusal, bodyDecisionBlockRefusal,
		anchorInvalidRefusal, artifactNotDocumentRefusal, postDeletedRefusal,
		mentionInvalidRefusal,
		{Condition: apicode.AskIDShort, Code: apicode.AskIDInput},
		{Condition: apicode.RouteMoved, Code: apicode.RouteChanged},
		{Condition: apicode.TurnWithoutAsk, Code: apicode.TurnRequiresAsk},
		{Condition: apicode.VisibilityNotAdmittedForKind, Code: apicode.VisibilityNotAdmitted},
		{Condition: apicode.AuthorProvedByNobody, Code: apicode.AuthorNamesNobody},
	}...), more...)
}

func messageWriteRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append([]apicode.Refusal{
		undeclaredKeyRefusal, messageInvalidRefusal, messageInputRefusal, valuePastBoundRefusal,
		bodyDecisionBlockRefusal, postDeletedRefusal, targetMissingRefusal, quoteAmbiguousRefusal,
	}, more...)
}

var correctionPosition = positionField{Field: "edited_at,id", Type: positionTimeAndID}

var postCorrectionsText = fmt.Sprintf("Position: edited_at,id, "+
	"each bound <RFC3339 time>,<id>, the edited_at and id of an item a page answered, the id breaking a tie "+
	"between two corrections written at one time. before keeps the items written before that item and after "+
	"those written after it, both together a window; the items come newest first, and oldest first from an "+
	"after. limit 1 to %d (default %d) and offset; total "+
	"the exact count of the items the window keeps. An after or a before that is no time and id, and an after "+
	"above the newest item, are 400 POSITION_INVALID naming the parameter and edited_at,id.",
	contracts.PostHistoryPageLimit, contracts.PostHistoryPageLimit)

const messageThreadText = "Each thread is one row: its root message's own fields at top level, with the root's delivery " +
	"attempts in deliveries, and replies, every message replying to it, oldest first, each with its own attempts."

func v2CommentIDs() *idRoute { return &idRoute{Kind: "comment", NotFound: apicode.CommentNotFound} }

func v2MessageIDs() *idRoute { return &idRoute{Kind: "message", NotFound: apicode.MessageNotFound} }

var v2HandoffList = listBounds{}

type commentReadV2Query struct {
	Include []string `query:"include,comma" enum:"blocks"`
}

type commentReadV2 struct {
	shapedComment
	Replies []shapedComment          `json:"replies"`
	Blocks  *displaymodel.ItemBlocks `json:"blocks,omitempty"`
}

type commentStateInput struct {
	State string       `json:"state"`
	Actor *model.Actor `json:"actor,omitempty"`
}

type resolveCommentStateInput struct {
	State string       `json:"state"`
	Actor *model.Actor `json:"actor"`
}

type issueCommentsV2Query struct {
	pageQuery
	Artifact string `query:"artifact"`
}

type messageReadV2Query struct {
	Include []string `query:"include,comma" enum:"blocks"`
}

type messageThreadV2 struct {
	shapedMessage
	Replies []shapedMessage `json:"replies"`
}

func messageThreadOf(read messageRead) messageThreadV2 {
	return messageThreadV2{shapedMessage: read.Message, Replies: read.Replies}
}

type messageReadV2 struct {
	messageThreadV2
	Blocks *displaymodel.ItemBlocks `json:"blocks,omitempty"`
}

type postCorrectionsV2Query struct {
	pageQuery
	After  *string `query:"after"`
	Before *string `query:"before"`
}

type postCorrectionV2 struct {
	ID int64 `json:"id"`
	postHistoryEntry
}

type postCorrectionsV2 struct {
	DeletedAt *time.Time   `json:"deleted_at"`
	DeletedBy *model.Actor `json:"deleted_by"`
	page[postCorrectionV2]
}

type acceptDeliveryStateInput struct {
	State string       `json:"state"`
	Actor *model.Actor `json:"actor"`
}

type messageRepliesV2Query struct {
	FollowUp bool `query:"follow_up"`
}

type issueMessagesV2Query struct {
	pageQuery
}

type agentMessagesV2Query struct {
	pageQuery
	Unread bool `query:"unread"`
}

type agentMessageV2 struct {
	agentConversationMessage
	Replies []agentConversationMessage `json:"replies"`
	Unread  bool                       `json:"unread"`
}

type broadcastsV2Query struct {
	pageQuery
}

type createBroadcastV2Input struct {
	Body       string   `json:"body" required:"true"`
	Delivery   string   `json:"delivery" required:"true"`
	SessionIDs []string `json:"session_ids" required:"true"`
}

type issueHandoffsV2Query struct {
	pageQuery
	Phase   string    `query:"phase"`
	Include []string  `query:"include,comma" enum:"body" renders:"body"`
	Sort    querySort `query:"sort" enum:"created_at,version" default:"-created_at"`
}

type handoffV2 struct {
	model.HandoffSummary
	Body       *string                             `json:"body,omitempty"`
	FieldTrees map[string]displaymodel.DisplayTree `json:"field_trees,omitempty"`
}

type createHandoffV2Input struct {
	Actor       *model.Actor `json:"actor"`
	Phase       string       `json:"phase" required:"true"`
	Body        *string      `json:"body" required:"true"`
	StepSession *string      `json:"step_session"`
}

func (s *server) requireHeldV2(w http.ResponseWriter, r *http.Request, id, what, exists string, missing error, more ...any) bool {
	held, err := heldV2(r.Context(), s.deps.Store.Pool, id, what, exists, more...)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	if !held {
		s.writeHandlerError(w, r, missing)
	}
	return held
}

// heldV2 is whether the object id names exists, read on q: exists is the select exists that finds
// it, over $1, the id, and more after it; what names the object in the error of a read that fails.
// An id that is no uuid names no object and is not read. A route's handler asks it through
// requireHeldV2, and a capability check's read of the step's targets on its own transaction
// (readStepTargets).
func heldV2(ctx context.Context, q queryer, id, what, exists string, more ...any) (bool, error) {
	held := false
	if _, err := uuid.Parse(id); err == nil && !hidesID(ctx, id) {
		if err := q.QueryRow(ctx, exists, append([]any{id}, more...)...).Scan(&held); err != nil {
			return false, fmt.Errorf("read whether the %s exists: %w", what, err)
		}
	}
	return held, nil
}

const (
	commentHeldRead = `select exists (select 1 from comments where id = $1)`
	messageHeldRead = `select exists (select 1 from messages where id = $1)`
)

func (s *server) requireCommentV2(w http.ResponseWriter, r *http.Request, id string) bool {
	return s.requireHeldV2(w, r, id, "comment", commentHeldRead, missingCommentV2(id))
}

func (s *server) requireMessageV2(w http.ResponseWriter, r *http.Request, id string) bool {
	return s.requireHeldV2(w, r, id, "message", messageHeldRead, missingMessageV2(id))
}

// missingCommentV2 and missingMessageV2 are /api/v2's refusals of an id no comment, or no
// message, has.
func missingCommentV2(id string) error {
	return errorf(apicode.CommentNotFound, "no comment has the id %s", id)
}

func missingMessageV2(id string) error {
	return errorf(apicode.MessageNotFound, "no message has the id %s", id)
}

// requireReadMessageV2 is the read check of a correction of the message: a message its caller may
// not read and one no row holds answer alike, missingMessageV2 to a credential that names no
// project (requireCallerReads, hiddenRowRefusal), since a missing row resolves to no project and
// no conversation admits a caller to it.
func (s *server) requireReadMessageV2(w http.ResponseWriter, r *http.Request, id string) bool {
	return s.requireCallerReads(w, r, missingMessageV2(id), projectPathMessage)
}

// requireReadCommentV2 is the read check of a write of the comment: a comment its caller may not
// read and one no row holds answer alike, as requireReadMessageV2's do.
func (s *server) requireReadCommentV2(w http.ResponseWriter, r *http.Request, id string) bool {
	return s.requireCallerReads(w, r, missingCommentV2(id), projectPathComment)
}

// requireCallerReads answers whether the caller may read the row of the kind of that the path's
// {id} names (callerReadsRow); where it may not, it writes what the caller is answered for an id no
// row has (hiddenRowRefusal), so a writer that may not read the row learns nothing of it, its
// author included. Each route asks it where it would find a missing row, with missing its own
// refusal of one, before any rule over what the row holds, and before it opens a transaction,
// since the caller's projects are read on the pool (hiddenRowViewer). Where it passes, it marks a
// keyed run so (markReadCheckPassed), and the run's kept answer is checked again before a repeat
// is answered from it.
func (s *server) requireCallerReads(w http.ResponseWriter, r *http.Request, missing error, of projectPath) bool {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return false
	}
	readable, err := s.callerReadsRow(r, caller, of)
	if err == nil && !readable {
		err = s.hiddenRowRefusal(r, missing)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	markReadCheckPassed(r.Context())
	return true
}

func (s *server) callerReadsRow(r *http.Request, caller model.Actor, of projectPath) (bool, error) {
	viewer, err := s.hiddenRowViewer(r, caller)
	if err != nil {
		return false, err
	}
	found, sees, err := readSightRow(r.Context(), s.deps.Store.Pool, of, r, viewer)
	return found && sees, err
}

// hiddenRowViewer is the projects the hidden-row check holds caller to (requireCallerReads), and
// the hidden-target layer too (withinSeenTarget), as rowReader reads them: what its credential
// reads is the request's one read of them (requestViewer), which the project check has already
// made for a credential that names a project (routeRow.HidesRow).
func (s *server) hiddenRowViewer(r *http.Request, caller model.Actor) (model.Viewer, error) {
	return rowReader(r.Context(), s.deps.Store.Pool, caller, caller.Credential, func() (model.Viewer, error) {
		return s.requestViewer(requestWithViewer(r, caller).Context())
	})
}

// rowReader is who the hidden-row check and the hidden-target layer read caller, whose credential
// is credential, as, on q: what its person reads (personViewer) for an approve-only token, and
// otherwise what its credential reads, credentialReads. The write's check (hiddenRowViewer) and
// the capability judge's reads of a step's targets (readStepTargets) and of its hidden target
// (judgeSeenTarget) each ask it, so the two cannot read one caller apart.
func rowReader(ctx context.Context, q queryer, caller model.Actor, credential *model.Credential, credentialReads func() (model.Viewer, error)) (model.Viewer, error) {
	if readsAsItsPerson(credential) {
		return personViewer(ctx, q, caller)
	}
	return credentialReads()
}

// rowViewer is who the hidden-row check reads caller as (rowReader), on q.
func (caller ruleCaller) rowViewer(ctx context.Context, q queryer) (model.Viewer, error) {
	return rowReader(ctx, q, caller.actor, caller.credential, func() (model.Viewer, error) { return caller.viewer, nil })
}

// personViewer is what caller's person reads today, read on q whatever cut ctx reads at
// (access.RecordedViewer): the projects the hidden-row check holds a credential that
// readsAsItsPerson to (rowReader), and the approve-only gate's decision too
// (approveOnlyAskAnswerRefusal).
func personViewer(ctx context.Context, q queryer, caller model.Actor) (model.Viewer, error) {
	return access.RecordedViewer(asof.WithoutCut(ctx), q, caller)
}

// readsAsItsPerson is whether the hidden-row check and the hidden-target layer, the handler's and
// the capability judge's alike (rowReader), read a credential's caller as its person rather than as
// the credential: an approve-only token's. It answers its person's approval requests and reads
// nothing else, while what access.Resolve gives a broker token that lists no project is the public
// projects alone, which would hide the approval requests of a private project its person reads.
func readsAsItsPerson(credential *model.Credential) bool {
	return credential != nil && credential.ApproveOnly
}

// hiddenRowRefusal is what the caller of r is answered for a row of a project it does not read:
// what it is answered for an id no row has. That is missing, the route's own refusal, for a
// credential that names no project. For one that names a project it is the route layer's refusal
// (withinProjectScope, outsideScopeRefusal), which answers such a credential an id no row has
// before the route reads anything; the project check refuses it such a row there first on every
// route whose handler asks this (routeRow.HidesRow), so a route that does not set it still gives
// it this one answer. The writes that ask it are none a delegation reads (DelegationRead), so a
// delegated token is refused as the delegation refuses a write.
func (s *server) hiddenRowRefusal(r *http.Request, missing error) error {
	covers, scoped := s.callerProject(r)
	if !scoped {
		return missing
	}
	token := resolvedCredential(r.Context())
	return outsideScopeRefusal(covers, token != nil && token.Delegated)
}

func (s *server) requireBearerCaller(w http.ResponseWriter, r *http.Request, refusal apicode.Code, message string) bool {
	if err := bearerCallerRefusal(strings.TrimSpace(r.Header.Get("Authorization")) != "", refusal, message); err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	return true
}

func bearerCallerRefusal(bearer bool, refusal apicode.Code, message string) error {
	if bearer {
		return nil
	}
	return errorf(refusal, "%s", message)
}

func (s *server) getCommentV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	id := r.PathValue("id")
	if !s.requireCommentV2(w, r, id) {
		return
	}
	who, trees := s.requestReader(r), wantsDisplayTrees(r)
	var read commentRead
	var blocks *displaymodel.ItemBlocks
	var err error
	if slices.Contains(v2Query[commentReadV2Query](r).Include, "blocks") {
		read, blocks, err = s.readCommentThreadWithBlocks(r.Context(), who, id, trees)
	} else {
		read, err = s.readCommentThread(r.Context(), who, id, trees)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if blocks != nil {
		s.withItemBlockTrees(r, blocks)
	}
	WriteJSON(w, http.StatusOK, commentReadV2{shapedComment: read.Comment, Replies: read.Replies, Blocks: blocks})
}

func (s *server) editCommentV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !s.requireReadCommentV2(w, r, r.PathValue("id")) {
		return
	}
	input := v2Body[editCommentInput](r)
	actor, ok := s.correctionActor(w, r, input.Actor)
	if !ok {
		return
	}
	s.editCommentAs(w, r, actor, input, nil)
}

func (s *server) deleteCommentV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !s.requireReadCommentV2(w, r, r.PathValue("id")) {
		return
	}
	actor, ok := s.correctionActor(w, r, v2Body[actorInput](r).Actor)
	if !ok {
		return
	}
	s.deleteCommentAs(w, r, actor)
}

func (s *server) listCommentCorrectionsV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !s.requireCommentV2(w, r, r.PathValue("id")) {
		return
	}
	s.answerPostCorrectionsV2(w, r, refs.ItemComment)
}

func (s *server) answerPostCorrectionsV2(w http.ResponseWriter, r *http.Request, kind refs.ItemKind) {
	query := v2Query[postCorrectionsV2Query](r)
	window := postHistoryWindow{limit: query.Limit, offset: query.Offset, counted: true}
	var err error
	if window.after, err = readCorrectionPosition("after", query.After); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if window.before, err = readCorrectionPosition("before", query.Before); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	window.oldestFirst = window.after != nil
	read, tally, err := s.postHistory(r.Context(), kind, r.PathValue("id"), window)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !tally.reached {
		s.writeHandlerError(w, r, errorf(apicode.PositionInvalid,
			"after is %q, above this log's last %s: no correction of this %s was written at or after it",
			*query.After, correctionPosition.Field, kind))
		return
	}
	items := make([]postCorrectionV2, len(read.Entries))
	for index, entry := range read.Entries {
		items[index] = postCorrectionV2{ID: entry.id, postHistoryEntry: entry}
	}
	reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	for index := range items {
		reader.body(&items[index].BodyTree, items[index].Body)
	}
	reader.resolve()
	WriteJSON(w, http.StatusOK, postCorrectionsV2{
		DeletedAt: read.DeletedAt, DeletedBy: read.DeletedBy, page: newPage(items, tally.total, query.pageQuery),
	})
}

func readCorrectionPosition(name string, raw *string) (*postHistoryPosition, error) {
	if raw == nil {
		return nil, nil
	}
	refusal := errorf(apicode.PositionInvalid,
		"%s reads a post's corrections' %s, an RFC3339 time and a correction's id joined by a comma; %q is none",
		name, correctionPosition.Field, *raw)
	at, id, found := strings.Cut(*raw, ",")
	if !found {
		return nil, refusal
	}
	when, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return nil, refusal
	}
	number, err := strconv.ParseInt(id, 10, 64)
	if err != nil || number < 1 {
		return nil, refusal
	}
	return &postHistoryPosition{at: when, id: number}, nil
}

func (s *server) createCommentDeliveryV2(w http.ResponseWriter, r *http.Request) {
	actor, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	if !s.requireCommentV2(w, r, r.PathValue("id")) {
		return
	}
	input := v2Body[createCommentDeliveryInput](r)
	if !human {
		if actor, err = bearerSessionActor(r, actor, input.Actor); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	s.retryCommentMention(w, r, actor, input)
}

func (s *server) replyCommentV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) ||
		!s.requireBearerCaller(w, r, apicode.ReplyForbidden, "reply requires an agent bearer token") ||
		!s.requireCommentV2(w, r, r.PathValue("id")) {
		return
	}
	s.answerCommentDelivery(w, r, v2Body[commentReplyInput](r))
}

func commentStateOf(comment model.Comment) string {
	switch {
	case !comment.Resolved:
		return "open"
	case comment.Suggestion != nil && comment.Suggestion.Accepted != nil && *comment.Suggestion.Accepted:
		return "accepted"
	case comment.Suggestion != nil && comment.Suggestion.Accepted != nil:
		return "rejected"
	}
	return "resolved"
}

func commentStateSetter(comment model.Comment) putSetter {
	switch {
	case !comment.Resolved:
		return noSetterRecorded
	case comment.ResolvedBy == nil:
		return setBy("")
	}
	return setBy(actorIdentity(*comment.ResolvedBy))
}

func (s *server) putCommentStateV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	id := r.PathValue("id")
	if !s.requireReadCommentV2(w, r, id) {
		return
	}
	var actor model.Actor
	var ok bool
	var sent commentStateInput
	switch body := v2BodyArm(r).(type) {
	case resolveCommentStateInput:
		sent = commentStateInput(body)
		actor, ok = s.requireActor(w, r, body.Actor)
	case commentStateInput:
		sent = body
		actor, ok = s.correctionActor(w, r, body.Actor)
	default:
		s.writeHandlerError(w, r, fmt.Errorf("PUT %s: the state body was decoded as %T, which no state of a comment is", r.URL.Path, body))
		return
	}
	if !ok {
		return
	}
	comment, err := s.loadComment(r.Context(), s.deps.Store.Pool, id)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	unchanged, err := commentStateChange(comment, sent, actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if unchanged {
		shaped := newShapedComment(comment, wantsDisplayTrees(r))
		if sent.State == "accepted" {
			WriteJSON(w, http.StatusOK, acceptedComment{shapedComment: shaped})
			return
		}
		WriteJSON(w, http.StatusOK, shaped)
		return
	}
	switch sent.State {
	case "open":
		s.reopenCommentAs(w, r, actor)
	case "resolved":
		s.commentActionAs(w, r, actor, "resolve")
	case "accepted":
		s.commentActionAs(w, r, actor, "accept")
	case "rejected":
		s.commentActionAs(w, r, actor, "reject")
	default:
		s.writeHandlerError(w, r, fmt.Errorf("PUT %s: the decoder took the state %q, which no arm of a comment's state is", r.URL.Path, sent.State))
	}
}

// commentStateChange is what PUT /api/v2/comments/{id}/state makes of a body sent by actor on
// comment as it stands, which a capability check of the write decides too, before any rule after
// it: unchanged for a body equal to the comment's present state from the caller who set it, the
// no-op rule of dispatch://INFRA-4071/spec R8 (putChangesNothing against commentStateSetter). A
// suggestion accepted or rejected is a thread resolved by whoever decided it, so {state: resolved}
// on it is that equal body from them, and from anyone else 409 ALREADY_ACTIONED, as an accept or a
// reject of it is: a resolve would record somebody else as the one who decided it. Every other
// body is a change.
func commentStateChange(comment model.Comment, sent commentStateInput, actor model.Actor) (unchanged bool, err error) {
	current := commentStateOf(comment)
	decided := current == "accepted" || current == "rejected"
	if sent.State == "resolved" && decided {
		current = "resolved"
	}
	present := sent
	present.State = current
	if putChangesNothing(sent, present, commentStateSetter(comment), actorIdentity(actor)) {
		return true, nil
	}
	if sent.State == "resolved" && decided {
		return false, errorf(apicode.AlreadyActioned, "suggestion has already been actioned")
	}
	return false, nil
}

func (s *server) issueCommentsV2ETag(key, artifactFilter string, basis commentListBasis, query pageQuery, trees bool) string {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "version=v2\nissue=%s\ncreated=%d\nfilter=%s\nwatermark=%d\nraised_by=%d@%d\nstorage=%s\nlast_seq=%d\nlimit=%d\noffset=%d\n",
		key, basis.createdAt.UnixMicro(), artifactFilter, basis.watermark, basis.raisedBy, basis.epoch, basis.storage, basis.lastSeq, query.Limit, query.Offset)
	return s.listETag(hash, trees)
}

func (s *server) listIssueCommentsV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	key := r.PathValue("key")
	query := v2Query[issueCommentsV2Query](r)
	artifact := strings.TrimSpace(query.Artifact)
	owner := issueOwner(key)
	basis, err := s.readCommentListBasis(r.Context(), owner)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !basis.ownerHeld {
		s.writeHandlerError(w, r, errorf(apicode.IssueNotFound, "no issue %s", key))
		return
	}
	trees := wantsDisplayTrees(r)
	etag := s.issueCommentsV2ETag(key, artifact, basis, query.pageQuery, trees)
	if answerNotModified(w, r, etag) {
		return
	}
	kept := listAnswerKeyFor(r, commentListV2Route, key, etag)
	if s.listAnswers.answer(w, kept) {
		return
	}
	listed, err := s.commentPageV2(r.Context(), everyReader, owner, artifact, query.pageQuery)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader := s.readDisplayTrees(r.Context(), trees)
	reads := shapedComments(listed.Items, reader)
	reader.resolve()
	encoded, err := encodeListAnswer(newPage(reads, listed.Total, query.pageQuery))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.writeListAnswer(w, kept, encoded, basis.keeps())
}

func (s *server) commentPageV2(ctx context.Context, who model.Actor, owner owner, artifactFilter string, query pageQuery) (page[model.Comment], error) {
	comments, err := readOwnerComments(ctx, s.deps.Store.Pool, owner, artifactFilter)
	if err != nil {
		return page[model.Comment]{}, err
	}
	listed := pageOf(comments, query)
	if listed.Items, err = s.hydrateCommentSideTables(ctx, s.deps.Store.Pool, who, listed.Items); err != nil {
		return page[model.Comment]{}, err
	}
	return listed, nil
}

func (s *server) createIssueCommentV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	key := r.PathValue("key")
	if !s.requireIssueV2(w, r, key) {
		return
	}
	s.writeComment(w, r, issueOwner(key), v2Body[commentInput](r))
}

func (s *server) getMessageV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	id := r.PathValue("id")
	if !s.requireMessageV2(w, r, id) {
		return
	}
	read, ok := s.readableThreadAs(w, r, id, requestSession(r))
	if !ok {
		return
	}
	answer := messageReadV2{messageThreadV2: messageThreadOf(read)}
	if slices.Contains(v2Query[messageReadV2Query](r).Include, "blocks") {
		blocks, err := s.itemBlocks(r.Context(), s.deps.Store.Pool, s.requestReader(r), refs.ItemMessage, id)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		s.withItemBlockTrees(r, &blocks)
		answer.Blocks = &blocks
	}
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) editMessageV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !s.requireReadMessageV2(w, r, r.PathValue("id")) {
		return
	}
	input := v2Body[editMessageInput](r)
	actor, ok := s.correctionActor(w, r, input.Actor)
	if !ok {
		return
	}
	s.editMessageAs(w, r, actor, input)
}

func (s *server) deleteMessageV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !s.requireReadMessageV2(w, r, r.PathValue("id")) {
		return
	}
	actor, ok := s.correctionActor(w, r, v2Body[actorInput](r).Actor)
	if !ok {
		return
	}
	s.deleteMessageAs(w, r, actor)
}

func (s *server) listMessageCorrectionsV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	id := r.PathValue("id")
	if !s.requireMessageV2(w, r, id) {
		return
	}
	if _, ok := s.readableThreadAs(w, r, id, requestSession(r)); !ok {
		return
	}
	s.answerPostCorrectionsV2(w, r, refs.ItemMessage)
}

func (s *server) createMessageDeliveryV2(w http.ResponseWriter, r *http.Request) {
	actor, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	if !s.requireMessageV2(w, r, r.PathValue("id")) {
		return
	}
	input := v2Body[createDeliveryInput](r)
	if !human {
		if actor, err = bearerSessionActor(r, actor, input.Actor); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	s.retryMessageDelivery(w, r, actor, input.Delivery)
}

func (s *server) putDeliveryStateV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) ||
		!s.requireBearerCaller(w, r, apicode.AcceptForbidden, "accept requires an agent bearer token") {
		return
	}
	id := r.PathValue("id")
	if !s.requireMessageV2(w, r, id) {
		return
	}
	attempt, ok := s.deliveryAttemptV2(w, r, id, r.PathValue("attempt"))
	if !ok {
		return
	}
	body := v2Body[acceptDeliveryStateInput](r)
	actor, ok := s.requireActor(w, r, body.Actor)
	if !ok {
		return
	}
	if attempt.AcceptedAt != nil && deref(attempt.AcceptedAs) == acceptedAsUserTurn {
		message, err := s.loadMessage(r.Context(), s.deps.Store.Pool, "", id)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		present := body
		present.State = "accepted"
		accepter := setBy("")
		if attemptIsFor(attempt.SessionID, actor.ID) {
			accepter = setBy(actorIdentity(actor))
		}
		if putChangesNothing(body, present, accepter, actorIdentity(actor)) {
			WriteJSON(w, http.StatusOK, acceptedDelivery{MessageDelivery: attempt, Body: message.Body})
			return
		}
	}
	s.acceptDeliveryAs(w, r, actor, time.Time{}, 0)
}

func (s *server) deliveryAttemptV2(w http.ResponseWriter, r *http.Request, messageID, number string) (model.MessageDelivery, bool) {
	missing := errorf(apicode.DeliveryNotFound, "message %s has no delivery attempt %s", messageID, number)
	attempt, err := strconv.Atoi(number)
	if err != nil || attempt < 1 || !fitsIntegerColumn(attempt) {
		s.writeHandlerError(w, r, missing)
		return model.MessageDelivery{}, false
	}
	read, err := scanMessageDelivery(s.deps.Store.Pool.QueryRow(r.Context(), `
		select `+messageDeliveryColumns+` from message_deliveries where message_id = $1 and attempt = $2
	`, messageID, attempt))
	if errors.Is(err, pgx.ErrNoRows) {
		s.writeHandlerError(w, r, missing)
		return model.MessageDelivery{}, false
	}
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read the delivery attempt: %w", err))
		return model.MessageDelivery{}, false
	}
	return read, true
}

func (s *server) replyMessageV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) ||
		!s.requireBearerCaller(w, r, apicode.ReplyForbidden, "reply requires an agent bearer token") ||
		!s.requireMessageV2(w, r, r.PathValue("id")) {
		return
	}
	s.answerMessageDelivery(w, r, v2Body[messageReplyInput](r), v2Query[messageRepliesV2Query](r).FollowUp, nil)
}

func (s *server) listIssueMessagesV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	key := r.PathValue("key")
	if !s.requireIssueV2(w, r, key) {
		return
	}
	query := v2Query[issueMessagesV2Query](r).pageQuery
	roots, err := s.issueRootMessages(r.Context(), key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	listed := pageOf(roots, query)
	reads, err := s.hydrateMessageThreads(r.Context(), s.requestReader(r), listed.Items, wantsDisplayTrees(r))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	items := make([]messageThreadV2, len(reads))
	for index, read := range reads {
		items[index] = messageThreadOf(read)
	}
	WriteJSON(w, http.StatusOK, newPage(items, listed.Total, query))
}

func (s *server) createIssueMessageV2(w http.ResponseWriter, r *http.Request) {
	actor, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	if !s.requireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	s.postIssueMessage(w, r, actor, human, v2Body[createMessageInput](r))
}

func (s *server) listAgentMessagesV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	sessionID := strings.TrimSpace(r.PathValue("session_id"))
	if sessionID == "" {
		writeError(w, r, apicode.MessageInput, "session id is required")
		return
	}
	query := v2Query[agentMessagesV2Query](r)
	reads, total, err := s.agentConversations(r.Context(), actor, sessionID, &query, wantsDisplayTrees(r))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	items := make([]agentMessageV2, len(reads))
	for index := range reads {
		read := &reads[index]
		items[index] = agentMessageV2{
			agentConversationMessage: read.Message,
			Replies:                  read.Replies,
			Unread:                   read.Unread,
		}
	}
	WriteJSON(w, http.StatusOK, newPage(items, total, query.pageQuery))
}

func (s *server) createAgentMessageV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	s.sendAgentMessage(w, r, actor, v2Body[createAgentMessageInput](r))
}

func (s *server) listBroadcastsV2(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.actingPerson(w, r); !ok {
		return
	}
	query := v2Query[broadcastsV2Query](r).pageQuery
	var total int
	if err := s.deps.Store.Pool.QueryRow(r.Context(), `select count(*) from broadcasts`).Scan(&total); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("count the broadcasts: %w", err))
		return
	}
	summaries, err := s.broadcastSummaries(r.Context(), wantsDisplayTrees(r), query.Limit, query.Offset)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, newPage(summaries, total, query))
}

func (s *server) createBroadcastV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	input := v2Body[createBroadcastV2Input](r)
	s.sendBroadcast(w, r, actor, input.Body, input.Delivery, input.SessionIDs)
}

func (s *server) getHandoffV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	id := r.PathValue("id")
	missing := "handoff " + id + " not found"
	if _, err := uuid.Parse(id); err != nil {
		writeError(w, r, apicode.HandoffNotFound, missing)
		return
	}
	s.writeHandoff(w, r, missing, handoffByIDQuery, id)
}

func handoffListOrder(sort querySort) string {
	switch {
	case sort.Field == "version" && sort.Descending:
		return "version desc, created_at desc, phase"
	case sort.Field == "version":
		return "version, created_at, phase"
	case sort.Descending:
		return "created_at desc, phase, version desc"
	}
	return "created_at, phase, version"
}

func (s *server) listIssueHandoffsV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	query := v2Query[issueHandoffsV2Query](r)
	key := r.PathValue("key")
	if !s.requireIssueV2(w, r, key) {
		return
	}
	if query.Phase != "" && !handoffPhasePattern.MatchString(query.Phase) {
		writeHandoffPhaseError(w, r, query.Phase)
		return
	}
	var total int
	if err := s.deps.Store.Pool.QueryRow(r.Context(), `
		select count(*) from handoffs where issue_key = $1 and ($2 = '' or phase = $2)
	`, key, query.Phase).Scan(&total); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("count the issue's handoffs: %w", err))
		return
	}
	withBody := slices.Contains(query.Include, "body")
	columns := handoffColumns
	if withBody {
		columns += ", body"
	}
	rows, err := s.deps.Store.Pool.Query(r.Context(), `
		select `+columns+`
		from handoffs
		where issue_key = $1 and ($2 = '' or phase = $2)
		order by `+handoffListOrder(query.Sort)+`
		limit $3 offset $4
	`, key, query.Phase, query.Limit, query.Offset)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	handoffs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (handoffV2, error) {
		if !withBody {
			summary, err := scanHandoff(row)
			return handoffV2{HandoffSummary: summary}, err
		}
		var body string
		summary, err := scanHandoff(row, &body)
		return handoffV2{HandoffSummary: summary, Body: &body}, err
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if withBody && wantsDisplayTrees(r) {
		shapeBuilt(true, func(reader *displayTreeReader) {
			for index := range handoffs {
				shapeHandoffBody(reader, *handoffs[index].Body, &handoffs[index].FieldTrees)
			}
		})
	}
	WriteJSON(w, http.StatusOK, newPage(handoffs, total, query.pageQuery))
}

func (s *server) createIssueHandoffV2(w http.ResponseWriter, r *http.Request) {
	actor, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	if err := handoffCallerRefusal(human); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !s.requireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	input := v2Body[createHandoffV2Input](r)
	if !handoffPhasePattern.MatchString(input.Phase) {
		writeHandoffPhaseError(w, r, input.Phase)
		return
	}
	s.recordHandoffInput(w, r, actor, input.Phase, createHandoffInput{Actor: input.Actor, Body: input.Body, StepSession: input.StepSession})
}
