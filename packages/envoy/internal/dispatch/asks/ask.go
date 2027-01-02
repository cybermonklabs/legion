package asks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// Ask is a stored ask, with what this package reads beside its row. It has the fields of model.Ask in
// the same order, so that Wire can convert it, and no JSON names, so that it refuses to be encoded or
// decoded. Its AnchorPosition stays empty: the route that reads one ask sets it on the wire form.
type Ask struct {
	ID              string
	IssueKey        *string
	ArtifactID      *string
	BlockID         *string
	BlockArtifactID *string
	AnchorArtifact  *model.AskAnchorArtifact
	BlockArtifact   *model.AskBlockArtifact
	Author          model.Actor
	Kind            string
	Question        string
	Options         []model.AskOption
	Multiple        bool
	Urgency         string
	Anchor          *model.Anchor
	model.AnchorPosition
	State             string
	Answer            *model.AskAnswer
	Resolution        *model.AskResolution
	OpenedEventID     *int64
	CreatedAt         time.Time
	ReferencedByCount *int
	Revision          int
	EditedAt          *string
	Approval          *model.AskApproval
	ApprovalArtifact  *model.AskAnchorArtifact
	AskedOf           *string
	AskedOfBy         *string
	AskedOfAt         *time.Time
	WaitingOn         string
	WaitingOnPerson   string
	Scope             model.TextScope
	Rewrite           *model.TextRewrite
}

// Wire is the ask as answers and stored events carry it.
func (a Ask) Wire() model.Ask { return model.Ask(a) }

var errNoJSONForm = errors.New("asks.Ask has no JSON form: use Wire")

// MarshalJSON refuses an ask that is not in its wire form.
func (Ask) MarshalJSON() ([]byte, error) { return nil, errNoJSONForm }

// UnmarshalJSON refuses an ask that is not in its wire form.
func (*Ask) UnmarshalJSON([]byte) error { return errNoJSONForm }

// Previous is what the ask asks as it stands, as the record of an edit keeps it.
func (a Ask) Previous() model.AskEditPrevious {
	return model.AskEditPrevious{Question: a.Question, Options: a.Options, Multiple: a.Multiple, Urgency: a.Urgency}
}

// IDOf returns the id of an ask that a request names, spelled as every other place spells it, or
// false for a text that is no id. PostgreSQL finds a row by an id in capitals too, but the graph and
// a map of Go compare the text. uuid.Parse alone takes any two characters for the braces around an id.
func IDOf(named string) (string, bool) {
	if uuid.Validate(named) != nil {
		return "", false
	}
	return uuid.MustParse(named).String(), true
}

// Columns are the columns of the ask aliased a that Scan reads.
var Columns, _ = rows.OfTable(rows.Bare)

// placedColumns are Columns and the documents that hold the ask's block, its anchor and its approval
// request, which scanPlaced reads. A statement that selects them reads from placedFrom.
var (
	placedColumns, placedJoins = rows.OfTable(rows.Placed)
	placedFrom                 = `from asks a` + placedJoins
)

// UnknownAuthor is the author of an ask that is shown although its stored author cannot be read.
var UnknownAuthor = model.Actor{Kind: "system", ID: "unknown"}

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
func Scan(row pgx.Row, extra ...any) (Ask, error) { return scan(row, nil, extra...) }

func scan(row pgx.Row, lacks func(*UndecodableError), extra ...any) (Ask, error) {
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
		err := value.decode(value.stored)
		if err == nil {
			continue
		}
		undecodable := &UndecodableError{AskID: ask.ID, Value: value.name, Err: err}
		switch {
		case lacks != nil && value.name == "author":
			ask.Author = UnknownAuthor
		case lacks != nil && value.name == "anchor":
			ask.Anchor = nil
		default:
			return Ask{}, undecodable
		}
		lacks(undecodable)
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

// scanPlaced reads placedColumns, and into extra the columns that follow them. Where lacks is not nil,
// it is told of an author and of an anchor that cannot be read: the ask has UnknownAuthor then, or no
// anchor.
func scanPlaced(row pgx.Row, lacks func(*UndecodableError), extra ...any) (Ask, error) {
	var blockID, blockSlug *string
	var blockPrimary *bool
	var anchor, approval namedDocument
	targets := append([]any{&blockID, &blockSlug, &blockPrimary}, anchor.targets()...)
	ask, err := scan(row, lacks, append(append(targets, approval.targets()...), extra...)...)
	if err != nil {
		return Ask{}, err
	}
	if blockID != nil {
		ask.BlockArtifact = &model.AskBlockArtifact{ID: *blockID, Slug: *blockSlug, Primary: *blockPrimary}
	}
	if ask.Anchor != nil {
		ask.AnchorArtifact = anchor.artifact()
	}
	ask.ApprovalArtifact = approval.artifact()
	return ask, nil
}

func timestamp(value *time.Time) *string {
	if value == nil {
		return nil
	}
	return new(value.UTC().Format(time.RFC3339Nano))
}

// Named are the documents that an ask names: the one of its anchor and the one of its approval
// request. Each is nil where the ask names none that is stored.
type Named struct{ Anchor, Request *model.AskAnchorArtifact }

// NamedDocumentsUnchecked are the documents that each of the asks names.
func NamedDocumentsUnchecked(ctx context.Context, q store.Queryer, ids []string) (map[string]Named, error) {
	found, err := q.Query(ctx, `
		select a.id::text, a.anchor_document_project, a.anchor_document_slug, a.anchor_document_name, a.anchor_document_primary,
			a.request_document_project, a.request_document_slug, a.request_document_name, a.request_document_primary
		from `+rows.Judged(rows.ID,
		rows.AnchorDocumentProject, rows.AnchorDocumentSlug, rows.AnchorDocumentName, rows.AnchorDocumentPrimary,
		rows.RequestDocumentProject, rows.RequestDocumentSlug, rows.RequestDocumentName, rows.RequestDocumentPrimary)+` a
		where a.id = any(array(select `+store.CastableUUID("named.id")+` from unnest($1::text[]) named(id)))`, ids)
	if err != nil {
		return nil, fmt.Errorf("read the documents that asks name: %w", err)
	}
	named := make(map[string]Named, len(ids))
	var id string
	var anchor, request namedDocument
	if _, err := pgx.ForEachRow(found, append(append([]any{&id}, anchor.targets()...), request.targets()...), func() error {
		named[id] = Named{Anchor: anchor.artifact(), Request: request.artifact()}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the documents that asks name: %w", err)
	}
	return named, nil
}

// WordingUnits is how much of its bound the wording of an ask spends: its question and the label and
// description of each option, in UTF-16 units, with nothing counted between them.
func WordingUnits(question string, options []model.AskOption) int {
	units := text.Units16(question)
	for _, option := range options {
		units += text.Units16(option.Label) + text.Units16(option.Description)
	}
	return units
}

// WordingOf is the words of an ask, as a rewording of it keeps them.
func WordingOf(ask Ask) model.TextWording {
	options := make([]model.AskOption, len(ask.Options))
	for index, option := range ask.Options {
		options[index] = model.AskOption{Label: option.Label, Description: option.Description}
	}
	return model.TextWording{Body: ask.Question, Options: options, Multiple: ask.Multiple}
}
