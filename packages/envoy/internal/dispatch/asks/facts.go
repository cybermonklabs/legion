package asks

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// Facts are what a request that names an ask must know of it before it answers or writes.
type Facts struct {
	ID string
	// The ask stands on the issue or the document, and Project is that one's.
	IssueKey, ArtifactID, Project *string
	// BlockArtifactID is the document whose block asks the question, or nil.
	BlockArtifactID *string
	Kind, Question  string
	// State is the graph's, and RowOpen the row's. They differ while two builds run.
	State   string
	RowOpen bool
	// Turn is whose turn it is, "human" or "agent", and Moved is set where that is because a
	// document changed after the approval was asked for.
	Turn  string
	Moved bool
	// Session is the session that asked, or nil for a person.
	Session *string
	// Scope is the document that the ask's text belongs to, or nil.
	Scope *string
	// Opened says that an event opened the ask.
	Opened bool

	slug *string
}

// Address is the ask's dispatch:// address, or "" where it has none.
func (f Facts) Address() string {
	ref := text.Ref{ID: f.ID}
	if f.IssueKey != nil {
		ref.IssueKey = *f.IssueKey
	} else if f.Project != nil && f.slug != nil {
		ref.Project, ref.Document = *f.Project, *f.slug
	}
	return refs.AskRef(ref)
}

// Owner is what the ask stands on.
func (f Facts) Owner() store.Owner { return *store.OwnerOf(f.IssueKey, f.ArtifactID) }

// FactsStatement reads the Facts of the ask with the id $1.
var FactsStatement = `
	select a.id::text, a.issue_key, a.artifact_id::text, a.project_key,
		case when a.block_id is not null then a.block_artifact_id::text end,
		a.kind, a.question, a.state, a.row_open, a.turn, a.moved,
		case when a.author->>'kind' = 'session' then a.author->>'id' end,
		` + refs.AskScopeColumn(`a`, `sp`) + `::text, a.document_slug, ` + events.AskOpenedEventExistsSQL + `
	from ` + rows.Judged(rows.ID, rows.IssueKey, rows.ArtifactID, rows.ProjectKey, rows.DocumentSlug, rows.BlockID, rows.BlockArtifactID,
	rows.Anchor, rows.Kind, rows.Question, rows.State, rows.RowOpen, rows.Turn, rows.Moved, rows.Author) + ` a
	` + refs.AskScopeJoin(`a`, `sp`) + `
	where a.id = $1`

// FactsUnchecked reads the facts of the ask with the id. It fails with pgx.ErrNoRows where there is none, or
// where the request may not see it (access.Hide).
func FactsUnchecked(ctx context.Context, q store.Queryer, id string) (Facts, error) {
	if access.HidesID(ctx, id) {
		return Facts{}, pgx.ErrNoRows
	}
	var f Facts
	err := q.QueryRow(ctx, FactsStatement, id).Scan(&f.ID, &f.IssueKey, &f.ArtifactID, &f.Project, &f.BlockArtifactID,
		&f.Kind, &f.Question, &f.State, &f.RowOpen, &f.Turn, &f.Moved, &f.Session, &f.Scope, &f.slug, &f.Opened)
	return f, err
}

// WaitsOn is the person whom the ask waits on, or "" where that is nobody. The ask need not be
// stored: what it stands on and its recipient decide.
func WaitsOn(ctx context.Context, q store.Queryer, ask Ask) (string, error) {
	var person string
	if err := q.QueryRow(ctx, `select `+rows.AskedOfPersonExpression+`
		from (select $1::text as asked_of, $2::text as issue_key, $3::uuid as artifact_id) a`+rows.AskedOfPersonJoins,
		ask.AskedOf, ask.IssueKey, ask.ArtifactID).Scan(&person); err != nil {
		return "", fmt.Errorf("read whom an ask waits on: %w", err)
	}
	return person, nil
}

// Unread is what an ask fails with that would wait on a person who does not read its project. The routes say so to the
// caller, since the words depend on who asks and on whom the request named.
type Unread struct{ Person string }

func (u Unread) Error() string {
	return "the person whom the ask would wait on does not read its project"
}

// EveryoneReadsSQL says that no project is private and nobody is limited, so that no ask waits on a person who does not read
// its project. Where it holds, its callers leave RefuseUnread out.
const EveryoneReadsSQL = `not (public.dispatch_privacy_active() or ` + store.MayHideSQL + `)`

// RefuseUnread fails with Unread where the ask waits on a person who does not read its project, as access.Answer says it:
// somebody who never signed in reads a public project.
func RefuseUnread(ctx context.Context, q store.Queryer, ask Ask) error {
	var person string
	var err error
	if ask.AskedOf != nil {
		person = *ask.AskedOf
	} else if person, err = WaitsOn(ctx, q, ask); err != nil {
		return err
	}
	project, _, err := graphstore.ScopeOf(ctx, q, ask.IssueKey, ask.ArtifactID)
	if err != nil {
		return err
	}
	if project == "" || person == "" {
		return nil
	}
	asked, err := access.Answer(ctx, q, project, person)
	if err != nil {
		return err
	}
	if !asked.Visible {
		return Unread{Person: person}
	}
	return nil
}

