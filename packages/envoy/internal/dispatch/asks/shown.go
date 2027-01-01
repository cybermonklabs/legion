package asks

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Reads reads asks for the requests of people and agents.
type Reads struct {
	db     refs.BatchQueryer
	pool   Pool
	pooled bool
	tx     store.Tx
	sends  func(ctx context.Context, b *pgx.Batch) error
	ends   func(ctx context.Context, b *pgx.Batch) error
	Settings
}

// Settings are what the reads take from their server.
type Settings struct {
	// RewriteBound is how long a rewording by a model that gives no sign of life counts as running.
	RewriteBound time.Duration
	// QuestionWait is how long a rewording waits for the answer of the session that asked.
	QuestionWait time.Duration
	// Now is the time by the clock of the server.
	Now func() time.Time
	// Unread is told of an edit whose rewording by a model cannot be read. A read of older edits goes
	// on without it.
	Unread func(ctx context.Context, askID string, event int64, err error)
	// Kept says in a sentence what a rewording kept of the text before it.
	Kept func(kept []string) string
	// QueueNamed queues, for a request at a past time whose reader may not see every person named,
	// the read of whom they may see. What it returns says so of a person that an ask waits on, once
	// the batch has closed. For any other request it returns nil.
	QueueNamed func(ctx context.Context, b *pgx.Batch, ids []string) func(askID, person string) bool
}

// NewReads returns the reads of a server's pool.
func NewReads(pool Pool, settings Settings) *Reads {
	sends := func(ctx context.Context, b *pgx.Batch) error { return pool.SendBatchInOneTrip(ctx, b).Close() }
	return &Reads{db: pool, pool: pool, pooled: true, sends: sends, ends: sends, Settings: settings}
}

// In returns the reads of a transaction that writes, which see what it wrote.
func (r *Reads) In(tx refs.BatchQueryer) *Reads {
	sends := func(ctx context.Context, b *pgx.Batch) error { return tx.SendBatch(ctx, b).Close() }
	return &Reads{db: tx, pool: r.pool, sends: sends, ends: sends, Settings: r.Settings}
}

// InRead returns the reads of a transaction that writes nothing. In one of the request pool they read two facts as the tables' owner:
// which event opened an ask, since a reader of an ask may see a later event of it and not that one, and how many things refer to it.
func (r *Reads) InRead(tx store.Tx) *Reads {
	sends := func(ctx context.Context, b *pgx.Batch) error { return r.pool.SendTxBatchInOneTrip(ctx, tx, b).Close() }
	return &Reads{db: tx, pool: r.pool, tx: tx, sends: sends, ends: sends, Settings: r.Settings}
}

// Tx is the transaction of InRead or of OverSnapshot, or nil.
func (r *Reads) Tx() store.Tx { return r.tx }

// OverSnapshot runs read with the reads of a case. Those of a list that is read outside a transaction
// take two round trips or more, so they are of one snapshot of the database: a page draws an ask's words
// beside the Rewrite that wrote them, and both must be of one time. The first batch opens the snapshot
// and the last ends it, each in its own round trip. more says that read reads beyond the case: then
// the snapshot ends after read, in a round trip of its own. Asks that a case names take one round trip,
// and a snapshot only where the case is Judged. A read at a past time takes no snapshot: its cut holds
// each statement to one time.
func (r *Reads) OverSnapshot(ctx context.Context, c Case, more bool, read func(reads *Reads) error) error {
	if _, past := asof.CutFrom(ctx); past || !r.pooled || c.ids != nil && !c.judged {
		return read(r)
	}
	var snapshot *store.ReadSnapshot
	defer func() {
		if snapshot != nil {
			snapshot.Rollback(ctx)
		}
	}()
	over, ended := &Reads{pool: r.pool, Settings: r.Settings}, false
	over.sends = func(ctx context.Context, b *pgx.Batch) (err error) {
		if snapshot != nil {
			return r.pool.SendTxBatchInOneTrip(ctx, over.tx, b).Close()
		}
		if snapshot, err = r.pool.ReadSnapshot(ctx, b); err == nil {
			over.tx, over.db = snapshot.Tx(), snapshot.Tx()
		}
		return err
	}
	end := func(ctx context.Context, b *pgx.Batch) error {
		ended = true
		return snapshot.Commit(ctx, b)
	}
	over.ends = end
	if more || c.ids != nil {
		over.ends = over.sends
	}
	if err := read(over); err != nil || snapshot == nil || ended {
		return err
	}
	return end(ctx, &pgx.Batch{})
}

// Snapshot runs read over one snapshot of the database, which its first statement takes.
func (r *Reads) Snapshot(ctx context.Context, read func(tx store.Tx) error) error {
	return r.pool.InSnapshot(ctx, read)
}

