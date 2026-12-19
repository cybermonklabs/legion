package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// A graph transaction is a transaction of this package that writes the node and tuple store under
// one identity (graph_tx_open, migration 20261217103957_graph_transaction_protocol): it takes
// every document gate it plans, one at a time in document-id byte order, then every node head
// it plans in (kind, id) byte order, and records one graph_transactions row. Its commit tail
// records the transaction on the head of every node it changed, flushes the deferred constraint
// groups the transaction holds pending, then seals it (graph_tx_seal) as the last statement
// before COMMIT, so the deferred close (graph_tx_close) finds the seal and passes; a close fired
// before then, by SET CONSTRAINTS, refuses the whole transaction.
//
// The pool wraps every transaction it begins (trackedTx), since it cannot know at begin whether
// a transaction will open, and BeginOn wraps a transaction it begins on a connection its caller
// holds pinned the same way. A transaction opens only once a writer names its typed writer
// (EnableGraphTransaction) and then sends a write batch that registers graph nodes or documents
// (WriteBatch.RegisterGraphNode, WriteBatch.RegisterGraphDocument): that batch sends the open first,
// with the union of what it registered, and every later graph batch of the transaction reuses
// the identity and the held set. A later batch may lock a node lazily only inside a document
// the transaction holds exclusively (graph_tx_lock_nodes); any other node or gate it did not
// plan is refused before anything is sent (GraphPlanError). A transaction that is never enabled
// writes as it always did and never seals.
//
// The commit tail goes at the end of the transaction's last write batch where its writer marks
// that batch (WriteBatch.SendLast), so the write phase holds its transaction id for that one
// batch and its COMMIT, as INFRA-636's window asks; otherwise the commit sends it, as one batch
// of its own, after the BeforeCommit step.

// The node kinds whose address names a document, as graph_tx_open derives it: an artifact's id
// is its document, and a block's document is its address before the first '#'
// (refs/block_nodes.go). Every other kind has no document gate.
const (
	graphArtifactKind = "artifact"
	graphBlockKind    = "block"
)

