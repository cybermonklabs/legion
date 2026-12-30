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
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

var (
	commentMissingRefusal = apicode.Refusal{Condition: apicode.CommentMissing, Code: apicode.CommentNotFound}

	deliveryMissingRefusal  = apicode.Refusal{Condition: apicode.DeliveryMissing, Code: apicode.DeliveryNotFound}
	broadcastMissingRefusal = apicode.Refusal{Condition: apicode.BroadcastMissing, Code: apicode.BroadcastNotFound}
	handoffMissingRefusal   = apicode.Refusal{Condition: apicode.HandoffMissing, Code: apicode.HandoffNotFound}
)

var (
	laterPostRefusal = apicode.Refusal{Condition: apicode.PostOfALaterBuild, Code: apicode.RecoveryUnreadable}
)

var (
	deleteRacedSendRefusal    = apicode.Refusal{Condition: apicode.DeleteRacedSend, Code: apicode.DeleteContended}
	replyNotRecipientRefusal  = apicode.Refusal{Condition: apicode.ReplyNotTheRecipient, Code: apicode.ReplyForbidden}
	correctionOfDirectRefusal = apicode.Refusal{Condition: apicode.CorrectionOfDirectMessage, Code: apicode.NotAnIssueMessage}
)

var (
	directThreadNoSessionRefusal = apicode.Refusal{Condition: apicode.DirectThreadWithoutSession, Code: apicode.SessionRequired}
	directThreadOutsideRefusal   = apicode.Refusal{Condition: apicode.DirectThreadOfAnotherSession, Code: apicode.ThreadForbidden}
	handoffInputRefusal          = apicode.Refusal{Condition: apicode.HandoffInputInvalid, Code: apicode.HandoffInput}
)

var correctionPosition = core.PositionFieldForAPI{Field: "edited_at,id", Type: core.PositionTimeAndID}

var postCorrectionsText = fmt.Sprintf("Position: edited_at,id, "+
	"each bound <RFC3339 time>,<id>, the edited_at and id of an item a page answered, the id breaking a tie "+
	"between two corrections written at one time. before keeps the items written before that item and after "+
	"those written after it, both together a window; the items come newest first, and oldest first from an "+
	"after. limit 1 to %d (default %d) and offset; total "+
	"the exact count of the items the window keeps. An after or a before that is no time and id, and an after "+
	"above the newest item, are 400 POSITION_INVALID naming the parameter and edited_at,id.",
	contracts.PostHistoryPageLimit, contracts.PostHistoryPageLimit)

func v2CommentIDs() *core.IdRoute {
	return &core.IdRoute{Kind: "comment", NotFound: apicode.CommentNotFound}
}

func v2MessageIDs() *core.IdRoute {
	return &core.IdRoute{Kind: "message", NotFound: apicode.MessageNotFound}
}

var v2HandoffList = core.ListBoundsForAPI{}

type commentReadV2Query struct {
	Include []string `query:"include,comma" enum:"blocks"`
}

type commentReadV2 struct {
	displaymodel.ShapedComment
	Replies            []displaymodel.ShapedComment `json:"replies"`
	Blocks             *displaymodel.ItemBlocks     `json:"blocks,omitempty"`
	SuggestionDecision *suggestionDecisionRead      `json:"suggestion_decision,omitempty" description:"Actor and time of the recorded suggestion acceptance or rejection, independent of the current thread resolution."`
}

type suggestionDecisionRead struct {
	Actor model.Actor `json:"actor"`
	At    string      `json:"at" format:"date-time"`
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
	core.PageQuery `dispatch:"private"`
	Artifact       string `query:"artifact"`
}

type messageReadV2Query struct {
	Include []string `query:"include,comma" enum:"blocks"`
}

type messageThreadV2 struct {
	core.ShapedMessage `dispatch:"private"`
	Replies            []core.ShapedMessage `json:"replies"`
}