// SnapshotTime is the statement that QueueSnapshotTime queues.
const SnapshotTime = `select statement_timestamp()`

// QueueSnapshotTime adds to the first batch of a snapshot the read of its time.
func QueueSnapshotTime(b *pgx.Batch, at *time.Time) {
	b.Queue(SnapshotTime).QueryRow(func(row pgx.Row) error {
		if err := row.Scan(at); err != nil {
			return fmt.Errorf("read the asks' snapshot time: %w", err)
		}
		return nil
	})
}

// Pool is what Reads runs its statements on outside a transaction.
type Pool interface {
	refs.BatchQueryer
	InSnapshot(ctx context.Context, read func(pgx.Tx) error) error
	ReadSnapshot(ctx context.Context, first *pgx.Batch) (*store.ReadSnapshot, error)
	SendBatchInOneTrip(ctx context.Context, b *pgx.Batch) pgx.BatchResults
	SendTxBatchInOneTrip(ctx context.Context, tx pgx.Tx, b *pgx.Batch) pgx.BatchResults
}

// Reader is who reads asks. Read answers what a request may show them, so its caller has judged
// the issue, the document or the ask that the case names; Across and Waiting judge each ask.
type Reader struct {
	Who model.Actor
	// Snoozes is the login whose snoozes the asks carry, or "" for none.
	Snoozes string
}

// Shown is an ask as its reader sees it: with the graph's answer, whose turn it is and whom it
// waits on.
type Shown struct {
	Ask
	// LastReply is the newest comment in the ask's thread, or nil.
	LastReply *model.AskLastReply
	// Issue or Document is what the ask stands on.
	Issue    *OnIssue
	Document *OnDocument
	// ScopeDocument is the document that the ask's text belongs to, or nil.
	ScopeDocument *string
	SnoozedUntil  *time.Time
	LastActivity  *time.Time
}

// OnIssue is the issue that an ask stands on. ResolvedPriority and PriorityFrom are what Waiting,
// Across and a case that is Resolved read.
type OnIssue struct {
	Key, Title                 string
	Status, Assignee           *string
	Priority, ResolvedPriority *int
	PriorityFrom               *string
}

// OnDocument is the project's document that an ask stands on.
type OnDocument struct{ Project, Slug, Name string }

// Answer is what Read answers.
type Answer struct {
	Asks []Shown
	// Total counts the asks of a case that takes a Page, over all its pages, and OnHuman and OnAgent
	// the open ones of Across by whose turn it is. OnHuman leaves out what Filter.AwakeAt says.
	Total, OnHuman, OnAgent int
	// Viewer is the access that Across or Waiting chose the asks by. For the other cases it is nil, and
	// where a list of no Place holds no ask.
	Viewer *model.Viewer

	Resolved bool
	// Undecoded are the asks that OpenQuestions and OpenInDocument leave out, since a stored value of
	// each cannot be read. Every other case fails on such an ask.
	Undecoded []*UndecodableError

	ids     []string
	hangs   hanging
	planned bool
}

// Page is the part of a list that a request asks for. A nil Page is the whole list, not counted. With
// a Limit of 0 the asks are counted and none is read.
type Page struct{ Limit, Offset int }

// Case is one of the reads below. They are all the reads of whole asks that a request makes.
type Case struct {
	write func(s *statement)
	page  *Page
	hangs hanging
	// ids are the asks of a case that names them, so that what hangs on them goes in the same round
	// trip as their rows.
	ids []string
	// judged says that the same batch judges the request. A case that names its asks then takes a
	// snapshot too, so that the judgement holds for every row.
	judged   bool
	one      bool
	unscoped bool
	lenient  bool
	planned  bool
	resolved bool
	// waits narrows by whom an ask waits on, which a read at a past time may not know.
	waits bool
}

// Judged returns the case for a request that is judged in the same batch.
func (c Case) Judged() Case {
	c.judged = true
	return c
}

// IsOne says that the case is of One.
func (c Case) IsOne() bool { return c.one }

type hanging int

const (
	opening hanging = iota + 1
	mentioned
	parted
	reworded
)

// The states that a list can be of. StateAll is any.
const StateAll = "all"

// One reads the ask with the id. It fails with ErrNone where there is none or it was hidden
// (access.Hide), whatever what hangs on it answers.
func One(id string) Case {
	if canonical, whole := access.CanonicalID(id); whole {
		id = canonical
	}
	return Case{write: byID(id), one: true, ids: []string{id}, hangs: reworded}
}