// The statements of the protocol this package sends. The seal is built in one place, the commit
// tail (graphState.commitTail), which TestOnlyTheCommitPathsSealAGraphTransaction holds. Before
// it, the tail records the transaction's identity and the time on the head of every node the
// transaction changed (graphHeadsStatement), so a node's revision (graphstore.NodeRevision) is
// the last transaction that changed it: a node of whose graph_nodes row this transaction wrote a
// version, or from which it appended a tuple. Of the heads the transaction holds - the open's and
// its lazy locks', so the update waits on no other writer - a head it took only to lock a node, as
// a retarget takes both far ends of its pointer, and the head of a node an arm found there already
// and left as it was, keep their revision. The statement reads what changed from the rows
// themselves, as the close does (graph_tx_close): a row version or tuple this transaction wrote
// carries its transaction id as xmin, compared in 32 bits; a tuple it appended has a seq above the
// floor its open read (graph_transactions.seq_floor), so the read of the tuples is one key range
// of the rows appended since the open. A graph write is refused in a savepoint (graphPrefix), so
// every one of them carries the top-level id. It names the identity by the transaction's own id
// (graph_transactions.xid), so it can follow the open in the same batch, before this process has
// read the identity back, and it stamps the time it runs (clock_timestamp), after the open took
// the head, so a head's time never moves back past the change before it.
//
// Between the two, the tail fires the transaction's pending deferred work (graphFlushStatement):
// in one statement, it reads the deferred constraint groups from pg_catalog alone - each distinct
// (schema, constraint) of a deferrable constraint trigger (pg_trigger.tgdeferrable, which Postgres
// keeps equal to its constraint's condeferrable), but the graph close,
// public.graph_transactions_close - and sets them all IMMEDIATE, each name quoted as an
// identifier, in byte order (COLLATE "C"), schema then name. A constraint of that name in another
// schema is another group. ALL would fire the graph close before the seal (ErrGraphClosedEarly),
// so it is never set. A group with no event pending fires nothing, so the flush reads no lock and
// no relation the transaction touched: it reads the catalog as it stands now, so a group created
// or dropped since the process started is read as it is. Every group is IMMEDIATE from that
// statement on, so the events a flushed trigger queues in another group fire at that trigger's
// statement end, still before the seal. The head update comes first, so the flush also fires any
// deferred work the update queues. The read starts from the few deferrable triggers, not from
// pg_constraint, which holds a row for every key, check and not-null constraint of the schema.
const (
	graphOpenStatement  = `select public.graph_tx_open($1::jsonb, $2::text[], $3::text[], $4::text[], $5::text[])::text`
	graphLockStatement  = `select public.graph_tx_lock_nodes($1::text[], $2::text[])`
	graphHeadsStatement = `with own as (
	select t.id, t.seq_floor, t.xid::pg_catalog.text::pg_catalog.int8 % 4294967296 as xid32
	from public.graph_transactions t
	where t.xid = pg_catalog.pg_current_xact_id()
), appended as (
	select distinct g.from_kind, g.from_id
	from public.graph_tuples g, own
	where g.seq > own.seq_floor and g.xmin::pg_catalog.text::pg_catalog.int8 = own.xid32
)
update public.graph_node_heads h
set last_transaction_id = own.id,
	last_changed_at = pg_catalog.clock_timestamp()
from own, rows from (pg_catalog.unnest($1::text[]), pg_catalog.unnest($2::text[])) as held(kind, id)
where h.kind = held.kind and h.id = held.id
	and ((held.kind, held.id) in (select a.from_kind, a.from_id from appended a)
		or exists (select from public.graph_nodes n
			where n.kind = held.kind and n.id = held.id and n.xmin::pg_catalog.text::pg_catalog.int8 = own.xid32))`
	graphSealStatement  = `select public.graph_tx_seal()`
	graphFlushStatement = `do $graph_flush$
declare
	groups text;
begin
	select pg_catalog.string_agg(pg_catalog.quote_ident(g.schema_name) || '.' || pg_catalog.quote_ident(g.constraint_name), ', '
		order by g.schema_name, g.constraint_name)
	into groups
	from (
		select distinct n.nspname::pg_catalog.text collate pg_catalog."C" as schema_name,
			c.conname::pg_catalog.text collate pg_catalog."C" as constraint_name
		from pg_catalog.pg_trigger t
		join pg_catalog.pg_constraint c on c.oid = t.tgconstraint
		join pg_catalog.pg_namespace n on n.oid = c.connamespace
		where t.tgdeferrable
			and not pg_catalog.pg_is_other_temp_schema(n.oid)
			and not (n.nspname = 'public' and c.conname = 'graph_transactions_close')
	) g;
	if groups is not null then
		execute 'set constraints ' || groups || ' immediate';
	end if;
end
$graph_flush$`
)