func messageThreadOf(read messageRead) messageThreadV2 {
	return messageThreadV2{ShapedMessage: read.Message, Replies: read.Replies}
}

type messageReadV2 struct {
	messageThreadV2
	Blocks *displaymodel.ItemBlocks `json:"blocks,omitempty"`
}

type postCorrectionsV2Query struct {
	core.PageQuery `dispatch:"private"`
	After          *string `query:"after"`
	Before         *string `query:"before"`
}

type postCorrectionV2 struct {
	ID int64 `json:"id"`
	postHistoryEntry
}

type postCorrectionsV2 struct {
	DeletedAt                   *time.Time   `json:"deleted_at"`
	DeletedBy                   *model.Actor `json:"deleted_by"`
	core.Page[postCorrectionV2] `dispatch:"private"`
}

type acceptDeliveryStateInput struct {
	State         string       `json:"state"`
	Actor         *model.Actor `json:"actor"`
	FirstHandling string       `json:"first_handling,omitempty"`
}

type messageRepliesV2Query struct {
	FollowUp bool `query:"follow_up"`
}

type issueMessagesV2Query struct {
	core.PageQuery `dispatch:"private"`
}

type agentMessagesV2Query struct {
	core.PageQuery `dispatch:"private"`
	Unread         bool `query:"unread"`
}

type agentMessageV2 struct {
	agentConversationMessage
	Replies []agentConversationMessage `json:"replies"`
	Unread  bool                       `json:"unread"`
}

type broadcastsV2Query struct {
	core.PageQuery `dispatch:"private"`
}

type createBroadcastV2Input struct {
	Body       string   `json:"body" required:"true"`
	Delivery   string   `json:"delivery" required:"true"`
	SessionIDs []string `json:"session_ids" required:"true"`
}

