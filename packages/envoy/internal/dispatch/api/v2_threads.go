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
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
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
	held := false
	if _, err := uuid.Parse(id); err == nil && !hidesID(r.Context(), id) {
		if err := s.deps.Store.Pool.QueryRow(r.Context(), exists, append([]any{id}, more...)...).Scan(&held); err != nil {
			s.writeHandlerError(w, r, fmt.Errorf("read whether the %s exists: %w", what, err))
			return false
		}
	}
	if !held {
		s.writeHandlerError(w, r, missing)
	}
	return held
}

func (s *server) requireCommentV2(w http.ResponseWriter, r *http.Request, id string) bool {
	return s.requireHeldV2(w, r, id, "comment", `select exists (select 1 from comments where id = $1)`,
		errorf(apicode.CommentNotFound, "no comment has the id %s", id))
}

func (s *server) requireMessageV2(w http.ResponseWriter, r *http.Request, id string) bool {
	return s.requireHeldV2(w, r, id, "message", `select exists (select 1 from messages where id = $1)`,
		errorf(apicode.MessageNotFound, "no message has the id %s", id))
}

func requireBearerCaller(w http.ResponseWriter, r *http.Request, refusal apicode.Code, message string) bool {
	if strings.TrimSpace(r.Header.Get("Authorization")) == "" {
		writeError(w, r, refusal, message)
		return false
	}
	return true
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
	if !s.requireAuthenticated(w, r) || !s.requireCommentV2(w, r, r.PathValue("id")) {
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
	if !s.requireAuthenticated(w, r) || !s.requireCommentV2(w, r, r.PathValue("id")) {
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
		!requireBearerCaller(w, r, apicode.ReplyForbidden, "reply requires an agent bearer token") ||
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
	if !s.requireCommentV2(w, r, id) {
		return
	}
	var actor model.Actor
	var ok bool
	var unchanged func(current string, setter putSetter) bool
	var state string
	switch body := v2BodyArm(r).(type) {
	case resolveCommentStateInput:
		state = body.State
		actor, ok = s.requireActor(w, r, body.Actor)
		unchanged = func(current string, setter putSetter) bool {
			present := body
			present.State = current
			return putChangesNothing(body, present, setter, actorIdentity(actor))
		}
	case commentStateInput:
		state = body.State
		actor, ok = s.correctionActor(w, r, body.Actor)
		unchanged = func(current string, setter putSetter) bool {
			present := body
			present.State = current
			return putChangesNothing(body, present, setter, actorIdentity(actor))
		}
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
	current := commentStateOf(comment)
	decided := current == "accepted" || current == "rejected"
	if state == "resolved" && decided {
		current = "resolved"
	}
	if unchanged(current, commentStateSetter(comment)) {
		shaped := newShapedComment(comment, wantsDisplayTrees(r))
		if state == "accepted" {
			WriteJSON(w, http.StatusOK, acceptedComment{shapedComment: shaped})
			return
		}
		WriteJSON(w, http.StatusOK, shaped)
		return
	}
	if state == "resolved" && decided {
		writeError(w, r, apicode.AlreadyActioned, "suggestion has already been actioned")
		return
	}
	switch state {
	case "open":
		s.reopenCommentAs(w, r, actor)
	case "resolved":
		s.commentActionAs(w, r, actor, "resolve")
	case "accepted":
		s.commentActionAs(w, r, actor, "accept")
	case "rejected":
		s.commentActionAs(w, r, actor, "reject")
	default:
		s.writeHandlerError(w, r, fmt.Errorf("PUT %s: the decoder took the state %q, which no arm of a comment's state is", r.URL.Path, state))
	}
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

// commentPageQuery is the one statement of a page of a /api/v2 comment list: $1 of the comments
// ids lists, from $2, each row inboxsql.CommentColumns with the count of every comment ids lists
// in one last column. ids is a select of the list's comment ids, oldest first and then by id, as /api/v1
// lists them whole (readOwnerComments), naming the owner from $3. An empty page answers one row,
// whose comment columns are null, with the count. One statement reads the page and its total in
// one snapshot.
//
// The page's ids come from an index in the list's order (comments_issue_created, the migration
// 20261223201212_comments_artifact_created, or comment_anchor_artifacts' index of migration
// 20261223201213), with the page's limit and offset, and only those ids' rows are read, bound as
// an array to comments_pkey (`= any(array(...))`), which keeps the planner off a join that reads
// the table whole, on the plan made for the binds and on the generic one. The total counts the
// same select over the same index, its order named so the planner reads the index rather than the
// table. Every column ids filters and orders by is a key column of its index, so the ids and the
// total read index entries and no comment's row, however deep the offset.
func commentPageQuery(ids string) string {
	return `
	select ` + inboxsql.CommentColumns + `,
	       (select count(*) from (` + ids + `) counted)
	from (values (true)) as one (present)
	left join lateral (
		select ` + inboxsql.CommentThreadColumns + `
		from comments c
		where c.id = any(array(` + ids + ` limit $1 offset $2))
	) listed on true
	order by listed.created_at, listed.id`
}

// The statements of commentPageV2, one for each shape of list, so none holds an arm another
// leaves out (`($n is null or ...)`), which would make the generic plan read every comment of the
// owner: an issue's comments, an issue's comments anchored in one of its documents (artifact=),
// and a project document's comments. The artifact= list keeps the comments whose
// anchor->>'artifact_id' is the document's id, as /api/v1's does, through comment_anchor_artifacts,
// the table triggers keep with one row for each anchored comment of an issue (migration
// 20261223201213): an index over the expression would read each anchored comment's row (that
// migration's comment).
var (
	issueCommentPageQuery    = commentPageQuery(`select id from comments where issue_key = $3 order by created_at, id`)
	anchorCommentPageQuery   = commentPageQuery(`select comment_id from comment_anchor_artifacts where issue_key = $3 and artifact_id = $4 order by created_at, comment_id`)
	documentCommentPageQuery = commentPageQuery(`select id from comments where artifact_id = $3 order by created_at, id`)
)

func (s *server) commentPageV2(ctx context.Context, who model.Actor, owner owner, artifactFilter string, query pageQuery) (page[model.Comment], error) {
	var statement string
	arguments := []any{query.Limit, query.Offset}
	switch {
	case owner.IssueKey != nil && artifactFilter == "":
		statement, arguments = issueCommentPageQuery, append(arguments, *owner.IssueKey)
	case owner.IssueKey != nil:
		statement, arguments = anchorCommentPageQuery, append(arguments, *owner.IssueKey, artifactFilter)
	case owner.ArtifactID != nil:
		statement, arguments = documentCommentPageQuery, append(arguments, *owner.ArtifactID)
	default:
		return page[model.Comment]{}, ownerInvalid()
	}
	rows, err := s.deps.Store.Pool.Query(ctx, statement, arguments...)
	if err != nil {
		return page[model.Comment]{}, fmt.Errorf("read a page of comments: %w", err)
	}
	defer rows.Close()
	var total int
	comments := make([]model.Comment, 0, query.Limit)
	for rows.Next() {
		if rows.RawValues()[0] == nil {
			// The one row an empty page answers: no comment, and the total in its last column.
			skipped := make([]any, len(rows.FieldDescriptions()))
			skipped[len(skipped)-1] = &total
			if err := rows.Scan(skipped...); err != nil {
				return page[model.Comment]{}, fmt.Errorf("scan an empty page of comments: %w", err)
			}
			continue
		}
		comment, err := scanComment(rows, &total)
		if err != nil {
			return page[model.Comment]{}, fmt.Errorf("scan a page of comments: %w", err)
		}
		comments = append(comments, comment)
	}
	if err := rows.Err(); err != nil {
		return page[model.Comment]{}, fmt.Errorf("read a page of comments: %w", err)
	}
	if comments, err = s.hydrateCommentSideTables(ctx, s.deps.Store.Pool, who, comments); err != nil {
		return page[model.Comment]{}, err
	}
	return newPage(comments, total, query), nil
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
	if !s.requireAuthenticated(w, r) || !s.requireMessageV2(w, r, r.PathValue("id")) {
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
	if !s.requireAuthenticated(w, r) || !s.requireMessageV2(w, r, r.PathValue("id")) {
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
		!requireBearerCaller(w, r, apicode.AcceptForbidden, "accept requires an agent bearer token") {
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
		!requireBearerCaller(w, r, apicode.ReplyForbidden, "reply requires an agent bearer token") ||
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
	if human {
		writeError(w, r, apicode.HandoffForbidden, "a handoff is written by an agent session under a bearer token, naming itself in actor")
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
