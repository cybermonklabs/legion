package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestProjectDocumentUploadTakesItsOwnerRowBeforeTheRoomLock(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	// The document's service runs on a fake clock nothing moves, so no settlement takes the owner
	// lock or the room behind the test's own holds.
	handler, database, _ := newTestServer(t, testServerOptions{documentClock: clocktest.New(time.Now())})
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "LOCK", "name": "Lock order",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	document := createProjectDocument(t, handler, "LOCK", "Notes", "# Notes\n")
	base := uploadBase(t, handler, document.ID)

	settling, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the settlement-shaped transaction: %v", err)
	}
	defer settling.Rollback(context.Background())
	if err := store.LockOwner(ctx, settling, store.ArtifactOwner(document.ID)); err != nil {
		t.Fatalf("hold the document owner: %v", err)
	}

	uploaded := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		uploaded <- dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/LOCK/artifacts", map[string]any{
			"name": "Notes", "content": "# Notes\n\nsecond\n", "precondition": base,
		}, "alice")
	}()
	waitForDatabaseLocks(t, settling, 1)

	if _, err := settling.Exec(ctx, `select pg_advisory_xact_lock(hashtext($1))`, document.ID); err != nil {
		t.Fatalf("take the room lock behind the upload: %v", err)
	}
	if err := settling.Rollback(context.Background()); err != nil {
		t.Fatalf("release the document owner: %v", err)
	}

	response := testwait.Receive(t, "the upload to answer once the owner lock and the room lock are let go", uploaded)
	if response.Code != http.StatusCreated {
		t.Fatalf("upload: status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestAnUploadOfACopyAndAnAnswerToItsSourceBothTakeTheCopysPendingRowBeforeTheirEvents(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	logs, logger := serverLog()
	// Every settlement runs where a wait below moves documents, the document service's clock, and
	// nowhere else: none runs during the race between the upload and the answer.
	documents := clocktest.New(time.Now())
	handler, database, _ := newTestServer(t, testServerOptions{documentClock: documents, logger: logger})
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "COPY", "name": "Copies",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	block := ":::ask{#shared urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n"
	source := createProjectDocument(t, handler, "COPY", "Source", "Context\n\n"+block)
	// The source's settlement indexes its block as an ask, which then shows in alice's Inbox, open
	// and asking the block's question.
	indexed := awaitSettledOn(t, "alice's Inbox to list the ask of the source's block shared (the block ids it lists)", func() (blockAsks, bool) {
		listed := inboxBlockAsks(t, handler)
		_, shared := listed["shared"]
		return listed, shared
	}, documents)
	indexed.requireOpen(t, source.ID, "shared", "Which region?")
	var ask string
	if err := database.Pool.QueryRow(ctx, `select id::text from asks where block_artifact_id = $1`, source.ID).Scan(&ask); err != nil {
		t.Fatalf("read the source ask: %v", err)
	}
	copied := createProjectDocument(t, handler, "COPY", "Copy", "Kept\n\n"+block)
	awaitCopyShows(t, ctx, handler, database, documents, copied.ID, `state="open" copied_from="`+ask+`"`)

	const holdUpload, holdAnswer = int64(4815162343), int64(4815162344)
	for _, statement := range []string{
		`create function dispatch_test_hold() returns trigger language plpgsql as $$
		begin
			perform pg_advisory_xact_lock(tg_argv[0]::bigint);
			return new;
		end;
		$$`,
		fmt.Sprintf(`create trigger dispatch_test_hold_upload before insert on artifact_versions for each row
			when (new.artifact_id = '%s') execute function dispatch_test_hold('%d')`, copied.ID, holdUpload),
		fmt.Sprintf(`create trigger dispatch_test_hold_answer before update on asks for each row
			when (new.id = '%s' and new.state = 'answered') execute function dispatch_test_hold('%d')`, ask, holdAnswer),
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("hold the upload and the answer before their events: %v", err)
		}
	}
	hold := func(key int64) pgx.Tx {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin a hold: %v", err)
		}
		testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, key); err != nil {
			t.Fatalf("take a hold: %v", err)
		}
		return tx
	}
	release := func(tx pgx.Tx) {
		t.Helper()
		if err := tx.Rollback(ctx); err != nil {
			t.Fatalf("release a hold: %v", err)
		}
	}
	copyBase := uploadBase(t, handler, copied.ID)
	uploadHold, answerHold := hold(holdUpload), hold(holdAnswer)
	const markingCopy, writingAnswer = "%insert into doc_settlements_pending%", "%update asks set state%"

	upload := startRequest(func() *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/COPY/artifacts", map[string]any{
			"name": "Copy", "content": "Kept again\n\n" + block, "precondition": copyBase,
		}, "alice")
	})
	awaitLockWaits(t, ctx, database, "the upload to wait between its document write and its event", func(waiting func(string) int) bool {
		return upload.finished() || waiting("%insert into artifact_versions%") > 0
	})
	if upload.finished() {
		t.Fatalf("the upload finished before its event could be held: %s", upload)
	}
	answer := startRequest(func() *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{
			"text": "eu-west-1",
		}, "alice")
	})
	awaitLockWaits(t, ctx, database, "the answer to reach the copy's pending row", func(waiting func(string) int) bool {
		return answer.finished() || waiting(markingCopy)+waiting(writingAnswer) > 0
	})
	release(uploadHold)
	awaitLockWaits(t, ctx, database, "the upload to finish or wait on the copy's pending row", func(waiting func(string) int) bool {
		return upload.finished() || (waiting(markingCopy) > 0 && waiting(writingAnswer) > 0)
	})
	release(answerHold)
	// Both finish once both holds are let go. The wait reads again as each request's done closes,
	// the upload's first, and its give-up prints each request as it stood then.
	testwait.UntilChanged(t, "the upload and the answer both to finish once both holds are let go (the upload, then the answer)", func() (string, bool, <-chan struct{}) {
		next := upload.done
		if upload.finished() {
			next = answer.done
		}
		return fmt.Sprintf("upload: %s; answer: %s", upload, answer), upload.finished() && answer.finished(), next
	})
	if upload.response.Code != http.StatusCreated || answer.response.Code != http.StatusOK {
		t.Fatalf("upload: %s\nanswer: %s\nwant 201 and 200; the server logged:\n%s", upload, answer, logs.Lines("API handler failed"))
	}
	awaitCopyShows(t, ctx, handler, database, documents, copied.ID, `state="answered" answered_by="alice"`)
}

