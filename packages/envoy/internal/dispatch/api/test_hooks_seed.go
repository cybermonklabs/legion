//go:build testhooks

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prclose"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// testSeedTimestampsInput is the body of POST /api/v1/_test/seed/timestamps and
// POST /api/v2/_test/seed/timestamps. Exactly one member is set per request, naming the row whose
// time the hook moves, since every product route stamps now().
type testSeedTimestampsInput struct {
	Event   *testSeedEventTimestamp  `json:"event,omitempty"`
	Issue   *testSeedIssueBackdate   `json:"issue,omitempty"`
	Comment *testSeedRecordTimestamp `json:"comment,omitempty"`
	Message *testSeedRecordTimestamp `json:"message,omitempty"`
	Ask     *testSeedRecordTimestamp `json:"ask,omitempty"`
	Handoff *testSeedRecordTimestamp `json:"handoff,omitempty"`
}

// testSeedEventTimestamp sets events.created_at to an explicit RFC 3339 timestamp for one event.
type testSeedEventTimestamp struct {
	ID        int64  `json:"id" required:"true"`
	CreatedAt string `json:"created_at" required:"true"`
}

// testSeedIssueBackdate moves an issue row (created_at, updated_at, last_event_at) and every
// event of that issue back by interval, a Postgres interval such as "12 minutes".
type testSeedIssueBackdate struct {
	Key      string `json:"key" required:"true"`
	Interval string `json:"interval" required:"true"`
}

// testSeedRecordTimestamp sets created_at on one comment, message, ask or handoff row (by UUID),
// either to an explicit RFC 3339 timestamp (created_at) or to now() minus a Postgres interval
// (back_by). Exactly one of created_at and back_by must be set.
type testSeedRecordTimestamp struct {
	ID        string `json:"id" required:"true"`
	CreatedAt string `json:"created_at,omitempty"`
	BackBy    string `json:"back_by,omitempty"`
}

// testSeedIssueMetadataInput is the body of POST /api/v1/_test/seed/issue-metadata and
// POST /api/v2/_test/seed/issue-metadata. Exactly one member is set per request, naming one piece
// of legacy, future-build or non-route metadata that no product route writes.
type testSeedIssueMetadataInput struct {
	NextIssueNumber      *testSeedNextIssueNumber      `json:"next_issue_number,omitempty"`
	ClearIssueCreator    *testSeedClearIssueCreator    `json:"clear_issue_creator,omitempty"`
	CommentAuthorService *testSeedCommentAuthorService `json:"comment_author_service,omitempty"`
	ExternalLink         *testSeedExternalLink         `json:"external_link,omitempty"`
	Ref                  *testSeedRef                  `json:"ref,omitempty"`
	Event                *testSeedEvent                `json:"event,omitempty"`
}

// testSeedNextIssueNumber sets projects.next_number for one project.
type testSeedNextIssueNumber struct {
	Project    string `json:"project" required:"true"`
	NextNumber int    `json:"next_number" required:"true"`
}

// testSeedClearIssueCreator sets issues.created_by to JSON null for one issue, representing a row
// written before creator metadata existed.
type testSeedClearIssueCreator struct {
	IssueKey string `json:"issue_key" required:"true"`
}

// testSeedCommentAuthorService stamps author.service on one comment, representing a write
// authenticated by a verified service token.
type testSeedCommentAuthorService struct {
	CommentID string `json:"comment_id" required:"true"`
	Service   string `json:"service" required:"true"`
}

// testSeedExternalLink inserts one row into issue_external_links without URL validation, for
// legacy unsafe URL fixtures. Kind defaults to "url" when empty.
type testSeedExternalLink struct {
	IssueKey string `json:"issue_key" required:"true"`
	URL      string `json:"url" required:"true"`
	Kind     string `json:"kind,omitempty"`
}

// testSeedRef inserts one edge into refs, allowing an unknown from_kind such as "future" written
// by a newer build.
type testSeedRef struct {
	FromKind string `json:"from_kind" required:"true"`
	FromID   string `json:"from_id" required:"true"`
	ToKind   string `json:"to_kind" required:"true"`
	ToID     string `json:"to_id" required:"true"`
}

// testSeedEvent appends one non-route event (issue.pull_request_closed or a session-origin
// message.created) through events.Broker.Append, optionally backdating created_at inside the same
// transaction by created_at (RFC 3339) or back_by (Postgres interval).
type testSeedEvent struct {
	IssueKey  string         `json:"issue_key" required:"true"`
	Type      string         `json:"type" enum:"issue.pull_request_closed,message.created" required:"true"`
	Actor     model.Actor    `json:"actor" required:"true"`
	Payload   map[string]any `json:"payload,omitempty"`
	CreatedAt string         `json:"created_at,omitempty"`
	BackBy    string         `json:"back_by,omitempty"`
}

// countSet counts how many of present are true.
func countSet(present ...bool) int {
	n := 0
	for _, set := range present {
		if set {
			n++
		}
	}
	return n
}