type issueHandoffsV2Query struct {
	core.PageQuery `dispatch:"private"`
	Phase          string         `query:"phase"`
	Include        []string       `query:"include,comma" enum:"body" renders:"body"`
	Sort           core.QuerySort `query:"sort" enum:"created_at,version" default:"-created_at"`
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

const commentHeldSQL = `select exists (select 1 from comments where id = $1)`

func (s *server) requireCommentV2(w http.ResponseWriter, r *http.Request, id string) bool {
	return s.RequireHeldV2(w, r, id, "comment", commentHeldSQL, missingCommentV2(id))
}

func missingCommentV2(id string) error {
	return core.Errorf(apicode.CommentNotFound, "no comment has the id %s", id)
}

func (s *server) requireReadCommentV2(w http.ResponseWriter, r *http.Request, id string) bool {
	return s.RequireReadV2(w, r, id, missingCommentV2(id), core.ProjectPathCommentForAPI)
}

func (s *server) requireAnsweredMessageV2(w http.ResponseWriter, r *http.Request, id string, supplied *model.Actor) bool {
	held, err := core.HeldV2(r.Context(), s.Database(), id, "message", core.MessageHeldSQL)
	switch {
	case err != nil:
		s.WriteHandlerError(w, r, err)
	case !held && s.actsAsSession(r, supplied):
		s.RefuseMissingMessage(w, r, s.Database(), core.MissingMessageV2(id))
	case !held:
		s.WriteHandlerError(w, r, core.MissingMessageV2(id))
	}
	return held
}

func (s *server) requireReadMessageV2(w http.ResponseWriter, r *http.Request, id string) bool {
	return s.RequireReadV2(w, r, id, core.MissingMessageV2(id), core.ProjectPathMessageForAPI)
}

func (s *server) getCommentV2(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := uuid.Parse(id); err != nil {
		s.WriteHandlerError(w, r, commentNotFoundV2(id))
		return
	}
	includeBlocks := slices.Contains(core.V2Query[commentReadV2Query](r).Include, "blocks")
	decision := new(suggestionDecisionRead)
	read, blocks, err := s.readCommentThread(r.Context(), s.RequestReader(r), id, commentThreadOptions{
		trees: texttrees.Wanted(r), v2: true, includeBlocks: includeBlocks,
		suggestionDecision: decision,
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if decision.At == "" {
		decision = nil
	}
	core.WriteJSON(w, http.StatusOK, commentReadV2{
		ShapedComment: read.Comment, Replies: read.Replies, Blocks: blocks, SuggestionDecision: decision,
	})
}

func queueSuggestionDecision(batch *pgx.Batch, ctx context.Context, comment model.Comment, decision *suggestionDecisionRead) {
	if comment.Suggestion == nil || comment.Suggestion.Accepted == nil || comment.DeletedAt != nil {
		return
	}
	kind := "suggestion.rejected"
	if *comment.Suggestion.Accepted {
		kind = "suggestion.accepted"
	}
	batch.Queue(`
		select actor, created_at from (
			select id, actor, created_at, type, issue_key, artifact_id from public.events
			where payload->>'id' = $1 and type in ('suggestion.accepted', 'suggestion.rejected')
			offset 0
		) as decisions
		where type = $2 and issue_key is not distinct from $3::text
			and artifact_id is not distinct from $4::uuid
			and ($5::timestamptz is null or created_at <= $5)
		order by id
		limit 1
	`, comment.ID, kind, comment.IssueKey, comment.ArtifactID, core.MentionCut(ctx)).QueryRow(func(row pgx.Row) error {
		var at time.Time
		err := row.Scan(&decision.Actor, &at)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read the decision of comment %s: %w", comment.ID, err)
		}
		decision.At = apiform.Timestamp(at)
		return nil
	})
}

func (s *server) editCommentV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireReadCommentV2(w, r, r.PathValue("id")) {
		return
	}
	input := core.V2Body[editCommentInput](r)
	actor, ok := s.CorrectionActor(w, r, input.Actor)
	if !ok {
		return
	}
	s.editCommentAs(w, r, actor, input, nil)
}

func (s *server) deleteCommentV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireReadCommentV2(w, r, r.PathValue("id")) {
		return
	}
	actor, ok := s.CorrectionActor(w, r, core.V2Body[core.ActorInput](r).Actor)
	if !ok {
		return
	}
	s.deleteCommentAs(w, r, actor)
}

func (s *server) listCommentCorrectionsV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireCommentV2(w, r, r.PathValue("id")) {
		return
	}
	s.answerPostCorrectionsV2(w, r, refs.ItemComment)
}

func (s *server) answerPostCorrectionsV2(w http.ResponseWriter, r *http.Request, kind refs.ItemKind) {
	query := core.V2Query[postCorrectionsV2Query](r)
	window := postHistoryWindow{limit: query.Limit, offset: query.Offset, counted: true}
	var err error
	if window.after, err = readCorrectionPosition("after", query.After); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if window.before, err = readCorrectionPosition("before", query.Before); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	window.oldestFirst = window.after != nil
	read, tally, err := s.postHistory(r.Context(), kind, r.PathValue("id"), window)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !tally.reached {
		s.WriteHandlerError(w, r, core.Errorf(apicode.PositionInvalid,
			"after is %q, above this log's last %s: no correction of this %s was written at or after it",
			*query.After, correctionPosition.Field, kind))
		return
	}
	items := make([]postCorrectionV2, len(read.Entries))
	for index, entry := range read.Entries {
		items[index] = postCorrectionV2{ID: entry.id, postHistoryEntry: entry}
	}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	for index := range items {
		reader.Body(&items[index].BodyTree, items[index].Body)
	}
	reader.Resolve()
	core.WriteJSON(w, http.StatusOK, postCorrectionsV2{
		DeletedAt: read.DeletedAt, DeletedBy: read.DeletedBy, Page: core.NewPage(items, tally.total, query.PageQuery),
	})
}

