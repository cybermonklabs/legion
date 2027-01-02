package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ApplyReceipt is the Apply a recorder proved before it posted: the origin repository's GitHub id,
// its run and attempt, the record key of that Apply, and the digest of the archive the verifier
// read. With the destination repository and program it is the durable key of one deploy row.
// Adopts, where it is set, is the deploys row that the verifier's protected evidence ties to this
// exact Apply and destination, which the receipt claims instead of inserting a row.
type ApplyReceipt struct {
	OriginRepositoryID int64  `json:"origin_repository_id"`
	RunID              int64  `json:"run_id"`
	RunAttempt         int64  `json:"run_attempt"`
	RecordKey          string `json:"record_key"`
	ArchiveDigest      string `json:"archive_digest"`
	Adopts             *int64 `json:"adopts,omitempty"`
}

// ReceiptStatus says whether this request stored the row or found it stored.
type ReceiptStatus string

const (
	ReceiptStored       ReceiptStatus = "stored"
	ReceiptAlreadyStore ReceiptStatus = "already_stored"
)

// OrderOutcome is what the write observed about the pair's current build.
type OrderOutcome string

const (
	// OrderCurrent is a completion later than the incumbent's: the row is current.
	OrderCurrent OrderOutcome = "current"
	// OrderSuperseded is a completion earlier than a receipt-backed incumbent's.
	OrderSuperseded OrderOutcome = "superseded"
	// OrderSameClock is a completion equal to a receipt-backed incumbent's.
	OrderSameClock OrderOutcome = "same_clock"
	// OrderUnresolved is a completion that no proved Apply completion can be compared with: an
	// incumbent with no receipt, or a post with no receipt at a pair that holds one.
	OrderUnresolved OrderOutcome = "order_unresolved"
)

// StoredReceipt is the answer of a receipt write: the durable row, whether this request stored it,
// and the order the write observed.
type StoredReceipt struct {
	Deploy  model.Deploy
	Receipt ApplyReceipt
	Status  ReceiptStatus
	Outcome OrderOutcome
}

// DeployReceiptConflict is the same durable key with different immutable facts: another commit,
// completion, url or archive digest than the stored row's.
type DeployReceiptConflict struct {
	Stored model.Deploy
	Field  string
}

func (e *DeployReceiptConflict) Error() string {
	return fmt.Sprintf("the stored receipt of this Apply names another %s: deploy %d", e.Field, e.Stored.ID)
}

// DeployAdoptionRefused is a receipt whose adopts names a row the evidence cannot claim.
type DeployAdoptionRefused struct {
	Deploy int64
	Reason string
}

func (e *DeployAdoptionRefused) Error() string {
	return fmt.Sprintf("deploy %d cannot be adopted: %s", e.Deploy, e.Reason)
}

// ErrDeployReceiptsNotAdmitted refuses a receipt while the servers still read the greatest
// (deployed_at, id) of a pair as its current build: before the switch a stored receipt would hold
// no selection anybody reads (SwitchDeployPointer).
var ErrDeployReceiptsNotAdmitted = errors.New("this server does not admit Apply receipts yet")

const receiptColumns = `receipt_repository_id, receipt_run_id, receipt_run_attempt, record_key, archive_digest`

const receiptKeyIs = `repo = $5 and program = $6 and receipt_repository_id = $1 and receipt_run_id = $2
	and receipt_run_attempt = $3 and record_key = $4`

// RecordReceiptDeploy stores one deploy row for one Apply and destination, keeps the pair's current
// pointer and appends the events of the write, in one transaction under the pair's writer lock.
// A key that is stored answers its own row with no second row and no event. A completion later than
// the incumbent's promotes the row and owes fan-out; any other outcome stores history alone.
func RecordReceiptDeploy(ctx context.Context, pool *store.Pool, broker *events.Broker,
	deploy model.Deploy, receipt ApplyReceipt,
) (StoredReceipt, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return StoredReceipt{}, err
	}
	defer tx.Rollback(ctx)
	var stored StoredReceipt
	var written []model.Event
	if err := store.AsOwner(ctx, tx, store.OwnerRecordsDeploys, func(tx pgx.Tx) (err error) {
		stored, written, err = recordReceiptDeploy(ctx, tx, broker, deploy, receipt)
		return err
	}); err != nil {
		return StoredReceipt{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return StoredReceipt{}, err
	}
	broker.Publish(written...)
	return stored, nil
}

