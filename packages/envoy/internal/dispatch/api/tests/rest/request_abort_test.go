//go:build testhooks

package rest_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/inbox"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// A request whose client closes it while one of its statements runs reads as closed by its client
// (status 499, and no error line) whatever route serves it and however that statement then ends,
// since the request's own context decides: on the server's cancel, which ends it with Postgres's
// 57014 "canceling statement due to user request" rather than context.Canceled; at its own
// statement bound, which ends it with a statement timeout's 57014 while that cancel is on its way;
// or with its result, which comes back while that cancel is on its way. The server's cancel ends
// the statement on the issue list, which reads no 57014 of its own, and on each route that reads a
// 57014 as its own statement bound, which are the references read's closure (issueClosure), the
// references list's read of its excerpts' whole texts (graphExcerptBlockTexts), search
// (searchkit.SearchFailed), search coverage (coverageFailed), a create's near-copy check (nearCopyBoundHit),
// write advice (documentkit.ReadOnSavepoint) and a document's removal under the bound of one server
// transaction (stoppedBeforeCommit). On each route that reads its own bound, a live request whose
// statement is held the same way past that bound still answers the bound; the references list
// answers its excerpt with the task form's empty comment drawn, as it draws it when no whole text
// was read. The two rows whose client has to close inside a bound of 2 s or less are
// TestAClientsCloseInsideAReadsOwnBoundReadsAsClosedByItsClient, which runs beside no other test.
//
// The server waits up to store.AbortedStatementBound for its cancel to land, and the statement can
// end before it does. Two rows hold the cancel request on its way to Postgres (heldCancels) until
// the backend the request's statement queued on has left active in pg_stat_activity, so the cancel
// lands after the statement has ended: in one the references read's closure ends at its own 2 s
// bound, and in the other a read of the caller's issue state (GET /api/v1/me/state) returns its
// result once the test lets its lock go. Each requires that exactly one cancel was held. A cancel
// let go within the bound keeps its statement's connection; the row of a write whose next statement
// meets a closed connection holds its cancel past the bound, where the connection closes. The
// issue-state read is held behind a REINDEX of its table's primary key, which its statement waits
// on when it is planned, at its execution: a lock on the table would hold it at its preparation on
// a connection that has not prepared it, the preparation would then end on its own, and pgx would
// refuse the execution after it on the ended context before sending it, so no result would come
// back.
//
// Each request's statement is held behind a lock that a transaction of the test's holds. The
// client closes once a backend that the request ran a statement on queues behind that lock, which
// the rig's tracer (heldRequestTrace) records by the request's own context, since background work
// can queue behind the lock too. The write advice the client closes runs with the read's fixed
// 500 ms bound lifted, which a busy runner could pass before the close. The live create lets the
// lock go once its near-copy check's statement has ended at its bound, as the related-item check
// after its commit reads the same table. The references list reads its edges' blocks from
// document_blocks and document_block_texts in the transaction its texts read runs in, so a lock on
// either table holds that earlier read, and once the transaction has read them it holds them past
// any lock taken later; the texts read alone opens the TOAST table of a block text too long to keep
// in its row, so the test holds that table's index with a REINDEX. The live coverage read waits out
// its 10 s bound: the hook that shortens it (embedqueue.ShortenCoverageBoundForTest) changes it for
// the whole process.
//
// Controls. The abort handler marks the line of a request its client ended once it takes the
// statement over, so where a control keeps that mark the line still reads 499 and the row fails
// on the error line or the answer: ClosedByClient without its reading of the 57014, and the issue
// list, the references closure, the references list, search coverage, the removal and the held
// closure each write "dispatch: API handler failed" at ERROR with sqlstate 57014; each route's own
// reading of the client's close reverted to read every 57014 as its bound, and the route answers
// that bound: the references closure 503 REFERENCES_TIMEOUT, search 503 SEARCH_TIMEOUT, search
// coverage 503 SEARCH_COVERAGE_TIMEOUT, the removal 503 TRANSACTION_TIMEOUT, and the references
// list 200 with its excerpts; the near-copy check's (ClientLeft) reverted, and a create its client
// closed writes an error line. With the server's cancel held, ClosedByClient taking only a cancel
// request's 57014 and the abort handler marking no line (accesslog.MarkClientEnded), and the
// closure's line reads 500 with an error line; the abort handler marking no line, and the
// issue-state read's line reads 200. Write advice has no control: a client's close ends the advice
// read, and documentkit.ReadOnSavepoint's end then runs on the ended context, which pgx refuses before it
// sends it, so no 57014 reaches its reading.
func TestAClientsCloseMidStatementReadsAsClosedByItsClient(t *testing.T) {
	t.Parallel()
	requireInternalError := func(t *testing.T, answer *httptest.ResponseRecorder) {
		t.Helper()
		if refusal := apitest.DecodeBody[core.ErrorBodyForTest](t, answer); answer.Code != http.StatusInternalServerError || refusal.Code != apicode.InternalError.V1Name() {
			t.Errorf("the request answered %d %s, want the 500 %s it met", answer.Code, answer.Body.String(), apicode.InternalError.V1Name())
		}
	}
	t.Run("the issue list, which reads no 57014 of its own", func(t *testing.T) {
		t.Parallel()
		rig := newClientCloseRig(t, testserver.TestServerOptions{})
		apitest.CreateTestProject(t, rig.handler, "TEST")
		apitest.TitleIssue(t, rig.handler, "An issue listed behind a held lock")
		list := func(ctx context.Context) *http.Request {
			return apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/issues?project=TEST", nil, "alice").WithContext(ctx)
		}
		answer := rig.requireClosedByItsClient(t, "lock table issues in access exclusive mode", http.MethodGet, "/api/v1/issues", list)
		requireInternalError(t, answer)
	})

	for _, kind := range []string{"comment", "message"} {
		t.Run("a "+kind+" follower's session-owner read", func(t *testing.T) {
			t.Parallel()
			rig := newClientCloseRig(t, testserver.TestServerOptions{})
			apitest.CreateTestProject(t, rig.handler, "TEST")
			issue := apitest.TitleIssue(t, rig.handler, "A follower waiting for its session's owner")
			var id string
			status := http.StatusNoContent
			if kind == "comment" {
				id = apitest.CreateReferenceAPIComment(t, rig.handler, issue.Key, "A thread to follow.").ID
			} else {
				id = apitest.CreateIssueMessage(t, rig.handler, issue.Key, map[string]any{"body": "A message, not a comment thread."}, "alice").ID
				status = http.StatusNotFound
			}
			token := apitest.MintPersonalToken(t, rig.handler, "alice", "thread follower", []string{model.ScopePerson})
			const lock, route = "lock table session_owners in access exclusive mode", "/api/v1/comments/{id}/followers/{session_id}"
			target := "/api/v1/comments/" + id + "/followers/session-followed"
			follow := func(ctx context.Context) *http.Request {
				request := httptest.NewRequestWithContext(ctx, http.MethodPut, target, nil)
				request.Header.Set("Authorization", "Bearer "+token.Token)
				return request
			}

			from := rig.logged.Len()
			_, answered := rig.send(follow(t.Context()))
			live := testwait.Receive(t, "the follower write before the hold to answer", answered)
			if live.Code != status {
				t.Fatalf("the live %s follower write answered %d %s, want %d", kind, live.Code, live.Body.String(), status)
			}
			requireRouteStatus(t, rig.logged.String()[from:], http.MethodPut, route, status)
			if faults := apitest.ErrorLinesIn(rig.logged.String()[from:]); len(faults) != 0 {
				t.Fatalf("the live %s follower write wrote level=ERROR lines:\n%s", kind, strings.Join(faults, "\n"))
			}

			from = rig.logged.Len()
			requireInternalError(t, rig.requireClosedByItsClient(t, lock, http.MethodPut, route, follow))
			if !strings.Contains(rig.logged.String()[from:], apitest.ClosedByClientLine) {
				t.Errorf("the %s follower write its client closed logged no client-closed classification:\n%s", kind, rig.logged.String()[from:])
			}

			holder := rig.hold(t, lock)
			from = rig.logged.Len()
			client, closeClient := context.WithCancel(t.Context())
			defer closeClient()
			held, answered := rig.send(follow(client))
			backend := queuedRequestBackend(t, holder, http.MethodPut, route, held, answered)
			var cancelled bool
			if err := holder.QueryRow(t.Context(), "select pg_cancel_backend($1)", int64(backend)).Scan(&cancelled); err != nil || !cancelled {
				t.Fatalf("cancel the live session-owner read on backend %d: cancelled %t, %v", backend, cancelled, err)
			}
			answer := testwait.Receive(t, "the follower write whose live owner read was cancelled to answer", answered)
			rig.release(t, holder)
			requireInternalError(t, answer)
			if err := client.Err(); err != nil {
				t.Fatalf("the database-cancelled follower write's client ended: %v", err)
			}
			written := rig.logged.String()[from:]
			requireRouteStatus(t, written, http.MethodPut, route, http.StatusInternalServerError)
			if strings.Contains(written, apitest.ClosedByClientLine) {
				t.Errorf("the %s follower write with a live client was classified as client-closed:\n%s", kind, written)
			}
			if !slices.ContainsFunc(apitest.ErrorLinesIn(written), func(line string) bool {
				return strings.Contains(line, `msg="dispatch: API handler failed"`) &&
					strings.Contains(line, "sqlstate=57014") && strings.Contains(line, "followerWriter")
			}) {
				t.Errorf("the %s follower write with a live client logged no session-owner 57014 error:\n%s", kind, written)
			}
		})
	}

	t.Run("the references read's closure", func(t *testing.T) {
		t.Parallel()
		rig := newClientCloseRig(t, testserver.TestServerOptions{})
		apitest.CreateTestProject(t, rig.handler, "TEST")
		issue := apitest.TitleIssue(t, rig.handler, "An issue whose references are read behind a held lock")
		const lock, route = "lock table block_refs in access exclusive mode", "/api/v1/issues/{key}/references"
		read := func(ctx context.Context) *http.Request {
			return apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue.Key+"/references", nil, "alice").WithContext(ctx)
		}
		requireInternalError(t, rig.requireClosedByItsClient(t, lock, http.MethodGet, route, read))

		*api.ServerReferencesBoundForTest(rig.served) = 100 * time.Millisecond
		answer := rig.requireOwnBound(t, lock, http.MethodGet, route, read, http.StatusServiceUnavailable)
		if refusal := apitest.DecodeBody[core.ErrorBodyForTest](t, answer); refusal.Code != "REFERENCES_TIMEOUT" {
			t.Errorf("a live references read past its closure's bound answered %s, want REFERENCES_TIMEOUT", answer.Body.String())
		}
	})

	t.Run("search", func(t *testing.T) {
		t.Parallel()
		rig := newClientCloseRig(t, testserver.TestServerOptions{})
		issue := apitest.CreateInteractionIssue(t, rig.handler, "KSEARCH", "Quillmotor gearbox maintenance", "Routine upkeep notes.")
		const path, query = "/api/v1/search/results", "q=quillmotor&keywords_only=true"
		if healthy := apitest.SearchResponseOn(t, rig.handler, path, query); len(healthy.Results) != 1 || healthy.Results[0].ID != issue.Key {
			t.Fatalf("search before the hold = %+v, want the issue %s found by its keywords", healthy, issue.Key)
		}
		const lock = "lock table message_blocks in access exclusive mode"
		search := func(ctx context.Context) *http.Request { return apitest.AliceSearch(ctx, path, query) }
		requireInternalError(t, rig.requireClosedByItsClient(t, lock, http.MethodGet, path, search))

		const bound = time.Millisecond
		testserver.EndSearchStatementsAt(t, rig.served, bound)
		answer := rig.requireOwnBound(t, lock, http.MethodGet, path, search, http.StatusServiceUnavailable)
		if refusal := apitest.DecodeBody[core.ErrorBodyForTest](t, answer); refusal.Code != apicode.SearchTimeout.V1Name() {
			t.Errorf("a live search past its statement's bound answered %s, want SEARCH_TIMEOUT", answer.Body.String())
		}
		apitest.RequireSearchTimedOut(t, answer, bound, issue.Key)
	})

	t.Run("search coverage", func(t *testing.T) {
		t.Parallel()
		rig := newClientCloseRig(t, testserver.TestServerOptions{})
		apitest.SearchCoverageResponse(t, rig.handler)
		const lock, route = "lock table search_coverage_counts in access exclusive mode", "/api/v1/search/coverage"
		coverage := func(ctx context.Context) *http.Request {
			return apitest.NewDispatchRequest(t, http.MethodGet, route, nil, "alice").WithContext(ctx)
		}
		requireInternalError(t, rig.requireClosedByItsClient(t, lock, http.MethodGet, route, coverage))

		answer := rig.requireOwnBound(t, lock, http.MethodGet, route, coverage, http.StatusServiceUnavailable)
		if refusal := apitest.DecodeBody[core.ErrorBodyForTest](t, answer); refusal.Code != "SEARCH_COVERAGE_TIMEOUT" {
			t.Errorf("a live coverage read past its bound answered %s, want SEARCH_COVERAGE_TIMEOUT", answer.Body.String())
		}
	})

	t.Run("a create's near-copy check", func(t *testing.T) {
		t.Parallel()
		rig := newClientCloseRig(t, testserver.TestServerOptions{Clock: clocktest.Held(), DuplicateBound: apitest.NearCopyVerdictBound(t)})
		apitest.CreateDuplicateTestProject(t, rig.handler, "NEAR")
		const lock, route = "lock table search_items in access exclusive mode", "/api/v1/issues"
		create := func(ctx context.Context) *http.Request {
			return apitest.NewDispatchRequest(t, http.MethodPost, route, map[string]any{
				"project": "NEAR", "title": "Astrolabe calibration drifts after a reseat", "spec": apitest.DuplicateSpecAstrolabe,
			}, "alice").WithContext(ctx)
		}
		rig.requireClosedByItsClient(t, lock, http.MethodPost, route, create)
		const pastBound = "near-copy check did not answer within its bound"
		if lines := rig.logged.Lines(pastBound); lines != "" {
			t.Errorf("a create whose client left during its near-copy check logged\n%s\nwant no line about the check's bound", lines)
		}

		const bound = 100 * time.Millisecond
		*api.ServerDuplicateBoundForTest(rig.served) = bound
		holder := rig.hold(t, lock)
		from := rig.logged.Len()
		held, answered := rig.send(create(t.Context()))
		testwait.Until(t, "the near-copy check's statement to end at its bound", func() ([]error, bool) {
			ended := held.endedWith()
			return ended, slices.ContainsFunc(ended, func(err error) bool { return store.ReadSQLState(err).Is(pgerrcode.QueryCanceled) })
		})
		rig.release(t, holder)
		answer := testwait.Receive(t, "the create past its near-copy check's bound to answer", answered)
		apitest.RequireCreatedIssue(t, answer)
		if check, want := testserver.CreatedSuggestions(t, answer).NearCopyCheck, graphkit.NearCopyCheckNotMadeForTest(bound); check != want {
			t.Errorf("near_copy_check = %q, want %q", check, want)
		}
		requireRouteStatus(t, rig.logged.String()[from:], http.MethodPost, route, http.StatusCreated)
		if lines := rig.logged.Lines(pastBound); strings.Count(lines, "\n") != 1 {
			t.Errorf("a live create past its near-copy check's bound logged\n%s\nwant one line about that bound", lines)
		}
	})

	t.Run("write advice", func(t *testing.T) {
		t.Parallel()
		rig := newClientCloseRig(t, testserver.TestServerOptions{Clock: clocktest.Held(), Settle: apitest.PastTheRun})
		apitest.CreateAdviceProject(t, rig.handler, "ADVICE")
		issue := testserver.CreateAdviceIssue(t, rig.handler, "ADVICE", "Advice read behind a held lock", nil)
		const lockKey int64 = 0x636c6f7365
		var lifted atomic.Bool
		*api.ServerAdviceQueryHookForTest(rig.served) = func(ctx context.Context, tx pgx.Tx, query string) error {
			if query != "session_writes_since_human" {
				return nil
			}
			if lifted.Load() {
				if _, err := tx.Exec(ctx, "set local statement_timeout = 0"); err != nil {
					return err
				}
			}
			_, err := tx.Exec(ctx, "select pg_advisory_xact_lock($1)", lockKey)
			return err
		}
		const lock, route = "select pg_advisory_xact_lock($1)", "/api/v1/issues/{key}/comments"
		comment := func(ctx context.Context) *http.Request {
			data, err := json.Marshal(map[string]any{
				"body": "A comment written while its advice waits.", "actor": apitest.AdviceSessionActor("session-advice-held"),
			})
			if err != nil {
				t.Fatalf("encode the comment: %v", err)
			}
			request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", bytes.NewReader(data))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Authorization", "Bearer agent-token")
			return request
		}
		lifted.Store(true)
		rig.requireClosedByItsClient(t, lock, http.MethodPost, route, comment, lockKey)

		lifted.Store(false)
		from := rig.logged.Len()
		rig.requireOwnBound(t, lock, http.MethodPost, route, comment, http.StatusCreated, lockKey)
		if !strings.Contains(rig.logged.String()[from:], `msg="dispatch: write advice omitted"`) {
			t.Error("a live comment whose advice read ran past its bound logged no omitted advice")
		}
	})

	t.Run("a removal under the bound of one server transaction", func(t *testing.T) {
		t.Parallel()
		rig := newClientCloseRig(t, testserver.TestServerOptions{Settle: time.Hour})
		apitest.CreateTestProject(t, rig.handler, "TEST")
		issue := apitest.TitleIssue(t, rig.handler, "Documents removed behind a held lock")
		const lock, route = "lock table user_document_reads in share mode", "/api/v1/artifacts/{id}"
		remove := func(document model.Artifact) func(context.Context) *http.Request {
			return func(ctx context.Context) *http.Request {
				return apitest.NewDispatchRequest(t, http.MethodDelete, "/api/v1/artifacts/"+document.ID, nil, "alice").WithContext(ctx)
			}
		}
		closed := apitest.EmptyDocument(t, rig.handler, issue.Key, "Closed removal")
		requireInternalError(t, rig.requireClosedByItsClient(t, lock, http.MethodDelete, route, remove(closed)))

		live := apitest.EmptyDocument(t, rig.handler, issue.Key, "Live removal")
		answer := rig.requireOwnBound(t, lock, http.MethodDelete, route, remove(live), http.StatusServiceUnavailable)
		if refusal := apitest.DecodeBody[core.ErrorBodyForTest](t, answer); refusal.Code != "TRANSACTION_TIMEOUT" {
			t.Errorf("a live removal past its transaction's bound answered %s, want TRANSACTION_TIMEOUT", answer.Body.String())
		}
	})

	t.Run("a plain pool read ending on its own while the server's cancel is held", func(t *testing.T) {
		t.Parallel()
		rig := newHeldCancelRig(t, testserver.TestServerOptions{})
		apitest.CreateTestProject(t, rig.handler, "TEST")
		issue := apitest.TitleIssue(t, rig.handler, "Read state returned after its client closed")
		saved := apitest.DispatchRequest(t, rig.handler, http.MethodPut, "/api/v1/me/issues/"+issue.Key+"/state",
			map[string]any{"pinned": true, "last_read_seq": 7}, "alice")
		if saved.Code != http.StatusOK {
			t.Fatalf("save the state the closed read returns: %d %s", saved.Code, saved.Body.String())
		}
		const route = "/api/v1/me/state"
		state := func(ctx context.Context) *http.Request {
			return apitest.NewDispatchRequest(t, http.MethodGet, route, nil, "alice").WithContext(ctx)
		}
		answer := rig.requireClosedPastAHeldCancel(t, "reindex index user_issue_state_pkey", http.MethodGet, route, state, true, takenWithinTheBound)
		if answer.Code != http.StatusOK {
			t.Fatalf("the statement that finished during its cancel's flight answered %d %s, want 200 with its state", answer.Code, answer.Body.String())
		}
		read := apitest.DecodeBody[inbox.UserStateForTest](t, answer)
		if got := read[issue.Key]; !got.Pinned || got.LastReadSeq != 7 {
			t.Errorf("the closed read returned %+v for %s, want pinned with last_read_seq 7", got, issue.Key)
		}
	})

	t.Run("a write whose next statement meets the connection the abort closed at its bound", func(t *testing.T) {
		t.Parallel()
		rig := newHeldCancelRig(t, testserver.TestServerOptions{})
		const route = "/api/v1/me/agents/{session_id}/state"
		pin := func(ctx context.Context) *http.Request {
			return apitest.NewDispatchRequest(t, http.MethodPut, "/api/v1/me/agents/closed-session/state", map[string]any{"pinned": true}, "alice").WithContext(ctx)
		}
		answer := rig.requireClosedPastAHeldCancel(t, fmt.Sprintf("select pg_advisory_xact_lock(%d, hashtext('alice'))", core.PersonMarksLockNamespaceForTest),
			http.MethodPut, route, pin, true, heldPastTheBound)
		if answer.Code != http.StatusInternalServerError {
			t.Errorf("the write whose pin statement met the closed connection answered %d %s, want 500: its connection takes no statement after the abort", answer.Code, answer.Body.String())
		}
		var pinned bool
		if err := rig.database.Pool.QueryRow(context.Background(),
			`select exists (select from user_agent_pin where login = 'alice' and session_id = 'closed-session')`).Scan(&pinned); err != nil {
			t.Fatalf("read the pin: %v", err)
		}
		if pinned {
			t.Error("the write whose connection the abort closed stored its pin, want nothing written after the abort")
		}
	})

	t.Run("a file-picker upload committed after its client closed during the key read", func(t *testing.T) {
		t.Parallel()
		rig := newHeldCancelRig(t, testserver.TestServerOptions{})
		const route = "/api/v1/agents/{session_id}/artifacts"
		upload := func(ctx context.Context) *http.Request {
			body, contentType, err := apitest.MultipartUpload(
				map[string]string{"name": "closed-picker.txt", "upload_source": "file-picker"},
				"closed-picker.txt", "text/plain", []byte("The committed upload's content."))
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(http.MethodPost, "/api/v1/agents/"+apitest.AgentSession+"/artifacts", body).WithContext(ctx)
			request.Header.Set("Content-Type", contentType)
			request.Header.Set("X-Dispatch-User", "alice")
			request.Header.Set(contracts.IdempotencyKeyHeader, "closed-picker-upload")
			return request
		}
		answer := rig.requireClosedPastAHeldCancel(t, "reindex index request_keys_pkey", http.MethodPost, route, upload, true, takenWithinTheBound)
		if answer.Code != http.StatusCreated {
			t.Fatalf("the detached upload answered %d %s, want 201 with its committed version", answer.Code, answer.Body.String())
		}
		uploaded := apitest.DecodeBody[documents.ArtifactUploadResponseForTest](t, answer)
		var stored string
		if err := rig.database.Pool.QueryRow(context.Background(),
			`select convert_from(content, 'UTF8') from artifact_versions where artifact_id = $1 and number = $2`,
			uploaded.Artifact.ID, uploaded.Version.Number).Scan(&stored); err != nil {
			t.Fatalf("read the committed upload: %v", err)
		}
		if stored != "The committed upload's content." {
			t.Errorf("the committed upload holds %q, want its uploaded content", stored)
		}
		lines := accesslogtest.Lines(rig.logged.String())
		found := false
		for _, line := range lines {
			if !strings.Contains(line, " route="+route+" ") {
				continue
			}
			found = true
			for _, field := range []string{
				"status=499", "upload_source=file-picker", "artifact_id=" + uploaded.Artifact.ID,
				fmt.Sprintf("artifact_version=%d", uploaded.Version.Number),
			} {
				if !slices.Contains(strings.Fields(line), field) {
					t.Errorf("the committed upload's access line %q lacks %s", line, field)
				}
			}
		}
		if !found {
			t.Fatal("the committed upload wrote no access line")
		}
	})
}

