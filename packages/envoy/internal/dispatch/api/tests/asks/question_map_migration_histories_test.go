//go:build testhooks

package asks_test

import (
	"context"
	"io/fs"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const (
	qmRevisionVersion = 20261203165018
	qmRevisionUpFile  = "20261203165018_question_map_revisions.up.sql"
)

func TestQuestionMapsKeepTheirAnswersAcrossBothMigrationHistories(t *testing.T) {
	t.Parallel()
	for _, history := range []struct {
		name      string
		open      func(testing.TB) *store.Store
		firstText bool
	}{
		{"where the migration is pending", storetest.OpenAtQuestionMapRevisionsPending, false},
		{"where the database ran the first text", storetest.OpenAtQuestionMapRevisionsFirstText, true},
	} {
		t.Run(history.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := history.open(t)
			if history.firstText {
				before := qmRecordedMigrations(t, database)
				err := database.MigrateSet(ctx, qmMigrationsWithoutReplaces(t))
				if err == nil || !strings.Contains(err.Error(), strconv.Itoa(qmRevisionVersion)) {
					t.Fatalf("boot without the replaces line: %v, want a refusal naming %d", err, qmRevisionVersion)
				}
				if after := qmRecordedMigrations(t, database); !slices.Equal(after, before) {
					t.Fatalf("refused boot changed schema_migrations: got %+v, want %+v", after, before)
				}
			}

			if err := database.Migrate(ctx); err != nil {
				t.Fatalf("migrate as the next release's boot does: %v", err)
			}
			qmRequireHistoryAnswers(t, database)
			qmRequireUnreadHistoryAnswers(t, database)

			down, err := fs.ReadFile(store.Migrations(), "migrations/20261203165018_question_map_revisions.down.sql")
			if err != nil {
				t.Fatalf("read the manual rollback: %v", err)
			}
			if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, string(down))
				return err
			}); err != nil {
				t.Fatalf("run the manual rollback in one transaction: %v", err)
			}
		})
	}
}