func recordReceiptDeploy(ctx context.Context, tx pgx.Tx, broker *events.Broker,
	deploy model.Deploy, receipt ApplyReceipt,
) (StoredReceipt, []model.Event, error) {
	if err := lockDeployProgram(ctx, tx, deploy.Repo, deploy.Program); err != nil {
		return StoredReceipt{}, nil, err
	}
	switch switched, err := DeployPointerSwitched(ctx, tx); {
	case err != nil:
		return StoredReceipt{}, nil, err
	case !switched:
		return StoredReceipt{}, nil, ErrDeployReceiptsNotAdmitted
	}
	stored, found, err := storedDeployReceipt(ctx, tx, deploy, receipt)
	if err != nil || found {
		return stored, nil, err
	}
	projects, err := broker.LockRepositoryProjects(ctx, tx, deploy.Repo)
	if err != nil {
		return StoredReceipt{}, nil, err
	}
	incumbent, backed, err := receiptIncumbent(ctx, tx, deploy.Repo, deploy.Program)
	if err != nil {
		return StoredReceipt{}, nil, err
	}
	if receipt.Adopts != nil {
		adopted, err := adoptLegacyDeploy(ctx, tx, deploy, *receipt.Adopts)
		if err != nil {
			return StoredReceipt{}, nil, err
		}
		outcome := adoptionOutcome(incumbent, backed, adopted)
		if err := claimReceipt(ctx, tx, adopted.ID, receipt, outcome); err != nil {
			return StoredReceipt{}, nil, err
		}
		adopted.OrderOutcome = string(outcome)
		return StoredReceipt{Deploy: adopted, Receipt: receipt, Status: ReceiptAlreadyStore, Outcome: outcome}, nil, nil
	}
	outcome := receiptOutcome(incumbent, backed, deploy.DeployedAt)
	row, err := insertReceiptDeploy(ctx, tx, deploy, receipt, outcome)
	if err != nil {
		return StoredReceipt{}, nil, err
	}
	if outcome == OrderCurrent {
		if err := pointDeploy(ctx, tx, deploy.Repo, deploy.Program, row.ID); err != nil {
			return StoredReceipt{}, nil, err
		}
	}
	written, err := appendDeployWritten(ctx, tx, broker, projects, outcome == OrderCurrent, row)
	if err != nil {
		return StoredReceipt{}, nil, err
	}
	if outcome == OrderCurrent {
		if err := notifyDeployFanOut(ctx, tx); err != nil {
			return StoredReceipt{}, nil, err
		}
	}
	row.OrderOutcome = string(outcome)
	return StoredReceipt{Deploy: row, Receipt: receipt, Status: ReceiptStored, Outcome: outcome}, written, nil
}

// StoredDeployReceipt reads the row a durable key already names and compares the facts the post
// carries with the stored ones. It answers the stored row, or the conflict that refuses the post.
func StoredDeployReceipt(ctx context.Context, q store.Queryer, deploy model.Deploy, receipt ApplyReceipt) (stored StoredReceipt, found bool, err error) {
	err = store.AsOwnerIn(ctx, q, store.OwnerRecordsDeploys, func(q store.Queryer) (err error) {
		stored, found, err = storedDeployReceipt(ctx, q, deploy, receipt)
		return err
	})
	return stored, found, err
}

func storedDeployReceipt(ctx context.Context, q store.Queryer, deploy model.Deploy, receipt ApplyReceipt) (StoredReceipt, bool, error) {
	var digest, outcome string
	row, err := scanDeploy(q.QueryRow(ctx, `select `+deployColumns+`, archive_digest, order_outcome from deploys where `+receiptKeyIs,
		receipt.OriginRepositoryID, receipt.RunID, receipt.RunAttempt, receipt.RecordKey, deploy.Repo, deploy.Program),
		&digest, &outcome)
	if errors.Is(err, pgx.ErrNoRows) {
		return StoredReceipt{}, false, nil
	}
	if err != nil {
		return StoredReceipt{}, false, err
	}
	if conflict := receiptDisagreement(row, digest, deploy, receipt); conflict != "" {
		return StoredReceipt{}, false, &DeployReceiptConflict{Stored: row, Field: conflict}
	}
	return StoredReceipt{Deploy: row, Receipt: receipt, Status: ReceiptAlreadyStore, Outcome: OrderOutcome(outcome)}, true, nil
}