func readCorrectionPosition(name string, raw *string) (*postHistoryPosition, error) {
	if raw == nil {
		return nil, nil
	}
	refusal := core.Errorf(apicode.PositionInvalid,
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
	actor, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	if !s.requireCommentV2(w, r, r.PathValue("id")) {
		return
	}
	input := core.V2Body[createCommentDeliveryInput](r)
	if !human {
		var err error
		if actor, err = s.BearerSessionActor(r, actor, input.Actor); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	s.retryCommentMention(w, r, actor, input)
}

func (s *server) replyCommentV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireCommentV2(w, r, r.PathValue("id")) {
		return
	}
	s.answerCommentDelivery(w, r, core.V2Body[commentReplyInput](r))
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

func commentStateSetter(comment model.Comment) apiform.Setter {
	switch {
	case !comment.Resolved:
		return apiform.NoSetterRecorded
	case comment.ResolvedBy == nil:
		return apiform.SetBy("")
	}
	return apiform.SetBy(apiform.IdentityOf(*comment.ResolvedBy))
}

func (s *server) putCommentStateV2(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.requireReadCommentV2(w, r, id) {
		return
	}
	var actor model.Actor
	var ok bool
	var sent commentStateInput
	switch body := core.V2BodyArm(r).(type) {
	case resolveCommentStateInput:
		sent = commentStateInput(body)
		actor, ok = s.RequireActor(w, r, body.Actor)
	case commentStateInput:
		sent = body
		actor, ok = s.CorrectionActor(w, r, body.Actor)
	default:
		s.WriteHandlerError(w, r, fmt.Errorf("PUT %s: the state body was decoded as %T, which no state of a comment is", r.URL.Path, body))
		return
	}
	if !ok {
		return
	}
	comment, err := s.LoadComment(r.Context(), s.Deps.Store.Pool, id)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if core.GoingMutation(r.Context()) == nil && commentStateUnchanged(comment, sent, actor) {
		comment.Body = core.ShownCommentBody(r.Context(), comment.Author, comment.Body)
		shaped := texttrees.NewShapedComment(r.Context(), comment, texttrees.Wanted(r))
		if sent.State == "accepted" {
			core.WriteJSON(w, http.StatusOK, core.AcceptedComment{ShapedComment: shaped})
			return
		}
		core.WriteJSON(w, http.StatusOK, shaped)
		return
	}
	if err := commentStateRefusal(comment, sent.State); err != nil {
		s.WriteHandlerError(w, r, err)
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
		s.WriteHandlerError(w, r, fmt.Errorf("PUT %s: the decoder took the state %q, which no arm of a comment's state is", r.URL.Path, sent.State))
	}
}

func suggestionDecided(comment model.Comment) bool {
	current := commentStateOf(comment)
	return current == "accepted" || current == "rejected"
}

func commentStateUnchanged(comment model.Comment, sent commentStateInput, actor model.Actor) bool {
	present := sent
	present.State = commentStateOf(comment)
	if sent.State == "resolved" && suggestionDecided(comment) {
		present.State = "resolved"
	}
	return apiform.ChangesNothing(sent, present, commentStateSetter(comment), apiform.IdentityOf(actor))
}

func commentStateRefusal(comment model.Comment, state string) error {
	if state == "resolved" && suggestionDecided(comment) {
		return core.Errorf(apicode.AlreadyActioned, "suggestion has already been actioned")
	}
	return nil
}

func (s *server) issueCommentsV2ETag(who model.Actor, key, artifactFilter string, basis core.CommentListBasis, query core.PageQuery, trees bool, schema pmdoc.Schema) string {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "version=v2\nissue=%s\ncreated=%d\nfilter=%s\nwatermark=%d\nraised_by=%d@%d\nstorage=%s\nlast_seq=%d\nlimit=%d\noffset=%d\n",
		key, basis.CreatedAt.UnixMicro(), artifactFilter, basis.Watermark, basis.RaisedBy, basis.Epoch, basis.Storage, basis.LastSeq, query.Limit, query.Offset)
	core.WriteReader(hash, who)
	if basis.Sight != "" {
		_, _ = fmt.Fprintf(hash, "sight=%s\n", basis.Sight)
	}
	return s.ListETagUnder(hash, trees, schema)
}

func (s *server) listIssueCommentsV2(w http.ResponseWriter, r *http.Request) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	key := r.PathValue("key")
	query := core.V2Query[issueCommentsV2Query](r)
	artifact := strings.TrimSpace(query.Artifact)
	answer, _, err := texttrees.PrepareDisplayResponse(r.Context(), func(ctx context.Context, schema pmdoc.Schema) (core.PreparedListAnswer, error) {
		return s.readIssueCommentsV2Response(r.WithContext(ctx), who, key, artifact, query.PageQuery, schema)
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.WritePreparedListAnswer(w, answer)
}

func (s *server) readIssueCommentsV2Response(r *http.Request, who model.Actor, key, artifact string, query core.PageQuery, schema pmdoc.Schema) (core.PreparedListAnswer, error) {
	owner := core.IssueOwner(key)
	basis, err := s.ReadCommentListBasis(r.Context(), owner)
	if err != nil {
		return core.PreparedListAnswer{}, err
	}
	if !basis.OwnerHeld {
		return core.PreparedListAnswer{}, core.Errorf(apicode.IssueNotFound, "no issue %s", key)
	}
	trees := texttrees.Wanted(r)
	etag := s.issueCommentsV2ETag(who, key, artifact, basis, query, trees, schema)
	answer, held := s.PrepareListAnswer(r, core.ListAnswerKeyFor(r, commentListV2Route, key, etag))
	if held {
		return answer, nil
	}
	listed, err := s.CommentPageV2(r.Context(), core.EveryReader, who, owner, artifact, query)
	if err != nil {
		return core.PreparedListAnswer{}, err
	}
	reader := s.ReadDisplayTrees(r.Context(), trees)
	reads := texttrees.ShapedComments(listed.Items, reader)
	reader.Resolve()
	if err := texttrees.DisplayError(r.Context()); err != nil {
		return core.PreparedListAnswer{}, err
	}
	answer.Body, err = core.EncodeListAnswer(core.NewPage(reads, listed.Total, query))
	answer.Keep = basis.Keeps()
	return answer, err
}

func (s *server) createIssueCommentV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	s.ValidateAndWriteComment(w, r, core.IssueOwner(key), core.V2Body[core.CommentInput](r))
}

func (s *server) getMessageV2(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.RequireMessageV2(w, r, id) {
		return
	}
	read, ok := s.readableThreadAs(w, r, id, core.RequestSession(r))
	if !ok {
		return
	}
	answer := messageReadV2{messageThreadV2: messageThreadOf(read)}
	if slices.Contains(core.V2Query[messageReadV2Query](r).Include, "blocks") {
		blocks, err := s.itemBlocks(r.Context(), s.RequestReader(r), refs.ItemMessage, id)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		s.withItemBlockTrees(r, &blocks)
		answer.Blocks = &blocks
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) editMessageV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireReadMessageV2(w, r, r.PathValue("id")) {
		return
	}
	input := core.V2Body[editMessageInput](r)
	actor, ok := s.CorrectionActor(w, r, input.Actor)
	if !ok {
		return
	}
	s.editMessageAs(w, r, actor, input)
}

func (s *server) deleteMessageV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireReadMessageV2(w, r, r.PathValue("id")) {
		return
	}
	actor, ok := s.CorrectionActor(w, r, core.V2Body[core.ActorInput](r).Actor)
	if !ok {
		return
	}
	s.deleteMessageAs(w, r, actor)
}