// Planned reads what hangs on the asks of a case by the plan that suits any of them.
func (c Case) Planned() Case {
	c.planned = true
	return c
}

// Resolved reads with each ask the priority that its issue resolves to, and the issue which that
// priority comes from. Its reader may not see that issue (access.ShowsIssueKey).
func (c Case) Resolved() Case {
	c.resolved = true
	return c
}

// Written is One for the answer to a write of the ask.
func Written(id string) Case {
	written := One(id)
	written.one, written.hangs, written.unscoped = false, parted, true
	return written
}

func byID(id string) func(*statement) {
	return func(s *statement) {
		s.where(`a.id = ` + s.arg(id))
		s.orderBy(`a.id`)
	}
}

// OfIssue reads the asks on an issue, the oldest first, and of those in a state the ones that the
// graph holds in it. With a page the case is Resolved.
func OfIssue(key, state string, page *Page) Case {
	return Case{page: page, hangs: reworded, resolved: page != nil, write: func(s *statement) {
		s.where(`a.issue_key = `+s.arg(key), rows.IssueKey)
		s.inState(state)
		s.orderBy(oldestFirst, rows.CreatedAt)
	}}
}

// OfOwner is OfIssue or OfDocument, by what the ask stands on.
func OfOwner(issueKey, artifactID *string, state string, page *Page) Case {
	if issueKey != nil {
		return OfIssue(*issueKey, state, page)
	}
	return OfDocument(nonNil(artifactID), state, page)
}

// OfDocument is OfIssue for the asks on a project's document.
func OfDocument(id, state string, page *Page) Case {
	return Case{page: page, hangs: reworded, resolved: page != nil, write: func(s *statement) {
		s.where(`a.artifact_id = `+s.arg(id), rows.ArtifactID)
		s.inState(state)
		s.orderBy(oldestFirst, rows.CreatedAt)
	}}
}

// OpenInDocument reads the open asks on an issue whose blocks a document holds. It leaves out an ask
// with a stored value that cannot be read, and names it in Undecoded.
func OpenInDocument(key, document string) Case {
	return Case{hangs: reworded, lenient: true, write: func(s *statement) {
		s.where(`a.issue_key = `+s.arg(key), rows.IssueKey)
		s.inState(rows.StateOpen)
		s.where(`a.block_artifact_id = `+s.arg(document)+`::uuid`, rows.BlockArtifactID)
		s.orderBy(oldestFirst, rows.CreatedAt)
	}}
}

func aboutDocument(key, document string, sources []string, state string, withOpen bool) Case {
	return Case{hangs: reworded, write: func(s *statement) {
		issue, held := s.arg(key), s.arg(document)
		s.where(`a.issue_key = `+issue, rows.IssueKey)
		s.where(`exists (select 1 from artifacts doc where doc.id = ` + held + `::uuid and doc.issue_key = ` + issue + ` and doc.kind = 'doc')`)
		s.where(`(coalesce(a.block_artifact_id, (a.anchor->>'artifact_id')::uuid) = `+held+`::uuid
			or a.id = any(`+s.arg(sources)+`::uuid[]) or (`+s.arg(withOpen)+`::boolean and a.node_open))`,
			rows.BlockArtifactID, rows.Anchor, rows.NodeOpen)
		s.inState(state)
		s.orderBy(oldestFirst, rows.CreatedAt)
	}}
}

// AboutDocument is the case of the asks on an issue about one of its documents, in a state: those of
// the document's blocks and quotes, and the sources of the questions that it copied. withOpen adds
// the issue's other open asks.
func (r *Reads) AboutDocument(ctx context.Context, key, document, state string, withOpen bool) (Case, error) {
	copies, err := refs.DocumentCopiedFrom(ctx, r.db, document)
	if err != nil {
		return Case{}, err
	}
	sources := make([]string, 0, len(copies))
	for _, copy := range copies {
		sources = append(sources, copy.Ask)
	}
	return aboutDocument(key, document, sources, state, withOpen), nil
}

// Picked reads the asks with the ids, in their order: those of a page of threads.
func Picked(ids []string) Case {
	return Case{ids: ids, hangs: reworded, write: func(s *statement) {
		picked := s.arg(ids) + `::uuid[]`
		s.where(`a.id = any(` + picked + `)`)
		s.orderBy(`array_position(` + picked + `, a.id)`)
	}}
}