// The rows of TestAClientsCloseMidStatementReadsAsClosedByItsClient whose client has to close before
// a bound of 2 s or less ends its statement: the references list's read of its excerpts'
// whole texts, and the references read's closure, whose cancel the row holds besides.
//
//nolint:paralleltest // each client has to close inside its read's wall-clock bound, 1 s (graphExcerptTextsTimeout) or 2 s (referencesClosureBound), which the package's parallel tests would share the machine with.
func TestAClientsCloseInsideAReadsOwnBoundReadsAsClosedByItsClient(t *testing.T) {
	t.Run("the references list's whole texts of its excerpts", func(t *testing.T) {
		rig := newClientCloseRig(t, testserver.TestServerOptions{TestHooks: true})
		apitest.CreateReferenceAPIProject(t, rig.handler, "CUTS")
		issue := apitest.CreateReferenceAPIIssue(t, rig.handler, "CUTS")
		document := testserver.CreateProjectDocument(t, rig.handler, "CUTS", "Cuts", "A block the references list draws.\n")
		blocks := apitest.DecodeBody[[]apitest.BlockWithReferences](t, apitest.DispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/artifacts/"+document.ID+"/blocks", nil, "alice"))
		if len(blocks) != 1 {
			t.Fatalf("the document's blocks are %+v, want one", blocks)
		}
		var whole strings.Builder
		whole.WriteString(apitest.TaskFormHead)
		for word := range 256 {
			fmt.Fprintf(&whole, "%x ", sha256.Sum256([]byte{byte(word)}))
		}
		const cut = "- [x] <!-- -->"
		if response := apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/_test/block-cut",
			map[string]any{"block_id": blocks[0].ID, "excerpt": cut, "text": whole.String()}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("the block cut: status=%d body=%s", response.Code, response.Body.String())
		}
		comment := apitest.CreateReferenceAPIComment(t, rig.handler, issue.Key, "See dispatch://CUTS/artifact/"+document.Slug+"#b-"+blocks[0].ID)
		target := "/api/v1/references?" + url.Values{"from": {"dispatch://" + issue.Key + "/comment/" + comment.ID}}.Encode()
		node := document.RefKey + "#" + blocks[0].ID
		excerptOf := func(t *testing.T, answer *httptest.ResponseRecorder) graphkit.GraphExcerptReadForTest {
			t.Helper()
			var listed struct {
				Edges []struct {
					Node    model.GraphNode                   `json:"node"`
					Excerpt *graphkit.GraphExcerptReadForTest `json:"excerpt"`
				} `json:"edges"`
			}
			if err := json.Unmarshal(answer.Body.Bytes(), &listed); err != nil {
				t.Fatalf("decode the references list %s: %v", answer.Body.String(), err)
			}
			for _, edge := range listed.Edges {
				if edge.Node.ID == node && edge.Excerpt != nil {
					return *edge.Excerpt
				}
			}
			t.Fatalf("the references list %s lists no excerpt of %s", answer.Body.String(), node)
			return graphkit.GraphExcerptReadForTest{}
		}
		requireCut := func(t *testing.T, name string, excerpt graphkit.GraphExcerptReadForTest, hidden []int) {
			t.Helper()
			if excerpt.Text != cut {
				t.Fatalf("%s: the excerpt is %q, want the stored cut %q", name, excerpt.Text, cut)
			}
			want := apitest.SameShape(t, pmdoc.DisplayJSONWithout(pmdoc.PieceMarkdown(cut), pmdoc.DisplayLatest, hidden))
			if got := apitest.SameShape(t, json.RawMessage(excerpt.TextTree)); !bytes.Equal(got, want) {
				t.Fatalf("%s: the excerpt's tree is\n\t%s\nwant\n\t%s", name, got, want)
			}
			var tree apitest.SnippetNode
			if err := json.Unmarshal(excerpt.TextTree, &tree); err != nil {
				t.Fatalf("%s: decode the excerpt's tree: %v", name, err)
			}
			if _, comment := apitest.DrawnTask(tree); comment != (len(hidden) == 0) {
				t.Fatalf("%s: the excerpt's tree %s draws the comment: %t, want %t", name, excerpt.TextTree, comment, len(hidden) == 0)
			}
		}
		requireCut(t, "the list before the hold", excerptOf(t, apitest.TreesRequest(t, rig.handler, target, true)), []int{len("- [x] ")})

		var toastIndex string
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select indexrelid::regclass::text from pg_index
			where indrelid = (select reltoastrelid from pg_class where oid = 'document_block_texts'::regclass)`).Scan(&toastIndex); err != nil {
			t.Fatalf("name the index of document_block_texts' TOAST table: %v", err)
		}
		const route = "/api/v1/references"
		lock := "reindex index " + toastIndex
		list := func(ctx context.Context) *http.Request {
			request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "alice").WithContext(ctx)
			request.Header.Set(texttrees.Header, "1")
			return request
		}
		requireAnsweredInternalError(t, rig.requireClosedByItsClient(t, lock, http.MethodGet, route, list))

		answer := rig.requireOwnBound(t, lock, http.MethodGet, route, list, http.StatusOK)
		requireCut(t, "a live list past its texts' bound", excerptOf(t, answer), nil)
	})

	t.Run("the references closure ending by its own bound while the server's cancel is held", func(t *testing.T) {
		rig := newHeldCancelRig(t, testserver.TestServerOptions{GraphTestOptions: testserver.GraphTestOptions{ReferencesBound: issues.ReferencesClosureBoundForTest}})
		apitest.CreateTestProject(t, rig.handler, "TEST")
		issue := apitest.TitleIssue(t, rig.handler, "An issue whose references are read behind a held lock and a held cancel")
		read := func(ctx context.Context) *http.Request {
			return apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue.Key+"/references", nil, "alice").WithContext(ctx)
		}
		requireAnsweredInternalError(t, rig.requireClosedPastAHeldCancel(t, "lock table block_refs in access exclusive mode",
			http.MethodGet, "/api/v1/issues/{key}/references", read, false, takenWithinTheBound))
	})
}

// A graph read's whole texts of its excerpts (graphExcerptBlockTexts) are left unread under their
// own bound alone: a client's close, which the server's cancel ends with 57014 as Postgres ends a
// statement at its statement_timeout, ends the read with its error, so the request reads as closed
// by its client rather than answering excerpts it marks unread. The read's statement is held
// behind a lock that a transaction of the test's holds on document_block_texts.
//
// Control: the read's reading of the bound back on any 57014, and the closed read answers its
// excerpts unread with no error.
//
//nolint:paralleltest // the client has to close inside the read's wall-clock bound, 1 s (graphExcerptTextsTimeout), which the package's parallel tests would share the machine with.
func TestAGraphExcerptsTextsAreLeftUnreadOnlyAtTheirOwnBound(t *testing.T) {
	database := storetest.Open(t)
	edge := refs.Edge{GraphEdge: model.GraphEdge{Node: model.GraphNode{Kind: "block", ID: "a-document#a-block"}}}
	edge.ReplaceExcerpt(&model.GraphExcerpt{Text: "- [x] <!-- -->"}, refs.ExcerptSource{BlockSum: "a-block-sum"})
	for _, row := range []struct {
		name   string
		closes bool
	}{
		{"its client closes the request", true},
		{"its own bound ends it on a live request", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			holder, err := database.Pool.Begin(context.Background())
			if err != nil {
				t.Fatalf("begin the transaction that holds document_block_texts: %v", err)
			}
			testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
			if _, err := holder.Exec(context.Background(), "lock table document_block_texts in access exclusive mode"); err != nil {
				t.Fatalf("hold document_block_texts: %v", err)
			}
			var texts graph.GraphExcerptTextsForTest
			request := aborttest.Serve(t, func(ctx context.Context) error {
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					return err
				}
				defer func() { _ = tx.Rollback(ctx) }()
				texts, err = graph.GraphExcerptBlockTextsForTest(ctx, tx, model.Actor{Kind: "user", ID: "alice"}, []refs.Edge{edge})
				return err
			})
			if row.closes {
				if waiting := storetest.WaitForLockWaiters(t, holder, 1); waiting != 1 {
					t.Fatalf("%d backends wait behind the transaction that holds document_block_texts, want the read's", waiting)
				}
				request.End()
			}
			answered := request.Answer(t, "the excerpts' text read")
			if err := holder.Rollback(context.Background()); err != nil {
				t.Fatalf("let document_block_texts go: %v", err)
			}
			switch {
			case row.closes && (answered == nil || graph.GraphExcerptTextsTimedOutForTest(&texts)):
				t.Errorf("the read its client closed answered unread %t and %v, want its error and nothing marked unread", graph.GraphExcerptTextsTimedOutForTest(&texts), answered)
			case !row.closes && (answered != nil || !graph.GraphExcerptTextsTimedOutForTest(&texts)):
				t.Errorf("the live read past its bound answered unread %t and %v, want its excerpts unread and no error", graph.GraphExcerptTextsTimedOutForTest(&texts), answered)
			}
		})
	}
}

// Each read waits behind a lock while the client closes its socket. The first subscription of a
// server starts the event relay, whose own reads run on past their client, so the live socket's row
// subscribes once before its own read waits.
//
// Control: a live socket's context without its mark (accesslog.EndsWithItsClient in liveSocket)
// closes the connection of the subscription's read, and a check's context without it
// (WhileCallerResolves) closes that of the project read.
func TestASocketsEndKeepsTheConnectionOfItsWaitingRead(t *testing.T) {
	t.Parallel()
	type socket struct {
		database         *store.Store
		table, statement string
		read, leave      func()
	}
	for _, row := range []struct {
		name string
		open func(t *testing.T) socket
	}{
		{"a live socket's subscription", func(t *testing.T) socket {
			rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{LiveSocketClock: clocktest.Held()}, nil)
			client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
			rig.Sockets(t, 1)
			testserver.SubscribeEvents(t, client, "relay", nil)
			return socket{
				database: rig.Database, table: "events", statement: "$2::bigint is null",
				read: func() { testserver.SendEventsSubscribe(t, client, "events", nil) },
				leave: func() {
					if err := client.Conn.Close(); err != nil {
						t.Fatalf("leave the live socket: %v", err)
					}
				},
			}
		}},
		{"a document socket's read of its project", func(t *testing.T) socket {
			opened := time.Now()
			fake := clocktest.New(opened)
			rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{DocumentSocket: true, Clock: fake, CredentialCheck: time.Hour})
			(*api.ServerSocketCheckBoundForTest(rig.Served)) = time.Hour
			server := httptest.NewServer(rig.Handler)
			testcleanup.Add(t, server.Close)
			peer := apitest.OpenRigRoom(t, server, rig.Public.Document, apitest.AsUser(apitest.BrokerTestPerson), apitest.BrokerTestPerson)
			return socket{
				database: rig.Database, table: "artifacts", statement: "with current_viewer as materialized",
				read: func() {
					due := opened.Add(requestkit.RoomReadIntervalForTest)
					apitest.AwaitArmedAt(t, fake, "the socket's first read of its project", due)
					fake.Set(due)
				},
				leave: peer.Close,
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			opened := row.open(t)
			apitest.HoldLock(t, opened.database, "lock table "+opened.table+" in access exclusive mode")
			opened.read()
			waiting := testwait.Until(t, "one read of the socket to wait on "+opened.table, func() ([]int64, bool) {
				pids := backendsOf(t, opened.database, `wait_event_type = 'Lock' and strpos(query, $1) > 0`, opened.statement)
				return pids, len(pids) == 1
			})
			opened.leave()
			type outcome struct{ Kept, Closed bool }
			ended := testwait.Until(t, "the waiting read's connection to go back to the pool or to close", func() (outcome, bool) {
				var got outcome
				for _, conn := range opened.database.Pool.AcquireAllIdle(context.Background()) {
					got.Kept = got.Kept || int64(conn.Conn().PgConn().PID()) == waiting[0]
					conn.Release()
				}
				if err := opened.database.Pool.QueryRow(context.Background(), `select not exists (
					select from pg_stat_activity where datname = current_database() and pid = $1)`, waiting[0]).Scan(&got.Closed); err != nil {
					t.Fatalf("look for the backend of the waiting read: %v", err)
				}
				return got, got.Kept || got.Closed
			})
			if !ended.Kept {
				t.Fatalf("the client left the socket while %s waited, and that read's connection closed, want it kept", row.name)
			}
		})
	}
}

func backendsOf(t *testing.T, database *store.Store, where string, arg any) []int64 {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select pid::bigint from pg_stat_activity
		where datname = current_database() and `+where, arg)
	if err != nil {
		t.Fatalf("read the server's sessions: %v", err)
	}
	pids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("read the server's sessions: %v", err)
	}
	return pids
}