// The refusals of a graph transaction. Each keeps the database error it came from, where there
// is one, so errors.As still finds the *pgconn.PgError.
var (
	// ErrGraphForeignTransaction refuses to open a graph transaction on a transaction this
	// package did not begin: a raw pgx connection's, or another pool's. Only Pool.Begin and
	// Pool.BeginTx (pgx.BeginFunc and pgx.BeginTxFunc over a *Pool among their callers), and
	// BeginOn on a connection its caller holds pinned, begin a transaction whose commit path
	// seals.
	ErrGraphForeignTransaction = errors.New("store: a graph transaction opens only on a transaction this package began (Pool.Begin, Pool.BeginTx or BeginOn)")
	// ErrGraphWriteInSavepoint refuses an open, or an enabled graph write, inside a savepoint:
	// the close reads the transaction's writes by its top-level transaction id, and a write
	// under a subtransaction id is one it cannot see. Non-enabled transactions keep their
	// existing savepoint writes.
	ErrGraphWriteInSavepoint = errors.New("store: a graph write never runs inside a savepoint")
	// ErrGraphTransactionSealed refuses a batch sent once the commit tail has sealed the graph
	// transaction, at the end of its last write batch (WriteBatch.SendLast) or at its commit:
	// nothing is sent between the seal and COMMIT.
	ErrGraphTransactionSealed = errors.New("store: the graph transaction is sealed for its commit, and no batch follows the seal")
	// ErrGraphClosedEarly is the close refusing a transaction whose close fired before its
	// commit seal, as SET CONSTRAINTS ALL IMMEDIATE or SET CONSTRAINTS graph_transactions_close
	// IMMEDIATE fires it: the statement fails and the transaction commits nothing.
	ErrGraphClosedEarly = errors.New("store: the graph transaction was closed before its commit")
	// ErrGraphPlanExpanded is what every GraphPlanError unwraps to.
	ErrGraphPlanExpanded = errors.New("store: a later batch names a node or a document gate its graph transaction did not plan")
	// ErrGraphWriterMissing refuses to enable a graph transaction with no typed writer.
	ErrGraphWriterMissing = errors.New("store: a graph transaction needs a person, session or service writer")
)

// GraphPlanError refuses a later graph batch of an open transaction before it is sent: a node
// the transaction neither declared nor may lock lazily, since its kind has no document or its
// document is not held exclusively, or a document gate it did not take, or took shared where
// the batch asks for it exclusively. A shared gate is never upgraded.
type GraphPlanError struct {
	// Kind and ID name the unplanned node; both are empty for a gate refusal.
	Kind, ID string
	// Document names the gate refused, empty for a node refusal; Exclusive is the mode the
	// batch asked for it in.
	Document  string
	Exclusive bool
}

func (e *GraphPlanError) Error() string {
	if e.Document != "" {
		mode := "shared"
		if e.Exclusive {
			mode = "exclusive"
		}
		return fmt.Sprintf("store: a later batch asks for the %s gate of document %q, which its graph transaction did not take so", mode, e.Document)
	}
	return fmt.Sprintf("store: a later batch writes node %s/%s, which its graph transaction neither declared nor holds the document of exclusively", e.Kind, e.ID)
}

func (e *GraphPlanError) Unwrap() error { return ErrGraphPlanExpanded }

// GraphWriter is who writes a graph transaction, as its graph_transactions row records it: a
// person, a session or a service. Only its constructors set its kind, so no Go writer can ask
// for the migration kind or its noted discovery, which graph_tx_open keeps for a migration's own
// text. The zero GraphWriter names nobody and enables nothing.
type GraphWriter struct {
	kind               string
	person, session    string
	sessionProven      bool
	actingCredentialID string
	service            string
	summary            string
}

// PersonGraphWriter is a person's write: their canonical login, the id of the credential that
// acted for them where one did (never its secret), and the session it acted from, proven or
// claimed.
func PersonGraphWriter(person, actingCredentialID, session string, sessionProven bool) GraphWriter {
	return GraphWriter{kind: "person", person: person, actingCredentialID: actingCredentialID, session: session, sessionProven: sessionProven}
}

// SessionGraphWriter is an agent session's write: its session id, whether its credential proved
// it, and the person a credential proved owns it, where one did.
func SessionGraphWriter(session string, proven bool, person string) GraphWriter {
	return GraphWriter{kind: "session", session: session, sessionProven: proven, person: person}
}

// ServiceGraphWriter is a write the server makes for itself, named by the service that makes
// it.
func ServiceGraphWriter(service string) GraphWriter {
	return GraphWriter{kind: "service", service: service}
}

// WithSummary is w recording summary, a short account of what the transaction does.
func (w GraphWriter) WithSummary(summary string) GraphWriter {
	w.summary = summary
	return w
}