// isInvalidInputSyntax reports whether err is a PostgreSQL syntax refusal on an interval or
// timestamp text input (22007 invalid_datetime_format, 22P02 invalid_text_representation).
func isInvalidInputSyntax(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return false
	}
	return pgErr.Code == "22007" || pgErr.Code == "22P02"
}

// seedTimestamps is POST /api/v1/_test/seed/timestamps and POST /api/v2/_test/seed/timestamps.
// Test-only: mounted only under Deps.TestHooks.Enabled.
func (s *server) seedTimestamps(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	var input testSeedTimestampsInput
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if countSet(
		input.Event != nil,
		input.Issue != nil,
		input.Comment != nil,
		input.Message != nil,
		input.Ask != nil,
		input.Handoff != nil,
	) != 1 {
		writeError(w, r, apicode.InvalidJSON, "set exactly one of event, issue, comment, message, ask or handoff")
		return
	}
	ctx := r.Context()
	switch {
	case input.Event != nil:
		if err := s.seedEventTimestamp(ctx, *input.Event); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	case input.Issue != nil:
		if err := s.seedIssueBackdate(ctx, *input.Issue); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	case input.Comment != nil:
		if err := s.seedRecordTimestamp(ctx, "comments", *input.Comment); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	case input.Message != nil:
		if err := s.seedRecordTimestamp(ctx, "messages", *input.Message); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	case input.Ask != nil:
		if err := s.seedRecordTimestamp(ctx, "asks", *input.Ask); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	case input.Handoff != nil:
		if err := s.seedRecordTimestamp(ctx, "handoffs", *input.Handoff); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	if s.listAnswers != nil {
		s.listAnswers.ClearForTest()
	}
	WriteJSON(w, http.StatusOK, testHookOK{OK: true})
}

func (s *server) seedEventTimestamp(ctx context.Context, input testSeedEventTimestamp) error {
	if input.ID <= 0 || strings.TrimSpace(input.CreatedAt) == "" {
		return errorf(apicode.InvalidJSON, "event requires a positive id and a created_at timestamp")
	}
	if _, err := time.Parse(time.RFC3339Nano, input.CreatedAt); err != nil {
		return errorf(apicode.InvalidJSON, "event created_at must be an RFC 3339 timestamp: %v", err)
	}
	tag, err := s.deps.Store.Pool.Exec(ctx,
		`update events set created_at = $1::timestamptz where id = $2`,
		input.CreatedAt, input.ID)
	if err != nil {
		return errorf(apicode.TestHookFailed, "update event %d created_at: %v", input.ID, err)
	}
	if tag.RowsAffected() == 0 {
		return errorf(apicode.TestHookFailed, "event %d not found", input.ID)
	}
	return nil
}

func (s *server) seedIssueBackdate(ctx context.Context, input testSeedIssueBackdate) error {
	key := strings.TrimSpace(input.Key)
	interval := strings.TrimSpace(input.Interval)
	if key == "" || interval == "" {
		return errorf(apicode.InvalidJSON, "issue requires key and interval")
	}
	tx, err := s.deps.Store.Pool.Begin(ctx)
	if err != nil {
		return errorf(apicode.TestHookFailed, "begin backdate transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx,
		`update events set created_at = created_at - $1::interval where issue_key = $2`,
		interval, key); err != nil {
		if isInvalidInputSyntax(err) {
			return errorf(apicode.InvalidJSON, "invalid interval %q: %v", interval, err)
		}
		return errorf(apicode.TestHookFailed, "backdate events of %s: %v", key, err)
	}
	tag, err := tx.Exec(ctx, `
		update issues
		set created_at = created_at - $1::interval,
			updated_at = updated_at - $1::interval,
			last_event_at = last_event_at - $1::interval
		where key = $2`, interval, key)
	if err != nil {
		if isInvalidInputSyntax(err) {
			return errorf(apicode.InvalidJSON, "invalid interval %q: %v", interval, err)
		}
		return errorf(apicode.TestHookFailed, "backdate issue %s: %v", key, err)
	}
	if tag.RowsAffected() == 0 {
		return errorf(apicode.TestHookFailed, "issue %s not found", key)
	}
	if err := tx.Commit(ctx); err != nil {
		return errorf(apicode.TestHookFailed, "commit backdate of %s: %v", key, err)
	}
	return nil
}

func (s *server) seedRecordTimestamp(ctx context.Context, table string, input testSeedRecordTimestamp) error {
	if _, err := uuid.Parse(input.ID); err != nil {
		return errorf(apicode.InvalidJSON, "%s id must be a UUID: %v", table, err)
	}
	createdAt := strings.TrimSpace(input.CreatedAt)
	backBy := strings.TrimSpace(input.BackBy)
	if (createdAt == "") == (backBy == "") {
		return errorf(apicode.InvalidJSON, "%s requires exactly one of created_at or back_by", table)
	}
	var statement string
	var arg string
	if createdAt != "" {
		if _, err := time.Parse(time.RFC3339Nano, createdAt); err != nil {
			return errorf(apicode.InvalidJSON, "%s created_at must be an RFC 3339 timestamp: %v", table, err)
		}
		statement = fmt.Sprintf(`update %s set created_at = $1::timestamptz where id = $2::uuid`, table)
		arg = createdAt
	} else {
		statement = fmt.Sprintf(`update %s set created_at = now() - $1::interval where id = $2::uuid`, table)
		arg = backBy
	}
	tag, err := s.deps.Store.Pool.Exec(ctx, statement, arg, input.ID)
	if err != nil {
		if isInvalidInputSyntax(err) {
			return errorf(apicode.InvalidJSON, "invalid time input %q: %v", arg, err)
		}
		return errorf(apicode.TestHookFailed, "update %s %s created_at: %v", table, input.ID, err)
	}
	if tag.RowsAffected() == 0 {
		return errorf(apicode.TestHookFailed, "%s %s not found", table, input.ID)
	}
	return nil
}

// seedIssueMetadata is POST /api/v1/_test/seed/issue-metadata and
// POST /api/v2/_test/seed/issue-metadata. Test-only: mounted only under Deps.TestHooks.Enabled.
func (s *server) seedIssueMetadata(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	var input testSeedIssueMetadataInput
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if countSet(
		input.NextIssueNumber != nil,
		input.ClearIssueCreator != nil,
		input.CommentAuthorService != nil,
		input.ExternalLink != nil,
		input.Ref != nil,
		input.Event != nil,
	) != 1 {
		writeError(w, r, apicode.InvalidJSON,
			"set exactly one of next_issue_number, clear_issue_creator, comment_author_service, external_link, ref or event")
		return
	}
	ctx := r.Context()
	switch {
	case input.NextIssueNumber != nil:
		if err := s.seedNextIssueNumber(ctx, *input.NextIssueNumber); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	case input.ClearIssueCreator != nil:
		if err := s.seedClearIssueCreator(ctx, *input.ClearIssueCreator); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	case input.CommentAuthorService != nil:
		if err := s.seedCommentAuthorService(ctx, *input.CommentAuthorService); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	case input.ExternalLink != nil:
		if err := s.seedExternalLink(ctx, *input.ExternalLink); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	case input.Ref != nil:
		if err := s.seedRef(ctx, *input.Ref); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	case input.Event != nil:
		if err := s.seedNonRouteEvent(ctx, *input.Event); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	if s.listAnswers != nil {
		s.listAnswers.ClearForTest()
	}
	WriteJSON(w, http.StatusOK, testHookOK{OK: true})
}

func (s *server) seedNextIssueNumber(ctx context.Context, input testSeedNextIssueNumber) error {
	project := strings.TrimSpace(input.Project)
	if project == "" || input.NextNumber < 1 {
		return errorf(apicode.InvalidJSON, "next_issue_number requires project and next_number >= 1")
	}
	tag, err := s.deps.Store.Pool.Exec(ctx,
		`update projects set next_number = $1 where key = $2`,
		input.NextNumber, project)
	if err != nil {
		return errorf(apicode.TestHookFailed, "update projects.next_number for %s: %v", project, err)
	}
	if tag.RowsAffected() == 0 {
		return errorf(apicode.TestHookFailed, "project %s not found", project)
	}
	return nil
}

func (s *server) seedClearIssueCreator(ctx context.Context, input testSeedClearIssueCreator) error {
	key := strings.TrimSpace(input.IssueKey)
	if key == "" {
		return errorf(apicode.InvalidJSON, "clear_issue_creator requires issue_key")
	}
	tag, err := s.deps.Store.Pool.Exec(ctx,
		`update issues set created_by = 'null'::jsonb where key = $1`, key)
	if err != nil {
		return errorf(apicode.TestHookFailed, "clear created_by on %s: %v", key, err)
	}
	if tag.RowsAffected() == 0 {
		return errorf(apicode.TestHookFailed, "issue %s not found", key)
	}
	return nil
}

func (s *server) seedCommentAuthorService(ctx context.Context, input testSeedCommentAuthorService) error {
	if _, err := uuid.Parse(input.CommentID); err != nil {
		return errorf(apicode.InvalidJSON, "comment_author_service comment_id must be a UUID: %v", err)
	}
	service := strings.TrimSpace(input.Service)
	if service == "" {
		return errorf(apicode.InvalidJSON, "comment_author_service requires service")
	}
	tag, err := s.deps.Store.Pool.Exec(ctx,
		`update comments set author = author || jsonb_build_object('service', $1::text) where id = $2::uuid`,
		service, input.CommentID)
	if err != nil {
		return errorf(apicode.TestHookFailed, "stamp author.service on comment %s: %v", input.CommentID, err)
	}
	if tag.RowsAffected() == 0 {
		return errorf(apicode.TestHookFailed, "comment %s not found", input.CommentID)
	}
	return nil
}

func (s *server) seedExternalLink(ctx context.Context, input testSeedExternalLink) error {
	key := strings.TrimSpace(input.IssueKey)
	if key == "" || input.URL == "" {
		return errorf(apicode.InvalidJSON, "external_link requires issue_key and url")
	}
	kind := strings.TrimSpace(input.Kind)
	if kind == "" {
		kind = "url"
	}
	if _, err := s.deps.Store.Pool.Exec(ctx,
		`insert into issue_external_links (issue_key, url, kind) values ($1, $2, $3)`,
		key, input.URL, kind); err != nil {
		return errorf(apicode.TestHookFailed, "insert external link on %s: %v", key, err)
	}
	return nil
}

func (s *server) seedRef(ctx context.Context, input testSeedRef) error {
	if strings.TrimSpace(input.FromKind) == "" || strings.TrimSpace(input.FromID) == "" ||
		strings.TrimSpace(input.ToKind) == "" || strings.TrimSpace(input.ToID) == "" {
		return errorf(apicode.InvalidJSON, "ref requires from_kind, from_id, to_kind and to_id")
	}
	if _, err := s.deps.Store.Pool.Exec(ctx,
		`insert into refs (from_kind, from_id, to_kind, to_id) values ($1, $2, $3, $4)`,
		input.FromKind, input.FromID, input.ToKind, input.ToID); err != nil {
		return errorf(apicode.TestHookFailed, "insert ref: %v", err)
	}
	return nil
}

func (s *server) seedNonRouteEvent(ctx context.Context, input testSeedEvent) error {
	key := strings.TrimSpace(input.IssueKey)
	if key == "" {
		return errorf(apicode.InvalidJSON, "event requires issue_key")
	}
	if input.Type != prclose.PullRequestClosedEventType && input.Type != "message.created" {
		return errorf(apicode.InvalidJSON, "event type %q is not a non-route event supported by this hook", input.Type)
	}
	if strings.TrimSpace(input.Actor.Kind) == "" || strings.TrimSpace(input.Actor.ID) == "" {
		return errorf(apicode.InvalidJSON, "event requires actor.kind and actor.id")
	}
	createdAt := strings.TrimSpace(input.CreatedAt)
	backBy := strings.TrimSpace(input.BackBy)
	if createdAt != "" && backBy != "" {
		return errorf(apicode.InvalidJSON, "event accepts at most one of created_at or back_by")
	}
	if createdAt != "" {
		if _, err := time.Parse(time.RFC3339Nano, createdAt); err != nil {
			return errorf(apicode.InvalidJSON, "event created_at must be an RFC 3339 timestamp: %v", err)
		}
	}
	payload := input.Payload
	if payload == nil {
		payload = map[string]any{}
	}

	tx, err := s.deps.Store.Pool.Begin(ctx)
	if err != nil {
		return errorf(apicode.TestHookFailed, "begin event seed transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	var exists bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from issues where key = $1)`, key).Scan(&exists); err != nil {
		return errorf(apicode.TestHookFailed, "check issue %s: %v", key, err)
	}
	if !exists {
		return errorf(apicode.TestHookFailed, "issue %s not found", key)
	}

	appended, err := s.deps.Events.Append(ctx, tx, model.Event{
		IssueKey: &key,
		Type:     input.Type,
		Actor:    input.Actor.Recorded(),
		Payload:  payload,
	})
	if err != nil {
		return errorf(apicode.TestHookFailed, "append %s on %s: %v", input.Type, key, err)
	}

	if createdAt != "" || backBy != "" {
		var stamped time.Time
		if createdAt != "" {
			err = tx.QueryRow(ctx,
				`update events set created_at = $1::timestamptz where id = $2 returning created_at`,
				createdAt, appended.ID).Scan(&stamped)
		} else {
			err = tx.QueryRow(ctx,
				`update events set created_at = now() - $1::interval where id = $2 returning created_at`,
				backBy, appended.ID).Scan(&stamped)
		}
		if err != nil {
			if isInvalidInputSyntax(err) {
				return errorf(apicode.InvalidJSON, "invalid event time input: %v", err)
			}
			return errorf(apicode.TestHookFailed, "backdate event %d: %v", appended.ID, err)
		}
		appended.CreatedAt = stamped
		if _, err := tx.Exec(ctx,
			`update issues set last_event_at = $1 where key = $2 and last_event_at_seq = $3`,
			stamped, key, appended.Seq); err != nil {
			return errorf(apicode.TestHookFailed, "align issue %s last_event_at: %v", key, err)
		}
		if input.Actor.Kind == "session" && input.Actor.Origin != nil && input.Actor.Origin.SessionTitle != "" {
			if _, err := tx.Exec(ctx, `
				with latest as (
					select actor->'origin'->>'session_title' as title, created_at
					from events
					where actor->>'kind' = 'session'
						and actor->>'id' = $1
						and coalesce(actor->'origin'->>'session_title', '') <> ''
					order by created_at desc, id desc
					limit 1
				)
				update session_titles s
				set title = latest.title, titled_at = latest.created_at
				from latest
				where s.session_id = $1`, input.Actor.ID); err != nil {
				return errorf(apicode.TestHookFailed, "align session_titles for %s: %v", input.Actor.ID, err)
			}
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return errorf(apicode.TestHookFailed, "commit %s on %s: %v", input.Type, key, err)
	}
	s.publish(ctx, appended)
	return nil
}

// testSeedCommentsInput is the body of POST /api/v1/_test/seed/comments and
// POST /api/v2/_test/seed/comments. Exactly one member is set per request, naming the kind of
// comment rows the hook writes into the database as the comment route cannot.
type testSeedCommentsInput struct {
	Comment          *testSeedComment          `json:"comment,omitempty"`
	BulkReplyThreads *testSeedBulkReplyThreads `json:"bulk_reply_threads,omitempty"`
	ScaleComments    *testSeedScaleComments    `json:"scale_comments,omitempty"`
}

// testSeedComment inserts one comment on an issue, with the author, body and thread the request
// names: a body that holds a decision block, which the comment route refuses
// (DECISION_BLOCK_IN_BODY), and an id of its own, since a comment's id is minted and two ids that
// share a prefix can only be made by naming one. A comment in an ask's thread (ask_id) records
// whose turn it hands over as a write through the route does (askReplyTurn): a person's reply
// hands the turn to the agent and a session's to the human. The row names no node: the block
// index gives it one, as it does a comment of the release before this one.
type testSeedComment struct {
	IssueKey string      `json:"issue_key" required:"true"`
	Author   model.Actor `json:"author" required:"true"`
	Body     string      `json:"body" required:"true"`
	// ID is the UUID the row takes, a minted one where absent.
	ID string `json:"id,omitempty"`
	// AskID is the ask whose thread the comment sits in.
	AskID string `json:"ask_id,omitempty"`
	// ReplyTo is the head of the thread the comment hangs under, as the server stores it.
	ReplyTo string `json:"reply_to,omitempty"`
}

// testSeedBulkReplyThreads inserts, in one statement, count unread comment threads on one issue:
// a root by the user login and a reply by the session under it, the pair count times, on the
// comments table so the user_threads triggers write the rows and their generated unread column.
// Thread g's root is older_than + 2g + 1 minutes old, so thread 1 is the newest of them and a
// second seed given a large enough older_than lies wholly before the first, and its reply a
// minute after it. A root says "<prefix> root <g>" and its reply "<prefix> reply <g>".
type testSeedBulkReplyThreads struct {
	IssueKey  string `json:"issue_key" required:"true"`
	Count     int    `json:"count" required:"true"`
	Login     string `json:"login" required:"true"`
	SessionID string `json:"session_id" required:"true"`
	Prefix    string `json:"prefix" required:"true"`
	// OlderThan is the minutes every thread of this seed is pushed back by.
	OlderThan int `json:"older_than,omitempty"`
}

// testSeedScaleComments inserts the comments of a very large issue and appends the
// comment.created event of each: roots comments by root_author a millisecond apart, ending now,
// then replies comments by reply_author on the oldest root, after every root, each replying to and
// answering it. A body is its template with {n} replaced by the comment's number among its kind,
// from 1. The comments name no node, as the release before this one wrote them, and the events
// take the issue's next seqs in the comments' order.
type testSeedScaleComments struct {
	IssueKey    string      `json:"issue_key" required:"true"`
	Roots       int         `json:"roots" required:"true"`
	Replies     int         `json:"replies" required:"true"`
	RootAuthor  model.Actor `json:"root_author" required:"true"`
	ReplyAuthor model.Actor `json:"reply_author" required:"true"`
	RootBody    string      `json:"root_body" required:"true"`
	ReplyBody   string      `json:"reply_body" required:"true"`
}

// testSeedCommentsAnswer is what POST /api/v1/_test/seed/comments answers: ok, the id of the
// comment a comment member wrote, and the comments a scale_comments member wrote.
type testSeedCommentsAnswer struct {
	OK bool `json:"ok"`
	// ID is the written comment's id, for a comment member.
	ID string `json:"id,omitempty"`
	// Comments is each comment of a scale_comments member with the seq of its comment.created
	// event, the oldest event first.
	Comments []testSeedWrittenComment `json:"comments,omitempty"`
}

// testSeedWrittenComment is one comment a scale_comments member wrote and the seq of its event.
type testSeedWrittenComment struct {
	ID  string `json:"id"`
	Seq int    `json:"seq"`
}

// testSeedMessagesInput is the body of POST /api/v1/_test/seed/messages and
// POST /api/v2/_test/seed/messages. Exactly one member is set per request.
type testSeedMessagesInput struct {
	Message          *testSeedMessage          `json:"message,omitempty"`
	BulkAgentThreads *testSeedBulkAgentThreads `json:"bulk_agent_threads,omitempty"`
}

// testSeedMessage inserts one root message on an issue, as a message written through the route
// with no target and no in_reply_to is, with a body the route would refuse for the decision block
// it holds (DECISION_BLOCK_IN_BODY).
type testSeedMessage struct {
	IssueKey string      `json:"issue_key" required:"true"`
	Author   model.Actor `json:"author" required:"true"`
	Body     string      `json:"body" required:"true"`
}

// testSeedBulkAgentThreads inserts, in one statement, count unread Agent rows for the user login:
// a one-off message to the session and a reply from it, the pair count times. An Agent row needs
// no delivery row: the Inbox reads the message and its reply. Thread g's message is 2g + 1
// minutes old and says "<prefix> ask <g>", and its reply, "<prefix> answer <g>", follows it by a
// minute.
type testSeedBulkAgentThreads struct {
	Count     int    `json:"count" required:"true"`
	Login     string `json:"login" required:"true"`
	SessionID string `json:"session_id" required:"true"`
	Prefix    string `json:"prefix" required:"true"`
}

// testSeedMessagesAnswer is what POST /api/v1/_test/seed/messages answers: ok, and the id of the
// message a message member wrote.
type testSeedMessagesAnswer struct {
	OK bool `json:"ok"`
	// ID is the written message's id, for a message member.
	ID string `json:"id,omitempty"`
}

// scaleCommentEventsPerBatch is how many comment.created events a scale_comments member queues on
// one write batch, which the batch sends in one round trip.
const scaleCommentEventsPerBatch = 500

// optionalUUID is what a uuid parameter of a hook takes: nil where id is empty, else the id
// canonically spelled, or the refusal naming what.
func optionalUUID(what, id string) (any, error) {
	if id == "" {
		return nil, nil
	}
	parsed, err := uuid.Parse(id)
	if err != nil {
		return nil, errorf(apicode.InvalidJSON, "%s must be a UUID: %v", what, err)
	}
	return parsed.String(), nil
}

// seedComments is POST /api/v1/_test/seed/comments and POST /api/v2/_test/seed/comments.
// Test-only: mounted only under Deps.TestHooks.Enabled.
func (s *server) seedComments(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	var input testSeedCommentsInput
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if countSet(input.Comment != nil, input.BulkReplyThreads != nil, input.ScaleComments != nil) != 1 {
		writeError(w, r, apicode.InvalidJSON, "set exactly one of comment, bulk_reply_threads or scale_comments")
		return
	}
	ctx := r.Context()
	var answer testSeedCommentsAnswer
	var err error
	switch {
	case input.Comment != nil:
		answer.ID, err = s.seedComment(ctx, *input.Comment)
	case input.BulkReplyThreads != nil:
		err = s.seedBulkReplyThreads(ctx, *input.BulkReplyThreads)
	case input.ScaleComments != nil:
		answer.Comments, err = s.seedScaleComments(ctx, *input.ScaleComments)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer.OK = true
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) seedComment(ctx context.Context, input testSeedComment) (string, error) {
	key := strings.TrimSpace(input.IssueKey)
	if key == "" || strings.TrimSpace(input.Body) == "" ||
		strings.TrimSpace(input.Author.Kind) == "" || strings.TrimSpace(input.Author.ID) == "" {
		return "", errorf(apicode.InvalidJSON, "comment requires issue_key, author.kind, author.id and body")
	}
	id, err := optionalUUID("comment id", input.ID)
	if err != nil {
		return "", err
	}
	askID, err := optionalUUID("comment ask_id", input.AskID)
	if err != nil {
		return "", err
	}
	replyTo, err := optionalUUID("comment reply_to", input.ReplyTo)
	if err != nil {
		return "", err
	}
	author, err := json.Marshal(input.Author.Recorded())
	if err != nil {
		return "", errorf(apicode.InvalidJSON, "encode comment author: %v", err)
	}
	var turn any
	if askID != nil {
		turn = askReplyTurn(input.Author, nil)
	}
	var seeded string
	if err := s.deps.Store.Pool.QueryRow(ctx, `
		insert into comments (id, issue_key, author, body, ask_id, reply_to, turn)
		values (coalesce($1::uuid, gen_random_uuid()), $2, $3::jsonb, $4, $5::uuid, $6::uuid, $7)
		returning id::text
	`, id, key, string(author), input.Body, askID, replyTo, turn).Scan(&seeded); err != nil {
		return "", errorf(apicode.TestHookFailed, "insert comment on %s: %v", key, err)
	}
	return seeded, nil
}

func (s *server) seedBulkReplyThreads(ctx context.Context, input testSeedBulkReplyThreads) error {
	key := strings.TrimSpace(input.IssueKey)
	if key == "" || input.Count < 1 || input.Login == "" || input.SessionID == "" || input.Prefix == "" || input.OlderThan < 0 {
		return errorf(apicode.InvalidJSON,
			"bulk_reply_threads requires issue_key, a count of 1 or more, login, session_id and prefix, and an older_than of 0 or more")
	}
	if _, err := s.deps.Store.Pool.Exec(ctx, `
		with roots as (
			insert into comments (issue_key, author, body, created_at)
			select $1::text, jsonb_build_object('kind', 'user', 'id', $2::text),
			       $3::text || ' root ' || g,
			       now() - (($4::int + 2 * g + 1) || ' minutes')::interval
			from generate_series(1, $5::int) g
			returning id, body, created_at
		)
		insert into comments (issue_key, author, body, reply_to, created_at)
		select $1::text, jsonb_build_object('kind', 'session', 'id', $6::text),
		       replace(roots.body, ' root ', ' reply '), roots.id,
		       roots.created_at + interval '1 minute'
		from roots
	`, key, input.Login, input.Prefix, input.OlderThan, input.Count, input.SessionID); err != nil {
		return errorf(apicode.TestHookFailed, "insert %d reply threads on %s: %v", input.Count, key, err)
	}
	return nil
}

// scaleComment is one comment seedScaleComments inserted, as the events it appends carry it.
type scaleComment struct {
	id        string
	body      string
	replyTo   *string
	answers   *string
	createdAt time.Time
}

func (s *server) seedScaleComments(ctx context.Context, input testSeedScaleComments) ([]testSeedWrittenComment, error) {
	key := strings.TrimSpace(input.IssueKey)
	if key == "" || input.Roots < 1 || input.Replies < 1 || input.RootBody == "" || input.ReplyBody == "" ||
		strings.TrimSpace(input.RootAuthor.Kind) == "" || strings.TrimSpace(input.RootAuthor.ID) == "" ||
		strings.TrimSpace(input.ReplyAuthor.Kind) == "" || strings.TrimSpace(input.ReplyAuthor.ID) == "" {
		return nil, errorf(apicode.InvalidJSON,
			"scale_comments requires issue_key, roots and replies of 1 or more, both authors and both bodies")
	}
	rootAuthor, err := json.Marshal(input.RootAuthor.Recorded())
	if err != nil {
		return nil, errorf(apicode.InvalidJSON, "encode root_author: %v", err)
	}
	replyAuthor, err := json.Marshal(input.ReplyAuthor.Recorded())
	if err != nil {
		return nil, errorf(apicode.InvalidJSON, "encode reply_author: %v", err)
	}
	tx, err := s.deps.Store.Pool.Begin(ctx)
	if err != nil {
		return nil, errorf(apicode.TestHookFailed, "begin scale comments transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	var exists bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from issues where key = $1)`, key).Scan(&exists); err != nil {
		return nil, errorf(apicode.TestHookFailed, "check issue %s: %v", key, err)
	}
	if !exists {
		return nil, errorf(apicode.TestHookFailed, "issue %s not found", key)
	}
	// The transaction takes its id before it draws an event id, the writer invariant the safe
	// horizon rests on (events.Broker.Append), and the sequence is moved past the block index's
	// event cursor, as the release before lands its events after the index's cursor.
	if _, err := tx.Exec(ctx, `select pg_current_xact_id()`); err != nil {
		return nil, errorf(apicode.TestHookFailed, "take the transaction id: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		select setval('events_id_seq', greatest(nextval('events_id_seq'),
			(select coalesce(max(event_id), 0) + 1 from block_index_event_cursors)))
	`); err != nil {
		return nil, errorf(apicode.TestHookFailed, "move events_id_seq past the block index's cursor: %v", err)
	}

	count := input.Roots + input.Replies
	rows, err := tx.Query(ctx, `
		with roots as (
			insert into comments (issue_key, author, body, created_at)
			select $1::text, $2::jsonb, replace($3::text, '{n}', g::text),
			       now() - ($6::int - g) * interval '1 millisecond'
			from generate_series(1, $4::int) g
			returning id, body, reply_to, answers, created_at
		), head as (
			select id from roots order by created_at limit 1
		), replies as (
			insert into comments (issue_key, author, body, reply_to, answers, created_at)
			select $1::text, $7::jsonb, replace($8::text, '{n}', g::text), head.id, head.id,
			       now() - ($6::int - ($4::int + g)) * interval '1 millisecond'
			from head cross join generate_series(1, $5::int) g
			returning id, body, reply_to, answers, created_at
		)
		select id::text, body, reply_to::text, answers::text, created_at
		from (select * from roots union all select * from replies) written
		order by created_at, id
	`, key, string(rootAuthor), input.RootBody, input.Roots, input.Replies, count, string(replyAuthor), input.ReplyBody)
	if err != nil {
		return nil, errorf(apicode.TestHookFailed, "insert %d comments on %s: %v", count, key, err)
	}
	written := make([]scaleComment, 0, count)
	for rows.Next() {
		var comment scaleComment
		if err := rows.Scan(&comment.id, &comment.body, &comment.replyTo, &comment.answers, &comment.createdAt); err != nil {
			rows.Close()
			return nil, errorf(apicode.TestHookFailed, "read the comments written on %s: %v", key, err)
		}
		written = append(written, comment)
	}
	if err := rows.Err(); err != nil {
		return nil, errorf(apicode.TestHookFailed, "read the comments written on %s: %v", key, err)
	}
	if len(written) != count {
		return nil, errorf(apicode.TestHookFailed, "inserted %d comments on %s, want %d", len(written), key, count)
	}

	// Each comment's event is appended through the event log's own append, in the comments' order,
	// a batch of them a round trip.
	eventIDs := make([]int64, count)
	answer := make([]testSeedWrittenComment, count)
	for start := 0; start < count; start += scaleCommentEventsPerBatch {
		end := min(start+scaleCommentEventsPerBatch, count)
		if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
			for i := start; i < end; i++ {
				author := input.RootAuthor.Recorded()
				payload := model.CommentEventPayload{}
				if written[i].replyTo != nil {
					author = input.ReplyAuthor.Recorded()
					payload.ThreadRootID = *written[i].replyTo
				}
				payload.Comment = model.Comment{
					ID: written[i].id, IssueKey: &key, Author: author, Body: written[i].body,
					ReplyTo: written[i].replyTo, Answers: written[i].answers, CreatedAt: written[i].createdAt.UTC(),
					Mentions: []model.Mention{}, Deliveries: []model.CommentDelivery{},
				}
				if err := s.deps.Events.QueueAppend(batch, model.Event{
					IssueKey: &key, Type: "comment.created", Actor: author, Payload: payload,
				}, func(appended model.Event) {
					eventIDs[i] = appended.ID
					answer[i] = testSeedWrittenComment{ID: written[i].id, Seq: appended.Seq}
				}); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return nil, errorf(apicode.TestHookFailed, "append the comment.created events of %s: %v", key, err)
		}
	}
	// Published at once and waking nobody, as a bulk write of the release before wrote them: the
	// outbox then has none of these thousands of events to fan out, and no route, claimant or
	// author is woken by them.
	if _, err := tx.Exec(ctx,
		`update events set notify = false, published_at = now() where id = any($1::bigint[])`, eventIDs); err != nil {
		return nil, errorf(apicode.TestHookFailed, "mark the comment.created events of %s published: %v", key, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, errorf(apicode.TestHookFailed, "commit the comments written on %s: %v", key, err)
	}
	return answer, nil
}

// seedMessages is POST /api/v1/_test/seed/messages and POST /api/v2/_test/seed/messages.
// Test-only: mounted only under Deps.TestHooks.Enabled.
func (s *server) seedMessages(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	var input testSeedMessagesInput
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if countSet(input.Message != nil, input.BulkAgentThreads != nil) != 1 {
		writeError(w, r, apicode.InvalidJSON, "set exactly one of message or bulk_agent_threads")
		return
	}
	ctx := r.Context()
	var answer testSeedMessagesAnswer
	var err error
	switch {
	case input.Message != nil:
		answer.ID, err = s.seedMessage(ctx, *input.Message)
	case input.BulkAgentThreads != nil:
		err = s.seedBulkAgentThreads(ctx, *input.BulkAgentThreads)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer.OK = true
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) seedMessage(ctx context.Context, input testSeedMessage) (string, error) {
	key := strings.TrimSpace(input.IssueKey)
	if key == "" || strings.TrimSpace(input.Body) == "" ||
		strings.TrimSpace(input.Author.Kind) == "" || strings.TrimSpace(input.Author.ID) == "" {
		return "", errorf(apicode.InvalidJSON, "message requires issue_key, author.kind, author.id and body")
	}
	author, err := json.Marshal(input.Author.Recorded())
	if err != nil {
		return "", errorf(apicode.InvalidJSON, "encode message author: %v", err)
	}
	var seeded string
	if err := s.deps.Store.Pool.QueryRow(ctx, `
		insert into messages (issue_key, author, body) values ($1, $2::jsonb, $3)
		returning id::text
	`, key, string(author), input.Body).Scan(&seeded); err != nil {
		return "", errorf(apicode.TestHookFailed, "insert message on %s: %v", key, err)
	}
	return seeded, nil
}

func (s *server) seedBulkAgentThreads(ctx context.Context, input testSeedBulkAgentThreads) error {
	if input.Count < 1 || input.Login == "" || input.SessionID == "" || input.Prefix == "" {
		return errorf(apicode.InvalidJSON, "bulk_agent_threads requires a count of 1 or more, login, session_id and prefix")
	}
	if _, err := s.deps.Store.Pool.Exec(ctx, `
		with roots as (
			insert into messages (issue_key, author, body, target, created_at)
			select null, jsonb_build_object('kind', 'user', 'id', $1::text),
			       $2::text || ' ask ' || g, 'session:' || $3::text,
			       now() - ((2 * g + 1) || ' minutes')::interval
			from generate_series(1, $4::int) g
			returning id, body, created_at
		)
		insert into messages (issue_key, author, body, in_reply_to, target, created_at)
		select null, jsonb_build_object('kind', 'session', 'id', $3::text),
		       replace(roots.body, ' ask ', ' answer '), roots.id,
		       'session:' || $3::text, roots.created_at + interval '1 minute'
		from roots
	`, input.Login, input.Prefix, input.SessionID, input.Count); err != nil {
		return errorf(apicode.TestHookFailed, "insert %d agent threads: %v", input.Count, err)
	}
	return nil
}
