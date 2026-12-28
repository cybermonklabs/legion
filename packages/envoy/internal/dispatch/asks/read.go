package asks

import (
	"cmp"
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Stored is an ask that a transaction read under the lock of the ask's owner, before it writes
// to the ask.
type Stored struct {
	Ask Ask
	// Scope is the document that the ask belongs to, or "".
	Scope string
	// Document holds the ask's block, or leads its approval request. It is nil for another ask.
	Document *Document
}

// Document is a document that an ask stands on.
type Document struct {
	Found      bool
	IssueKey   *string
	Project    string
	Slug, Name *string
	DeletedAt  *time.Time
	DeletedBy  []byte
}

func (d *Document) targets() []any {
	return []any{&d.Found, &d.IssueKey, &d.Project, &d.Slug, &d.Name, &d.DeletedAt, &d.DeletedBy}
}

const (
	// Withdrawn is the condition for the ask aliased a that the close of its issue closed.
	Withdrawn = `a.state = '` + StateResolved + `' and a.resolution->>'kind' = '` + model.AskResolutionWithdrawn + `'`

	// Restorable is the condition for the ask aliased a that a reopen of its issue opens again: a
	// withdrawn one whose document was not deleted.
	Restorable = Withdrawn + ` and not exists (
		select from artifact_deletions d
		where d.deleted_at is not null and d.artifact_id = coalesce(a.block_artifact_id,
			case when a.kind = 'approval' then (a.approval->>'artifact_id')::uuid end))`

	approvalDocuments = `jsonb_path_query_array(a.approval, '$.documents[*].artifact_id')`

	documentColumns = `, ba.id is not null, ba.issue_key, coalesce(ba.project_key, ''), ba.slug, ba.name, ba_deletion.deleted_at, ba_deletion.deleted_by,
		pa.id is not null, pa.issue_key, coalesce(pa.project_key, ''), pa.slug, pa.name, pa_deletion.deleted_at, pa_deletion.deleted_by, now()`
	documentJoins = `
		left join artifact_deletions ba_deletion on ba_deletion.artifact_id = ba.id
		left join artifact_deletions pa_deletion on pa_deletion.artifact_id = pa.id`
)

func knownStatement(ctx context.Context, opened bool, columns, joins, where string) string {
	event := `null::bigint`
	if opened {
		event = events.AskOpenedEventIDSQL(ctx)
	}
	return `select ` + RowColumns + `, ` + refs.AskScopeColumn("a", "sp") + `::text, ` + refs.AskBlockHeldSQL("a") + `, ` + event + columns + `
		` + RowFrom + `
		` + refs.AskScopeJoin("a", "sp") + joins + `
		where ` + where
}

func scanKnown(row pgx.Row, extra ...any) (known, error) {
	var ask known
	var scope *string
	var err error
	ask.ask, err = ScanRow(row, append([]any{&scope, &ask.blockHeld, &ask.opened}, extra...)...)
	if scope != nil {
		ask.scope = *scope
	}
	return ask, err
}

// Read reads the ask for a write under the lock of its owner, and in the same round trip what
// Settle reads of it. It fails with pgx.ErrNoRows where no ask has the id.
func Read(ctx context.Context, u *Unsent, lock store.OwnerLock, id string) (Stored, error) {
	if err := u.refusal(); err != nil {
		return Stored{}, err
	}
	if canonical, err := uuid.Parse(id); err == nil {
		id = canonical.String()
	}
	var ask known
	var block, approval Document
	var now time.Time
	b := &pgx.Batch{}
	b.Queue(knownStatement(ctx, true, documentColumns, documentJoins, `a.id = $1::uuid`), id).QueryRow(func(row pgx.Row) error {
		var err error
		ask, err = scanKnown(row, append(append(block.targets(), approval.targets()...), &now)...)
		return err
	})
	keep, err := u.queueReads(b, id)
	if err != nil {
		return Stored{}, err
	}
	if err := u.writes.Tx().SendBatch(ctx, b).Close(); err != nil {
		return Stored{}, err
	}
	if err := lock.Covers(u.writes.Tx(), ownerOf(ask.ask)); err != nil {
		return Stored{}, notLocked(ask.ask.ID, err)
	}
	if ask.opened == nil {
		return Stored{}, missingOpening(ask.ask.ID)
	}
	keep()
	u.writes.SeedNow(now)
	ask = u.latest(ask)
	stored := ask.stored()
	switch {
	case ask.ask.BlockArtifactID != nil:
		stored.Document = &block
	case ask.ask.Approval != nil:
		stored.Document = &approval
	}
	return stored, nil
}

// OpenOfIssue reads the open asks of an issue in the order of their ids, for a close.
func OpenOfIssue(ctx context.Context, u *Unsent, lock store.OwnerLock, issue string) ([]Stored, error) {
	return u.readOfIssue(ctx, lock, `a.issue_key = $1 and a.state = 'open' order by a.id`, issue)
}

// WithdrawnOfIssue reads the asks that a reopen of the issue opens again, in the order of their
// ids.
func WithdrawnOfIssue(ctx context.Context, u *Unsent, lock store.OwnerLock, issue string) ([]Stored, error) {
	return u.readOfIssue(ctx, lock, `a.issue_key = $1 and `+Restorable+` order by a.id`, issue)
}

func (u *Unsent) readOfIssue(ctx context.Context, lock store.OwnerLock, where, issue string) ([]Stored, error) {
	read, err := u.read(ctx, lock, true, where, issue)
	if err != nil {
		return nil, fmt.Errorf("read the issue's asks: %w", err)
	}
	stored := make([]Stored, len(read))
	for index, ask := range read {
		if ask.opened == nil {
			return nil, missingOpening(ask.ask.ID)
		}
		stored[index] = ask.stored()
	}
	return stored, nil
}

// OfBlocks reads the asks of a document's blocks by their block, as the queue leaves them.
func OfBlocks(ctx context.Context, u *Unsent, lock store.OwnerLock, artifactID string) (map[string]Ask, error) {
	read, err := u.read(ctx, lock, false, `a.block_artifact_id = $1::uuid and a.block_id is not null`, artifactID)
	if err != nil {
		return nil, fmt.Errorf("read the asks of a document's blocks: %w", err)
	}
	blocks := u.changedBlocks(artifactID)
	if blocks == nil {
		blocks = make(map[string]Ask, len(read))
	}
	for _, ask := range read {
		blocks[*ask.ask.BlockID] = ask.bare()
	}
	return blocks, nil
}

// OpenRequest returns the open approval request that names one of the documents, as the queue
// leaves it, or nil: the newest of several. A request that this transaction moved or answered is
// the request of its documents for the rest of it, whichever others are open.
func OpenRequest(ctx context.Context, u *Unsent, lock store.OwnerLock, artifactIDs ...string) (*Ask, error) {
	if err := u.refusal(); err != nil {
		return nil, err
	}
	for _, artifactID := range artifactIDs {
		if ask := u.Approval(artifactID); ask != nil {
			if ask.State != StateOpen {
				return nil, nil
			}
			return ask, nil
		}
	}
	newest, changed := u.changedRequests(artifactIDs)
	read, err := u.read(ctx, lock, false, `a.kind = 'approval' and a.state = 'open' and `+approvalDocuments+` ?| $1::text[]
		and a.id <> all($2::uuid[])
		order by a.created_at desc, a.id desc limit 1`, artifactIDs, changed)
	if err != nil {
		return nil, fmt.Errorf("read open approval ask: %w", err)
	}
	if len(read) == 0 {
		return newest, nil
	}
	if ask := read[0].bare(); newest == nil || isNewerRequest(ask, *newest) {
		return &ask, nil
	}
	return newest, nil
}

func (u *Unsent) read(ctx context.Context, lock store.OwnerLock, opened bool, where string, args ...any) ([]known, error) {
	if err := u.refusal(); err != nil {
		return nil, err
	}
	rows, err := u.writes.Tx().Query(ctx, knownStatement(ctx, opened, "", "", where), args...)
	if err != nil {
		return nil, err
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (known, error) { return scanKnown(row) })
	if err != nil {
		return nil, err
	}
	for index, ask := range read {
		if err := lock.Covers(u.writes.Tx(), ownerOf(ask.ask)); err != nil {
			return nil, notLocked(ask.ask.ID, err)
		}
		read[index] = u.latest(ask)
	}
	return read, nil
}

func (u *Unsent) latest(read known) known {
	if kept, found := u.known[read.ask.ID]; found {
		opened := cmp.Or(kept.opened, read.opened)
		if kept.changed {
			read = kept
		}
		read.opened = opened
	}
	u.remember(read)
	return read
}

func (u *Unsent) take(ctx context.Context, lock store.OwnerLock, id string, opened bool) (known, error) {
	if err := u.refusal(); err != nil {
		return known{}, err
	}
	ask, found := u.known[id]
	if !found || opened && ask.opened == nil {
		read, err := u.read(ctx, lock, opened, `a.id = $1::uuid`, id)
		if err != nil {
			return known{}, fmt.Errorf("read ask %s: %w", id, err)
		}
		if len(read) == 0 {
			return known{}, fmt.Errorf("read ask %s: %w", id, pgx.ErrNoRows)
		}
		ask = read[0]
	}
	if err := lock.Covers(u.writes.Tx(), ownerOf(ask.ask)); err != nil {
		return known{}, notLocked(id, err)
	}
	if opened && ask.opened == nil {
		return known{}, missingOpening(id)
	}
	return ask, nil
}

func (a known) stored() Stored {
	return Stored{Ask: a.whole(), Scope: a.scope}
}

func (a known) whole() Ask {
	ask := a.ask
	ask.OpenedEventID = a.opened
	return ask
}

func (a known) bare() Ask {
	ask := a.ask
	ask.AnchorArtifact, ask.ApprovalArtifact = nil, nil
	return ask
}

func ownerOf(ask Ask) store.Owner {
	if owner := store.OwnerOf(ask.IssueKey, ask.ArtifactID); owner != nil {
		return *owner
	}
	return store.Owner{}
}

func notLocked(id string, err error) error {
	return fmt.Errorf("ask %s: %w", id, err)
}

func missingOpening(id string) error {
	return fmt.Errorf("ask %q has no event", id)
}