// valid is whether w names somebody graph_tx_open accepts: a person or a session with an id,
// or a service with a name.
func (w GraphWriter) valid() bool {
	switch w.kind {
	case "person":
		return w.person != ""
	case "session":
		return w.session != ""
	case "service":
		return w.service != ""
	}
	return false
}

// graphWriterRecord is the writer object graph_tx_open reads. The protocol is always 0: this
// build advertises no graph protocol, and it names no discovery, which the open sets itself.
type graphWriterRecord struct {
	Kind               string `json:"kind"`
	PersonID           string `json:"person_id,omitempty"`
	SessionID          string `json:"session_id,omitempty"`
	SessionProven      bool   `json:"session_proven"`
	ActingCredentialID string `json:"acting_credential_id,omitempty"`
	Service            string `json:"service,omitempty"`
	Summary            string `json:"summary,omitempty"`
	Protocol           int    `json:"protocol"`
}

func (w GraphWriter) record() graphWriterRecord {
	return graphWriterRecord{
		Kind: w.kind, PersonID: w.person, SessionID: w.session, SessionProven: w.sessionProven,
		ActingCredentialID: w.actingCredentialID, Service: w.service, Summary: w.summary,
	}
}

type graphWriterKey struct{}

// WithGraphWriter is ctx naming writer as the writer of the graph transactions a writer enables
// under it (docs' ledger reads it as it joins its transaction).
func WithGraphWriter(ctx context.Context, writer GraphWriter) context.Context {
	return context.WithValue(ctx, graphWriterKey{}, writer)
}

// GraphWriterFrom is the writer ctx names (WithGraphWriter), and false where it names none.
func GraphWriterFrom(ctx context.Context) (GraphWriter, bool) {
	writer, ok := ctx.Value(graphWriterKey{}).(GraphWriter)
	return writer, ok && writer.valid()
}

// GraphNode is one node a write batch registers: a node row it writes, or the from-end of a
// tuple it appends.
type GraphNode struct {
	Kind, ID string
}

// document is the document gate n is under, as graph_tx_open derives it from the full address:
// an artifact's own id, a block's address before its first '#'. A node of any other kind is
// under no gate.
func (n GraphNode) document() (string, bool) {
	switch n.Kind {
	case graphArtifactKind:
		return n.ID, true
	case graphBlockKind:
		document, _, _ := strings.Cut(n.ID, "#")
		return document, true
	}
	return "", false
}

// compareGraphNodes orders nodes as the heads are taken: kind, then id, both in byte order,
// which is Postgres's COLLATE "C".
func compareGraphNodes(a, b GraphNode) int {
	if order := strings.Compare(a.Kind, b.Kind); order != 0 {
		return order
	}
	return strings.Compare(a.ID, b.ID)
}

// graphDocument is one document gate a batch registers itself, beside the ones its nodes are
// under, which it takes shared.
type graphDocument struct {
	id        string
	exclusive bool
}

// graphRegistration is what one write batch registers of the graph transaction it is sent in.
type graphRegistration struct {
	nodes     []GraphNode
	documents []graphDocument
}

func (r *graphRegistration) registered() bool {
	return len(r.nodes) > 0 || len(r.documents) > 0
}

// graphState is the graph transaction of one trackedTx, as this process knows it: the writer an
// enabling writer named, the identity the open answered, the gates and heads the transaction
// holds, and whether the commit path has sealed it. The database holds the same state in its
// transaction-local settings, which graph_tx_lock_nodes and the close read.
type graphState struct {
	writer  GraphWriter
	enabled bool
	// identity is the graph_transactions id the open answered, empty before the open.
	identity string
	sealed   bool
	// documents holds each gate the open took, true where it took it exclusively.
	documents map[string]bool
	// nodes is every head the open took, sorted and distinct; lazy each head a later batch
	// locked inside an exclusively held document.
	nodes []GraphNode
	lazy  map[GraphNode]struct{}
}