func receiptDisagreement(row model.Deploy, digest string, deploy model.Deploy, receipt ApplyReceipt) string {
	switch {
	case row.Commit != deploy.Commit:
		return "commit"
	case !sameInstant(row.DeployedAt, deploy.DeployedAt):
		return "Apply completion"
	case row.URL != deploy.URL:
		return "url"
	case !sameText(row.ImageDigest, deploy.ImageDigest):
		return "image digest"
	case !sameText(row.ConfigFingerprint, deploy.ConfigFingerprint):
		return "configuration fingerprint"
	case digest != receipt.ArchiveDigest:
		return "archive digest"
	case !row.RecordedBy.SameCredential(deploy.RecordedBy):
		return "writer"
	}
	return ""
}

func sameInstant(stored, posted time.Time) bool {
	return stored.Equal(posted.Truncate(time.Microsecond))
}

func receiptIncumbent(ctx context.Context, tx pgx.Tx, repo, program string) (model.Deploy, bool, error) {
	id, err := pointedDeploy(ctx, tx, repo, program)
	if err == nil && id == 0 {
		id, err = pointLatestDeploy(ctx, tx, repo, program)
	}
	if err != nil || id == 0 {
		return model.Deploy{}, false, err
	}
	var backed bool
	row, err := scanDeploy(tx.QueryRow(ctx, `select `+deployColumns+`, receipt_run_id is not null from deploys where id = $1`, id), &backed)
	if err != nil {
		return model.Deploy{}, false, err
	}
	return row, backed, nil
}

func receiptOutcome(incumbent model.Deploy, backed bool, completed time.Time) OrderOutcome {
	stored := completed.Truncate(time.Microsecond)
	switch {
	case incumbent.ID == 0:
		return OrderCurrent
	case stored.After(incumbent.DeployedAt):
		return OrderCurrent
	case !backed:
		return OrderUnresolved
	case stored.Equal(incumbent.DeployedAt):
		return OrderSameClock
	}
	return OrderSuperseded
}

func adoptionOutcome(incumbent model.Deploy, backed bool, adopted model.Deploy) OrderOutcome {
	switch {
	case incumbent.ID == adopted.ID:
		return OrderCurrent
	case !backed:
		return OrderUnresolved
	case adopted.DeployedAt.Equal(incumbent.DeployedAt):
		return OrderSameClock
	case adopted.DeployedAt.Before(incumbent.DeployedAt):
		return OrderSuperseded
	}
	return OrderUnresolved
}

func insertReceiptDeploy(ctx context.Context, tx pgx.Tx, deploy model.Deploy, receipt ApplyReceipt, outcome OrderOutcome) (model.Deploy, error) {
	actor, err := json.Marshal(deploy.RecordedBy)
	if err != nil {
		return model.Deploy{}, err
	}
	return scanDeploy(tx.QueryRow(ctx, `insert into deploys (repo, program, commit_sha, deployed_at, source, url, recorded_by,
			generation, image_digest, config_fingerprint, fanned_out_at, `+receiptColumns+`, order_outcome, receipt_stored_at)
		values ($1, $2, $3, $4, 'route', $5, $6, null, $7, $8, case when $9 then null else now() end,
			$10, $11, $12, $13, $14, $15, now()) returning `+deployColumns,
		deploy.Repo, deploy.Program, deploy.Commit, deploy.DeployedAt, deploy.URL, actor,
		deploy.ImageDigest, deploy.ConfigFingerprint, outcome == OrderCurrent,
		receipt.OriginRepositoryID, receipt.RunID, receipt.RunAttempt, receipt.RecordKey, receipt.ArchiveDigest, string(outcome)))
}

func adoptLegacyDeploy(ctx context.Context, tx pgx.Tx, deploy model.Deploy, id int64) (model.Deploy, error) {
	var claimed bool
	row, err := scanDeploy(tx.QueryRow(ctx, `select `+deployColumns+`, receipt_run_id is not null from deploys
		where id = $1 and repo = $2 and program = $3 for update`, id, deploy.Repo, deploy.Program), &claimed)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.Deploy{}, &DeployAdoptionRefused{Deploy: id, Reason: "there is no such deploy"}
	}
	if err != nil {
		return model.Deploy{}, err
	}
	reason := adoptionRefusal(row, deploy, claimed)
	if reason != "" {
		return model.Deploy{}, &DeployAdoptionRefused{Deploy: id, Reason: reason}
	}
	return row, nil
}