type pendingRequest struct {
	done     chan struct{}
	response *httptest.ResponseRecorder
}

func startRequest(send func() *httptest.ResponseRecorder) *pendingRequest {
	request := &pendingRequest{done: make(chan struct{})}
	go func() {
		request.response = send()
		close(request.done)
	}()
	return request
}

func (r *pendingRequest) finished() bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

func (r *pendingRequest) String() string {
	if !r.finished() {
		return "still running"
	}
	return fmt.Sprintf("status=%d body=%s", r.response.Code, strings.TrimSpace(r.response.Body.String()))
}

func awaitLockWaits(t *testing.T, ctx context.Context, database *store.Store, what string, reached func(waiting func(like string) int) bool) {
	t.Helper()
	testwait.Until(t, what, func() ([]string, bool) {
		var counts []string
		waiting := func(like string) int {
			count, err := storetest.CountLockWaits(ctx, database, like)
			if err != nil {
				t.Fatal(err)
			}
			counts = append(counts, fmt.Sprintf("%d waiting on %s", count, like))
			return count
		}
		held := reached(waiting)
		return counts, held
	})
}

func awaitCopyShows(t *testing.T, ctx context.Context, handler http.Handler, database *store.Store, documents *clocktest.Fake, copy, want string) {
	t.Helper()
	awaitSettledOn(t, fmt.Sprintf("the copy's text to hold %s with nothing owed (owed, then the text)", want), func() (string, bool) {
		var pending int
		if err := database.Pool.QueryRow(ctx, `select count(*) from doc_settlements_pending`).Scan(&pending); err != nil {
			t.Fatalf("count the owed settlements: %v", err)
		}
		text := agentText(t, handler, copy)
		return fmt.Sprintf("%d owed:\n%s", pending, text), strings.Contains(text, want) && pending == 0
	}, documents)
}

