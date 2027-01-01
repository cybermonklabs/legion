//go:build testhooks

package conversations_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func seedComments(t *testing.T, database *store.Store, statements ...string) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		for _, statement := range slices.Concat([]string{
			`set local session_replication_role = replica`,
			`alter table comments disable trigger comments_watermark, disable trigger comments_scope_marks`,
		}, statements, []string{
			`alter table comments enable always trigger comments_watermark, enable always trigger comments_scope_marks`,
		}) {
			if _, err := tx.Exec(t.Context(), statement); err != nil {
				return fmt.Errorf("%s: %w", statement, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the comments: %v", err)
	}
}

func TestTheSideTablesOfOneCommentAndOfThousandsAnswerWhatEachCommentHolds(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	const many = 4000
	id := func(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }
	seedComments(t, database,
		`insert into projects (key, name, default_assignee) values ('SIDES', 'SIDES', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('SIDES-1', 'SIDES', 1, 'Long thread', '{"kind":"user","id":"alice"}', 'U')`,
		`insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
		 values ('00000000-0000-4000-9000-000000000001', 'SIDES-1', 'SIDES', 'notes', 'notes', 'doc', '{"kind":"user","id":"alice"}')`,
		fmt.Sprintf(`insert into comments (id, issue_key, artifact_id, author, body, reply_to)
			select ('00000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid,
				case when n %% 3 <> 0 then 'SIDES-1' end,
				case when n %% 3 = 0 then '00000000-0000-4000-9000-000000000001'::uuid end,
				'{"kind":"user","id":"alice"}', 'Comment ' || n,
				case when n > 1 and n %% 3 = 1 then ('00000000-0000-4000-8000-' || lpad((n - 1)::text, 12, '0'))::uuid end
			from generate_series(1, %d) n`, many),
		fmt.Sprintf(`insert into comment_mentions (comment_id, target, delivery)
			select ('00000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid, 'session:s' || n, 'steer' from generate_series(2, %d, 2) n`, many),
		fmt.Sprintf(`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
			select ('00000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid, 'session:s' || n, attempt, 'steer', 's' || n, case attempt when 1 then 'failed' else 'sent' end
			from generate_series(4, %d, 4) n cross join generate_series(1, 2) attempt`, many),
	)
	if _, err := database.Pool.Exec(ctx, `analyze`); err != nil {
		t.Fatal(err)
	}
	for _, list := range []struct {
		name              string
		first, last, step int
	}{
		{"a comment with a mention and two attempts", 4, 4, 1},
		{"a comment with neither", 5, 5, 1},
		{"thousands of comments", 1, many, 1},
		{"replies, and none of the comments they answer", 4, many, 3},
	} {
		t.Run(list.name, func(t *testing.T) {
			comments := make([]model.Comment, 0, (list.last-list.first)/list.step+1)
			for n := list.first; n <= list.last; n += list.step {
				comment := model.Comment{ID: id(n)}
				if n%3 == 0 {
					comment.ArtifactID = new("00000000-0000-4000-9000-000000000001")
				} else {
					comment.IssueKey = new("SIDES-1")
				}
				if n > 1 && n%3 == 1 {
					comment.ReplyTo = new(id(n - 1))
				}
				comments = append(comments, comment)
			}
			batch := &pgx.Batch{}
			apply, err := core.QueueCommentSideTables(ctx, batch, model.ServerReader, &model.ServerReader, comments)
			if err != nil {
				t.Fatal(err)
			}
			if err := database.Pool.SendBatch(ctx, batch).Close(); err != nil {
				t.Fatal(err)
			}
			apply()
			for index, comment := range comments {
				n := list.first + index*list.step
				target := fmt.Sprintf("session:s%d", n)
				wantMentions, wantAttempts, wantScope := 0, 0, model.TextScope{Named: true}
				if n%2 == 0 {
					wantMentions = 1
				}
				if n%4 == 0 {
					wantAttempts = 2
				}
				if n%3 == 0 || n > 1 && n%3 == 1 {
					wantScope.Document = "00000000-0000-4000-9000-000000000001"
				}
				if len(comment.Mentions) != wantMentions || wantMentions == 1 && comment.Mentions[0].Target != target {
					t.Fatalf("comment %d has the mentions %+v, want %d of %s", n, comment.Mentions, wantMentions, target)
				}
				if len(comment.Deliveries) != wantAttempts || wantAttempts == 2 && (comment.Deliveries[0].Attempt != 1 || comment.Deliveries[1].Attempt != 2 || comment.Deliveries[1].Target != target) {
					t.Fatalf("comment %d has the deliveries %+v, want attempts 1 to %d to %s", n, comment.Deliveries, wantAttempts, target)
				}
				if comment.Scope != wantScope {
					t.Fatalf("comment %d resolves against %+v, want %+v", n, comment.Scope, wantScope)
				}
			}
		})
	}
}