type clientCloseRig struct {
	handler  http.Handler
	database *store.Store
	served   *api.ServerForTest
	logged   *apitest.LogBuffer
	cancels  *heldCancels
}

func newClientCloseRig(t *testing.T, options testserver.TestServerOptions) *clientCloseRig {
	t.Helper()
	logged := &apitest.LogBuffer{}
	options.Logger = slog.New(slog.NewTextHandler(logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
	options.Tracer = heldRequestTrace{}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	return &clientCloseRig{handler: handler, database: database, served: served, logged: logged}
}

func newHeldCancelRig(t *testing.T, options testserver.TestServerOptions) *clientCloseRig {
	t.Helper()
	cancels := &heldCancels{let: make(chan struct{})}
	options.Store = storetest.Reopened(t, storetest.Open(t), cancels.dialThroughHold)
	rig := newClientCloseRig(t, options)
	rig.cancels = cancels
	testcleanup.Add(t, cancels.letGo)
	return rig
}

type heldCancels struct {
	held    atomic.Int64
	dialed  sync.Map
	let     chan struct{}
	letting sync.Once
}

func TestHeldCancelObserverRefusesProtectedAndRemoteFixturesBeforeDial(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		host    string
		mode    string
		allowed bool
	}{
		{name: "local plaintext", host: "127.0.0.1", mode: "disable", allowed: true},
		{name: "remote plaintext", host: "192.0.2.1", mode: "disable"},
		{name: "mixed original hosts", host: "127.0.0.1,192.0.2.1", mode: "disable"},
		{name: "Unix primary with remote fallback", host: "/fixture,192.0.2.1", mode: "disable"},
		{name: "mixed localhost answers", host: "localhost", mode: "disable"},
		{name: "mixed fallback answers", host: "127.0.0.1,localhost", mode: "disable"},
		{name: "require", host: "127.0.0.1", mode: "require"},
		{name: "allow", host: "127.0.0.1", mode: "allow"},
		{name: "prefer", host: "127.0.0.1", mode: "prefer"},
		{name: "verify-ca", host: "127.0.0.1", mode: "verify-ca"},
		{name: "verify-full", host: "127.0.0.1", mode: "verify-full"},
	} {
		t.Run(row.name, func(t *testing.T) {
			config, err := pgxpool.ParseConfig("host=" + row.host + " user=observer sslmode=" + row.mode)
			if err != nil {
				t.Fatal(err)
			}
			config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
			config.ConnConfig.LookupFunc = func(context.Context, string) ([]string, error) {
				return []string{"127.0.0.1", "192.0.2.1"}, nil
			}
			var dials atomic.Int32
			stopped := errors.New("the synthetic fixture dial")
			config.ConnConfig.DialFunc = func(context.Context, string, string) (net.Conn, error) {
				dials.Add(1)
				return nil, stopped
			}
			held := &heldCancels{}
			held.dialThroughHold(config)
			pool, err := pgxpool.NewWithConfig(t.Context(), config)
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()
			conn, err := pool.Acquire(t.Context())
			if conn != nil {
				conn.Release()
			}
			if row.allowed {
				if !errors.Is(err, stopped) || dials.Load() != 1 {
					t.Fatalf("local plaintext fixture: error=%v, dials=%d; want the configured dial", err, dials.Load())
				}
			} else if err == nil || errors.Is(err, stopped) || dials.Load() != 0 {
				t.Fatalf("protected or remote fixture: error=%v, dials=%d; want refusal before dial", err, dials.Load())
			}
		})
	}
}

func TestHeldCancelObserverUsesTheSuppliedPeer(t *testing.T) {
	t.Parallel()
	config, err := pgxpool.ParseConfig("host=127.0.0.1,127.0.0.2 port=5432 user=observer sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	stopped := errors.New("the supplied peer dial")
	var addresses []string
	config.ConnConfig.DialFunc = func(_ context.Context, network, address string) (net.Conn, error) {
		if network != "tcp" {
			t.Errorf("network=%q; want tcp", network)
		}
		addresses = append(addresses, address)
		return nil, stopped
	}
	held := &heldCancels{}
	held.dialThroughHold(config)
	for _, address := range []string{"127.0.0.2:5432", "127.0.0.1:5432"} {
		if _, err := config.ConnConfig.DialFunc(t.Context(), "tcp", address); !errors.Is(err, stopped) {
			t.Fatalf("supplied peer %q: error=%v; want the configured dial", address, err)
		}
	}
	if !slices.Equal(addresses, []string{"127.0.0.2:5432", "127.0.0.1:5432"}) {
		t.Fatalf("supplied peers dialed %v; want the supplied fallback before the primary", addresses)
	}
}

func (c *heldCancels) dialThroughHold(config *pgxpool.Config) {
	dial := testdb.PlaintextObserverDial(&config.ConnConfig.Config)
	config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return &cancelHoldingConn{Conn: conn, cancels: c}, nil
	}
	connected := config.AfterConnect
	config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		c.dialed.Store(conn.PgConn().PID(), conn.PgConn())
		if connected == nil {
			return nil
		}
		return connected(ctx, conn)
	}
}

