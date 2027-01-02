package asof_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var alice = model.Actor{Kind: "user", ID: "alice"}

func sessionActor(id string) model.Actor { return model.Actor{Kind: "session", ID: id} }

type world struct {
	t        *testing.T
	database *store.Store
}

func newWorld(t *testing.T) world {
	t.Helper()
	return world{t: t, database: storetest.Open(t)}
}

func when(t *testing.T, raw string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		t.Fatalf("parse %q: %v", raw, err)
	}
	return parsed.UTC()
}

func atCut(t *testing.T, raw string) context.Context {
	t.Helper()
	return asof.WithCut(context.Background(), mustCut(t, raw))
}

func (w world) exec(sql string, args ...any) {
	w.t.Helper()
	if _, err := w.database.Pool.Exec(context.Background(), sql, args...); err != nil {
		w.t.Fatalf("seed (%s): %v", strings.Join(strings.Fields(sql), " "), err)
	}
}

func (w world) encode(value any) []byte {
	w.t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		w.t.Fatalf("encode %T: %v", value, err)
	}
	return encoded
}

type owner struct {
	issue, project *string
}

func issueOwned(key string) owner   { return owner{issue: &key} }
func projectOwned(key string) owner { return owner{project: &key} }

func (w world) event(o owner, kind string, actor model.Actor, payload any, at time.Time) int64 {
	w.t.Helper()
	_, carriesRankRevision := payload.(interface{ WithRankRevision(*int64) any })
	args := []any{o.issue, nil, o.project, kind, w.encode(actor), w.encode(payload), at, carriesRankRevision && o.issue != nil}
	var id int64
	if err := w.database.Pool.QueryRow(context.Background(), `
		with appended as (
			insert into events (issue_key, artifact_id, project_key, seq, type, actor, payload, notify, created_at)
			values ($1, $2::uuid, $3, coalesce(
				(select last_seq from issues where key = $1) + 1,
				(select last_seq from artifacts where id = $2::uuid) + 1,
				(select last_seq from projects where key = $3) + 1,
				0), $4, $5, case when $8::boolean then jsonb_set($6::jsonb, '{rank_revision}', to_jsonb(`+store.IssueRankRevisionOf("$1")+`))
				else $6::jsonb end, false, $7)
			returning id, seq, created_at
		), issue as (
			update issues set last_seq = appended.seq, updated_at = greatest(issues.updated_at, appended.created_at)
			from appended where issues.key = $1
		), artifact as (
			update artifacts set last_seq = appended.seq from appended where artifacts.id = $2::uuid
		), project as (
			update projects set last_seq = appended.seq from appended where projects.key = $3
		)
		select id from appended
	`, args...).Scan(&id); err != nil {
		w.t.Fatalf("append %s: %v", kind, err)
	}
	return id
}

func (w world) project(key, defaultAssignee string, created time.Time) {
	w.t.Helper()
	w.exec(`insert into projects (key, name, default_assignee, created_at) values ($1, $1, $2, $3)`,
		key, defaultAssignee, created)
	w.event(projectOwned(key), "project.created", alice,
		map[string]any{"key": key, "name": key, "created_at": created, "open_asks": 0, "gated_steps": []string{}}, created)
}

func newIssue(key, project string, number int, title string, created time.Time) model.Issue {
	return model.Issue{
		Key: key, Project: project, Number: number, Title: title, Status: model.IssueStatusTriage, Rank: "m",
		Labels: []string{}, BlockedBy: []string{}, Advances: []model.IssueAdvance{},
		Components:    model.IssueComponents{Mode: "inherit", IDs: []string{}, Unknown: []string{}},
		ExternalLinks: []model.ExternalLink{}, CreatedBy: &alice, CreatedAt: created, UpdatedAt: created,
	}
}

func (w world) insertIssue(issue model.Issue) {
	w.t.Helper()
	var claimedBy any
	var claimedAt *time.Time
	if issue.Claim != nil {
		claimedBy, claimedAt = w.encode(issue.Claim.Actor), &issue.Claim.At
	}
	w.exec(`
		insert into issues (key, project_key, number, title, status, labels, rank, created_by, created_at,
			updated_at, closed_at, assignee, priority, parent_key, route, repo, claimed_by, claimed_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18)
	`, issue.Key, issue.Project, issue.Number, issue.Title, issue.Status, issue.Labels, issue.Rank,
		w.encode(issue.CreatedBy), issue.CreatedAt, issue.UpdatedAt, issue.ClosedAt, issue.Assignee,
		issue.Priority, issue.Parent, issue.Route, issue.Repo, claimedBy, claimedAt)
}

