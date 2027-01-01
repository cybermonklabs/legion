//go:build testhooks

package rest_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/inbox"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// Each lock a request writer of this package takes waits for its holder past the role's default
// statement_timeout and gives its transaction back the bound in force before (store.ExecLockWait,
// store.WriteBatch.QueueLockWait, and the owner lock's own, lockIssueOwners through
// store.LockOwnersAndRead): the write ahead holds it through its whole transaction
// (storetest.RequireLockWaitsPastTheRolesDefault). A shared wait waits behind an exclusive hold.
// The row locks take the rows of one message of a conversation, the caller's Inbox rows of its
// thread, an attempt of that message, an attempt of a mention on a conversation's file, that file's
// document and a request's key, which the test writes first.
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheRequestWritersLocksWaitPastTheRolesDefault(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	const login = "marks@example.test"
	message := apitest.SeedConversationMessage(t, database, model.Actor{Kind: "user", ID: login}, "Held.", "session:ses_lock_waits")
	if _, err := database.Pool.Exec(ctx, `
		insert into user_threads (login, thread_id, kind, project_key, read_through) values ($1, $2::uuid, 'message', 'WAIT', now())
	`, login, message); err != nil {
		t.Fatalf("write the caller's Inbox row of the message's thread: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into user_agent_thread_dismissed (login, message_id, dismissed_at) values ($1, $2::uuid, now())
	`, login, message); err != nil {
		t.Fatalf("write the caller's dismissal of the message's thread: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state) values ($1::uuid, 1, 'steer', 'ses_lock_waits', 'queued')
	`, message); err != nil {
		t.Fatalf("write an attempt of the message: %v", err)
	}
	var comment string
	if err := database.Pool.QueryRow(ctx, `
		with artifact as (
			insert into artifacts (session_id, slug, name, kind, created_by)
			values ('ses_lock_waits', 'held-png', 'held.png', 'image', '{"kind":"user","id":"alice"}')
			returning id
		), comment as (
			insert into comments (artifact_id, author, body)
			select id, '{"kind":"user","id":"alice"}', 'Held.' from artifact
			returning id
		)
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
		select id, 'role:reviewer', 1, 'aside', 'ses_lock_waits', 'failed' from comment
		returning comment_id::text
	`).Scan(&comment); err != nil {
		t.Fatalf("write an attempt of a mention: %v", err)
	}
	var document string
	if err := database.Pool.QueryRow(ctx, `select artifact_id::text from comments where id = $1::uuid`, comment).Scan(&document); err != nil {
		t.Fatalf("read the document of the mention: %v", err)
	}
	claim := core.RequestKeyClaim{Login: login, Key: "held-key", Attempt: 1}
	if err := database.Pool.QueryRow(ctx, `
		insert into request_keys (login, idempotency_key, request_digest, method, path)
		values ($1, $2, 'digest', 'POST', '/api/v1/broadcasts') returning created_at
	`, claim.Login, claim.Key).Scan(&claim.CreatedAt); err != nil {
		t.Fatalf("write a request's key: %v", err)
	}
	removed := func(ctx context.Context, tx pgx.Tx) error {
		return documents.LockRemovedDocumentForTest(ctx, tx, document)
	}
	requestKey := func(ctx context.Context, tx pgx.Tx) error {
		return conversations.HoldRequestKeyUntilBound(context.WithValue(ctx, core.RequestKeyClaimKey{}, claim), tx)
	}
	marks := func(mode core.PersonMarksLockForTest) func(context.Context, pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error { return core.LockPersonMarksForTest(ctx, tx, login, mode) }
	}
	agentArtifacts := func(ctx context.Context, tx pgx.Tx) error {
		return documentkit.LockAgentArtifactsForTest(ctx, tx, "ses_lock_waits")
	}
	issueTree := func(ctx context.Context, tx pgx.Tx) error { return core.LockIssueTreeForTest(ctx, tx, "WAIT-1") }
	specTerms := func(ctx context.Context, tx pgx.Tx) error { return core.LockSpecTermsForTest(ctx, tx, "WAIT-1") }
	delivered := func(ctx context.Context, tx pgx.Tx) error {
		return conversations.LockDeliveredMessageForTest(ctx, tx, message)
	}
	withdrawn := func(ctx context.Context, tx pgx.Tx) error {
		return conversations.LockWithdrawnMessagesForTest(ctx, tx, []string{message})
	}
	replyParent := func(ctx context.Context, tx pgx.Tx) error {
		return conversations.LockReplyParentMessageForTest(ctx, tx, message)
	}
	messageAttempt := func(ctx context.Context, tx pgx.Tx) error {
		return conversations.LockMessageAttemptTxForTest(ctx, tx, message, 1)
	}
	commentAttempt := func(ctx context.Context, tx pgx.Tx) error {
		return conversations.LockCommentAttemptTxForTest(ctx, tx, comment, "role:reviewer", 1)
	}
	agentRoots := func(ctx context.Context, tx pgx.Tx) error {
		return inbox.LockInboxAgentRootsForTest(ctx, tx, []string{message})
	}
	agentThreads := func(ctx context.Context, tx pgx.Tx) error {
		return inbox.LockInboxAgentThreadsForTest(ctx, tx, login, []string{message})
	}
	threads := func(ctx context.Context, tx pgx.Tx) error {
		return inbox.LockInboxThreadsForTest(ctx, tx, login, []string{message})
	}
	agentRoot := func(ctx context.Context, tx pgx.Tx) error {
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			conversationkit.QueueOwnAgentReplyRootLockForTest(b, message)
			return nil
		})
	}
	sessionMoves := func(ctx context.Context, tx pgx.Tx) error {
		return access.LockSessionMovesForTest(ctx, tx, "ses_lock_waits")
	}
	externalCreate := func(ctx context.Context, tx pgx.Tx) error {
		return issuekit.LockExternalIssueCreationForTest(ctx, tx, "acme/widgets#47")
	}
	provenSessions := func(ctx context.Context, tx pgx.Tx) error { return access.LockProvenSessionsForTest(ctx, tx, "WAIT") }
	provenSessionsShared := func(ctx context.Context, tx pgx.Tx) error {
		return core.LockProvenSessionsSharedForTest(ctx, tx, "WAIT")
	}
	githubLink := func(ctx context.Context, tx pgx.Tx) error {
		return issuekit.LockGitHubIssueLinksForTest(ctx, tx, []string{"acme/widgets#1"})
	}
	goingWrites := func(ctx context.Context, tx pgx.Tx) error { return going.LockGoingWrites(ctx, tx, "WAIT-PLAN") }
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "a conversation's artifacts (lockAgentArtifacts)", Hold: agentArtifacts, Wait: agentArtifacts},
		{Name: "an issue tree (LockDependencyTree)", Hold: issueTree, Wait: issueTree},
		{Name: "the deployment's issue dependencies (LockDeploymentIssueDependencies)", Hold: issuekit.LockDeploymentIssueDependenciesForTest, Wait: issuekit.LockDeploymentIssueDependenciesForTest},
		{Name: "a GitHub issue link (lockGitHubIssueLinks)", Hold: githubLink, Wait: githubLink},
		{Name: "a root's spec terms (lockSpecTerms)", Hold: specTerms, Wait: specTerms},
		{Name: "a person's marks, exclusive (lockPersonMarks)", Hold: marks(core.MarksAloneForTest), Wait: marks(core.MarksAloneForTest)},
		{Name: "a person's marks, shared beside the Inbox (lockPersonMarks)", Hold: marks(core.MarksAloneForTest), Wait: marks(core.MarksBesideTheInboxForTest)},
		{Name: "a delivered message's row (lockDeliveredMessage)", Hold: delivered, Wait: delivered},
		{Name: "a stop's withdrawn messages (lockWithdrawnMessages)", Hold: withdrawn, Wait: withdrawn},
		{Name: "a reply's parent message (lockReplyParentMessage)", Hold: replyParent, Wait: replyParent},
		{Name: "a message attempt's row (lockMessageAttemptTx)", Hold: messageAttempt, Wait: messageAttempt},
		{Name: "a mention attempt's row (lockCommentAttemptTx)", Hold: commentAttempt, Wait: commentAttempt},
		{Name: "a removed document's row (lockRemovedDocument)", Hold: removed, Wait: removed},
		{Name: "a request's key (HoldRequestKeyUntilBound)", Hold: requestKey, Wait: requestKey},
		{Name: "the root of the Agent thread a person's own reply marks read (queueOwnAgentReplyRootLock)", Hold: agentRoot, Wait: agentRoot},
		{Name: "the Agent threads' roots (lockInboxAgentRoots)", Hold: agentRoots, Wait: agentRoots},
		{Name: "the caller's Agent thread dismissals (lockInboxAgentThreads)", Hold: agentThreads, Wait: agentThreads},
		{Name: "the caller's Inbox threads (lockInboxThreads)", Hold: threads, Wait: threads},
		{Name: "a session's moves (lockSessionMoves)", Hold: sessionMoves, Wait: sessionMoves},
		{Name: "a command run's plan writes (lockGoingWrites)", Hold: goingWrites, Wait: goingWrites},
		{Name: "a GitHub reference during issue creation (lockExternalIssueCreation)", Hold: externalCreate, Wait: externalCreate},
		{Name: "a project's proven-sessions setting, exclusive (lockProvenSessions)", Hold: provenSessions, Wait: provenSessions},
		{Name: "a project's proven-sessions setting, shared behind its writer (lockProvenSessionsShared)", Hold: provenSessions, Wait: provenSessionsShared},
		{
			Name: "an issue's owner and the issues a PATCH names (lockIssueOwners)",
			Hold: func(ctx context.Context, tx pgx.Tx) error {
				return store.LockOwner(ctx, tx, store.IssueOwner("WAIT-2"))
			},
			Wait: func(ctx context.Context, tx pgx.Tx) error {
				_, err := issuekit.LockIssueOwnersForTest(ctx, tx, "WAIT-1", "WAIT-2")
				return err
			},
		},
	})
}

