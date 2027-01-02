//go:build testhooks

package rest_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Each lock a request writer of this package takes waits for its holder past the role's default
// statement_timeout and gives its transaction back the bound in force before (store.ExecLockWait,
// store.WriteBatch.QueueLockWait, and the owner lock's own, lockIssueOwners through
// store.LockOwnersAndRead): the write ahead holds it through its whole transaction
// (storetest.RequireLockWaitsPastTheRolesDefault). A shared wait waits behind an exclusive hold.
// The row locks take the row of one direct post, the caller's Inbox rows of its conversation, an
// attempt and the mention of a post on a conversation's file, that file's document and a request's
// key, which the test writes first.
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheRequestWritersLocksWaitPastTheRolesDefault(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	const login = "marks@example.test"
	var post string
	if err := database.Pool.QueryRow(ctx, `
		insert into comments (author, body, direct_session_id)
		values (jsonb_build_object('kind', 'user', 'id', $1::text), 'Held.', 'ses_lock_waits')
		returning id::text
	`, login).Scan(&post); err != nil {
		t.Fatalf("write a direct post: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into user_threads (login, thread_id, kind, project_key, read_through) values ($1, $2::uuid, 'message', 'WAIT', now())
	`, login, post); err != nil {
		t.Fatalf("write the caller's Inbox row of the post's conversation: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into user_agent_comment_thread_dismissed (comment_id, login, dismissed_at) values ($2::uuid, $1, now())
	`, login, post); err != nil {
		t.Fatalf("write the caller's dismissal of the post's conversation: %v", err)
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
		), mention as (
			insert into comment_mentions (comment_id, target, delivery)
			select id, 'role:reviewer', 'aside' from comment
		)
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
		select id, 'role:reviewer', 1, 'aside', 'ses_lock_waits', 'failed' from comment
		returning comment_id::text
	`).Scan(&comment); err != nil {
		t.Fatalf("write a mention and its attempt: %v", err)
	}
	var document string
	if err := database.Pool.QueryRow(ctx, `select artifact_id::text from comments where id = $1::uuid`, comment).Scan(&document); err != nil {
		t.Fatalf("read the document of the mention: %v", err)
	}
	claim := core.RequestKeyClaim{Login: login, Key: "held-key", Attempt: 1}
	if err := database.Pool.QueryRow(ctx, `
		insert into request_keys (login, idempotency_key, request_digest, method, path)
		values ($1, $2, 'digest', 'POST', '/api/v2/broadcasts') returning created_at
	`, claim.Login, claim.Key).Scan(&claim.CreatedAt); err != nil {
		t.Fatalf("write a request's key: %v", err)
	}
	removed := func(ctx context.Context, tx pgx.Tx) error {
		return documents.LockRemovedDocumentForTest(ctx, tx, document)
	}
	requestKey := func(ctx context.Context, tx pgx.Tx) error {
		return core.RecoveryHandle[core.BroadcastRecovery]{}.HoldUntilBound(context.WithValue(ctx, core.RequestKeyClaimKey{}, claim), tx)
	}
	marks := func(mode core.PersonMarksLockForTest) func(context.Context, pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error { return core.LockPersonMarksForTest(ctx, tx, login, mode) }
	}
	agentArtifacts := func(ctx context.Context, tx pgx.Tx) error {
		return documentkit.LockAgentArtifactsForTest(ctx, tx, "ses_lock_waits")
	}
	issueTree := func(ctx context.Context, tx pgx.Tx) error { return core.LockIssueTreeForTest(ctx, tx, "WAIT-1") }
	specTerms := func(ctx context.Context, tx pgx.Tx) error { return core.LockSpecTermsForTest(ctx, tx, "WAIT-1") }
	delivered := func(ctx context.Context, tx pgx.Tx) error { return core.LockDirectPostForTest(ctx, tx, post) }
	withdrawn := func(ctx context.Context, tx pgx.Tx) error {
		return conversations.LockWithdrawnPostsForTest(ctx, tx, []string{post})
	}
	mention := func(ctx context.Context, tx pgx.Tx) error {
		return conversations.LockCommentMentionForTest(ctx, tx, comment, "role:reviewer")
	}
	commentAttempt := func(ctx context.Context, tx pgx.Tx) error {
		return conversations.LockCommentAttemptTxForTest(ctx, tx, comment, "role:reviewer", 1)
	}
	withdrawnAttempts := func(ctx context.Context, tx pgx.Tx) error {
		return conversations.LockWithdrawnAttemptsForTest(ctx, tx, []string{comment}, []string{"role:reviewer"}, []int32{1})
	}
	roleAttempts := func(ctx context.Context, tx pgx.Tx) error {
		return store.LockRoleAttempts(ctx, tx, comment, "reviewer")
	}
	agentRoots := func(ctx context.Context, tx pgx.Tx) error {
		return inbox.LockInboxAgentRootsForTest(ctx, tx, []string{post})
	}
	agentThreads := func(ctx context.Context, tx pgx.Tx) error {
		return inbox.LockInboxAgentThreadsForTest(ctx, tx, login, []string{post})
	}
	threads := func(ctx context.Context, tx pgx.Tx) error {
		return inbox.LockInboxThreadsForTest(ctx, tx, login, post, "WAIT")
	}
	agentRoot := func(ctx context.Context, tx pgx.Tx) error {
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			conversationkit.QueueOwnAgentReplyRootLockForTest(b, post)
			return nil
		})
	}
	sessionMoves := func(ctx context.Context, tx pgx.Tx) error {
		return access.LockSessionMovesForTest(ctx, tx, "ses_lock_waits")
	}
	holdNewIssueSettings := func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `lock table new_issue_settings in row exclusive mode`)
		return err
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
<<<<<<< HEAD
		{Name: "a delivered message's row (lockDeliveredMessage)", Hold: delivered, Wait: delivered},
		{Name: "a stop's withdrawn messages (lockWithdrawnMessages)", Hold: withdrawn, Wait: withdrawn},
		{Name: "a reply's parent message (lockReplyParentMessage)", Hold: replyParent, Wait: replyParent},
		{Name: "the Search intake destination settings (lockNewIssueSettings)", Hold: holdNewIssueSettings, Wait: issues.LockNewIssueSettings},
		{Name: "a message attempt's row (lockMessageAttemptTx)", Hold: messageAttempt, Wait: messageAttempt},
=======
		{Name: "a direct post's row, which its take and a reply to its block lock (lockDirectPost)", Hold: delivered, Wait: delivered},
		{Name: "a stop's withdrawn posts (lockWithdrawnPosts)", Hold: withdrawn, Wait: withdrawn},
		{Name: "a mention a Retry claims an attempt of (lockCommentMention)", Hold: mention, Wait: mention},
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
		{Name: "a mention attempt's row (lockCommentAttemptTx)", Hold: commentAttempt, Wait: commentAttempt},
		{Name: "a stop's withdrawn attempts (lockWithdrawnAttempts)", Hold: commentAttempt, Wait: withdrawnAttempts},
		{Name: "the attempts that the end of a role's kept copy can end (LockRoleAttempts)", Hold: commentAttempt, Wait: roleAttempts},
		{Name: "a removed document's row (lockRemovedDocument)", Hold: removed, Wait: removed},
		{Name: "a request's key (HoldUntilBound)", Hold: requestKey, Wait: requestKey},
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
	if !store.ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Fatalf("a plain Exec of the session's moves lock behind its holder answered %v, want SQLSTATE %s at the role's default of %s", err, pgerrcode.QueryCanceled, storetest.LockWaitRoleDefault)
	}
}

// The Inbox's mark-all transaction bounds its SQL statements at inboxReadStatementTimeout
// (boundInboxStatements), while waiting for a busy owner goes through BeginInTurn's queue and does
// not end at that statement bound. With inboxStatementBound well below the role's default, a held
// issue owner lets the request wait past the statement bound and store its mark once released; a
// SQL statement blocked by a table lock ends at the Inbox's bound with SQLSTATE 57014 and marks
// nothing; and a table lock released before a longer bound lets the request succeed with its update
// running under that bound.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault), and each statement of the mark-all that is to succeed has to end inside longerBound, two thirds of the role's 30 s (store.RoleStatementTimeout), a wall-clock bound parallel tests' load could push past.
func TestTheInboxsLockWaitsKeepItsOwnBound(t *testing.T) {
	ctx := context.Background()
	const (
		shortBound  = 200 * time.Millisecond
		longerBound = store.RoleStatementTimeout * 2 / 3
	)
	t.Run("an owner wait outlasts the statement bound and stores the mark once", func(t *testing.T) {
		handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
			Settle: time.Hour, InboxStatementBound: shortBound,
		})
		issue := apitest.CreateInteractionIssue(t, handler, "INBX", "Inbox waits", "A spec")
		thread := apitest.SeedUnreadThread(t, handler, "/api/v1/issues/"+issue.Key+"/comments", "Still unread?")
		through := testserver.DatabaseNow(t, database.Pool).UTC().Format(time.RFC3339Nano)
		bounds := storetest.RecordStatementTimeouts(t, database, "user_threads", "update")
		holder := apitest.BeginGateHold(t, database, "the marked issue")
		if err := store.LockOwner(ctx, holder.Tx, store.IssueOwner(issue.Key)); err != nil {
			t.Fatalf("hold %s's owner lock: %v", issue.Key, err)
		}
		answered := apitest.ServeRequest(t, handler, http.MethodPost, "/api/v1/me/inbox/read",
			map[string]any{"read_through": through}, "alice")
		apitest.AwaitMarkTurnPlaces(t, database, holder.Tx, 1, 0, answered)
		began := time.Now()
		testwait.Quiet(t, "the mark's answer while its owner is held past the statement bound", answered, shortBound*2,
			"the queue wait has no length limit; only waiting longer than the statement bound can show it does not end the request")
		t.Logf("the owner stayed held for %s after the writer queued, longer than the %s statement bound", time.Since(began), shortBound)
		holder.Release()
		response := apitest.AwaitResponse(t, answered)
		if response.Code != http.StatusOK || apitest.MarkedBy(t, response) != 1 {
			t.Fatalf("the mark after the owner was released answered %d %s, want 200 marking one thread", response.Code, response.Body.String())
		}
		if got, _ := apitest.ReadThrough(t, database, thread); got.IsZero() {
			t.Fatal("the mark was not stored")
		}
		if ran := bounds(database.Pool); !slices.Equal(ran, []time.Duration{shortBound}) {
			t.Fatalf("the stored mark's updates ran under statement_timeout %v, want once at %s", ran, shortBound)
		}
	})
	t.Run("a SQL statement waiting for a table ends at the Inbox bound", func(t *testing.T) {
		handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
			Settle: time.Hour, InboxStatementBound: shortBound,
		})
		issue := apitest.CreateInteractionIssue(t, handler, "INBX", "Inbox statement bound", "A spec")
		thread := apitest.SeedUnreadThread(t, handler, "/api/v1/issues/"+issue.Key+"/comments", "Still bounded?")
		before, _ := apitest.ReadThrough(t, database, thread)
		through := testserver.DatabaseNow(t, database.Pool).UTC().Format(time.RFC3339Nano)
		holder := apitest.HoldGateThread(t, database)
		logged := apitest.CaptureLog(t)
		began := time.Now()
		response := apitest.PostInboxRead(t, handler, "alice", map[string]any{"read_through": through})
		elapsed := time.Since(began)
		if response.Code != http.StatusInternalServerError || !strings.Contains(logged.String(), "error.sqlstate=57014") {
			t.Fatalf("mark-all answered %d %s after %s, want 500 from SQLSTATE 57014 at its %s statement bound:\n%s",
				response.Code, response.Body.String(), elapsed, shortBound, logged.String())
		}
		if elapsed < shortBound {
			t.Fatalf("mark-all failed after %s, before its %s statement bound", elapsed, shortBound)
		}
		holder.Release()
		if after, _ := apitest.ReadThrough(t, database, thread); !after.Equal(before) {
			t.Fatalf("the failed statement moved the mark from %s to %s", before, after)
		}
	})
	t.Run("succeeds when the table holder lets go before the bound", func(t *testing.T) {
		handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
			Settle: time.Hour, InboxStatementBound: longerBound,
		})
		issue := apitest.CreateInteractionIssue(t, handler, "INBX", "Inbox released", "A spec")
		apitest.SeedUnreadThread(t, handler, "/api/v1/issues/"+issue.Key+"/comments", "Released in time?")
		through := testserver.DatabaseNow(t, database.Pool).UTC().Format(time.RFC3339Nano)
		bounds := storetest.RecordStatementTimeouts(t, database, "user_threads", "update")
		holder := apitest.HoldGateThread(t, database)
		answered := apitest.ServeRequest(t, handler, http.MethodPost, "/api/v1/me/inbox/read",
			map[string]any{"read_through": through}, "alice")
		storetest.WaitForStatementBehind(t, database, holder.Tx, inbox.InboxReadLockThreadsForTest+" nowait")
		holder.Release()
		if response := apitest.AwaitResponse(t, answered); response.Code != http.StatusOK || apitest.MarkedBy(t, response) != 1 {
			t.Fatalf("mark-all once the table holder let go: status=%d body=%s, want 200 marking one thread",
				response.Code, response.Body.String())
		}
		if ran := bounds(database.Pool); !slices.Equal(ran, []time.Duration{longerBound}) {
			t.Fatalf("the mark-all's update ran under statement_timeout %v, want once at %s", ran, longerBound)
		}
	})
}
