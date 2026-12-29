package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/events"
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
	Deploy  displaymodel.Deploy
	Receipt ApplyReceipt
	Status  ReceiptStatus
	Outcome OrderOutcome
}

// DeployReceiptConflict is the same durable key with different immutable facts: another commit,
// completion, url or archive digest than the stored row's.
type DeployReceiptConflict struct {
	Stored displaymodel.Deploy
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

const receiptColumns = `origin_repository_id, run_id, run_attempt, record_key, archive_digest`

// RecordReceiptDeploy stores one deploy row for one Apply and destination, keeps the pair's current
// pointer and appends the events of the write, in one transaction under the pair's writer lock.
// A key that is stored answers its own row with no second row and no event. A completion later than
// the incumbent's promotes the row and owes fan-out; any other outcome stores history alone.
func RecordReceiptDeploy(ctx context.Context, pool *store.Pool, broker *events.Broker,
	deploy displaymodel.Deploy, receipt ApplyReceipt,
) (StoredReceipt, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return StoredReceipt{}, err
	}
	defer tx.Rollback(ctx)
	if err := lockDeployProgram(ctx, tx, deploy.Repo, deploy.Program); err != nil {
		return StoredReceipt{}, err
	}
	switch switched, err := DeployPointerSwitched(ctx, tx); {
	case err != nil:
		return StoredReceipt{}, err
	case !switched:
		return StoredReceipt{}, ErrDeployReceiptsNotAdmitted
	}
	stored, found, err := StoredDeployReceipt(ctx, tx, deploy, receipt)
	if err != nil || found {
		if err != nil {
			return StoredReceipt{}, err
		}
		return stored, tx.Commit(ctx)
	}
	incumbent, backed, err := receiptIncumbent(ctx, tx, deploy.Repo, deploy.Program)
	if err != nil {
		return StoredReceipt{}, err
	}
	if receipt.Adopts != nil {
		adopted, err := adoptLegacyDeploy(ctx, tx, deploy, *receipt.Adopts)
		if err != nil {
			return StoredReceipt{}, err
		}
		outcome := adoptionOutcome(incumbent, backed, adopted)
		if err := insertReceipt(ctx, tx, adopted.ID, deploy.Repo, deploy.Program, receipt, outcome); err != nil {
			return StoredReceipt{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return StoredReceipt{}, err
		}
		adopted.OrderOutcome = string(outcome)
		return StoredReceipt{Deploy: adopted, Receipt: receipt, Status: ReceiptAlreadyStore, Outcome: outcome}, nil
	}
	outcome := receiptOutcome(incumbent, backed, deploy.DeployedAt)
	row, err := insertReceiptDeploy(ctx, tx, deploy, outcome == OrderCurrent)
	if err != nil {
		return StoredReceipt{}, err
	}
	if err := insertReceipt(ctx, tx, row.ID, deploy.Repo, deploy.Program, receipt, outcome); err != nil {
		return StoredReceipt{}, err
	}
	if outcome == OrderCurrent {
		if err := pointDeploy(ctx, tx, deploy.Repo, deploy.Program, row.ID); err != nil {
			return StoredReceipt{}, err
		}
	}
	projects, err := events.RepositoryProjects(ctx, tx, deploy.Repo)
	if err != nil {
		return StoredReceipt{}, err
	}
	written, err := appendDeployWritten(ctx, tx, broker, projects, outcome == OrderCurrent, row)
	if err != nil {
		return StoredReceipt{}, err
	}
	if outcome == OrderCurrent {
		if err := notifyDeployFanOut(ctx, tx); err != nil {
			return StoredReceipt{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return StoredReceipt{}, err
	}
	publishAppended(broker, written)
	row.OrderOutcome = string(outcome)
	return StoredReceipt{Deploy: row, Receipt: receipt, Status: ReceiptStored, Outcome: outcome}, nil
}

// StoredDeployReceipt reads the row a durable key already names and compares the facts the post
// carries with the stored ones. It answers the stored row, or the conflict that refuses the post.
func StoredDeployReceipt(ctx context.Context, q store.Queryer, deploy displaymodel.Deploy, receipt ApplyReceipt) (StoredReceipt, bool, error) {
	var id int64
	var digest, outcome string
	err := q.QueryRow(ctx, `select deploy_id, archive_digest, order_outcome from deploy_receipts
		where origin_repository_id = $1 and run_id = $2 and run_attempt = $3 and record_key = $4 and repo = $5 and program = $6`,
		receipt.OriginRepositoryID, receipt.RunID, receipt.RunAttempt, receipt.RecordKey, deploy.Repo, deploy.Program).
		Scan(&id, &digest, &outcome)
	if errors.Is(err, pgx.ErrNoRows) {
		return StoredReceipt{}, false, nil
	}
	if err != nil {
		return StoredReceipt{}, false, err
	}
	row, err := scanDeploy(q.QueryRow(ctx, `select `+deployColumns+` from deploys where id = $1`, id))
	if err != nil {
		return StoredReceipt{}, false, err
	}
	if conflict := receiptDisagreement(row, digest, deploy, receipt); conflict != "" {
		return StoredReceipt{}, false, &DeployReceiptConflict{Stored: row, Field: conflict}
	}
	return StoredReceipt{Deploy: row, Receipt: receipt, Status: ReceiptAlreadyStore, Outcome: OrderOutcome(outcome)}, true, nil
}

func receiptDisagreement(row displaymodel.Deploy, digest string, deploy displaymodel.Deploy, receipt ApplyReceipt) string {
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
	}
	return ""
}

// receiptIncumbent reads the pair's current row and whether a receipt proves its Apply completion.
func sameInstant(stored, posted time.Time) bool {
	return stored.Equal(posted.Truncate(time.Microsecond))
}

func receiptIncumbent(ctx context.Context, tx pgx.Tx, repo, program string) (displaymodel.Deploy, bool, error) {
	id, err := pointedDeploy(ctx, tx, repo, program)
	if err != nil || id == 0 {
		return displaymodel.Deploy{}, false, err
	}
	row, err := scanDeploy(tx.QueryRow(ctx, `select `+deployColumns+` from deploys where id = $1`, id))
	if err != nil {
		return displaymodel.Deploy{}, false, err
	}
	var backed bool
	if err := tx.QueryRow(ctx, `select exists (select from deploy_receipts where deploy_id = $1)`, id).Scan(&backed); err != nil {
		return displaymodel.Deploy{}, false, err
	}
	return row, backed, nil
}

// receiptOutcome compares Apply completions at stored precision. An incumbent with no receipt has
// no proved completion, so an earlier or equal completion cannot be compared with it.
func receiptOutcome(incumbent displaymodel.Deploy, backed bool, completed time.Time) OrderOutcome {
	switch {
	case incumbent.ID == 0:
		return OrderCurrent
	case completed.After(incumbent.DeployedAt):
		return OrderCurrent
	case !backed:
		return OrderUnresolved
	case completed.Equal(incumbent.DeployedAt):
		return OrderSameClock
	}
	return OrderSuperseded
}

// adoptionOutcome is what an adoption observed. An adoption never moves the pointer, so a row later
// than a receipt-backed incumbent is unresolved rather than current: its evidence names the Apply
// of a row another writer stamped, which no proved completion of this pair orders.
func adoptionOutcome(incumbent displaymodel.Deploy, backed bool, adopted displaymodel.Deploy) OrderOutcome {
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

// insertReceiptDeploy writes the deploy row of an Apply. A row that does not become current owes no
// fan-out, so it is stored as fanned out; the promoting row owes it, as every deploy write does.
func insertReceiptDeploy(ctx context.Context, tx pgx.Tx, deploy displaymodel.Deploy, owesFanOut bool) (displaymodel.Deploy, error) {
	actor, err := json.Marshal(deploy.RecordedBy)
	if err != nil {
		return displaymodel.Deploy{}, err
	}
	return scanDeploy(tx.QueryRow(ctx, `insert into deploys (repo, program, commit_sha, deployed_at, source, url, recorded_by,
			generation, image_digest, config_fingerprint, fanned_out_at)
		values ($1, $2, $3, $4, 'route', $5, $6, null, $7, $8, case when $9 then null else now() end) returning `+deployColumns,
		deploy.Repo, deploy.Program, deploy.Commit, deploy.DeployedAt, deploy.URL, actor,
		deploy.ImageDigest, deploy.ConfigFingerprint, owesFanOut))
}

// adoptLegacyDeploy claims one existing row for this Apply instead of inserting a second. Every
// condition the server can check must hold: the row is of this pair, holds no receipt, has this
// Apply's commit, completion and url, was recorded by the configured recorder of this post, and
// carries no generation, image digest or configuration fingerprint, as the legacy five-field
// publisher left it.
func adoptLegacyDeploy(ctx context.Context, tx pgx.Tx, deploy displaymodel.Deploy, id int64) (displaymodel.Deploy, error) {
	row, err := scanDeploy(tx.QueryRow(ctx, `select `+deployColumns+` from deploys where id = $1 for update`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return displaymodel.Deploy{}, &DeployAdoptionRefused{Deploy: id, Reason: "there is no such deploy"}
	}
	if err != nil {
		return displaymodel.Deploy{}, err
	}
	var claimed bool
	if err := tx.QueryRow(ctx, `select exists (select from deploy_receipts where deploy_id = $1)`, id).Scan(&claimed); err != nil {
		return displaymodel.Deploy{}, err
	}
	reason := adoptionRefusal(row, deploy, claimed)
	if reason != "" {
		return displaymodel.Deploy{}, &DeployAdoptionRefused{Deploy: id, Reason: reason}
	}
	return row, nil
}

func adoptionRefusal(row, deploy displaymodel.Deploy, claimed bool) string {
	switch {
	case claimed:
		return "a receipt already names it"
	case row.Repo != deploy.Repo || row.Program != deploy.Program:
		return "it belongs to another repository and program"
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

func insertReceipt(ctx context.Context, tx pgx.Tx, id int64, repo, program string, receipt ApplyReceipt, outcome OrderOutcome) error {
	_, err := tx.Exec(ctx, `insert into deploy_receipts (deploy_id, repo, program, `+receiptColumns+`, order_outcome)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		id, repo, program, receipt.OriginRepositoryID, receipt.RunID, receipt.RunAttempt, receipt.RecordKey,
		receipt.ArchiveDigest, string(outcome))
	return err
}

// ReceiptOfDeploy reads the receipt a deploy row holds, for the keyed readback.
func ReceiptOfDeploy(ctx context.Context, q store.Queryer, id int64) (ApplyReceipt, bool, error) {
	var receipt ApplyReceipt
	err := q.QueryRow(ctx, `select `+receiptColumns+` from deploy_receipts where deploy_id = $1`, id).
		Scan(&receipt.OriginRepositoryID, &receipt.RunID, &receipt.RunAttempt, &receipt.RecordKey, &receipt.ArchiveDigest)
	if errors.Is(err, pgx.ErrNoRows) {
		return ApplyReceipt{}, false, nil
	}
	return receipt, err == nil, err
}

// Described is the answer of a receipt write: the stored row, the key as the server holds it, and
// what the write observed about the program's current build.
func (s StoredReceipt) Described() displaymodel.Deploy {
	deploy := s.Deploy
	deploy.Receipt = displayReceipt(s.Receipt, s.Status)
	deploy.OrderOutcome = string(s.Outcome)
	return deploy
}

func displayReceipt(receipt ApplyReceipt, status ReceiptStatus) *displaymodel.DeployReceipt {
	return &displaymodel.DeployReceipt{
		OriginRepositoryID: strconv.FormatInt(receipt.OriginRepositoryID, 10),
		RunID:              strconv.FormatInt(receipt.RunID, 10),
		RunAttempt:         strconv.FormatInt(receipt.RunAttempt, 10),
		RecordKey:          receipt.RecordKey,
		ArchiveDigest:      receipt.ArchiveDigest,
		Status:             string(status),
	}
}

// KeyedDeploy reads the one row a durable key names, with the key and the order outcome as they
// are stored: the readback that proves the key-to-row binding.
func KeyedDeploy(ctx context.Context, q store.Queryer, repo, program string, key ApplyReceipt) (displaymodel.Deploy, bool, error) {
	var id int64
	var stored ApplyReceipt
	var outcome string
	err := q.QueryRow(ctx, `select deploy_id, `+receiptColumns+`, order_outcome from deploy_receipts
		where origin_repository_id = $1 and run_id = $2 and run_attempt = $3 and record_key = $4 and repo = $5 and program = $6`,
		key.OriginRepositoryID, key.RunID, key.RunAttempt, key.RecordKey, repo, program).
		Scan(&id, &stored.OriginRepositoryID, &stored.RunID, &stored.RunAttempt, &stored.RecordKey, &stored.ArchiveDigest, &outcome)
	if errors.Is(err, pgx.ErrNoRows) {
		return displaymodel.Deploy{}, false, nil
	}
	if err != nil {
		return displaymodel.Deploy{}, false, err
	}
	row, err := scanDeploy(q.QueryRow(ctx, `select `+deployColumns+` from deploys where id = $1`, id))
	if err != nil {
		return displaymodel.Deploy{}, false, err
	}
	row.Receipt = displayReceipt(stored, "")
	row.OrderOutcome = outcome
	return row, true, nil
}