func (s *server) listMessageCorrectionsV2(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.RequireMessageV2(w, r, id) {
		return
	}
	if _, ok := s.readableThreadAs(w, r, id, core.RequestSession(r)); !ok {
		return
	}
	s.answerPostCorrectionsV2(w, r, refs.ItemMessage)
}

func (s *server) createMessageDeliveryV2(w http.ResponseWriter, r *http.Request) {
	actor, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	if !s.RequireMessageV2(w, r, r.PathValue("id")) {
		return
	}
	input := core.V2Body[createDeliveryInput](r)
	if !human {
		var err error
		if actor, err = s.BearerSessionActor(r, actor, input.Actor); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	s.retryMessageDelivery(w, r, actor, input.Delivery)
}

func (s *server) putDeliveryStateV2(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	body := core.V2Body[acceptDeliveryStateInput](r)
	if !s.requireAnsweredMessageV2(w, r, id, body.Actor) {
		return
	}
	attempt, ok := s.deliveryAttemptV2(w, r, id, r.PathValue("attempt"))
	if !ok {
		return
	}
	actor, ok := s.RequireActor(w, r, body.Actor)
	if !ok {
		return
	}
	if attempt.AcceptedAt != nil && core.Deref(attempt.AcceptedAs) == acceptedAsUserTurn {
		message, err := s.LoadMessage(r.Context(), s.Deps.Store.Pool, "", id)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		present := body
		present.State = "accepted"
		accepter := apiform.SetBy("")
		if attemptIsFor(attempt.SessionID, actor.ID) {
			accepter = apiform.SetBy(apiform.IdentityOf(actor))
		}
		if apiform.ChangesNothing(body, present, accepter, apiform.IdentityOf(actor)) {
			core.WriteJSON(w, http.StatusOK, core.AcceptedDelivery{MessageDelivery: attempt, Body: message.Body})
			return
		}
	}
	s.acceptDeliveryAs(w, r, actor, time.Time{}, 0, body.FirstHandling)
}

func (s *server) deliveryAttemptV2(w http.ResponseWriter, r *http.Request, messageID, number string) (model.MessageDelivery, bool) {
	missing := core.Errorf(apicode.DeliveryNotFound, "message %s has no delivery attempt %s", messageID, number)
	attempt, err := strconv.Atoi(number)
	if err != nil || attempt < 1 || !core.FitsIntegerColumn(attempt) {
		s.WriteHandlerError(w, r, missing)
		return model.MessageDelivery{}, false
	}
	read, err := core.LoadMessageDeliveryAttempt(r.Context(), s.Deps.Store.Pool, messageID, attempt)
	if errors.Is(err, pgx.ErrNoRows) {
		s.WriteHandlerError(w, r, missing)
		return model.MessageDelivery{}, false
	}
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the delivery attempt: %w", err))
		return model.MessageDelivery{}, false
	}
	return read, true
}

