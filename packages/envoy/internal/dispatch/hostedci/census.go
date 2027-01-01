package hostedci

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Check refuses a census registration that breaks the census contract with an *InputError: version
// 1, a lower-case owner/name repository, a workflow file under .github/workflows/, the branch main
// and the event workflow_dispatch.
func (r CensusRequest) Check() error {
	switch {
	case r.Version != 1:
		return &InputError{Reason: "version must be 1"}
	case !repositoryForm.MatchString(r.Scope.Repository):
		return &InputError{Reason: "scope.repository must be a lower-case owner/name"}
	case !workflowForm(r.Scope.Workflow):
		return &InputError{Reason: "scope.workflow must be a file under .github/workflows/"}
	case r.Scope.Branch != "main":
		return &InputError{Reason: "scope.branch must be main"}
	case r.Scope.Event != "workflow_dispatch":
		return &InputError{Reason: "scope.event must be workflow_dispatch"}
	}
	return nil
}

func newID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", fmt.Errorf("hostedci: draw an id: %w", err)
	}
	return hex.EncodeToString(id[:]), nil
}

// requestIDForm is the form of a census request's id, which the job that opens it draws: 128
// random bits as 32 lower-case hex digits.
var requestIDForm = regexp.MustCompile(`^[0-9a-f]{32}$`)

// Register records caller's census request id for request's scope, which its grant must count
// (else ErrScopeRefused), and says whether this call recorded it. id is the job's own: 32
// lower-case hex digits, else an *InputError. The same id again records nothing: it is caller's
// request of the same scope, an *InputError for another scope, or ErrRequestNotFound where another
// identity holds it.
func Register(ctx context.Context, db DB, caller Caller, id string, request CensusRequest, now time.Time) (bool, error) {
	if err := checkCensusCall(caller, id, request); err != nil {
		return false, err
	}
	scope := request.Scope
	// In a transaction of its own, not a statement the pool commits by itself, so a check the caller
	// puts before a write and before its commit (store.WithBeforeWrite) judges this one.
	tx, err := db.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("hostedci: begin the census request: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `insert into hosted_ci_census_requests (id, repo, workflow, branch, event, grant_name, principal,
		caller_repository_id, caller_run_id, caller_run_attempt, registered_at) values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		on conflict (id) do nothing`,
		id, scope.Repository, scope.Workflow, scope.Branch, scope.Event, caller.Grant.Name, caller.Grant.Principal,
		caller.RepositoryID, caller.RunID, caller.RunAttempt, now)
	if err != nil {
		return false, fmt.Errorf("hostedci: record the census request: %w", err)
	}
	if tag.RowsAffected() == 0 {
		held, found, err := readCensusRequest(ctx, tx, id, false)
		if err != nil {
			return false, err
		}
		if !found || !held.registeredBy(caller) {
			return false, ErrRequestNotFound
		}
		if held.scope != scope {
			return false, &InputError{Reason: "the census request id names this job's request of another scope"}
		}
		return false, nil
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("hostedci: commit the census request: %w", err)
	}
	return true, nil
}

// checkCensusCall refuses a census call that breaks the census contract, or whose id is not 32
// lower-case hex digits, with an *InputError, and one of a scope caller's grant does not count with
// ErrScopeRefused. It reads nothing.
func checkCensusCall(caller Caller, id string, request CensusRequest) error {
	if err := request.Check(); err != nil {
		return err
	}
	if !requestIDForm.MatchString(id) {
		return &InputError{Reason: "the census request id must be 32 lower-case hex digits"}
	}
	if !caller.Grant.CountsScope(request.Scope.Repository, request.Scope.Workflow) {
		return ErrScopeRefused
	}
	return nil
}

// Put is the census call of caller under its request id. Without a receipt (absent or null) it
// opens the request (Register) and answers its state (ReadRequest), which may elect it producer; the
// same call again opens nothing and answers the state again. With a receipt it publishes that
// receipt for the census the request is bound to (PublishReceipt), as the producer: after the checks
// of Register, ErrRequestNotFound where caller holds no request of this id, an *InputError where it
// holds one of another scope, and ErrNotProducer where the request is bound to no census yet; it then
// answers the state, complete. created says that this call recorded the request or the receipt.
func Put(ctx context.Context, db DB, caller Caller, id string, request CensusRequest, now time.Time) (Answer, bool, error) {
	if receipt := bytes.TrimSpace(request.Receipt); len(receipt) == 0 || bytes.Equal(receipt, []byte("null")) {
		created, err := Register(ctx, db, caller, id, request, now)
		if err != nil {
			return Answer{}, false, err
		}
		answer, err := ReadRequest(ctx, db, caller, id, now)
		return answer, created, err
	}
	if err := checkCensusCall(caller, id, request); err != nil {
		return Answer{}, false, err
	}
	held, found, err := readCensusRequest(ctx, db, id, false)
	if err != nil {
		return Answer{}, false, err
	}
	switch {
	case !found || !held.registeredBy(caller):
		return Answer{}, false, ErrRequestNotFound
	case held.scope != request.Scope:
		return Answer{}, false, &InputError{Reason: "the census request id names this job's request of another scope"}
	case held.censusID == nil:
		return Answer{}, false, ErrNotProducer
	}
	created, err := PublishReceipt(ctx, db, caller, *held.censusID, id, request.Receipt, now)
	if err != nil {
		return Answer{}, false, err
	}
	answer, err := ReadRequest(ctx, db, caller, id, now)
	return answer, created, err
}

type censusRequestRow struct {
	scope               Scope
	grant, repositoryID string
	runID, runAttempt   string
	registeredAt        time.Time
	censusID            *string
}

func (r censusRequestRow) registeredBy(caller Caller) bool {
	return r.grant == caller.Grant.Name && r.repositoryID == caller.RepositoryID && r.runID == caller.RunID && r.runAttempt == caller.RunAttempt
}

func readCensusRequest(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, id string, lock bool) (censusRequestRow, bool, error) {
	query := `select repo, workflow, branch, event, grant_name, caller_repository_id, caller_run_id, caller_run_attempt, registered_at, census_id
		from hosted_ci_census_requests where id = $1`
	if lock {
		query += ` for update`
	}
	var row censusRequestRow
	err := q.QueryRow(ctx, query, id).Scan(&row.scope.Repository, &row.scope.Workflow, &row.scope.Branch, &row.scope.Event,
		&row.grant, &row.repositoryID, &row.runID, &row.runAttempt, &row.registeredAt, &row.censusID)
	if errors.Is(err, pgx.ErrNoRows) {
		return censusRequestRow{}, false, nil
	}
	if err != nil {
		return censusRequestRow{}, false, fmt.Errorf("hostedci: read the census request: %w", err)
	}
	return row, true, nil
}

type censusRow struct {
	scope             Scope
	producerRequestID string
	deadline          time.Time
	receipt           []byte
	receiptSHA256     *string
	publishedAt       *time.Time
}

func readCensus(ctx context.Context, tx pgx.Tx, id string, lock bool) (censusRow, bool, error) {
	query := `select repo, workflow, branch, event, producer_request_id, deadline_at, receipt, receipt_sha256, published_at
		from hosted_ci_censuses where id = $1`
	if lock {
		query += ` for update`
	}
	var row censusRow
	err := tx.QueryRow(ctx, query, id).Scan(&row.scope.Repository, &row.scope.Workflow, &row.scope.Branch, &row.scope.Event,
		&row.producerRequestID, &row.deadline, &row.receipt, &row.receiptSHA256, &row.publishedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return censusRow{}, false, nil
	}
	if err != nil {
		return censusRow{}, false, fmt.Errorf("hostedci: read the census: %w", err)
	}
	return row, true, nil
}

func censusMembers(ctx context.Context, tx pgx.Tx, censusID string) ([]string, error) {
	rows, err := tx.Query(ctx, `select id from hosted_ci_census_requests where census_id = $1 order by registered_at, id`, censusID)
	if err != nil {
		return nil, fmt.Errorf("hostedci: read the census's members: %w", err)
	}
	members, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("hostedci: read the census's members: %w", err)
	}
	return members, nil
}

func lockScope(ctx context.Context, tx pgx.Tx, scope Scope) error {
	key := scope.Repository + "\n" + scope.Workflow + "\n" + scope.Branch + "\n" + scope.Event
	if err := store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtextextended('hosted-ci-census:' || $1, 0))`, key); err != nil {
		return fmt.Errorf("hostedci: lock the census scope: %w", err)
	}
	return nil
}