func (c *heldCancels) cleanedUp(pid uint32) bool {
	conn, dialed := c.dialed.Load(pid)
	if !dialed {
		return false
	}
	select {
	case <-conn.(*pgconn.PgConn).CleanupDone():
		return true
	default:
		return false
	}
}

func (c *heldCancels) letGo() { c.letting.Do(func() { close(c.let) }) }

type cancelHoldingConn struct {
	net.Conn
	cancels *heldCancels
}

func (c *cancelHoldingConn) Write(p []byte) (int, error) {
	if len(p) >= 8 && binary.BigEndian.Uint32(p[0:4]) == uint32(len(p)) && binary.BigEndian.Uint32(p[4:8]) == postgresCancelRequestCode {
		c.cancels.held.Add(1)
		<-c.cancels.let
	}
	return c.Conn.Write(p)
}

func (rig *clientCloseRig) hold(t *testing.T, lock string, args ...any) pgx.Tx {
	t.Helper()
	holder, err := rig.database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the transaction that holds %q: %v", lock, err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(context.Background(), lock, args...); err != nil {
		t.Fatalf("take %q: %v", lock, err)
	}
	return holder
}

func (rig *clientCloseRig) awaitConnectionsAtRest(t *testing.T, held *heldRequest) {
	t.Helper()
	testserver.AwaitBackgroundWrites(t, rig.served)
	testwait.Until(t, "each connection of the closed request to answer a ping from the pool or to end its cleanup, which pgconn does only after the cancel it sends (the backends of those that did neither)", func() ([]uint32, bool) {
		backends := held.backends()
		var answers []uint32
		for _, conn := range rig.database.Pool.AcquireAllIdle(context.Background()) {
			if pid := conn.Conn().PgConn().PID(); slices.Contains(backends, pid) && conn.Conn().Ping(context.Background()) == nil {
				answers = append(answers, pid)
			}
			store.ReleaseAsNew(context.Background(), conn)
		}
		moving := slices.DeleteFunc(backends, func(pid uint32) bool { return slices.Contains(answers, pid) || rig.cancels.cleanedUp(pid) })
		return moving, len(moving) == 0
	})
}