// OpenQuestions reads the asks on an issue that stand open in its spec, in a block that waits on a
// person. It leaves out an ask with a stored value that cannot be read, and names it in Undecoded.
func OpenQuestions(key, spec string) Case {
	return Case{hangs: mentioned, lenient: true, write: func(s *statement) {
		s.where(`a.issue_key = `+s.arg(key), rows.IssueKey)
		s.where(`a.block_artifact_id = `+s.arg(spec)+`::uuid`, rows.BlockArtifactID, rows.BlockID)
		s.where(`exists (
			select 1 from document_blocks d
			where d.artifact_id = a.block_artifact_id and d.block_id = a.block_id and d.type = any(` + s.arg(pmdoc.WaitingTypes()) + `::text[]))`)
		s.open = true
		s.orderBy(oldestFirst, rows.CreatedAt)
	}}
}

// Order is what a list of asks goes by.
type Order int

const (
	// Oldest is the time of the ask and then its id, neither of which changes.
	Oldest Order = iota
	// Urgent is the priority that the issue of the ask resolves to, none last, and then as Oldest. All
	// asks of a Place have one priority, so a list of a Place under it is in the order of Oldest.
	Urgent
	// Active is the time of the last activity in the ask's thread, and then its id.
	Active
)

// Filter narrows Across. A zero field narrows nothing. Participant is a login or a session that wrote
// the ask, a reply to it, its answer or its resolution. AwakeAt narrows no list: it leaves out of
// Answer.OnHuman the asks that WaitsOn put off to a later time.
type Filter struct {
	Place    *Place
	State    string
	Projects []string
	// WaitsOn is a login that the asks wait on.
	WaitsOn       *string
	WaitsOnNobody bool
	AwakeAt       *time.Time
	Session       string
	Kind          string
	From, To      *time.Time
	// IDs, where it is not nil, are the only asks.
	IDs         []string
	Participant string
	Order       Order
	Descending  bool
}

// Place is an issue, a document of a project, or the Document of an Issue, which WithOpen gives the other
// open asks of its issue too. ReadDocument reads a Document before its list, since the issue that it is of
// decides which asks are about it. Judge then refuses a document whose asks the request cannot list.
type Place struct {
	Issue, Document string
	WithOpen        bool
	Judge           func(Placed) error

	noText bool
}

// Placed is the Issue that a document is of, or the agent in whose conversation a file is, by its Session.
type Placed struct {
	Issue, Session *string
}

// Across reads the asks of every project that the reader finds in a list, or those of a Place. An open
// one of no Place is open by its row and by the graph, on an issue that is open too. credential is the
// request's. The case is Resolved. At a past time the document of a Place is a project's, and no filter
// names whom the asks wait on.
func Across(credential []byte, filter Filter, page *Page) Case {
	order := filter.Order
	if order == Urgent && filter.Place != nil {
		order = Oldest
	}
	return Case{page: page, hangs: reworded, resolved: true, write: func(s *statement) {
		s.turns = true
		switch {
		case filter.Place != nil:
			s.placed = true
			s.at(*filter.Place)
			s.inState(filter.State)
		case filter.State == rows.StateOpen:
			s.terms = append(s.terms, s.sees(credential))
			s.where(`a.open and a.issue_open`, rows.Open, rows.IssueOpen)
			s.openAtCut(filter)
		default:
			s.terms = append(s.terms, s.sees(credential))
			s.inState(filter.State)
		}
		if len(filter.Projects) > 0 {
			s.where(`a.project_key = any(`+s.arg(filter.Projects)+`::text[])`, rows.ProjectKey)
		}
		if filter.WaitsOnNobody {
			s.where(`a.person is null`, rows.Person)
		} else if filter.WaitsOn != nil {
			s.where(rows.WaitsOn(s.arg(*filter.WaitsOn)), rows.AskedOf, rows.Person)
			s.awakeFor, s.awakeAt = *filter.WaitsOn, filter.AwakeAt
		}
		if filter.Session != "" {
			s.where(`a.author->>'kind' = 'session' and a.author->>'id' = `+s.arg(filter.Session), rows.Author)
		}
		if filter.Kind != "" {
			s.where(`a.kind = `+s.arg(filter.Kind), rows.Kind)
		}
		if filter.From != nil {
			s.where(`a.created_at >= `+s.arg(*filter.From), rows.CreatedAt)
		}
		if filter.To != nil {
			s.where(`a.created_at < `+s.arg(*filter.To), rows.CreatedAt)
		}
		if filter.IDs != nil {
			s.where(`a.id = any(` + s.arg(filter.IDs) + `::uuid[])`)
		}
		if filter.Participant != "" {
			s.where(wroteIn(s.arg(filter.Participant)), rows.Author, rows.AnsweredBy, rows.Resolution)
		}
		s.orderAs(order, filter.Descending)
	}}
}