func (g *graphState) holds(node GraphNode) bool {
	if _, found := slices.BinarySearchFunc(g.nodes, node, compareGraphNodes); found {
		return true
	}
	_, locked := g.lazy[node]
	return locked
}

// heads is every node whose head the transaction holds, in (kind, id) order: each node one of
// its batches registered (WriteBatch.RegisterGraphNode), which the open declared or a later batch
// locked lazily. These are the head update's candidates; it moves only the ones the transaction
// changed (graphHeadsStatement).
func (g *graphState) heads() []GraphNode {
	nodes := slices.Clone(g.nodes)
	for node := range g.lazy {
		nodes = append(nodes, node)
	}
	slices.SortFunc(nodes, compareGraphNodes)
	return nodes
}

// open is the first statement of the transaction's first graph batch: graph_tx_open with every
// document and node the batch registered, each document at its strongest mode. The open itself
// deduplicates and sorts both again and takes them one at a time; the sort here is what the
// later batches' checks search.
func (g *graphState) open(registration graphRegistration) *pgx.QueuedQuery {
	nodes := registration.nodes
	slices.SortFunc(nodes, compareGraphNodes)
	nodes = slices.Compact(nodes)
	held := make(map[string]bool, len(registration.documents))
	for _, document := range registration.documents {
		held[document.id] = held[document.id] || document.exclusive
	}
	for _, node := range nodes {
		if document, ok := node.document(); ok {
			if _, listed := held[document]; !listed {
				held[document] = false
			}
		}
	}
	documents := make([]string, 0, len(held))
	for document := range held {
		documents = append(documents, document)
	}
	slices.Sort(documents)
	modes := make([]string, len(documents))
	for index, document := range documents {
		modes[index] = "shared"
		if held[document] {
			modes[index] = "exclusive"
		}
	}
	kinds, ids := graphNodeArrays(nodes)
	query := &pgx.QueuedQuery{SQL: graphOpenStatement, Arguments: []any{g.writer.record(), documents, modes, kinds, ids}}
	query.Fn = func(results pgx.BatchResults) error {
		var identity string
		if err := results.QueryRow().Scan(&identity); err != nil {
			return classifyGraphError(err)
		}
		g.identity, g.documents, g.nodes = identity, held, nodes
		return nil
	}
	return query
}

// lock is the first statement of every later graph batch: graph_tx_lock_nodes with the nodes it
// registered that the transaction does not hold yet, each inside a document the transaction
// holds exclusively. A node or a gate outside the plan is refused here, before anything is sent.
// The call is sent with no node too, so the database refuses a batch on a transaction that is
// sealed or not open (GX010, GX008) as well as this process does.
func (g *graphState) lock(registration graphRegistration) (*pgx.QueuedQuery, error) {
	for _, document := range registration.documents {
		exclusive, held := g.documents[document.id]
		if !held || (document.exclusive && !exclusive) {
			return nil, &GraphPlanError{Document: document.id, Exclusive: document.exclusive}
		}
	}
	nodes := registration.nodes[:0]
	for _, node := range registration.nodes {
		if !g.holds(node) {
			nodes = append(nodes, node)
		}
	}
	slices.SortFunc(nodes, compareGraphNodes)
	lazy := slices.Compact(nodes)
	for _, node := range lazy {
		if document, ok := node.document(); !ok || !g.documents[document] {
			return nil, &GraphPlanError{Kind: node.Kind, ID: node.ID}
		}
	}
	kinds, ids := graphNodeArrays(lazy)
	query := &pgx.QueuedQuery{SQL: graphLockStatement, Arguments: []any{kinds, ids}}
	query.Fn = func(results pgx.BatchResults) error {
		if _, err := results.Exec(); err != nil {
			return classifyGraphError(err)
		}
		if len(lazy) > 0 && g.lazy == nil {
			g.lazy = make(map[GraphNode]struct{}, len(lazy))
		}
		for _, node := range lazy {
			g.lazy[node] = struct{}{}
		}
		return nil
	}
	return query, nil
}