// ReadRequest answers the read of caller's census request requestID (ErrRequestNotFound for any
// other identity): complete with the receipt once its census published one; unavailable expired
// once its census's deadline passed unpublished; produce, with the census and its members in the
// order they registered, for the producer of an open census; pending for another member of it. An
// unbound request older than CensusWindow is unavailable stale_registration. An unbound request
// whose scope has an open census is pending on it; else the read elects it: in one transaction,
// under the scope's lock, it makes a census with the deadline CensusWindow from now, binds every
// unbound request of the scope registered in the last CensusWindow, makes this request its
// producer, and commits before it answers produce, so the membership is fixed before the producer
// lists anything.
func ReadRequest(ctx context.Context, db DB, caller Caller, requestID string, now time.Time) (Answer, error) {
	first, found, err := readCensusRequest(ctx, db, requestID, false)
	if err != nil {
		return Answer{}, err
	}
	if !found || !first.registeredBy(caller) {
		return Answer{}, ErrRequestNotFound
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return Answer{}, fmt.Errorf("hostedci: begin the census read: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockScope(ctx, tx, first.scope); err != nil {
		return Answer{}, err
	}
	request, found, err := readCensusRequest(ctx, tx, requestID, true)
	if err != nil {
		return Answer{}, err
	}
	if !found {
		return Answer{}, ErrRequestNotFound
	}
	if request.censusID != nil {
		return boundAnswer(ctx, tx, requestID, *request.censusID, now)
	}
	if now.Sub(request.registeredAt) > CensusWindow {
		return Answer{State: StateUnavailable, Reason: ReasonStaleRegistration}, nil
	}
	var open string
	err = tx.QueryRow(ctx, `select id from hosted_ci_censuses where repo = $1 and workflow = $2 and branch = $3 and event = $4
		and published_at is null and deadline_at > $5 order by deadline_at desc limit 1`,
		request.scope.Repository, request.scope.Workflow, request.scope.Branch, request.scope.Event, now).Scan(&open)
	if err == nil {
		return Answer{State: StatePending, CensusID: open}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Answer{}, fmt.Errorf("hostedci: read the scope's open census: %w", err)
	}
	censusID, err := newID()
	if err != nil {
		return Answer{}, err
	}
	if _, err := tx.Exec(ctx, `insert into hosted_ci_censuses (id, repo, workflow, branch, event, producer_request_id, created_at, deadline_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8)`, censusID, request.scope.Repository, request.scope.Workflow, request.scope.Branch,
		request.scope.Event, requestID, now, now.Add(CensusWindow)); err != nil {
		return Answer{}, fmt.Errorf("hostedci: make the census: %w", err)
	}
	if _, err := tx.Exec(ctx, `update hosted_ci_census_requests set census_id = $1
		where repo = $2 and workflow = $3 and branch = $4 and event = $5 and census_id is null and registered_at >= $6`,
		censusID, request.scope.Repository, request.scope.Workflow, request.scope.Branch, request.scope.Event, now.Add(-CensusWindow)); err != nil {
		return Answer{}, fmt.Errorf("hostedci: bind the census's members: %w", err)
	}
	members, err := censusMembers(ctx, tx, censusID)
	if err != nil {
		return Answer{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Answer{}, fmt.Errorf("hostedci: commit the census: %w", err)
	}
	return Answer{State: StateProduce, CensusID: censusID, RequestIDs: members}, nil
}

func boundAnswer(ctx context.Context, tx pgx.Tx, requestID, censusID string, now time.Time) (Answer, error) {
	census, found, err := readCensus(ctx, tx, censusID, false)
	if err != nil {
		return Answer{}, err
	}
	if !found {
		return Answer{}, fmt.Errorf("hostedci: the census %s of a bound request is gone", censusID)
	}
	switch {
	case census.publishedAt != nil:
		return Answer{State: StateComplete, CensusID: censusID, Receipt: json.RawMessage(census.receipt)}, nil
	case !now.Before(census.deadline):
		return Answer{State: StateUnavailable, CensusID: censusID, Reason: ReasonExpired}, nil
	case census.producerRequestID == requestID:
		members, err := censusMembers(ctx, tx, censusID)
		if err != nil {
			return Answer{}, err
		}
		return Answer{State: StateProduce, CensusID: censusID, RequestIDs: members}, nil
	}
	return Answer{State: StatePending, CensusID: censusID}, nil
}

// PublishReceipt publishes body as the receipt of the census censusID, sent by caller under the
// census's producer request requestID. In order: ErrCensusNotFound for no such census;
// ErrNotProducer unless requestID is the census's producer and caller the identity that registered
// it; once published, no error and created false for a body whose canonical form has the published
// receipt's sum, else ErrReceiptConflict; ErrCensusExpired past the deadline; a *ReceiptError for a
// body that breaks the census contract; else it stores the canonical form and answers created.
func PublishReceipt(ctx context.Context, db DB, caller Caller, censusID, requestID string, body []byte, now time.Time) (bool, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("hostedci: begin the publication: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	census, found, err := readCensus(ctx, tx, censusID, true)
	if err != nil {
		return false, err
	}
	if !found {
		return false, ErrCensusNotFound
	}
	if census.producerRequestID != requestID {
		return false, ErrNotProducer
	}
	producer, found, err := readCensusRequest(ctx, tx, requestID, false)
	if err != nil {
		return false, err
	}
	if !found || !producer.registeredBy(caller) {
		return false, ErrNotProducer
	}
	canonical, sum, err := CanonicalReceipt(body)
	if err != nil {
		return false, err
	}
	if census.publishedAt != nil {
		if census.receiptSHA256 != nil && *census.receiptSHA256 == sum {
			return false, nil
		}
		return false, ErrReceiptConflict
	}
	if !now.Before(census.deadline) {
		return false, ErrCensusExpired
	}
	members, err := censusMembers(ctx, tx, censusID)
	if err != nil {
		return false, err
	}
	if err := ValidateReceipt(body, Census{ID: censusID, Scope: census.scope}, members); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `update hosted_ci_censuses set receipt = $2::jsonb, receipt_sha256 = $3, published_at = $4 where id = $1`,
		censusID, string(canonical), sum, now); err != nil {
		return false, fmt.Errorf("hostedci: store the receipt: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("hostedci: commit the receipt: %w", err)
	}
	return true, nil
}