func (s *statement) at(place Place) {
	if place.Document != "" && place.Issue == "" {
		s.where(`a.artifact_id = `+s.arg(place.Document)+`::uuid`, rows.ArtifactID)
		return
	}
	s.where(`a.issue_key = `+s.arg(place.Issue), rows.IssueKey)
	if place.Document == "" {
		return
	}
	held := s.arg(place.Document)
	s.where(`(coalesce(a.block_artifact_id, (a.anchor->>'artifact_id')::uuid) = `+held+`::uuid
			or a.id::text = any(array(`+refs.CopiedAsks(held)+`)) or (`+s.arg(place.WithOpen)+`::boolean and a.node_open))`,
		rows.BlockArtifactID, rows.Anchor, rows.NodeOpen)
	if place.noText {
		s.where(`false`)
	}
}

func (s *statement) orderAs(order Order, descending bool) {
	direction, none := ``, ` nulls last`
	if descending {
		direction, none = ` desc`, ` nulls first`
	}
	switch order {
	case Oldest:
		s.orderBy(`a.created_at`+direction+`, a.id`+direction, rows.CreatedAt)
	case Urgent:
		s.urgent = true
		s.orderBy(refs.IssuePriorityResolved+direction+none+`, a.created_at`+direction+`, a.id`+direction, rows.CreatedAt)
	case Active:
		s.activity = lastActivity(`(select max(c.created_at) from comments c where c.ask_id = a.id)`)
		s.orderBy(`last_activity_at`+direction+`, a.id`+direction, rows.CreatedAt, rows.AnsweredAtText, rows.Resolution)
	}
}

// ReadDocument reads the Document of a place and judges it, in the round trip of what first holds, which
// refuses a document that is not there. The place that it returns names the issue that the document is of.
func (r *Reads) ReadDocument(ctx context.Context, first *pgx.Batch, place Place) (Place, error) {
	var placed Placed
	var kind string
	first.Queue(`select d.issue_key, d.session_id, d.kind from artifacts d where d.id = $1::uuid`, place.Document).QueryRow(func(row pgx.Row) error {
		return row.Scan(&placed.Issue, &placed.Session, &kind)
	})
	if err := r.Send(ctx, first); err != nil {
		return Place{}, err
	}
	if err := place.Judge(placed); err != nil {
		return Place{}, err
	}
	place.Issue, place.noText = nonNil(placed.Issue), kind != "doc"
	return place, nil
}

// Waiting reads the open asks of every project that the reader finds in a list, on open issues,
// each with the priority that its issue resolves to. credential is the request's, project narrows
// to one, and of, where it is not nil, to those that wait on that login. With nobody it lists those
// that wait on none.
func Waiting(credential []byte, project string, of *string, nobody bool) Case {
	return Case{hangs: reworded, waits: of != nil || nobody, write: func(s *statement) {
		s.terms = append(s.terms, s.sees(credential))
		s.resolved = true
		in := s.arg(project)
		waiting := `a.open and a.issue_open and (` + in + ` = '' or a.project_key = ` + in + `)`
		s.terms = append(s.terms, subjectsOf(rows.Seen(s.viewer, rows.IssueKey, rows.ProjectKey, rows.Open, rows.IssueOpen), waiting),
			refs.IssuePriorityTerms)
		s.join(refs.IssuePriorityJoinOn(`a.issue_key`))
		s.where(waiting)
		if nobody {
			s.where(`a.person is null`)
		} else if of != nil {
			s.where(rows.WaitsOn(s.arg(*of)))
		}
		s.orderBy(refs.IssuePriorityResolved + ` asc nulls last, a.turn desc, ` + active + ` desc, a.id desc`)
	}}
}

const (
	oldestFirst = `a.created_at, a.id`
	active      = `coalesce(a.last_reply_at, a.created_at)`
)

// A statement reads the asks of a case. reads are the columns that the conditions and the order name. A
// Resolved case picks its asks by them before it reads the asks whole: PostgreSQL looks up all that a select
// names before it sorts, so a list that reads its asks whole and then cuts pays for every ask it leaves out.
type statement struct {
	args       []any
	conditions []string
	reads      []rows.Column
	terms      []string
	joins      string
	order      string
	viewer     string
	resolved   bool
	open       bool
	cut        *time.Time
	placed     bool
	turns      bool
	awakeFor   string
	awakeAt    *time.Time
	urgent     bool
	activity   string
}

func (s *statement) with() string {
	if len(s.terms) == 0 {
		return ``
	}
	return `with recursive ` + strings.Join(s.terms, `,
		`) + `
	`
}

func subjectsOf(asks, condition string) string {
	return `subjects as (
			select distinct a.issue_key as key
			from ` + asks + ` a
			where a.issue_key is not null and ` + condition + `
		)`
}