func (rig *clientCloseRig) release(t *testing.T, holder pgx.Tx) {
	t.Helper()
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("release the held lock: %v", err)
	}
}

func (rig *clientCloseRig) send(request *http.Request) (*heldRequest, <-chan *httptest.ResponseRecorder) {
	held := &heldRequest{}
	request = request.WithContext(context.WithValue(request.Context(), closeRigRequestKey{}, held))
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		rig.handler.ServeHTTP(response, request)
		answered <- response
	}()
	return held, answered
}

func (rig *clientCloseRig) requireClosedByItsClient(t *testing.T, lock, method, route string, request func(context.Context) *http.Request, args ...any) *httptest.ResponseRecorder {
	t.Helper()
	holder := rig.hold(t, lock, args...)
	from := rig.logged.Len()
	answer, _ := rig.closeOnceQueued(t, holder, method, route, request, nil)
	rig.release(t, holder)
	requireClosedLine(t, rig.logged.String()[from:], method, route)
	return answer
}

type heldCancelFate int

const (
	takenWithinTheBound heldCancelFate = iota
	heldPastTheBound
)

func (rig *clientCloseRig) requireClosedPastAHeldCancel(t *testing.T, lock, method, route string, request func(context.Context) *http.Request, lockGoes bool, fate heldCancelFate) *httptest.ResponseRecorder {
	t.Helper()
	holder := rig.hold(t, lock)
	from := rig.logged.Len()
	var closed uint32
	answer, held := rig.closeOnceQueued(t, holder, method, route, request, func(backend uint32, answered <-chan *httptest.ResponseRecorder) {
		closed = backend
		testwait.UntilBeforeAnswer(t, "the server's cancel of the closed statement reached its hold", method+" "+route, answered, func() (int64, bool) {
			held := rig.cancels.held.Load()
			return held, held > 0
		})
		if lockGoes {
			rig.release(t, holder)
		}
		testwait.Until(t, fmt.Sprintf("backend %d, whose statement the client closed, to leave active", backend), func() (string, bool) {
			var state string
			if err := rig.database.Pool.QueryRow(context.Background(), `
				select coalesce((select state from pg_stat_activity where pid = $1 and datname = current_database()), '')`,
				backend).Scan(&state); err != nil {
				t.Fatalf("read the state of backend %d: %v", backend, err)
			}
			held := rig.cancels.held.Load()
			return fmt.Sprintf("%q with %d cancels held", state, held), state != "active" || held > 1
		})
		if fate == heldPastTheBound {
			testwait.Span(t, store.AbortedStatementBound+100*time.Millisecond, "the hold ignores the cancel's own deadline, so nothing the test reads shows the abort bound passing while the cancel is held")
		}
		rig.cancels.letGo()
	})
	if !lockGoes {
		rig.release(t, holder)
	}
	if held := rig.cancels.held.Load(); held != 1 {
		t.Errorf("%s %s, closed by its client mid-statement, held %d of the server's cancels, want 1", method, route, held)
	}
	rig.awaitConnectionsAtRest(t, held)
	if held := rig.cancels.held.Load(); held != 1 {
		t.Errorf("%s %s, closed by its client mid-statement, had sent %d cancels once its connections were at rest, want only the server's one: a later write on the connection it did not keep sent another", method, route, held)
	}
	present := func() bool {
		var present bool
		if err := rig.database.Pool.QueryRow(context.Background(), `select exists (select from pg_stat_activity where pid = $1)`, closed).Scan(&present); err != nil {
			t.Fatalf("read backend %d: %v", closed, err)
		}
		return present
	}
	refused, why := context.Canceled, "the ended request refused"
	if fate == heldPastTheBound {
		refused, why = pgconn.ErrConnClosed, "the closed connection refused"
		testwait.Until(t, fmt.Sprintf("backend %d, whose connection the abort did not keep, to leave pg_stat_activity", closed), func() (bool, bool) {
			here := present()
			return here, !here
		})
	} else if !present() {
		t.Errorf("backend %d has left after its request's answer, want its connection kept: its statement ended and the server took its cancel within the bound", closed)
	}
	requireClosedLine(t, rig.logged.String()[from:], method, route)
	if lockGoes {
		for _, err := range held.endedWith() {
			if !errors.Is(err, refused) {
				t.Errorf("a statement of the request whose statement finished during its cancel's flight ended with %v, want none to fail but a later one that %s (%v)", err, why, refused)
			}
		}
		wantBytes := fmt.Sprintf(" bytes=%d ", answer.Body.Len())
		for _, line := range accesslogtest.Lines(rig.logged.String()[from:]) {
			if strings.Contains(line, " method="+method+" ") && strings.Contains(line, " route="+route+" ") && !strings.Contains(line, wantBytes) {
				t.Errorf("the closed request's line %q does not count its %d response bytes", line, answer.Body.Len())
			}
		}
	}
	return answer
}