// graphNodeArrays are the paired kind and id arrays the protocol's functions take, never nil: a
// nil slice would bind SQL null, which they refuse.
func graphNodeArrays(nodes []GraphNode) (kinds, ids []string) {
	kinds, ids = make([]string, len(nodes)), make([]string, len(nodes))
	for index, node := range nodes {
		kinds[index], ids[index] = node.Kind, node.ID
	}
	return kinds, ids
}

// graphPlace is where a transaction a write batch is sent in stands for the protocol.
type graphPlace int

const (
	// graphTop is a transaction this pool or BeginOn began (trackedTx).
	graphTop graphPlace = iota
	// graphSavepoint is a savepoint of one (savepointTx).
	graphSavepoint
	// graphAtCut is a transaction this pool or BeginOn began under a cut (cutTx): read-only,
	// whose every write the cut refuses, so it never opens.
	graphAtCut
	// graphForeign is any other transaction.
	graphForeign
)

func graphPlaceOf(tx pgx.Tx) (*trackedTx, graphPlace) {
	switch t := tx.(type) {
	case *trackedTx:
		return t, graphTop
	case *savepointTx:
		return t.top, graphSavepoint
	case *cutTx:
		return nil, graphAtCut
	}
	return nil, graphForeign
}

// EnableGraphTransaction makes tx a graph transaction written by writer: its first write batch
// that registers graph nodes opens it, and its commit seals it. It refuses a transaction neither
// this pool nor BeginOn began (ErrGraphForeignTransaction), a savepoint (ErrGraphWriteInSavepoint)
// and a writer that names nobody (ErrGraphWriterMissing), and enables nothing then. A transaction
// begun under a cut writes nothing, so it is left as it is. A transaction already enabled keeps
// its first writer.
func EnableGraphTransaction(tx pgx.Tx, writer GraphWriter) error {
	if !writer.valid() {
		return ErrGraphWriterMissing
	}
	tracked, place := graphPlaceOf(tx)
	switch place {
	case graphAtCut:
		return nil
	case graphSavepoint:
		return ErrGraphWriteInSavepoint
	case graphForeign:
		return ErrGraphForeignTransaction
	}
	if !tracked.graph.enabled {
		tracked.graph.enabled, tracked.graph.writer = true, writer
	}
	return nil
}

// graphPrefix is the statement a write batch sends first in tx, for what it registered: the open
// for the first graph batch of an enabled transaction, the lazy lock for each later one, and none
// for a batch that registers nothing or a transaction that does not open. It refuses any batch
// once the transaction is sealed, a registered graph batch on a foreign transaction, an enabled
// graph batch in a savepoint, or a later batch that leaves the plan, before anything is sent;
// under the registration check, it also refuses a registered graph batch in a transaction no
// writer enabled (unregisteredGraphWrite).
func graphPrefix(tx pgx.Tx, registration graphRegistration) (*pgx.QueuedQuery, error) {
	tracked, place := graphPlaceOf(tx)
	switch {
	case place == graphAtCut:
		return nil, nil
	case tracked != nil && tracked.graph.sealed:
		return nil, ErrGraphTransactionSealed
	case !registration.registered():
		return nil, nil
	case place == graphForeign:
		return nil, ErrGraphForeignTransaction
	case !tracked.graph.enabled:
		return nil, unregisteredGraphWrite(tracked)
	case place == graphSavepoint:
		return nil, ErrGraphWriteInSavepoint
	case tracked.graph.identity == "":
		return tracked.graph.open(registration), nil
	}
	return tracked.graph.lock(registration)
}