func (s *statement) arg(value any) string {
	s.args = append(s.args, value)
	return "$" + strconv.Itoa(len(s.args))
}

// sees makes the statement judge each ask by what the credential may see, which its with clause
// resolves once.
func (s *statement) sees(credential []byte) string {
	s.viewer = `(select arg from ask_visibility)`
	return `ask_visibility as materialized (select ` + access.ResolveArgumentSQL(s.arg(string(credential))) + ` as arg)`
}

func (s *statement) where(condition string, reads ...rows.Column) {
	s.conditions = append(s.conditions, condition)
	s.reads = append(s.reads, reads...)
}

func (s *statement) orderBy(order string, reads ...rows.Column) {
	s.order = order
	s.reads = append(s.reads, reads...)
}

func (s *statement) join(joined string) { s.joins += "\n\t" + joined }

func (s *statement) inState(state string) {
	if state != StateAll {
		s.where(`a.state = `+s.arg(state), rows.State)
	}
}

func (s *statement) openAtCut(filter Filter) {
	if s.cut == nil {
		return
	}
	const project = `coalesce(i.project_key, ar.project_key)`
	named := access.OwnedRowClause(project, `ar.session_id`, s.viewer)
	if len(filter.Projects) > 0 {
		named += ` and ` + project + ` = any(` + s.arg(filter.Projects) + `::text[])`
	}
	if filter.Session != "" {
		named += ` and a.author->>'kind' = 'session' and a.author->>'id' = ` + s.arg(filter.Session)
	}
	s.where(`a.id = any(array(` + asof.OpenAskCandidates(s.arg(*s.cut)+`::timestamptz`, named) + `))`)
}

func (s *statement) from(columns []rows.Column) string {
	slices.Sort(columns)
	columns = slices.Compact(columns)
	if s.viewer != "" {
		return ` from ` + rows.Seen(s.viewer, columns...) + ` a`
	}
	return ` from ` + rows.Judged(columns...) + ` a`
}

func (s *statement) filter() string {
	if len(s.conditions) == 0 {
		return ""
	}
	return `
	where ` + strings.Join(s.conditions, `
	  and `)
}

var wholeColumns = append(slices.Clone(rows.Whole), rows.State, rows.NodeOpen, rows.Open, rows.IssueOpen, rows.ProjectKey)

func (s *statement) count(b *pgx.Batch, answer *Answer) {
	columns, into, args := append(slices.Clone(s.reads), rows.ID), []any{&answer.Total}, slices.Clone(s.args)
	counted := `count(*)` + s.from(columns) + s.filter()
	if s.turns {
		into = append(into, &answer.OnHuman, &answer.OnAgent)
		counted = s.countTurns(&args)
	}
	b.Queue(s.with()+`select `+counted, args...).QueryRow(func(row pgx.Row) error {
		if err := row.Scan(into...); err != nil {
			return fmt.Errorf("count the asks: %w", err)
		}
		return nil
	})
}

// countTurns counts the asks of the statement, and the open ones by whose turn it is. At a Place most
// asks are closed, so there the turn is looked up in a select of the open ones alone.
func (s *statement) countTurns(args *[]any) string {
	columns := append(slices.Clone(s.reads), rows.ID)
	turning := append(slices.Clone(columns), rows.NodeOpen, rows.Turn)
	if s.placed {
		waiting := *s
		waiting.conditions = append(slices.Clone(s.conditions), `a.node_open`)
		return `(select count(*)` + s.from(columns) + s.filter() + `),
		count(*) filter (where a.turn = 'human'),
		count(*) filter (where a.turn = 'agent')` + waiting.from(turning) + waiting.filter()
	}
	awake := ``
	if s.awakeAt != nil {
		*args = append(*args, s.awakeFor, *s.awakeAt)
		awake = fmt.Sprintf(` and not exists (select 1 from %s sn where sn.ask_id = a.id and sn.login = $%d and sn.snoozed_until > $%d)`,
			rows.SnoozedUnchecked, len(*args)-1, len(*args))
	}
	return `count(*),
		count(*) filter (where a.node_open and a.turn = 'human'` + awake + `),
		count(*) filter (where a.node_open and a.turn = 'agent')` + s.from(turning) + s.filter()
}

var (
	wholeSelect   = `select ` + rows.WholeOf(`a`) + `, `
	scopeDocument = refs.AskScopeColumn(`a`, `sp`) + `::text`
	scopeJoin     = `
	` + refs.AskScopeJoin(`a`, `sp`)
)