func (w world) issueEvent(kind string, issue model.Issue, at time.Time) int64 {
	w.t.Helper()
	return w.event(issueOwned(issue.Key), kind, alice, model.NewIssueEventPayload(issue, model.ReferenceChanges{}), at)
}

func (w world) storeDecisionsDocument(issue model.Issue, made time.Time) string {
	w.t.Helper()
	var id string
	if err := w.database.Pool.QueryRow(context.Background(), `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by, created_at)
		values ($1, $2, $3, 'decisions.md', 'doc', $4, $5) returning id::text
	`, issue.Key, issue.Project, refs.RetiredDecisionsSlug, w.encode(alice), made).Scan(&id); err != nil {
		w.t.Fatalf("store the decisions document of %s: %v", issue.Key, err)
	}
	return id
}

func (w world) seedDecisionsDocument(key string, number int, made time.Time) (string, model.DocumentRetiredEventPayload) {
	w.t.Helper()
	w.project("ASOF", "carol", made)
	issue := newIssue(key, "ASOF", number, "Retired decisions", made)
	w.insertIssue(issue)
	w.issueEvent("issue.created", issue, made)
	id := w.storeDecisionsDocument(issue, made)
	return id, model.DocumentRetiredEventPayload{
		ArtifactID: id, RefKey: key + "/" + refs.RetiredDecisionsSlug, Name: "decisions.md", Reason: "Converted into the spec.",
	}
}

func newComment(id, issueKey string, author model.Actor, body string, created time.Time) model.Comment {
	return model.Comment{
		ID: id, IssueKey: &issueKey, Author: author, Body: body, CreatedAt: created,
		Mentions: []model.Mention{}, Deliveries: []model.CommentDelivery{},
	}
}

func commentPayload(comment model.Comment) model.CommentEventPayload {
	body, truncated := model.EventBody(comment.Body)
	comment.Body = body
	return model.CommentEventPayload{Comment: comment, BodyTruncated: truncated}
}

func messagePayload(message model.Message) model.MessageEventPayload {
	body, truncated := model.EventBody(message.Body)
	message.Body = body
	return model.MessageEventPayload{Message: message, BodyTruncated: truncated}
}

// replaceBody is the transaction of an edit or a delete of a post: it keeps the body that set replaces. text_editions
// follows a comment from the first time an index reads it, so the replaced body is indexed first where none did.
func (w world) replaceBody(table, postID, replaced string, kept time.Time, set string, args ...any) {
	w.t.Helper()
	ctx := context.Background()
	column := strings.TrimSuffix(table, "s") + "_id"
	index := func(tx pgx.Tx) error {
		if table != "comments" {
			return nil
		}
		var body string
		if err := tx.QueryRow(ctx, `select body from comments where id = $1`, postID).Scan(&body); err != nil {
			return err
		}
		_, err := refs.IndexItem(ctx, tx, refs.ItemComment, postID, body, text.Origins{}, kept, nil, nil)
		return err
	}
	if err := pgx.BeginFunc(ctx, w.database.Pool, index); err != nil {
		w.t.Fatalf("index the replaced body of %s %s: %v", table, postID, err)
	}
	if err := pgx.BeginFunc(ctx, w.database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into post_body_history (`+column+`, body, edited_by, edited_at) values ($1, $2, $3, $4)`,
			postID, replaced, w.encode(alice), kept); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update `+table+` set `+set+` where id = $1`, append([]any{postID}, args...)...); err != nil {
			return err
		}
		return index(tx)
	}); err != nil {
		w.t.Fatalf("replace the body of %s %s: %v", table, postID, err)
	}
}

func scanAll(t *testing.T, rows pgx.Rows, err error) []map[string]any {
	t.Helper()
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	collected, err := pgx.CollectRows(rows, pgx.RowToMap)
	if err != nil {
		t.Fatalf("read the rows: %v", err)
	}
	return collected
}