func qmMigrationsWithoutReplaces(t *testing.T) fs.FS {
	t.Helper()
	embedded := pgmigrate.WithoutBaselines(store.Migrations(), "migrations")
	entries, err := fs.ReadDir(embedded, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	set := fstest.MapFS{}
	for _, entry := range entries {
		path := "migrations/" + entry.Name()
		data, err := fs.ReadFile(embedded, path)
		if err != nil {
			t.Fatal(err)
		}
		if entry.Name() == qmRevisionUpFile {
			line, rest, found := strings.Cut(string(data), "\n")
			if !found || !strings.HasPrefix(line, "-- replaces: ") {
				t.Fatalf("%s has no replaces first line: %q", path, line)
			}
			data = []byte(rest)
		}
		set[path] = &fstest.MapFile{Data: data}
	}
	return set
}

func qmRecordedMigrations(t *testing.T, database *store.Store) []pgmigrate.Recorded {
	t.Helper()
	recorded, err := pgmigrate.ReadRecorded(context.Background(), database.Pool, "schema_migrations")
	if err != nil {
		t.Fatal(err)
	}
	return recorded
}

func qmRequireHistoryAnswers(t *testing.T, database *store.Store) {
	t.Helper()
	srv := newConditionalQuestionMapServer(t, testserver.TestServerOptions{Store: database})
	issueA := qmCreateIssue(t, srv.handler, database, "QMH1", "Message starts here", "# Spec A")
	issueB := qmCreateIssue(t, srv.handler, database, "QMH1", "Message moves here", "# Spec B")
	message := uuid.NewString()
	apitest.SeedExec(t, database, "kind message on A", `insert into messages (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Which issue?')`, message, issueA.Key)
	document := qmNewDocument(t, srv.handler, database, issueA.Key, "history-questions")
	qmInsertVersion(t, database, document, "# Questions\n\n"+apitest.QuestionBlockText("before", "Before the upgrade?"))
	beforeAsk := uuid.NewString()
	apitest.SeedExec(t, database, "question of the first document version", `
		insert into asks (id, issue_key, author, question, block_artifact_id, block_id)
		values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Before the upgrade?', $3::uuid, 'before')
	`, beforeAsk, issueA.Key, document)
	messageTag, messageAnswer := requireFreshTag(t, srv, "alice", "message", message, "kind message before move")
	requireQuestionMap(t, messageAnswer, qmIssueMap(issueA.PrimaryArtifactID, issueA.Key), "kind message on A")
	require304(t, srv, "alice", "message", message, messageTag, "kind message unchanged")
	documentTag, documentAnswer := requireFreshTag(t, srv, "alice", "artifact", document, "document before new version")
	requireQuestionMap(t, documentAnswer, qmIssueMap(document, issueA.Key, "before", beforeAsk), "document before new version")
	require304(t, srv, "alice", "artifact", document, documentTag, "document unchanged")

	apitest.SeedExec(t, database, "move kind message A->B", `update messages set issue_key = $1 where id = $2::uuid`, issueB.Key, message)
	messageTag = requireInvalidatedMatchesNoTag(t, srv, "alice", "message", message, messageTag, "kind message moved A->B", http.StatusOK, qmIssueMap(issueB.PrimaryArtifactID, issueB.Key), &messageAnswer, true)
	apitest.SeedExec(t, database, "delete kind message", `delete from messages where id = $1::uuid`, message)
	requireInvalidatedMatchesNoTag(t, srv, "alice", "message", message, messageTag, "kind message deleted", http.StatusNotFound, questionMapAnswer{}, nil, false)

	qmInsertVersion(t, database, document, "# Questions\n\n"+apitest.QuestionBlockText("after", "After the upgrade?"))
	afterAsk := uuid.NewString()
	apitest.SeedExec(t, database, "question of the new document version", `
		insert into asks (id, issue_key, author, question, block_artifact_id, block_id)
		values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'After the upgrade?', $3::uuid, 'after')
	`, afterAsk, issueA.Key, document)
	requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", document, documentTag, "document new version", http.StatusOK, qmIssueMap(document, issueA.Key, "after", afterAsk), &documentAnswer, true)
}

func qmRequireUnreadHistoryAnswers(t *testing.T, database *store.Store) {
	t.Helper()
	root, reply := uuid.NewString(), uuid.NewString()
	apitest.SeedExec(t, database, "direct message after migration", `
		insert into messages (id, author, body, target)
		values ($1::uuid, '{"kind":"user","id":"alice"}'::jsonb, 'Status?', 'session:qm-history-first')
	`, root)
	apitest.SeedExec(t, database, "session reply after migration", `
		insert into messages (id, author, body, target, in_reply_to)
		values ($1::uuid, '{"kind":"session","id":"qm-history-first"}'::jsonb,
		        'All clear', 'session:qm-history-first', $2::uuid)
	`, reply, root)
	requireCounts := func(what string, first, next int) {
		t.Helper()
		live := testserver.LiveUnread(t, database)
		if live[apitest.UnreadPair{Login: "alice", Session: "qm-history-first"}] != first || live[apitest.UnreadPair{Login: "alice", Session: "qm-history-next"}] != next {
			t.Fatalf("after %s, live unread = %v, want alice/qm-history-first = %d and alice/qm-history-next = %d", what, live, first, next)
		}
		testserver.RequireUnreadKept(t, database, what)
	}
	requireCounts("a session reply after migration", 1, 0)

	apitest.SeedExec(t, database, "retarget direct message after migration", `
		update messages set target = 'session:qm-history-next' where id = $1::uuid
	`, root)
	requireCounts("retargeting a direct message after migration", 0, 1)

	apitest.SeedExec(t, database, "delete session reply after migration", `delete from messages where id = $1::uuid`, reply)
	requireCounts("deleting a session reply after migration", 0, 0)
}