func (s *statement) list(reader Reader, c Case) string {
	priority, snoozed, scope, viewer := `null::int, null::text`, `null::timestamptz`, `null::text`, cmp.Or(s.viewer, `null::jsonb`)
	if s.resolved || c.resolved {
		priority = refs.IssuePriorityColumns
	}
	if reader.Snoozes != "" && s.cut == nil {
		snoozed = `sn.snoozed_until`
		s.join(`left join ` + rows.SnoozedUnchecked + ` sn on sn.ask_id = a.id and sn.login = ` + s.arg(reader.Snoozes))
	}
	if !c.unscoped {
		scope = readerScope(s.arg(refs.VisibilityArg(reader.Who)))
	}
	if c.resolved && !s.resolved {
		s.resolve(c.page)
	}
	activity := `null::timestamptz`
	if s.activity != "" {
		activity = `(select picked.last_activity_at from picked where picked.id = a.id) as last_activity_at`
	}
	return s.with() + wholeSelect + priority + `, ` + snoozed + `, ` + scopeDocument + `, ` + scope + `, ` + viewer + `, ` + activity +
		s.from(slices.Clone(wholeColumns)) + scopeJoin + s.joins + s.filter() + `
	order by ` + s.order
}

func (s *statement) paged(page *Page) string {
	paged := `
		order by ` + s.order
	if page != nil {
		paged += ` limit ` + s.arg(page.Limit) + ` offset ` + s.arg(page.Offset)
	}
	return paged
}

func (s *statement) resolve(page *Page) {
	found := s.from(append(slices.Clone(s.reads), rows.ID, rows.IssueKey)) + s.filter()
	if s.urgent {
		s.terms = append(s.terms, `matching as materialized (select a.id, a.issue_key, a.created_at`+found+`)`, subjectsOf(`matching`, `true`), refs.IssuePriorityTerms,
			`picked as materialized (select a.id from matching a `+refs.IssuePriorityJoinOn(`a.issue_key`)+s.paged(page)+`)`)
	} else {
		activity := ``
		if s.activity != "" {
			activity = `, ` + s.activity + ` as last_activity_at`
		}
		s.terms = append(s.terms, `picked as materialized (select a.id, a.issue_key`+activity+found+s.paged(page)+`)`, subjectsOf(`picked`, `true`), refs.IssuePriorityTerms)
	}
	s.join(refs.IssuePriorityJoinOn(`a.issue_key`))
	s.viewer, s.conditions = ``, []string{`a.id = any(array(select picked.id from picked))`}
}

var readerScopes sync.Map

func readerScope(param string) string {
	if written, ok := readerScopes.Load(param); ok {
		return written.(string)
	}
	written, _ := readerScopes.LoadOrStore(param, refs.ScopeColumn(string(refs.ItemAsk), `a.id`, param))
	return written.(string)
}

// Read reads the asks of a case for reader.
func (r *Reads) Read(ctx context.Context, reader Reader, c Case) (answer Answer, err error) {
	err = r.OverSnapshot(ctx, c, false, func(reads *Reads) error {
		answer, err = reads.ReadWith(ctx, &pgx.Batch{}, reader, c, func(*pgx.Batch, *Answer, []string) {})
		return err
	})
	return answer, err
}

// ReadWith is Read for a request that reads more than the asks. What first holds goes before them
// in the same round trip, and an error of it wins over theirs. beside queues, by their ids, what
// goes in the round trip of what hangs on them. The answer holds their rows by then, unless the case
// names its asks.
func (r *Reads) ReadWith(ctx context.Context, first *pgx.Batch, reader Reader, c Case, beside func(b *pgx.Batch, answer *Answer, ids []string)) (Answer, error) {
	answer, err := r.Queue(ctx, first, reader, c)
	if err != nil {
		return Answer{}, err
	}
	hanging := first
	if c.ids == nil {
		if err := r.Send(ctx, first); err != nil {
			return Answer{}, err
		}
		if len(answer.Asks) == 0 {
			return *answer, nil
		}
		hanging = &pgx.Batch{}
	}
	give := r.QueueBeside(ctx, hanging, reader.Who, answer)
	beside(hanging, answer, answer.ids)
	if err := r.ends(ctx, hanging); err != nil {
		return Answer{}, err
	}
	return *answer, give()
}

// AskUnchecked reads the ask with the id for the server itself, with the event that opened it. It fails
// as One does.
func (r *Reads) AskUnchecked(ctx context.Context, id string) (Ask, error) {
	one := One(id)
	one.hangs, one.unscoped = opening, true
	answer, err := r.Read(ctx, Reader{}, one)
	if err != nil {
		return Ask{}, err
	}
	return answer.Asks[0].Ask, nil
}