func (rig *clientCloseRig) closeOnceQueued(t *testing.T, holder pgx.Tx, method, route string, request func(context.Context) *http.Request, closed func(backend uint32, answered <-chan *httptest.ResponseRecorder)) (*httptest.ResponseRecorder, *heldRequest) {
	t.Helper()
	client, closeClient := context.WithCancel(context.Background())
	defer closeClient()
	held, answered := rig.send(request(client))
	queued := queuedRequestBackend(t, holder, method, route, held, answered)
	closeClient()
	if closed != nil {
		closed(queued, answered)
	}
	return testwait.Receive(t, "the request its client closed to answer", answered), held
}

func queuedRequestBackend(t *testing.T, holder pgx.Tx, method, route string, held *heldRequest, answered <-chan *httptest.ResponseRecorder) uint32 {
	t.Helper()
	var queued uint32
	testwait.Until(t, "a statement of the request to queue behind the held lock", func() (string, bool) {
		select {
		case early := <-answered:
			t.Fatalf("%s %s answered %d before a statement of it queued behind the held lock: %s", method, route, early.Code, early.Body.String())
		default:
		}
		backends := held.backends()
		for _, pid := range backends {
			behind, err := storetest.QueuedBehind(context.Background(), holder, pid)
			if err != nil {
				t.Fatal(err)
			}
			if behind {
				queued = pid
				return fmt.Sprintf("backend %d queued", pid), true
			}
		}
		return fmt.Sprintf("none of the request's backends %v queued", backends), false
	})
	return queued
}

