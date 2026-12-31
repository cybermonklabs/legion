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
	db    refs.BatchQueryer
	pool  Pool
	sends func(ctx context.Context, b *pgx.Batch) pgx.BatchResults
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
	return &Reads{db: pool, pool: pool, sends: pool.SendBatchInOneTrip, Settings: settings}
}

// In returns the reads of a transaction that writes, which see what it wrote.
func (r *Reads) In(tx refs.BatchQueryer) *Reads {
	return &Reads{db: tx, pool: r.pool, sends: tx.SendBatch, Settings: r.Settings}
}

// InRead returns the reads of a transaction of the pool that writes nothing.
func (r *Reads) InRead(tx store.Tx) *Reads {
	return &Reads{db: tx, pool: r.pool, Settings: r.Settings, sends: func(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
		return r.pool.SendTxBatchInOneTrip(ctx, tx, b)
	}}
}

// Snapshot runs read over one snapshot of the database, which its first statement takes.
func (r *Reads) Snapshot(ctx context.Context, read func(tx store.Tx) error) error {
	return pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error { return read(tx) })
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
	BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error)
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
	ApprovalRequestKey
}

// OnIssue is the issue that an ask stands on. ResolvedPriority and PriorityFrom are what Waiting
// alone reads.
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
	// the open ones of Across by whose turn it is.
	Total, OnHuman, OnAgent int
	// Viewer is the access that Across or Waiting chose the asks by. It is nil where there are none,
	// and for the other cases.
	Viewer *model.Viewer
	// Undecoded are the asks that OpenQuestions leaves out, since a stored value of each cannot be
	// read. Every other case fails on such an ask.
	Undecoded []*UndecodableError

	ids     []string
	hangs   hanging
	planned bool
}

// Page is the part of a list that a request asks for. A nil Page is the whole list, not counted.
type Page struct{ Limit, Offset int }