// Queue adds the read of a case to a batch that reads more than asks. The answer is there once the
// batch has closed, and whole once QueueBeside has read what hangs on its asks. Only One fails, with
// ErrNone, for an ask that was hidden.
func (r *Reads) Queue(ctx context.Context, b *pgx.Batch, reader Reader, c Case) (*Answer, error) {
	answer := &Answer{Asks: []Shown{}, ids: c.ids, hangs: c.hangs, planned: c.planned}
	if c.one && access.HidesID(ctx, c.ids[0]) {
		return nil, ErrNone
	}
	var s statement
	if cut, atCut := asof.CutFrom(ctx); atCut {
		s.cut = new(cut.Time())
	}
	c.write(&s)
	answer.Resolved = s.resolved || c.resolved
	if c.page != nil {
		s.count(b, answer)
		if c.page.Limit == 0 {
			return answer, nil
		}
	}
	statement := s.list(reader, c)
	b.Queue(statement, s.args...).Query(func(found pgx.Rows) error {
		for found.Next() {
			var holder, scope *string
			var viewer []byte
			var activity *time.Time
			shown, err := ScanShown(found, &holder, &scope, &viewer, &activity)
			if undecodable, ok := errors.AsType[*UndecodableError](err); ok && c.lenient {
				answer.Undecoded = append(answer.Undecoded, undecodable)
				continue
			}
			if err != nil {
				return err
			}
			if viewer != nil && answer.Viewer == nil {
				chosenBy, err := access.ArgumentViewer(viewer)
				if err != nil {
					return err
				}
				answer.Viewer = &chosenBy
			}
			if s.open && shown.State != rows.StateOpen || s.cut != nil && c.waits && shown.WaitingOnPerson == "" {
				continue
			}
			shown.ScopeDocument, shown.LastActivity = holder, activity
			if !c.unscoped {
				shown.Scope = model.ScopeNamed(scope)
			}
			answer.Asks = append(answer.Asks, shown)
		}
		if err := found.Err(); err != nil {
			return fmt.Errorf("read the asks: %w", err)
		}
		if c.one && len(answer.Asks) == 0 {
			return ErrNone
		}
		return nil
	})
	return answer, nil
}

// QueueBeside adds what hangs on the asks of an answer to a batch. The answer has it once the batch
// has closed and the function returned has run.
func (r *Reads) QueueBeside(ctx context.Context, b *pgx.Batch, who model.Actor, answer *Answer) func() error {
	if answer.ids == nil {
		answer.ids = distinctIDs(answer.asks())
	}
	give := r.hang(ctx, b, who, answer.ids, answer.hangs, answer.planned)
	return func() error { return give(answer.asks()) }
}

func (a *Answer) asks() []*Ask {
	listed := make([]*Ask, len(a.Asks))
	for index := range a.Asks {
		listed[index] = &a.Asks[index].Ask
	}
	return listed
}

// ScanShown reads the columns that rows.WholeOf lists, the priority that the ask's issue resolves to
// with its source, and until when the ask is put off. Into extra it reads the columns that follow.
func ScanShown(row pgx.Row, extra ...any) (Shown, error) {
	var shown Shown
	var replyAuthor, nodeAnswer []byte
	var repliedAt *time.Time
	var turn string
	var person, title, project, slug, name *string
	var issue OnIssue
	ask, err := scanPlaced(row, append([]any{
		&replyAuthor, &repliedAt, &turn, &person, &nodeAnswer,
		&title, &issue.Status, &issue.Assignee, &issue.Priority, &project, &slug, &name,
		&issue.ResolvedPriority, &issue.PriorityFrom, &shown.SnoozedUntil,
	}, extra...)...)
	if err != nil {
		return Shown{}, err
	}
	node, err := readNodeAnswer(nodeAnswer)
	if err != nil {
		return Shown{}, &UndecodableError{AskID: ask.ID, Value: "node's answer", Err: err}
	}
	node.ApplyTo(&ask)
	if ask.State == rows.StateOpen {
		ask.WaitingOn = turn
	}
	if person != nil {
		ask.WaitingOnPerson = *person
	}
	shown.Ask = ask
	if title != nil {
		issue.Key, issue.Title = *ask.IssueKey, *title
		shown.Issue = &issue
	}
	if project != nil {
		shown.Document = &OnDocument{Project: *project, Slug: *slug, Name: *name}
	}
	if repliedAt == nil {
		return shown, nil
	}
	shown.LastReply = &model.AskLastReply{CreatedAt: *timestamp(repliedAt)}
	if err := json.Unmarshal(replyAuthor, &shown.LastReply.Author); err != nil {
		return Shown{}, &UndecodableError{AskID: ask.ID, Value: "newest reply's author", Err: err}
	}
	return shown, nil
}