// inboxBlockAsks reads alice's Inbox once and answers every ask it lists that stands on a block,
// keyed by the block's id: the reading of a wait that moves the document clock until the blocks
// it names are listed. Where two asks stand on blocks of one id, it keeps the first the Inbox
// lists.
func inboxBlockAsks(t *testing.T, handler http.Handler) blockAsks {
	t.Helper()
	inbox := dispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, "alice")
	if inbox.Code != http.StatusOK {
		t.Fatalf("read alice's Inbox: status=%d body=%s", inbox.Code, inbox.Body.String())
	}
	listed := blockAsks{}
	for _, ask := range decodeBody[[]model.Ask](t, inbox) {
		if ask.BlockID == nil {
			continue
		}
		if _, kept := listed[*ask.BlockID]; !kept {
			listed[*ask.BlockID] = ask
		}
	}
	return listed
}

// blockAsks is what inboxBlockAsks read: each ask the Inbox lists that stands on a block, by the
// block's id. A wait's give-up prints it as the block ids it holds, sorted.
type blockAsks map[string]model.Ask

func (asks blockAsks) String() string {
	return fmt.Sprint(slices.Sorted(maps.Keys(asks)))
}

// requireOpen fails the test unless the ask asks holds on block blockID is open, stands on
// artifactID and asks question, printing that ask.
func (asks blockAsks) requireOpen(t *testing.T, artifactID, blockID, question string) {
	t.Helper()
	ask := asks[blockID]
	if ask.Question != question || ask.State != "open" || ask.BlockArtifact == nil || ask.BlockArtifact.ID != artifactID {
		t.Fatalf("the Inbox's ask on block %q = %#v, want it open on %s asking %q", blockID, ask, artifactID, question)
	}
}

func TestProjectDocumentUploadOwnerLockLeavesTheForeignKeyFree(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	// The document's service runs on a fake clock nothing moves, so no settlement takes the owner
	// lock or the room behind the test's own holds.
	handler, database, _ := newTestServer(t, testServerOptions{documentClock: clocktest.New(time.Now())})
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "LEVEL", "name": "Lock level",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	document := createProjectDocument(t, handler, "LEVEL", "Notes", "# Notes\n")
	base := uploadBase(t, handler, document.ID)

	appending, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the durable writer: %v", err)
	}
	defer appending.Rollback(context.Background())
	if _, err := appending.Exec(ctx, `select pg_advisory_xact_lock(hashtext($1))`, document.ID); err != nil {
		t.Fatalf("hold the document room lock: %v", err)
	}

	uploaded := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		uploaded <- dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/LEVEL/artifacts", map[string]any{
			"name": "Notes", "content": "# Notes\n\nsecond\n", "precondition": base,
		}, "alice")
	}()
	waitForDatabaseLocks(t, appending, 1)

	if _, err := appending.Exec(ctx, `
		insert into doc_updates (artifact_id, version, update, content_changed)
		values ($1, (select coalesce(max(version), 0) + 1 from doc_updates where artifact_id = $1), $2, true)
	`, document.ID, []byte{0}); err != nil {
		t.Fatalf("append while the upload holds the document owner: %v", err)
	}
	if err := appending.Rollback(context.Background()); err != nil {
		t.Fatalf("release the room lock: %v", err)
	}

	response := testwait.Receive(t, "the upload to answer once the room lock is let go", uploaded)
	if response.Code != http.StatusCreated {
		t.Fatalf("upload: status=%d body=%s", response.Code, response.Body.String())
	}
}