// lastBatchTail is the commit tail a transaction's last write batch sends after its own
// statements (WriteBatch.SendLast), where registration is what that batch registered, read before
// graphPrefix, which sorts and filters it in place. It is none for a transaction this pool or
// BeginOn did not begin, one that takes a BeforeCommit step (the commit sends the tail after the
// step's statements), a rollback-only or sealed one, and one that neither has opened nor opens
// with this batch. The heads it updates are the ones the transaction holds once the batch's open
// or lazy lock has run.
func lastBatchTail(tx pgx.Tx, registration graphRegistration) []*pgx.QueuedQuery {
	tracked, place := graphPlaceOf(tx)
	if place != graphTop || !tracked.graph.enabled || tracked.graph.sealed || tracked.beforeCommit != nil || tracked.rollbackOnly {
		return nil
	}
	if tracked.graph.identity == "" && !registration.registered() {
		return nil
	}
	return tracked.graph.commitTail(tracked.graph.heldWith(registration.nodes))
}

// heldWith is every node whose head the transaction holds once a batch that registers nodes has
// run, in (kind, id) order: the ones it holds already (heads) and nodes.
func (g *graphState) heldWith(nodes []GraphNode) []GraphNode {
	held := append(g.heads(), nodes...)
	slices.SortFunc(held, compareGraphNodes)
	return slices.Compact(held)
}

// commitTail is g's commit tail, for the heads held: the update of the heads it changed (none for
// no head held), the flush and the seal, each answering a refusal of the protocol by its Go error
// (classifyGraphError). The seal's result marks g sealed, so no batch follows it (graphPrefix).
// It is the one builder of the seal: the commit sends it (trackedTx.sendCommitTail), or the
// transaction's last write batch does (lastBatchTail).
func (g *graphState) commitTail(held []GraphNode) []*pgx.QueuedQuery {
	tail := make([]*pgx.QueuedQuery, 0, 3)
	if len(held) > 0 {
		kinds, ids := graphNodeArrays(held)
		tail = append(tail, &pgx.QueuedQuery{SQL: graphHeadsStatement, Arguments: []any{kinds, ids}, Fn: execGraphStatement})
	}
	seal := &pgx.QueuedQuery{SQL: graphSealStatement}
	seal.Fn = func(results pgx.BatchResults) error {
		if err := execGraphStatement(results); err != nil {
			return err
		}
		g.sealed = true
		return nil
	}
	return append(tail, &pgx.QueuedQuery{SQL: graphFlushStatement, Fn: execGraphStatement}, seal)
}

// execGraphStatement reads one protocol statement's result of a batch, its refusal named by its
// Go error (classifyGraphError).
func execGraphStatement(results pgx.BatchResults) error {
	_, err := results.Exec()
	return classifyGraphError(err)
}

// classifyGraphError names a database refusal of the protocol by its Go error, keeping the
// database error beside it: the close fired before the seal (P0001, with the close's own
// message), a batch on a sealed transaction (GX010) and an open inside a savepoint (GX004). Any
// other error is answered as it is.
func classifyGraphError(err error) error {
	var pgErr *pgconn.PgError
	if err == nil || !errors.As(err, &pgErr) {
		return err
	}
	var named error
	switch {
	case pgErr.Code == "P0001" && strings.HasPrefix(pgErr.Message, "graph transaction ") && strings.HasSuffix(pgErr.Message, " was closed before its commit"):
		named = ErrGraphClosedEarly
	case pgErr.Code == "GX010":
		named = ErrGraphTransactionSealed
	case pgErr.Code == "GX004":
		named = ErrGraphWriteInSavepoint
	default:
		return err
	}
	if errors.Is(err, named) {
		return err
	}
	return fmt.Errorf("%w: %w", named, err)
}

