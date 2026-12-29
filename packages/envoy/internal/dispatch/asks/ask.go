package asks

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Ask is a stored ask, with the documents that ScanRow reads beside it.
type Ask = model.Ask

// Columns are the columns of the ask aliased a that Scan reads.
const Columns = `a.id::text, a.issue_key, a.artifact_id::text, a.block_id, a.block_artifact_id::text, a.author, a.question, a.options, a.multiple, a.urgency,
		a.anchor, a.state, a.answer, a.resolution, a.created_at, a.edited_at, a.kind, a.approval, a.asked_of, a.asked_of_by, a.asked_of_at`

// RowColumns are Columns and the documents that hold the ask's block, its anchor and its approval
// request, which ScanRow reads. A statement that selects them reads from RowFrom.
const RowColumns = Columns + `, ba.id::text, ba.slug, ba.is_primary,
	aa.project_key, aa.slug, aa.name, aa.is_primary,
	pa.project_key, pa.slug, pa.name, pa.is_primary`

// AnchorArtifactID is the id of the document that the anchor of the ask aliased a names, whatever
// its spelling. A stored artifact_id that is no uuid gives null, where a plain cast would fail the
// whole read with SQLSTATE 22P02.
var AnchorArtifactID = store.CastableUUID(`a.anchor->>'artifact_id'`)

// RowFrom joins the documents that RowColumns names.
var RowFrom = `from asks a
	left join artifacts ba on ba.id = a.block_artifact_id
	left join artifacts aa on aa.id = ` + AnchorArtifactID + `
	left join artifacts pa on pa.id = (a.approval->>'artifact_id')::uuid`

// UndecodableError answers a stored ask with a value that cannot be read.
type UndecodableError struct {
	AskID, Value string
	Err          error
}

func (e *UndecodableError) Error() string {
	return fmt.Sprintf("ask %s: decode its %s: %v", e.AskID, e.Value, e.Err)
}

func (e *UndecodableError) Unwrap() error { return e.Err }

// Scan reads Columns, and into extra the columns that follow them.
func Scan(row pgx.Row, extra ...any) (Ask, error) {
	var ask Ask
	var author, options, anchor, answer, resolution, approval []byte
	var editedAt *time.Time
	targets := append([]any{
		&ask.ID, &ask.IssueKey, &ask.ArtifactID, &ask.BlockID, &ask.BlockArtifactID, &author, &ask.Question, &options, &ask.Multiple, &ask.Urgency,
		&anchor, &ask.State, &answer, &resolution, &ask.CreatedAt, &editedAt, &ask.Kind, &approval, &ask.AskedOf, &ask.AskedOfBy, &ask.AskedOfAt,
	}, extra...)
	if err := row.Scan(targets...); err != nil {
		return Ask{}, err
	}
	if len(anchor) > 0 {
		ask.Anchor = new(model.Anchor)
	}
	if len(answer) > 0 {
		ask.Answer = new(model.AskAnswer)
	}
	if len(resolution) > 0 {
		ask.Resolution = new(model.AskResolution)
	}
	if len(approval) > 0 {
		ask.Approval = new(model.AskApproval)
	}
	for _, value := range []struct {
		name   string
		stored []byte
		decode func([]byte) error
	}{
		{"author", author, func(stored []byte) error { return json.Unmarshal(stored, &ask.Author) }},
		{"options", options, func(stored []byte) error { return json.Unmarshal(stored, &ask.Options) }},
		{"anchor", anchor, func(stored []byte) error { return model.DecodeAnchor(stored, ask.Anchor) }},
		{"answer", answer, func(stored []byte) error { return json.Unmarshal(stored, ask.Answer) }},
		{"resolution", resolution, func(stored []byte) error { return json.Unmarshal(stored, ask.Resolution) }},
		{"approval", approval, func(stored []byte) error { return json.Unmarshal(stored, ask.Approval) }},
	} {
		if len(value.stored) == 0 && value.name != "author" && value.name != "options" {
			continue
		}
		if err := value.decode(value.stored); err != nil {
			return Ask{}, &UndecodableError{AskID: ask.ID, Value: value.name, Err: err}
		}
	}
	ask.EditedAt = timestamp(editedAt)
	return ask, nil
}

type namedDocument struct {
	project, slug, name *string
	primary             *bool
}

func (d *namedDocument) targets() []any { return []any{&d.project, &d.slug, &d.name, &d.primary} }

func (d *namedDocument) artifact() *model.AskAnchorArtifact {
	if d.project == nil {
		return nil
	}
	return &model.AskAnchorArtifact{Project: *d.project, Slug: *d.slug, Name: *d.name, Primary: *d.primary}
}

// ScanRow reads RowColumns, and into extra the columns that follow them.
func ScanRow(row pgx.Row, extra ...any) (Ask, error) {
	var blockID, blockSlug *string
	var blockPrimary *bool
	var anchor, approval namedDocument
	targets := append([]any{&blockID, &blockSlug, &blockPrimary}, anchor.targets()...)
	ask, err := Scan(row, append(append(targets, approval.targets()...), extra...)...)
	if err != nil {
		return Ask{}, err
	}
	if blockID != nil {
		ask.BlockArtifact = &model.AskBlockArtifact{ID: *blockID, Slug: *blockSlug, Primary: *blockPrimary}
	}
	ask.AnchorArtifact, ask.ApprovalArtifact = anchor.artifact(), approval.artifact()
	return ask, nil
}

func timestamp(value *time.Time) *string {
	if value == nil {
		return nil
	}
	return new(value.UTC().Format(time.RFC3339Nano))
}