//nolint:paralleltest // it runs the move's wait under the 200 ms role default storetest.SetRoleDefault sets, a wall-clock bound parallel tests' load could push past.
func TestASessionMovesLockSentWithAPlainExecIsCutAtTheRolesDefault(t *testing.T) {
	ctx := context.Background()
	const session = "ses_moves_control"
	const plainLock = `select pg_advisory_xact_lock(hashtextextended('session-moves:' || $1, 0))`
	database := storetest.Open(t)
	storetest.SetRoleDefault(t, database, storetest.LockWaitRoleDefault)
	slow := storetest.Reopened(t, database, func(*pgxpool.Config) {})
	acquire := func(who string, statements func(context.Context, pgx.Tx) error) *pgxpool.Conn {
		connection, err := slow.Pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("take the %s's connection: %v", who, err)
		}
		t.Cleanup(connection.Release)
		testdb.Warm(t, connection, statements)
		return connection
	}
	holding := acquire("holder", func(ctx context.Context, tx pgx.Tx) error { return access.LockSessionMovesForTest(ctx, tx, session) })
	connection := acquire("waiter", func(ctx context.Context, tx pgx.Tx) error {
		storetest.StatementTimeoutIn(t, tx, "in the waiter's warm-up")
		_, err := tx.Exec(ctx, plainLock, session)
		return err
	})
	holder, err := holding.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder's transaction: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if err := access.LockSessionMovesForTest(ctx, holder, session); err != nil {
		t.Fatalf("hold the session's moves lock: %v", err)
	}
	waiter, err := connection.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the waiter's transaction: %v", err)
	}
	t.Cleanup(func() { _ = waiter.Rollback(context.Background()) })
	if before := storetest.StatementTimeoutIn(t, waiter, "in the waiter's transaction before the wait"); before != storetest.LockWaitRoleDefault {
		t.Fatalf("the waiter's transaction starts at statement_timeout %s, want the role's default %s", before, storetest.LockWaitRoleDefault)
	}
	_, err = waiter.Exec(ctx, plainLock, session)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != pgerrcode.QueryCanceled {
		t.Fatalf("a plain Exec of the session's moves lock behind its holder answered %v, want SQLSTATE %s at the role's default of %s", err, pgerrcode.QueryCanceled, storetest.LockWaitRoleDefault)
	}
}