func requireClosedLine(t *testing.T, written, method, route string) {
	t.Helper()
	requireRouteStatus(t, written, method, route, accesslog.StatusClientClosed)
	if faults := apitest.ErrorLinesIn(written); len(faults) != 0 {
		t.Errorf("%s %s, closed by its client mid-statement, wrote level=ERROR lines:\n%s", method, route, strings.Join(faults, "\n"))
	}
}

func (rig *clientCloseRig) requireOwnBound(t *testing.T, lock, method, route string, request func(context.Context) *http.Request, status int, args ...any) *httptest.ResponseRecorder {
	t.Helper()
	holder := rig.hold(t, lock, args...)
	from := rig.logged.Len()
	_, answered := rig.send(request(t.Context()))
	answer := testwait.Receive(t, "the live request past its bound to answer", answered)
	rig.release(t, holder)
	if answer.Code != status {
		t.Errorf("%s %s past its bound answered %d %s, want %d", method, route, answer.Code, answer.Body.String(), status)
	}
	requireRouteStatus(t, rig.logged.String()[from:], method, route, status)
	return answer
}

func requireRouteStatus(t *testing.T, written, method, route string, status int) {
	t.Helper()
	var named []string
	for _, line := range accesslogtest.Lines(written) {
		if strings.Contains(line, " method="+method+" ") && strings.Contains(line, " route="+route+" ") {
			named = append(named, line)
		}
	}
	if len(named) != 1 || !strings.Contains(named[0], fmt.Sprintf(" status=%d ", status)) {
		t.Errorf("the access lines of %s %s are %q, want one with status=%d", method, route, named, status)
	}
}

