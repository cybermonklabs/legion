//go:build testhooks

package api

import (
	"context"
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