func (s *server) replyMessageV2(w http.ResponseWriter, r *http.Request) {
	body := core.V2Body[messageReplyInput](r)
	if !s.requireAnsweredMessageV2(w, r, r.PathValue("id"), body.Actor) {
		return
	}
	s.answerMessageDelivery(w, r, body, core.V2Query[messageRepliesV2Query](r).FollowUp, nil)
}

func (s *server) listIssueMessagesV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	query := core.V2Query[issueMessagesV2Query](r).PageQuery
	roots, err := s.issueRootMessages(r.Context(), key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	listed := core.PageOf(roots, query)
	reads, err := s.hydrateMessageThreads(r.Context(), s.RequestReader(r), listed.Items, texttrees.Wanted(r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	items := make([]messageThreadV2, len(reads))
	for index, read := range reads {
		items[index] = messageThreadOf(read)
	}
	core.WriteJSON(w, http.StatusOK, core.NewPage(items, listed.Total, query))
}

func (s *server) createIssueMessageV2(w http.ResponseWriter, r *http.Request) {
	actor, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	s.postIssueMessage(w, r, actor, human, core.V2Body[core.CreateMessageInput](r))
}

func (s *server) listAgentMessagesV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	sessionID := strings.TrimSpace(r.PathValue("session_id"))
	if sessionID == "" {
		core.WriteError(w, r, apicode.MessageInput, "session id is required")
		return
	}
	query := core.V2Query[agentMessagesV2Query](r)
	reads, total, err := s.agentConversations(r.Context(), actor, sessionID, &query, texttrees.Wanted(r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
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
	core.WriteJSON(w, http.StatusOK, core.NewPage(items, total, query.PageQuery))
}

func (s *server) createAgentMessageV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	s.sendAgentMessage(w, r, actor, core.V2Body[createAgentMessageInput](r))
}

func (s *server) listBroadcastsV2(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ActingPerson(w, r); !ok {
		return
	}
	query := core.V2Query[broadcastsV2Query](r).PageQuery
	var total int
	if err := s.Deps.Store.Pool.QueryRow(r.Context(), `select count(*) from broadcasts`).Scan(&total); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("count the broadcasts: %w", err))
		return
	}
	summaries, err := s.broadcastSummaries(r.Context(), texttrees.Wanted(r), query.Limit, query.Offset)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, core.NewPage(summaries, total, query))
}