// savepointTx is a savepoint of a transaction the pool or BeginOn began. It knows that transaction:
// an enabled graph write in it is refused by name (ErrGraphWriteInSavepoint), its own savepoints
// are savepoints of the same transaction, and each statement runs on that transaction. Commit releases
// the savepoint, and Rollback rolls back to it and then releases it, in one round trip, so either
// way the transaction goes on at its own level. pgx's nested transaction rolls back to its
// savepoint and keeps it: every statement the transaction sent afterwards ran in a subtransaction
// of it, so a graph open there inserted its identity under a subtransaction id, which the open's
// top-level check refuses (GX004). Once closed, a savepoint refuses each later use with
// pgx.ErrTxClosed, as pgx's does.
type savepointTx struct {
	pgx.Tx
	top    *trackedTx
	name   string
	closed bool
}

func (t *savepointTx) Begin(ctx context.Context) (pgx.Tx, error) {
	if t.closed {
		return nil, pgx.ErrTxClosed
	}
	return t.top.savepoint(ctx)
}

func (t *savepointTx) Commit(ctx context.Context) error {
	if t.closed {
		return pgx.ErrTxClosed
	}
	t.closed = true
	_, err := t.Tx.Exec(ctx, "release savepoint "+t.name)
	return err
}

// Rollback sends both statements with no argument, which pgx sends as one simple query.
func (t *savepointTx) Rollback(ctx context.Context) error {
	if t.closed {
		return pgx.ErrTxClosed
	}
	t.closed = true
	_, err := t.Tx.Exec(ctx, "rollback to savepoint "+t.name+"; release savepoint "+t.name)
	return err
}

func (t *savepointTx) Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error) {
	if t.closed {
		return pgconn.CommandTag{}, pgx.ErrTxClosed
	}
	return t.top.Exec(ctx, sql, arguments...)
}

func (t *savepointTx) Query(ctx context.Context, sql string, arguments ...any) (pgx.Rows, error) {
	if t.closed {
		return nil, pgx.ErrTxClosed
	}
	return t.Tx.Query(ctx, sql, arguments...)
}

func (t *savepointTx) QueryRow(ctx context.Context, sql string, arguments ...any) pgx.Row {
	if t.closed {
		return errRow{err: pgx.ErrTxClosed}
	}
	return t.Tx.QueryRow(ctx, sql, arguments...)
}

func (t *savepointTx) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	if t.closed {
		return errBatchResults{err: pgx.ErrTxClosed}
	}
	return t.Tx.SendBatch(ctx, batch)
}

func (t *savepointTx) CopyFrom(ctx context.Context, table pgx.Identifier, columns []string, source pgx.CopyFromSource) (int64, error) {
	if t.closed {
		return 0, pgx.ErrTxClosed
	}
	return t.Tx.CopyFrom(ctx, table, columns, source)
}

func (t *savepointTx) Prepare(ctx context.Context, name, sql string) (*pgconn.StatementDescription, error) {
	if t.closed {
		return nil, pgx.ErrTxClosed
	}
	return t.Tx.Prepare(ctx, name, sql)
}

// PrepareTransaction prepares tx for a two-phase commit under gid (PREPARE TRANSACTION), for a
// test that holds a transaction prepared: the prepared-transaction counterpart of Commit, which
// flushes an open graph transaction's deferred constraint groups and then seals it as the last
// statement before the PREPARE, as Commit does before COMMIT, so its close passes at COMMIT
// PREPARED. tx must be one this pool or BeginOn began; the caller rolls it back as usual, which
// clears its hold, and resolves the prepared transaction with COMMIT PREPARED or ROLLBACK
// PREPARED.
func PrepareTransaction(ctx context.Context, tx pgx.Tx, gid string) error {
	tracked, place := graphPlaceOf(tx)
	switch place {
	case graphSavepoint:
		return ErrGraphWriteInSavepoint
	case graphAtCut, graphForeign:
		return ErrGraphForeignTransaction
	}
	if err := tracked.prepareCommit(ctx); err != nil {
		return err
	}
	_, err := tracked.Tx.Exec(ctx, "prepare transaction "+QuoteLiteral(gid))
	return err
}