// The Inbox's mark-all transaction bounds every statement at inboxReadStatementTimeout
// (boundInboxStatements), its owner-lock waits included (store.QueueLockWait,
// store.LiftDefaultStatementTimeout): the helper lifts only the role's default and keeps a bound
// the transaction set of its own. With the test server's inboxStatementBound well below the role's
// default, a held issue owner lock ends the mark-all's request with SQLSTATE 57014 at that bound
// while the holder still holds the lock, and a holder let go before a longer bound lets the same
// request succeed and mark the thread. The test records, inside public.owner_lock, the
// statement_timeout that request's owner lock runs under, and wants exactly the Inbox's own.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault), and each statement of the mark-all that is to succeed has to end inside longerBound, two thirds of the role's 30 s (store.RoleStatementTimeout), a wall-clock bound parallel tests' load could push past.
func TestTheInboxsLockWaitsKeepItsOwnBound(t *testing.T) {
	ctx := context.Background()
	const (
		shortBound  = 200 * time.Millisecond
		longerBound = store.RoleStatementTimeout * 2 / 3
	)
	t.Run("ends at the Inbox's own bound while the owner lock is held", func(t *testing.T) {
		handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
			Settle:              time.Hour,
			InboxStatementBound: shortBound,
		})
		issue := apitest.CreateInteractionIssue(t, handler, "INBX", "Inbox kept bound", "A spec")
		apitest.SeedUnreadThread(t, handler, "/api/v1/issues/"+issue.Key+"/comments", "Still bounded?")
		through := testserver.DatabaseNow(t, database.Pool).UTC().Format(time.RFC3339Nano)

		holder, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the holder's transaction: %v", err)
		}
		defer func() { _ = holder.Rollback(ctx) }()
		if err := store.LockOwner(ctx, holder, store.IssueOwner(issue.Key)); err != nil {
			t.Fatalf("hold %s's owner lock: %v", issue.Key, err)
		}

		request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1/me/inbox/read", map[string]any{"read_through": through}, "alice")
		response := httptest.NewRecorder()
		logged := apitest.CaptureLog(t)
		began := time.Now()
		handler.ServeHTTP(response, request.WithContext(testwait.Context(t)))
		elapsed := time.Since(began)
		logText := logged.String()
		if response.Code != http.StatusInternalServerError ||
			!strings.Contains(logText, "error.sqlstate="+pgerrcode.QueryCanceled) || !strings.Contains(logText, "site=inbox.(*Server).markInboxReadUnder:") {
			t.Fatalf("mark-all answered %d %s after %s, want 500 from SQLSTATE %s at its own %s bound:\n%s",
				response.Code, response.Body.String(), elapsed, pgerrcode.QueryCanceled, shortBound, logText)
		}
		if elapsed < shortBound {
			t.Fatalf("mark-all failed after %s, before its own %s bound:\n%s", elapsed, shortBound, logText)
		}
	})
	t.Run("succeeds when the holder lets go before the bound", func(t *testing.T) {
		database := storetest.Open(t)
		if _, err := database.Pool.Exec(ctx, `
			create table shared_owner_locks ();
			alter function public.owner_lock(text, integer, text[], double precision, double precision) rename to owner_lock_itself;
			create function public.owner_lock(lock_mode text, lock_namespace integer, lock_keys text[],
				legacy_window_secs double precision, mark_window_secs double precision)
			returns table (locked_key text, legacy_fleet boolean) language plpgsql as $$
			begin
				if lock_mode = 'shared' then
					insert into shared_owner_locks default values;
				end if;
				return query select * from public.owner_lock_itself(lock_mode, lock_namespace, lock_keys, legacy_window_secs, mark_window_secs);
			end $$
		`); err != nil {
			t.Fatalf("record each shared owner lock where it is taken: %v", err)
		}
		bounds := storetest.RecordStatementTimeouts(t, database, "shared_owner_locks", "insert")
		handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
			Store:               database,
			Settle:              time.Hour,
			InboxStatementBound: longerBound,
		})
		issue := apitest.CreateInteractionIssue(t, handler, "INBX", "Inbox released", "A spec")
		apitest.SeedUnreadThread(t, handler, "/api/v1/issues/"+issue.Key+"/comments", "Released in time?")
		through := testserver.DatabaseNow(t, database.Pool).UTC().Format(time.RFC3339Nano)

		holder, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the holder's transaction: %v", err)
		}
		defer func() { _ = holder.Rollback(ctx) }()
		if err := store.LockOwner(ctx, holder, store.IssueOwner(issue.Key)); err != nil {
			t.Fatalf("hold %s's owner lock: %v", issue.Key, err)
		}

		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			answered <- apitest.PostInboxRead(t, handler, "alice", map[string]any{"read_through": through})
		}()
		if early, answeredEarly, _ := storetest.AwaitOwnerLockWaiter(t, database, "the Mark all read", answered); answeredEarly {
			t.Fatalf("mark-all answered %d %s while this test held %s's owner lock", early.Code, early.Body.String(), issue.Key)
		}
		if err := holder.Commit(ctx); err != nil {
			t.Fatalf("let %s's owner lock go: %v", issue.Key, err)
		}
		if response := apitest.AwaitResponse(t, answered); response.Code != http.StatusOK || apitest.MarkedBy(t, response) != 1 {
			t.Fatalf("mark-all once the holder let go: status=%d body=%s, want 200 marking the 1 thread",
				response.Code, response.Body.String())
		}
		if ran := bounds(database.Pool); !slices.Equal(ran, []time.Duration{longerBound}) {
			t.Fatalf("the mark-all's shared owner locks ran under statement_timeout %v, want one at the Inbox's own %s", ran, longerBound)
		}
	})
}