// Case is one of the reads below. They are all the reads of whole asks that a request makes.
type Case struct {
	write func(s *statement)
	page  *Page
	hangs hanging
	// ids are the asks of a case that names them, so that what hangs on them goes in the same round
	// trip as their rows.
	ids             []string
	one             bool
	unscoped        bool
	lenient         bool
	planned         bool
	approvalRequest bool
	// waits narrows by whom an ask waits on, which a read at a past time may not know.
	waits bool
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

// WithApprovalRequest takes the request time and sequence from the same event as each approval.
func (c Case) WithApprovalRequest() Case {
	c.approvalRequest = true
	return c
}

// Written is One for the answer to a write of the ask.
func Written(id string) Case { return Case{write: byID(id), hangs: parted, unscoped: true} }

func byID(id string) func(*statement) {
	return func(s *statement) {
		s.where(`a.id = ` + s.arg(id))
		s.orderBy(`a.id`)
	}
}

// OfIssue reads the asks on an issue, the oldest first, and of those in a state the ones that the
// graph holds in it.
func OfIssue(key, state string, page *Page) Case {
	return Case{page: page, hangs: reworded, write: func(s *statement) {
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
	return Case{page: page, hangs: reworded, write: func(s *statement) {
		s.where(`a.artifact_id = `+s.arg(id), rows.ArtifactID)
		s.inState(state)
		s.orderBy(oldestFirst, rows.CreatedAt)
	}}
}

// OpenInDocument reads the open asks on an issue whose blocks a document holds.
func OpenInDocument(key, document string) Case {
	return Case{hangs: reworded, write: func(s *statement) {
		s.where(`a.issue_key = ` + s.arg(key))
		s.inState(rows.StateOpen)
		s.where(`a.block_artifact_id = ` + s.arg(document) + `::uuid`)
		s.orderBy(oldestFirst)
	}}
}

func aboutDocument(key, document string, sources []string, state string, withOpen bool) Case {
	return Case{hangs: reworded, write: func(s *statement) {
		issue, held := s.arg(key), s.arg(document)
		s.where(`a.issue_key = ` + issue)
		s.where(`exists (select 1 from artifacts doc where doc.id = ` + held + `::uuid and doc.issue_key = ` + issue + ` and doc.kind = 'doc')`)
		s.where(`(coalesce(a.block_artifact_id, (a.anchor->>'artifact_id')::uuid) = ` + held + `::uuid
			or a.id = any(` + s.arg(sources) + `::uuid[]) or (` + s.arg(withOpen) + `::boolean and a.node_open))`)
		s.inState(state)
		s.orderBy(oldestFirst)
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
		s.where(`a.issue_key = ` + s.arg(key))
		s.where(`a.block_artifact_id = ` + s.arg(spec) + `::uuid`)
		s.where(`exists (
			select 1 from document_blocks d
			where d.artifact_id = a.block_artifact_id and d.block_id = a.block_id and d.type = any(` + s.arg(pmdoc.WaitingTypes()) + `::text[]))`)
		s.open = true
		s.orderBy(oldestFirst)
	}}
}

// Filter narrows Across. A zero field narrows nothing.
type Filter struct {
	State    string
	Projects []string
	// WaitsOn is a login that the asks wait on.
	WaitsOn       *string
	WaitsOnNobody bool
	Session       string
	From, To      *time.Time
	// IDs, where it is not nil, are the only asks.
	IDs []string
	// Created orders by the time of the ask alone, and Descending the other way round.
	Created, Descending bool
}

// Across reads the asks of every project that the reader finds in a list. An open one is open by
// its row and by the graph, on an issue that is open too. credential is the request's.
func Across(credential []byte, filter Filter, page *Page) Case {
	return Case{page: page, hangs: reworded, write: func(s *statement) {
		s.with = `with ` + s.sees(credential) + `
	`
		if filter.State == rows.StateOpen {
			s.where(`a.open and a.issue_open`, rows.Open, rows.IssueOpen)
		} else {
			s.inState(filter.State)
		}
		if len(filter.Projects) > 0 {
			s.where(`a.project_key = any(`+s.arg(filter.Projects)+`::text[])`, rows.ProjectKey)
		}
		if filter.WaitsOnNobody {
			s.where(`a.person is null`, rows.Person)
		} else if filter.WaitsOn != nil {
			s.where(rows.WaitsOn(s.arg(*filter.WaitsOn)), rows.AskedOf, rows.Person)
		}
		if filter.Session != "" {
			s.where(`a.author->>'kind' = 'session' and a.author->>'id' = `+s.arg(filter.Session), rows.Author)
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
		switch {
		case filter.Created && filter.Descending:
			s.orderBy(`a.created_at desc, a.id desc`, rows.CreatedAt)
		case filter.Created:
			s.orderBy(oldestFirst, rows.CreatedAt)
		case filter.Descending:
			s.orderBy(`a.issue_priority desc nulls first, a.turn asc, `+active+` asc, a.id asc`, urgent...)
		default:
			s.orderBy(`a.issue_priority asc nulls last, a.turn desc, `+active+` desc, a.id desc`, urgent...)
		}
	}}
}

// Waiting reads the open asks of every project that the reader finds in a list, on open issues,
// each with the priority that its issue resolves to. credential is the request's, project narrows
// to one, and of, where it is not nil, to those that wait on that login. With nobody it lists those
// that wait on none.
func Waiting(credential []byte, project string, of *string, nobody bool) Case {
	return Case{hangs: reworded, waits: of != nil || nobody, write: func(s *statement) {
		sees := s.sees(credential)
		s.resolved = true
		in := s.arg(project)
		waiting := `a.open and a.issue_open and (` + in + ` = '' or a.project_key = ` + in + `)`
		s.with = `with recursive ` + sees + `,
		subjects as (
			select distinct a.issue_key as key
			from ` + rows.Seen(s.viewer, rows.IssueKey, rows.ProjectKey, rows.Open, rows.IssueOpen) + ` a
			where a.issue_key is not null and ` + waiting + `
		), ` + refs.IssuePriorityTerms + `
	`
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

// WaitingScope narrows the waiting asks that a request may see.
type WaitingScope struct {
	Projects, ExcludeProjects         []string
	Kind, Turn, ExcludeQuestionPrefix string
}

// InWaitingScope applies the same Inbox filters to full and keys reads.
func (c Case) InWaitingScope(scope WaitingScope) Case {
	write := c.write
	c.write = func(s *statement) {
		write(s)
		if len(scope.Projects) != 0 || len(scope.ExcludeProjects) != 0 {
			s.where(ProjectScopePredicate(`a.project_key`, s.arg(scope.Projects), s.arg(scope.ExcludeProjects)))
		}
		if scope.Kind != "" {
			s.where(`a.kind = ` + s.arg(scope.Kind))
		}
		if scope.Turn != "" {
			s.where(`a.turn = ` + s.arg(scope.Turn))
		}
		if scope.ExcludeQuestionPrefix != "" {
			s.where(`(a.kind <> 'question' or not starts_with(a.question, ` + s.arg(scope.ExcludeQuestionPrefix) + `))`)
		}
	}
	return c
}

// ApprovalRequestKey names the event that requested the displayed document versions.
type ApprovalRequestKey struct {
	ApprovalRequestedAt *string `json:"approval_requested_at,omitempty" format:"date-time"`
	ApprovalRequestSeq  *int    `json:"approval_request_seq,omitempty"`
}

// ApprovalRequestOf exposes both parts of a request or leaves both out.
func ApprovalRequestOf(at *time.Time, seq *int) ApprovalRequestKey {
	if at == nil || seq == nil {
		return ApprovalRequestKey{}
	}
	return ApprovalRequestKey{ApprovalRequestedAt: timestamp(at), ApprovalRequestSeq: seq}
}

const approvalRequestColumns = `approval_request.created_at, approval_request.seq`

var approvalRequestJoin = `
	left join lateral (
		select e.created_at, e.seq
		from events e
		cross join lateral (
			select coalesce(e.payload->'approval'->'documents', jsonb_build_array(e.payload->'approval')) as event_documents,
			       coalesce(a.approval->'documents', jsonb_build_array(a.approval)) as current_documents
		) versions
		where a.kind = 'approval'
		  and e.payload->>'id' = a.id::text
		  and e.payload->>'kind' = 'approval'
		  and e.issue_key is not distinct from a.issue_key
		  and e.artifact_id is not distinct from a.artifact_id
		  and e.type in ('` + strings.Join(asof.AskStateTypes(), `', '`) + `')
		  and e.created_at is not null
		  and e.created_at > '-infinity'
		  and e.type in ('ask.opened', 'ask.handed_back', 'ask.edited', 'ask.asked_of')
		  and case jsonb_typeof(versions.event_documents)
			when 'array' then
				jsonb_array_length(versions.event_documents) = jsonb_array_length(versions.current_documents)
				and not exists (
					select from jsonb_array_elements(versions.current_documents) as current_document(doc)
					where not exists (
						select from jsonb_array_elements(versions.event_documents) as event_document(doc)
						where event_document.doc->'artifact_id' = current_document.doc->'artifact_id'
						  and event_document.doc->'version' = current_document.doc->'version'
						  and (event_document.doc->'requested_version' = current_document.doc->'version'
						       or (e.payload->'approval'->'documents' is null and not (event_document.doc ? 'requested_version')))
					)
				)
			else false end
		order by e.id desc
		limit 1
	) approval_request on true`

// ApprovalDocumentSlugsSQL adds each requested document’s slug within its project.
func ApprovalDocumentSlugsSQL(approval, project, document string) string {
	return `(select coalesce(jsonb_agg(` + document + ` || jsonb_strip_nulls(jsonb_build_object('slug', d.slug))
			order by requested.position), '[]'::jsonb)
		from jsonb_array_elements(coalesce(` + approval + `->'documents', jsonb_build_array(` + approval + `)))
			with ordinality as requested(document, position)
		left join artifacts d on d.id = ` + store.CastableUUID(`requested.document->>'artifact_id'`) + `
			and d.project_key = ` + project + `)`
}

// ProjectScopePredicate is the selection shared by Inbox rows and their events.
func ProjectScopePredicate(project, included, excluded string) string {
	return `(cardinality(` + included + `::text[]) = 0 or ` + project + ` = any(` + included + `))
		and not (coalesce(` + project + `, '') = any(` + excluded + `::text[]))`
}

// WaitingKeysStatement reads the Inbox identity and revision in one statement and leaves out its text and thread.
func WaitingKeysStatement(ctx context.Context, waiting Case) (string, []any) {
	var s statement
	waiting.write(&s)
	revision := `0`
	if _, atCut := asof.CutFrom(ctx); atCut {
		if waiting.waits {
			s.where(`a.person is not null`)
		}
	} else {
		revision = `coalesce(parts.revision, 0)`
		s.join(`left join ask_block_state parts on parts.ask_id = a.id`)
	}
	s.join(approvalRequestJoin)
	approval := `case when a.approval is not null then jsonb_build_object(
		'artifact_id', a.approval->'artifact_id', 'version', a.approval->'version',
		'documents', ` + ApprovalDocumentSlugsSQL(`a.approval`, `a.project_key`, `jsonb_build_object(
			'artifact_id', requested.document->'artifact_id', 'version', requested.document->'version')`) + `) end`
	columns := []rows.Column{
		rows.ID, rows.IssueKey, rows.ArtifactID, rows.BlockDocumentSlug, rows.AnchorDocumentSlug, rows.DocumentSlug,
		rows.ProjectKey, rows.Kind, rows.CreatedAt, rows.EditedAt, rows.AskedOfAt, rows.Approval, rows.Open, rows.IssueOpen,
		rows.AskedOf, rows.Person, rows.Turn, rows.LastReplyAt, rows.Question,
	}
	return s.with + `select a.id::text, a.issue_key, a.artifact_id::text,
		case when a.kind = 'question' then coalesce(a.document_slug, a.block_document_slug, a.anchor_document_slug, '') else '' end,
		coalesce(a.project_key, ''), a.kind, a.created_at, a.edited_at,
		case when a.kind = 'question' then a.asked_of_at end, ` + revision + `, ` + approval + `, ` + approvalRequestColumns +
		s.from(columns) + s.joins + s.filter() + ` order by ` + s.order, s.args
}

const (
	oldestFirst = `a.created_at, a.id`
	active      = `coalesce(a.last_reply_at, a.created_at)`
)

var urgent = []rows.Column{rows.IssuePriority, rows.Turn, rows.LastReplyAt, rows.CreatedAt}

// A statement reads the asks of a case. reads are the columns that the conditions and the order of
// a case with a page name, since such a case picks the asks of the page before it reads them whole.
type statement struct {
	args       []any
	conditions []string
	reads      []rows.Column
	with       string
	joins      string
	order      string
	viewer     string
	resolved   bool
	open       bool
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
	columns, counted, into := append(slices.Clone(s.reads), rows.ID), `count(*)`, []any{&answer.Total}
	if s.viewer != "" {
		columns, into = append(columns, rows.NodeOpen, rows.Turn), append(into, &answer.OnHuman, &answer.OnAgent)
		counted += `,
		count(*) filter (where a.node_open and a.turn = 'human'),
		count(*) filter (where a.node_open and a.turn = 'agent')`
	}
	b.Queue(s.with+`select `+counted+s.from(columns)+s.filter(), slices.Clone(s.args)...).QueryRow(func(row pgx.Row) error {
		if err := row.Scan(into...); err != nil {
			return fmt.Errorf("count the asks: %w", err)
		}
		return nil
	})
}

var (
	wholeSelect   = `select ` + rows.WholeOf(`a`) + `, `
	scopeDocument = refs.AskScopeColumn(`a`, `sp`) + `::text`
	scopeJoin     = `
	` + refs.AskScopeJoin(`a`, `sp`)
)

func (s *statement) list(reader Reader, c Case, atCut bool) string {
	priority, snoozed, scope, viewer := `null::int, null::text`, `null::timestamptz`, `null::text`, cmp.Or(s.viewer, `null::jsonb`)
	if s.resolved {
		priority = refs.IssuePriorityColumns
	}
	if reader.Snoozes != "" && !atCut {
		snoozed = `sn.snoozed_until`
		s.join(`left join ` + rows.SnoozedUnchecked + ` sn on sn.ask_id = a.id and sn.login = ` + s.arg(reader.Snoozes))
	}
	if !c.unscoped {
		scope = readerScope(s.arg(refs.VisibilityArg(reader.Who)))
	}
	if c.page != nil {
		s.pick(c.page)
	}
	request := ""
	if c.approvalRequest {
		request = `, ` + approvalRequestColumns
		s.join(approvalRequestJoin)
	}
	return s.with + wholeSelect + priority + `, ` + snoozed + `, ` + scopeDocument + `, ` + scope + `, ` + viewer + request +
		s.from(slices.Clone(wholeColumns)) + scopeJoin + s.joins + s.filter() + `
	order by ` + s.order
}

// pick narrows the statement to the asks of a page. PostgreSQL looks up all that a select names
// before it sorts, so a list that reads its asks whole and then cuts pays for every ask it leaves out.
func (s *statement) pick(page *Page) {
	picked := `select a.id` + s.from(append(slices.Clone(s.reads), rows.ID)) + s.filter() + `
		order by ` + s.order + ` limit ` + s.arg(page.Limit) + ` offset ` + s.arg(page.Offset)
	s.viewer, s.conditions = ``, []string{`a.id = any(array(` + picked + `))`}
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
func (r *Reads) Read(ctx context.Context, reader Reader, c Case) (Answer, error) {
	return r.ReadWith(ctx, &pgx.Batch{}, reader, c, func(*pgx.Batch, *Answer, []string) {})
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
	if err := r.Send(ctx, hanging); err != nil {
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
	c.write(&s)
	if c.page != nil {
		s.count(b, answer)
	}
	_, atCut := asof.CutFrom(ctx)
	statement := s.list(reader, c, atCut)
	b.Queue(statement, s.args...).Query(func(found pgx.Rows) error {
		for found.Next() {
			var holder, scope *string
			var viewer []byte
			var requestedAt *time.Time
			var requestSeq *int
			columns := []any{&holder, &scope, &viewer}
			if c.approvalRequest {
				columns = append(columns, &requestedAt, &requestSeq)
			}
			shown, err := ScanShown(found, columns...)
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
			if s.open && shown.State != rows.StateOpen || atCut && c.waits && shown.WaitingOnPerson == "" {
				continue
			}
			shown.ApprovalRequestKey = ApprovalRequestOf(requestedAt, requestSeq)
			shown.ScopeDocument = holder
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