func requireAnsweredInternalError(t *testing.T, answer *httptest.ResponseRecorder) {
	t.Helper()
	if code, _ := testserver.RefusalOf(t, answer); answer.Code != http.StatusInternalServerError || code != apicode.InternalError.V1Name() {
		t.Errorf("the request its client closed was answered %d %s, want the 500 %s it met", answer.Code, answer.Body.String(), apicode.InternalError.V1Name())
	}
}

type closeRigRequestKey struct{}

type heldRequest struct {
	mu    sync.Mutex
	pids  []uint32
	ended []error
}

func (h *heldRequest) ran(pid uint32) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !slices.Contains(h.pids, pid) {
		h.pids = append(h.pids, pid)
	}
}

func (h *heldRequest) end(err error) {
	if err == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ended = append(h.ended, err)
}

func (h *heldRequest) backends() []uint32 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.pids)
}

func (h *heldRequest) endedWith() []error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.ended)
}

type heldRequestTrace struct{}

func heldRequestOf(ctx context.Context) *heldRequest {
	held, _ := ctx.Value(closeRigRequestKey{}).(*heldRequest)
	return held
}

func (heldRequestTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	if held := heldRequestOf(ctx); held != nil {
		held.ran(conn.PgConn().PID())
	}
	return ctx
}

func (heldRequestTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if held := heldRequestOf(ctx); held != nil {
		held.end(data.Err)
	}
}

func (heldRequestTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	if held := heldRequestOf(ctx); held != nil {
		held.ran(conn.PgConn().PID())
	}
	return ctx
}

func (heldRequestTrace) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	if held := heldRequestOf(ctx); held != nil {
		held.end(data.Err)
	}
}

func (heldRequestTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}