// RefuseUnread refuses the new ask as the function RefuseUnread does. A question that opens with agents waits on nobody.
func (n New) RefuseUnread(ctx context.Context, q store.Queryer) error {
	if n.everyoneReads || openingTurn(n) != nil {
		return nil
	}
	return RefuseUnread(ctx, q, Ask{IssueKey: n.IssueKey, ArtifactID: n.ArtifactID, AskedOf: n.AskedOf})
}

// RefuseUnreadOpening refuses the ask that opening would open as New.RefuseUnread refuses it, for a dry run, which
// starts no ask: it reads EveryoneReadsSQL itself. The opening names the ask's owner, its author, whom it asks and
// whether it is written under a node of its issue's conversation (Under).
func RefuseUnreadOpening(ctx context.Context, q store.Queryer, opening New) error {
	if openingTurn(opening) != nil {
		return nil
	}
	return refuseUnreadUnlessEveryoneReads(ctx, q, Ask{IssueKey: opening.IssueKey, ArtifactID: opening.ArtifactID, AskedOf: opening.AskedOf})
}

// RefuseUnreadHandOn refuses handing the stored ask on to login as HandTo refuses it, for a dry run: it reads
// EveryoneReadsSQL itself.
func RefuseUnreadHandOn(ctx context.Context, q store.Queryer, ask Ask, login string) error {
	ask.AskedOf = &login
	return refuseUnreadUnlessEveryoneReads(ctx, q, ask)
}

func refuseUnreadUnlessEveryoneReads(ctx context.Context, q store.Queryer, ask Ask) error {
	var everyoneReads bool
	if err := q.QueryRow(ctx, `select `+EveryoneReadsSQL).Scan(&everyoneReads); err != nil {
		return fmt.Errorf("read whether an ask may wait on a person who does not read its project: %w", err)
	}
	if everyoneReads {
		return nil
	}
	return RefuseUnread(ctx, q, ask)
}

// StatesUnchecked are the states of the asks with the ids, as the graph holds them.
func StatesUnchecked(ctx context.Context, q store.Queryer, ids []string) (map[string]string, error) {
	found, err := q.Query(ctx, `select a.id::text, a.state from `+rows.Judged(rows.ID, rows.State)+` a where a.id = any($1::uuid[])`, ids)
	if err != nil {
		return nil, fmt.Errorf("read the states of asks: %w", err)
	}
	states := make(map[string]string, len(ids))
	var id, state string
	if _, err := pgx.ForEachRow(found, []any{&id, &state}, func() error { states[id] = state; return nil }); err != nil {
		return nil, fmt.Errorf("read the states of asks: %w", err)
	}
	return states, nil
}

// ErrNone is what a read of one ask fails with where there is none, or where the request may not see
// it (access.Hide).
var ErrNone = pgx.ErrNoRows

// Held says that there is an ask with the id that the request may see.
func (r *Reads) Held(ctx context.Context, id string) (held bool, err error) {
	if _, malformed := uuid.Parse(id); malformed != nil || access.HidesID(ctx, id) {
		return false, nil
	}
	err = r.db.QueryRow(ctx, `select exists (select 1 from `+rows.Judged(rows.ID)+` a where a.id = $1)`, id).Scan(&held)
	return held, err
}

// ProjectUnchecked is the project of the ask with the id, or "" where the request may see no such ask.
func (r *Reads) ProjectUnchecked(ctx context.Context, id string) (string, error) {
	facts, err := FactsUnchecked(ctx, r.db, id)
	if errors.Is(err, ErrNone) {
		return "", nil
	}
	return nonNil(facts.Project), err
}

// OwnerProject is the project of an issue or a document, or "" where there is none, or where the
// request may not see it (access.Hide).
func (r *Reads) OwnerProject(ctx context.Context, issueKey, artifactID *string) (string, error) {
	if access.HidesTarget(ctx, nonNil(artifactID), nonNil(issueKey)) {
		return "", nil
	}
	project, _, err := graphstore.ScopeOf(ctx, r.db, issueKey, artifactID)
	return project, err
}

// InProjectOf says that viewer reads the project of the ask with the id. A rewording by a model
// takes this rule beside the one on who may open an ask, since the model reads the whole issue.
func (r *Reads) InProjectOf(ctx context.Context, viewer model.Viewer, id string) (bool, error) {
	defer access.Span(ctx)()
	var project string
	err := r.db.QueryRow(ctx, `
		select coalesce(a.project_key, '') from `+rows.Judged(rows.ID, rows.ProjectKey)+` a where a.id = $1`, id).Scan(&project)
	if errors.Is(err, ErrNone) {
		return false, nil
	}
	return project != "" && viewer.Reads(project), err
}

// SourceID is the id of the item of one of refs.QuestionSourceKinds that prefix begins, as viewer may
// see it, or prefix where there is none.
func (r *Reads) SourceID(ctx context.Context, kind, prefix string, who model.Actor, viewer refs.Viewer) (string, error) {
	viewer.Documents = true
	found, err := refs.ResolvePrefix(ctx, r.db, who, kind, refs.Scope{}, prefix, viewer)
	if errors.Is(err, ErrNone) {
		return prefix, nil
	}
	return found.ID, err
}

func nonNil(text *string) string {
	if text == nil {
		return ""
	}
	return *text
}
