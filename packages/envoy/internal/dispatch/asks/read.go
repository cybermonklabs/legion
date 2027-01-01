package asks

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Stored is an ask with what a write of it, or a check of whether that write would be refused, reads
// beside it.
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

// openRequestOf is the test of an open approval request that names one of the documents of $1.
var openRequestOf = `a.kind = 'approval' and ` + rows.RowOpenOf(`a`) + ` and jsonb_path_query_array(a.approval, '$.documents[*].artifact_id') ?| $1::text[]`

// DocumentsOfOpenRequests is the query for the ids, as text, of the documents that the open approval
// requests of issue $1 name in the store. A request belongs to the issue of the documents it names.
var DocumentsOfOpenRequests = `
		select named->>'artifact_id' from asks request, jsonb_array_elements(request.approval->'documents') named
		where request.issue_key = $1 and request.kind = 'approval' and ` + rows.RowOpenOf(`request`)

const newestRequest = `
		order by a.created_at desc, a.id desc limit 1`

const (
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
	return `select ` + placedColumns + `, ` + refs.AskScopeColumn("a", "sp") + `::text, ` + refs.AskBlockHeldSQL("a") + `, ` + event + `,
		a.attached_ref, a.attached_ref_at, a.attached_pictures, a.attached_pictures_at, a.attached_question_sha256` + columns + `
		` + placedFrom + `
		` + refs.AskScopeJoin("a", "sp") + joins + `
		where ` + where
}

// scanKnown reads what knownStatement selects. The record of an ask's attachments holds only for the
// question that it was written for: a build without the record that edits the ask, during a rolling
// release or after a rollback, writes the question and leaves the record as it was, and the trigger
// asks_attached_question sets the record to null. Where attached_question_sha256 is null or names
// another question, as in a row written with that trigger off, the ask reads as one with no record,
// and its next edit infers what it attached from the question.
func scanKnown(row pgx.Row, extra ...any) (known, error) {
	var ask known
	var scope *string
	var ref, questionSHA256 *string
	var footerAt, picturesAt *int
	var pictures []string
	var err error
	ask.ask, err = scanPlaced(row, append([]any{&scope, &ask.blockHeld, &ask.opened, &ref, &footerAt, &pictures, &picturesAt, &questionSHA256}, extra...)...)
	if ref != nil && questionSHA256 != nil && *questionSHA256 == QuestionSHA256(ask.ask.Question) {
		ask.ask.Attachments = &model.AskAttachments{Ref: *ref, FooterAt: footerAt, Pictures: pictures, PicturesAt: picturesAt}
	}
	if scope != nil {
		ask.scope = *scope
	}
	return ask, err
}

// Locked reads the ask for a write under the lock of its owner, and in the same round trip what
// Settle reads of it. It fails with pgx.ErrNoRows where no ask has the id.
func Locked(ctx context.Context, u *Unsent, lock store.OwnerLock, id string) (Stored, error) {
	if err := u.refusal(); err != nil {
		return Stored{}, err
	}
	id = canonicalID(id)
	var read storedRead
	b := &pgx.Batch{}
	b.Queue(storedStatement(ctx), id).QueryRow(read.scan)
	keep, err := u.queueReads(ctx, b, id)
	if err != nil {
		return Stored{}, err
	}
	if err := u.writes.Tx().SendBatch(ctx, b).Close(); err != nil {
		return Stored{}, err
	}
	if err := lock.Covers(u.writes.Tx(), ownerOf(read.ask.ask)); err != nil {
		return Stored{}, notLocked(read.ask.ask.ID, err)
	}
	if read.ask.opened == nil {
		return Stored{}, missingOpening(read.ask.ask.ID)
	}
	keep()
	u.writes.SeedNow(read.now)
	read.ask = u.latest(read.ask)
	return read.stored(), nil
}

// StoredUnchecked reads what Locked reads of an ask, its row's state among it, for a check of whether the
// ask would refuse a write. Its caller has found that the request may see the ask. It asks for no lock of
// the owner and knows of no write that a transaction queued. It fails with pgx.ErrNoRows where no ask has the id.
func StoredUnchecked(ctx context.Context, q store.Queryer, id string) (Stored, error) {
	var read storedRead
	if err := read.scan(q.QueryRow(ctx, storedStatement(ctx), canonicalID(id))); err != nil {
		return Stored{}, err
	}
	if read.ask.opened == nil {
		return Stored{}, missingOpening(read.ask.ask.ID)
	}
	return read.stored(), nil
}

func canonicalID(id string) string {
	if canonical, err := uuid.Parse(id); err == nil {
		return canonical.String()
	}
	return id
}

func storedStatement(ctx context.Context) string {
	return knownStatement(ctx, true, documentColumns, documentJoins, `a.id = $1::uuid`)
}

type storedRead struct {
	ask             known
	block, approval Document
	now             time.Time
}

func (r *storedRead) scan(row pgx.Row) error {
	var err error
	r.ask, err = scanKnown(row, append(append(r.block.targets(), r.approval.targets()...), &r.now)...)
	return err
}

func (r *storedRead) stored() Stored {
	stored := r.ask.stored()
	switch {
	case r.ask.ask.BlockArtifactID != nil:
		stored.Document = &r.block
	case r.ask.ask.Approval != nil:
		stored.Document = &r.approval
	}
	return stored
}

// OpenOfIssue reads the open asks of an issue, as the queue leaves them, in the order of their
// ids, for a close.
func OpenOfIssue(ctx context.Context, u *Unsent, lock store.OwnerLock, issue string) ([]Stored, error) {
	open, err := u.readOfIssue(ctx, lock, `a.issue_key = $1 and `+rows.RowOpenOf(`a`), issue)
	if err != nil {
		return nil, err
	}
	open = slices.DeleteFunc(open, func(read Stored) bool { return read.Ask.State != StateOpen })
	for id, kept := range u.known {
		if kept.changed && kept.ask.State == StateOpen && kept.ask.IssueKey != nil && *kept.ask.IssueKey == issue &&
			!slices.ContainsFunc(open, func(read Stored) bool { return read.Ask.ID == id }) {
			open = append(open, kept.stored())
		}
	}
	slices.SortFunc(open, func(a, b Stored) int { return cmp.Compare(a.Ask.ID, b.Ask.ID) })
	return open, nil
}

// WithdrawnOfIssue reads the asks that a reopen of the issue opens again, in the order of their
// ids.
func WithdrawnOfIssue(ctx context.Context, u *Unsent, lock store.OwnerLock, issue string) ([]Stored, error) {
	return u.readOfIssue(ctx, lock, `a.issue_key = $1 and `+rows.RestorableOf(`a`)+` order by a.id`, issue)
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
	read, err := u.read(ctx, lock, false, openRequestOf+`
		and a.id <> all($2::uuid[])`+newestRequest, artifactIDs, changed)
	if err != nil {
		return nil, fmt.Errorf("read open approval ask: %w", err)
	}
	if len(read) == 0 {
		if newest == nil {
			u.keepRequestless(artifactIDs)
		}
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