func adoptionRefusal(row, deploy model.Deploy, claimed bool) string {
	switch {
	case claimed:
		return "a receipt already names it"
	case row.Commit != deploy.Commit:
		return "it names another commit"
	case !sameInstant(row.DeployedAt, deploy.DeployedAt):
		return "it names another deploy time"
	case row.URL != deploy.URL:
		return "it names another url"
	case row.RecordedBy.Kind != deploy.RecordedBy.Kind || row.RecordedBy.ID != deploy.RecordedBy.ID ||
		!sameText(row.RecordedBy.Service, deploy.RecordedBy.Service):
		return "another writer recorded it"
	case row.Generation != nil || row.ImageDigest != nil || row.ConfigFingerprint != nil:
		return "it carries a generation, an image digest or a configuration fingerprint"
	case deploy.Generation != nil || deploy.ImageDigest != nil || deploy.ConfigFingerprint != nil:
		return "the post carries a generation, an image digest or a configuration fingerprint, which the row does not"
	}
	return ""
}

func claimReceipt(ctx context.Context, tx pgx.Tx, id int64, receipt ApplyReceipt, outcome OrderOutcome) error {
	claimed, err := tx.Exec(ctx, `update deploys set receipt_repository_id = $2, receipt_run_id = $3, receipt_run_attempt = $4,
			record_key = $5, archive_digest = $6, order_outcome = $7, receipt_stored_at = now()
		where id = $1 and receipt_run_id is null`,
		id, receipt.OriginRepositoryID, receipt.RunID, receipt.RunAttempt, receipt.RecordKey, receipt.ArchiveDigest, string(outcome))
	if err == nil && claimed.RowsAffected() != 1 {
		err = fmt.Errorf("deploy %d holds a receipt already", id)
	}
	return err
}

// Described is the answer of a receipt write: the stored row, the key as the server holds it, and
// what the write observed about the program's current build.
func (s StoredReceipt) Described() model.Deploy {
	deploy := s.Deploy
	deploy.Receipt = displayReceipt(s.Receipt, s.Status)
	deploy.OrderOutcome = string(s.Outcome)
	return deploy
}

func displayReceipt(receipt ApplyReceipt, status ReceiptStatus) *model.DeployReceipt {
	return &model.DeployReceipt{
		OriginRepositoryID: strconv.FormatInt(receipt.OriginRepositoryID, 10),
		RunID:              strconv.FormatInt(receipt.RunID, 10),
		RunAttempt:         strconv.FormatInt(receipt.RunAttempt, 10),
		RecordKey:          receipt.RecordKey,
		ArchiveDigest:      receipt.ArchiveDigest,
		Status:             string(status),
	}
}

// KeyedDeploy reads the one row a durable key names, with the key and the order outcome as they
// are stored: the readback that proves the key-to-row binding. It finds none where the repository is closed to reader.
func KeyedDeploy(ctx context.Context, q store.Queryer, repo, program string, key ApplyReceipt, reader RowReader) ([]model.Deploy, error) {
	return deploysFor(ctx, q, repo, reader, func(q store.Queryer) ([]model.Deploy, error) { return keyedDeploy(ctx, q, repo, program, key) })
}

func keyedDeploy(ctx context.Context, q store.Queryer, repo, program string, key ApplyReceipt) ([]model.Deploy, error) {
	var stored ApplyReceipt
	var outcome string
	row, err := scanDeploy(q.QueryRow(ctx, `select `+deployColumns+`, `+receiptColumns+`, order_outcome from deploys where `+receiptKeyIs,
		key.OriginRepositoryID, key.RunID, key.RunAttempt, key.RecordKey, repo, program),
		&stored.OriginRepositoryID, &stored.RunID, &stored.RunAttempt, &stored.RecordKey, &stored.ArchiveDigest, &outcome)
	if errors.Is(err, pgx.ErrNoRows) {
		return []model.Deploy{}, nil
	}
	if err != nil {
		return nil, err
	}
	row.Receipt = displayReceipt(stored, "")
	row.OrderOutcome = outcome
	return []model.Deploy{row}, nil
}