func (s *server) createBroadcastV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	input := core.V2Body[createBroadcastV2Input](r)
	s.sendBroadcast(w, r, actor, input.Body, input.Delivery, input.SessionIDs)
}

func (s *server) getHandoffV2(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	missing := "handoff " + id + " not found"
	if _, err := uuid.Parse(id); err != nil {
		core.WriteError(w, r, apicode.HandoffNotFound, missing)
		return
	}
	s.WriteHandoff(w, r, missing, handoffByIDQuery, id)
}

func handoffListOrder(sort core.QuerySort) string {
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
	query := core.V2Query[issueHandoffsV2Query](r)
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	if query.Phase != "" && !handoffPhasePattern.MatchString(query.Phase) {
		writeHandoffPhaseError(w, r, query.Phase)
		return
	}
	var total int
	if err := s.Deps.Store.Pool.QueryRow(r.Context(), `
		select count(*) from handoffs where issue_key = $1 and ($2 = '' or phase = $2)
	`, key, query.Phase).Scan(&total); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("count the issue's handoffs: %w", err))
		return
	}
	withBody := slices.Contains(query.Include, "body")
	columns := core.HandoffColumns
	if withBody {
		columns += ", body"
	}
	rows, err := s.Deps.Store.Pool.Query(r.Context(), `
		select `+columns+`
		from handoffs
		where issue_key = $1 and ($2 = '' or phase = $2)
		order by `+handoffListOrder(query.Sort)+`
		limit $3 offset $4
	`, key, query.Phase, query.Limit, query.Offset)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	handoffs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (handoffV2, error) {
		if !withBody {
			summary, err := core.ScanHandoff(row)
			return handoffV2{HandoffSummary: summary}, err
		}
		var body string
		summary, err := core.ScanHandoff(row, &body)
		return handoffV2{HandoffSummary: summary, Body: &body}, err
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if withBody && texttrees.Wanted(r) {
		texttrees.ShapeBuilt(r.Context(), true, func(reader *texttrees.Reader) {
			for index := range handoffs {
				core.ShapeHandoffBody(reader, *handoffs[index].Body, &handoffs[index].FieldTrees)
			}
		})
	}
	core.WriteJSON(w, http.StatusOK, core.NewPage(handoffs, total, query.PageQuery))
}

func (s *server) createIssueHandoffV2(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	input := core.V2Body[createHandoffV2Input](r)
	if err := handoffPhaseRefusal(input.Phase); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.recordHandoffInput(w, r, actor, input.Phase, createHandoffInput{Actor: input.Actor, Body: input.Body, StepSession: input.StepSession})
}
