package store

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// RequestRole is the role the request pool runs as (OpenRequestPool): NOLOGIN, NOBYPASSRLS, no
// superuser, owning nothing, granted to the migrating login with SET, so every policy holds it
// (plan D1, D7).
const RequestRole = "dispatch_app"

// ErrNoViewer is the request pool refusing a statement, before any SQL, under a context that
// carries neither a viewer (WithViewer) nor the system-work mark (WithSystemWork), and
// RequireViewer refusing a context with no viewer whatever its mark: a request path that lost its
// viewer fails loudly rather than reading no row, or reading as the owner (plan D2, D3).
var ErrNoViewer = errors.New("store: the request pool runs a statement only under a viewer (store.WithViewer) or, for the server's own work, the system-work mark (store.WithSystemWork), and this context carries neither")

// ErrRequestPoolRefuses is the request pool refusing a method that would send a statement outside
// the viewer's settings: a connection it hands out (Acquire, AcquireFunc, AcquireAllIdle,
// Listener, Dedicated), a copy (CopyFrom) and every side pool (plan D1, D2).
var ErrRequestPoolRefuses = errors.New("store: the request pool hands out no connection, copy or side pool, since a statement sent on one would run outside the viewer's settings; take it from the system pool")

// viewerKey is the context key WithViewer stores the viewer under, with its settings
// (viewerContext).
type viewerKey struct{}

// systemWorkKey is the context key WithSystemWork marks the server's own work with.
type systemWorkKey struct{}

// WithViewer returns ctx carrying viewer, as access.Resolve answers it for the request's caller:
// each statement the request pool runs under ctx runs as dispatch_app with the viewer's settings
// (plan D2). The settings' values are computed here, once (viewerContext), since the viewer a
// context carries never changes; a viewer whose settings cannot be sent (settingValues) is
// refused at the first statement under ctx, before any SQL.
func WithViewer(ctx context.Context, viewer model.Viewer) context.Context {
	return context.WithValue(ctx, viewerKey{}, newViewerContext(viewer))
}

// ViewerFrom is the viewer ctx carries (WithViewer), and false when it carries none.
func ViewerFrom(ctx context.Context) (model.Viewer, bool) {
	viewed, ok := ctx.Value(viewerKey{}).(*viewerContext)
	if !ok {
		return model.Viewer{}, false
	}
	return viewed.viewer, true
}

// WithSystemWork marks ctx as the server's own work: under it, with no viewer, the request store's
// pool runs a statement on the system pool it holds; a viewer wins over the mark (plan D3).
func WithSystemWork(ctx context.Context) context.Context {
	return context.WithValue(ctx, systemWorkKey{}, true)
}

// WithoutSystemWork is ctx with the system-work mark (WithSystemWork) cleared, and ctx itself
// where it carries none: the request context's wrappers clear it before the viewer is attached, so
// a request path that lost its viewer is refused (ErrNoViewer) rather than run on the system pool
// as the owner, whatever base context the request was served on (plan D3).
func WithoutSystemWork(ctx context.Context) context.Context {
	if !isSystemWork(ctx) {
		return ctx
	}
	return context.WithValue(ctx, systemWorkKey{}, false)
}

// isSystemWork reports whether ctx carries the system-work mark (WithSystemWork).
func isSystemWork(ctx context.Context) bool {
	marked, _ := ctx.Value(systemWorkKey{}).(bool)
	return marked
}

// RequireViewer refuses (ErrNoViewer) a context that carries no viewer, whatever its mark: a read
// that must run under a viewer on a lifetime context, which the system-work mark would otherwise
// send to the owner (plan D3).
func RequireViewer(ctx context.Context) error {
	if _, ok := ViewerFrom(ctx); !ok {
		return ErrNoViewer
	}
	return nil
}

// viewerSeesSetting opens the viewer's part of the settings statement (viewerSettingsSelect): the
// set of its first setting, dispatch.viewer_sees, up to its value. Every form of the settings
// statement carries it, and so does the begin of a transaction begun with the settings written in
// (beginWith), which writes a literal where the statement holds $1 (ViewerSettingsStatement).
const viewerSeesSetting = `set_config('dispatch.viewer_sees', `

// viewerSettingsSelect is the viewer's part of the settings statement each transaction of a
// request pool begins with (plan D2), each setting local to the transaction: the projects the
// viewer sees, joined with commas; its person; whether it is open; its session; whether the
// deployment holds a private project; and the request's caller as JSON (model.CallerCredential),
// the empty string for a viewer that carries none. The D2 reader functions (dispatch_viewer_sees
// and the rest) are the only readers of these names, and a transaction that set none of them reads
// each one's fail-closed default.
const viewerSettingsSelect = viewerSeesSetting + `$1, true), set_config('dispatch.viewer_person', $2, true), ` +
	`set_config('dispatch.viewer_open', $3, true), set_config('dispatch.viewer_session', $4, true), ` +
	`set_config('dispatch.viewer_private', $5, true), set_config('dispatch.viewer_credential', $6, true)`

// ViewerSettingsStatement reports whether sql sends a viewer's settings (plan D2): the settings
// statement of a request pool in any of its forms (settingsSQL), as a pipeline carries it
// (sendPipeline), or the begin of a transaction the pool opens under a viewer, which carries them
// written in (beginWith). A test that reads what a request pool sent finds the viewer's settings
// by it, so what it finds moves with the statement.
func ViewerSettingsStatement(sql string) bool {
	return strings.Contains(sql, viewerSeesSetting)
}

// The index of each of the viewer's settings among the values of its settings statement
// (viewerSettings.values), $1 to $6 in viewerSettingsSelect's order: settingValues writes each,
// and queue sends each as its placeholder's argument.
const (
	settingSees = iota
	settingPerson
	settingOpen
	settingSession
	settingPrivate
	settingCredential
	settingCount
)

// requestSettingsSQL is the settings statement of a request pool (OpenRequestPool). It sets the
// role first, local to the transaction, so the transaction runs as RequestRole even on a connection
// whose session role something reset.
const requestSettingsSQL = `select set_config('role', '` + RequestRole + `', true), ` + viewerSettingsSelect

// ownerReadSettingsSQL is the settings statement of a statement AsOwnerIn sends on a request pool
// as the table owner: the same viewer settings, with the role set to none, local to the
// transaction, so the role falls back to the session user, the login that owns the tables, for
// that transaction alone, as AsOwner's switch sets it.
const ownerReadSettingsSQL = `select set_config('role', 'none', true), ` + viewerSettingsSelect

// ownerSettingsSQL is the settings statement of the test-only request pool that runs as the owner
// (OpenRequestPoolAsOwnerForTest): the same viewer settings, and no role.
const ownerSettingsSQL = `select ` + viewerSettingsSelect

// settingsForm is which settings statement a request pool's transactions begin with, and where a
// viewer holds its settings statement in that form (viewerContext.settings).
type settingsForm int

const (
	// asRequestRole is the request pool's form (requestSettingsSQL).
	asRequestRole settingsForm = iota
	// asOwnerRead is the form of a statement AsOwnerIn sends on the request pool as the owner
	// (ownerReadSettingsSQL).
	asOwnerRead
	// asOwnerForTest is the form of the test-only request pool that runs as the owner
	// (ownerSettingsSQL).
	asOwnerForTest
	settingsForms
)

// settingsSQL is the settings statement of each form.
var settingsSQL = [settingsForms]string{
	asRequestRole:  requestSettingsSQL,
	asOwnerRead:    ownerReadSettingsSQL,
	asOwnerForTest: ownerSettingsSQL,
}

// viewerSettings is one viewer's settings statement, as a request pool sends it first in each
// transaction it opens under that viewer: form, which of the statements of settingsSQL it is, the
// value of each of its placeholders, $1 to $settingCount, in order, and whether the viewer reads
// every row by the policies' fast path (readsEveryRow).
type viewerSettings struct {
	form     settingsForm
	values   [settingCount]string
	everyRow bool
}

// viewerContext is what WithViewer keeps on a context: the viewer, and its settings statement in
// each form (settingsForm), which route hands the pool a statement runs on, so no statement
// computes them again; err is why the viewer's settings cannot be sent (settingValues), which
// route answers for each statement under the context, before any SQL.
type viewerContext struct {
	viewer   model.Viewer
	settings [settingsForms]viewerSettings
	err      error
}

// newViewerContext is viewer's viewerContext.
func newViewerContext(viewer model.Viewer) *viewerContext {
	viewed := &viewerContext{viewer: viewer}
	values, err := settingValues(viewer)
	if err != nil {
		viewed.err = err
		return viewed
	}
	everyRow := viewer.ReadsEveryRow()
	for form := range settingsForms {
		viewed.settings[form] = viewerSettings{form: form, values: values, everyRow: everyRow}
	}
	return viewed
}

// settingValues is the value of each of viewer's settings, in the order of their placeholders. It
// refuses a project key holding a comma, which viewer_sees, a list joined with commas, cannot
// carry: a project key is [A-Z][A-Z0-9]{1,9}, so no stored key holds one. It refuses a value
// holding a NUL byte, which no setting holds and no string literal carries (beginWith), so a value
// the statement cannot carry whole is refused before any SQL. The viewer's credential goes as its
// JSON object, which only the going rule reads (dispatch_viewer_credential), and a viewer with
// none sends the empty string, which that reader reads as none.
func settingValues(viewer model.Viewer) ([settingCount]string, error) {
	for _, key := range viewer.Sees {
		if strings.Contains(key, ",") {
			return [settingCount]string{}, fmt.Errorf("store: the viewer sees a project key %q holding a comma, which the viewer_sees setting cannot carry", key)
		}
	}
	credential := ""
	if viewer.Credential != nil {
		encoded, err := json.Marshal(viewer.Credential)
		if err != nil {
			return [settingCount]string{}, fmt.Errorf("store: encode the viewer's credential: %w", err)
		}
		credential = string(encoded)
	}
	values := [settingCount]string{
		settingSees:       strings.Join(viewer.Sees, ","),
		settingPerson:     viewer.Person,
		settingOpen:       strconv.FormatBool(viewer.Open),
		settingSession:    viewer.Session,
		settingPrivate:    strconv.FormatBool(viewer.AnyPrivate),
		settingCredential: credential,
	}
	for index, value := range values {
		if strings.IndexByte(value, 0) >= 0 {
			return [settingCount]string{}, fmt.Errorf("store: the viewer's setting $%d holds a NUL byte, which no setting can carry", index+1)
		}
	}
	return values, nil
}

// ViewerDigest is a digest of the viewer settings a request pool sends for a request
// (ViewerSettingsDigest): a fixed 32 bytes, so a comparable key can hold it whole.
type ViewerDigest [sha256.Size]byte

// ViewerSettingsDigest is the digest of the settings a request pool sends for viewer
// (settingValues): the projects it sees, its person, whether it is open, its session, whether the
// deployment holds a private project, and its credential, each value hashed after its length, so
// no two lists of values hash one input. Those six values are everything a row-security policy
// reads of a request: the viewer reader functions are the only readers of the settings
// (viewerSettingsSelect), and the fast path every policy opens with (readsEveryRow) is two of
// them. So two requests of one digest are passed the same rows by every policy, and a change of
// any setting a policy reads changes the digest. A viewer whose settings cannot be sent reads no
// row at all, since the pool refuses its first statement before any SQL (settingValues), and its
// digest is the zero digest, which no sendable viewer's is.
func ViewerSettingsDigest(viewer model.Viewer) ViewerDigest {
	values, err := settingValues(viewer)
	if err != nil {
		return ViewerDigest{}
	}
	// A viewer's values fit this buffer unless it sees hundreds of projects, so the input is
	// usually written where it allocates nothing.
	var buffer [512]byte
	input := buffer[:0]
	for _, value := range values {
		input = binary.AppendUvarint(input, uint64(len(value)))
		input = append(input, value...)
	}
	return ViewerDigest(sha256.Sum256(input))
}

// queue queues the settings statement into batch, its values as its arguments: the form a
// pipeline carries it in (sendPipeline).
func (s *viewerSettings) queue(batch *pgx.Batch) {
	values := &s.values
	batch.Queue(settingsSQL[s.form], values[settingSees], values[settingPerson], values[settingOpen],
		values[settingSession], values[settingPrivate], values[settingCredential])
}

// beginWith is the begin query of a transaction a request pool opens with options under these
// settings: the begin options name (writeBegin), then the settings statement with each value
// written into it as a string literal (quoteLiteral), so the begin and the settings go as one
// round trip. A begin query has no arguments, and pgx sends a statement with none by the simple
// protocol (pgx.Conn.BeginTx sends it through pgx.Conn.Exec), which runs each statement of the
// query in turn and answers the first error; the begin leaves the transaction open past the query.
// Each placeholder, $1 to $settingCount, is one digit.
func (s *viewerSettings) beginWith(options pgx.TxOptions) string {
	sql := settingsSQL[s.form]
	var query strings.Builder
	size := 64 + len(sql)
	for _, value := range s.values {
		size += 2 * len(value)
	}
	query.Grow(size)
	writeBegin(&query, options)
	query.WriteString("; ")
	for index := 0; index < len(sql); index++ {
		if sql[index] == '$' && index+1 < len(sql) && sql[index+1] >= '1' && sql[index+1] < '1'+settingCount {
			quoteLiteral(&query, s.values[sql[index+1]-'1'])
			index++
			continue
		}
		query.WriteByte(sql[index])
	}
	return query.String()
}

// writeBegin writes the begin of a transaction with options: the begin query they name
// (pgx.TxOptions.BeginQuery), else the one pgx writes of their isolation level, access mode and
// deferrable mode.
func writeBegin(query *strings.Builder, options pgx.TxOptions) {
	if options.BeginQuery != "" {
		query.WriteString(options.BeginQuery)
		return
	}
	query.WriteString("begin")
	if options.IsoLevel != "" {
		query.WriteString(" isolation level ")
		query.WriteString(string(options.IsoLevel))
	}
	if options.AccessMode != "" {
		query.WriteByte(' ')
		query.WriteString(string(options.AccessMode))
	}
	if options.DeferrableMode != "" {
		query.WriteByte(' ')
		query.WriteString(string(options.DeferrableMode))
	}
}

// quoteLiteral writes value as an escape string literal (E'...') with each quote and each
// backslash in it doubled: in such a literal a backslash starts an escape whatever
// standard_conforming_strings says, so a doubled one stands for itself, as a doubled quote does.
// Neither byte occurs inside a UTF-8 character of more than one byte, the encoding every Dispatch
// connection runs with, so the value is copied byte by byte. settingValues has refused a value
// holding a NUL byte, which no literal carries.
func quoteLiteral(query *strings.Builder, value string) {
	query.WriteString("E'")
	for index := range len(value) {
		if value[index] == '\'' || value[index] == '\\' {
			query.WriteByte(value[index])
		}
		query.WriteByte(value[index])
	}
	query.WriteByte('\'')
}

// beginOwn opens a transaction on p's own connections with options and, where settings are given,
// begins it with them in the same round trip (beginWith): the begin of a transaction Begin or
// BeginTx hands on, of a read-only transaction the pool opens of its own for one statement or batch
// at a cut, and of a transaction for one statement under a viewer that no pipeline carries
// (pipelines). A settings statement that fails fails the begin, and pgxpool closes the connection
// it leaves inside the failed transaction rather than give it back.
//
// A transaction begun with settings, a request pool's under a viewer, is handed on as a checkedTx,
// which checks each statement sent in it, and in each savepoint it opens, for the owner lookups it
// calls (checkOwnerLookups) before it is sent, whichever of those transactions it is; around it is
// a trackedTx that holds the settings, to which Pool.begin adds its hold mark and BeforeCommit step.
func (p *Pool) beginOwn(ctx context.Context, options pgx.TxOptions, settings *viewerSettings) (pgx.Tx, error) {
	if settings == nil {
		return p.pool.BeginTx(ctx, options)
	}
	options.BeginQuery = settings.beginWith(options)
	tx, err := p.pool.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	return &trackedTx{Tx: checkedTx{tx}, settings: settings}, nil
}

// A request pool runs each statement of Query, QueryRow and Exec, and each batch of SendBatch,
// under a viewer in a transaction of its own, sent as one pipelined round trip on one connection
// (sendPipeline): a pgx batch of the begin, the viewer's settings, the statement or the batch's
// statements, and the commit, which the server runs in turn. The pool reads the results in that
// order: the rows of Query, the row of QueryRow, the tag of Exec or the batch's own results, and
// the commit's once the rows end, the row is scanned, the statement returns or the batch closes;
// the commit's error is the caller's (statementPipeline.end). A statement that fails leaves the
// transaction failed, and the server runs nothing after it until the batch's end, the commit
// included, so the pool rolls it back on the same connection before it gives the connection back.
// The commit goes with the statement, so a statement the server ran commits whatever its caller
// then does with the answer, as one sent with no transaction commits at the end of its round trip
// on the system pool: a Scan that fails on the client does not undo a write the server made. The
// transaction is not one Begin opens, so it takes no BeforeCommit step: a keyed write's step
// commits with the transaction its writer opened, not with each statement the request sends beside
// it.
//
// pgx sends a batch's statements in the connection's own mode and reads no mode or result format
// among a queued statement's arguments (pgx.Batch.Queue), so a statement whose arguments begin with
// one (pipelines) runs in a transaction of its own instead, begun with the settings in the round
// trip of its begin (beginOwn) and ended by endStatement: two round trips more than on the system
// pool. So does a statement at a cut, whose bound text takes a mode of its own (pool_cut.go).

// pipelines reports whether a statement whose arguments are args can go in a pipeline: pgx reads
// only a query rewriter (pgx.QueryRewriter) among a queued statement's leading arguments, so one
// whose leading arguments name a mode (pgx.QueryExecMode) or a result format
// (pgx.QueryResultFormats, pgx.QueryResultFormatsByOID), as pgx.Conn.Query reads them, cannot.
func pipelines(args []any) bool {
	for _, arg := range args {
		switch arg.(type) {
		case pgx.QueryExecMode, pgx.QueryResultFormats, pgx.QueryResultFormatsByOID:
			return false
		case pgx.QueryRewriter:
			continue
		}
		return true
	}
	return true
}

// statementPipeline is one statement or batch a request pool sends under a viewer as one pipelined
// round trip (sendPipeline): the connection it holds until its end, and the batch's results.
type statementPipeline struct {
	ctx     context.Context
	conn    *pgxpool.Conn
	results pgx.BatchResults
	ended   bool
	err     error
}

// pipelineBegin and pipelineCommit are the begin and the commit a request pool's pipeline sends
// around the viewer's settings and its caller's statements (sendPipeline, RequestPipeline).
const (
	pipelineBegin  = "begin"
	pipelineCommit = "commit"
)

// sendPipeline takes a connection of p and sends on it, as one batch, the begin, settings, the
// caller's statements queued and the commit, and reads the begin's and the settings' results, so
// what is left to read is the caller's results and then the commit's. A begin or settings that fail
// end the pipeline (end), and their error is answered. Each statement queued is checked for the
// owner lookups it calls (checkOwnerLookups) first: one that calls a lookup the request's owner
// rules do not name answers ErrOwnerRuleNotNamed, and nothing is sent, no connection taken.
func (p *Pool) sendPipeline(ctx context.Context, settings *viewerSettings, queued ...*pgx.QueuedQuery) (*statementPipeline, error) {
	if err := checkQueuedOwnerLookups(ctx, queued); err != nil {
		return nil, err
	}
	conn, err := p.pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	batch := &pgx.Batch{QueuedQueries: make([]*pgx.QueuedQuery, 0, len(queued)+3)}
	batch.Queue(pipelineBegin)
	settings.queue(batch)
	batch.QueuedQueries = append(batch.QueuedQueries, queued...)
	batch.Queue(pipelineCommit)
	pipeline := &statementPipeline{ctx: ctx, conn: conn, results: conn.SendBatch(ctx, batch)}
	if _, err := pipeline.results.Exec(); err != nil {
		pipeline.end(err)
		return nil, err
	}
	if _, err := pipeline.results.Exec(); err != nil {
		pipeline.end(err)
		return nil, fmt.Errorf("store: send the viewer's settings: %w", err)
	}
	return pipeline, nil
}

// RequestPipeline is the statements batch's caller queued, and whether batch is a request pool's
// pipeline (sendPipeline): the one round trip a request pool sends each statement of Query,
// QueryRow and Exec, and each batch of SendBatch, under a viewer as, its begin, the viewer's
// settings in one of their forms (settingsSQL) and its commit around the caller's statements. A
// tracer handed such a batch (pgx.TraceBatchStartData) reads the caller's statements here, as main
// sent them: one statement alone, or the caller's batch. A batch of any other sender answers its
// own statements and false.
func RequestPipeline(batch *pgx.Batch) ([]*pgx.QueuedQuery, bool) {
	queued := batch.QueuedQueries
	if len(queued) < 4 || queued[0].SQL != pipelineBegin || !slices.Contains(settingsSQL[:], queued[1].SQL) ||
		queued[len(queued)-1].SQL != pipelineCommit {
		return queued, false
	}
	return queued[2 : len(queued)-1], true
}

// end ends the pipeline once its caller's results are read, or left: the batch's Close reads what
// is left, running the callbacks of the caller's statements not read yet and reading the commit's
// result, and answers the first error among them (pgx.BatchResults.Close), which already holds the
// error the statement failed with, so the error end is given is not read. On an error the pool
// rolls back what the transaction left open (rollback), and then it gives the connection back. A
// second end answers the first's error and sends nothing.
func (s *statementPipeline) end(error) error {
	if s.ended {
		return s.err
	}
	s.ended = true
	s.err = s.results.Close()
	if s.err != nil {
		s.rollback()
	}
	s.conn.Release()
	return s.err
}

// rollback rolls back the transaction a failed pipeline left open on its connection: a statement
// that failed leaves it failed, and the server ran none of the pipeline after it, the commit
// included. It sends nothing where the connection is idle, as a failed commit leaves it, or closed,
// as pgx leaves one whose read failed; pgxpool closes a connection given back inside a
// transaction, as one whose rollback failed is. The rollback runs on a context the end of the
// caller's does not end, bounded by rollbackTimeout, as rollbackBounded's does.
func (s *statementPipeline) rollback() {
	conn := s.conn.Conn()
	if conn.IsClosed() || conn.PgConn().TxStatus() == 'I' {
		return
	}
	rollback, cancel := context.WithTimeout(context.WithoutCancel(s.ctx), rollbackTimeout)
	defer cancel()
	_, _ = conn.Exec(rollback, "rollback")
}

// statementEnd ends one statement a request pool runs under a viewer once its results are read: a
// pipeline (statementPipeline) or a transaction of its own (statementTx). failed is the error the
// statement ended with, nil where it ran. It answers the error the caller learns besides the
// statement's own: the commit's.
type statementEnd interface {
	end(failed error) error
}

// statementTx is the transaction of one statement under a viewer that no pipeline carries
// (pipelines), which endStatement ends.
type statementTx struct {
	ctx context.Context
	tx  pgx.Tx
}

func (s *statementTx) end(failed error) error {
	return endStatement(s.ctx, s.tx, failed)
}

// statementCommitTimeout bounds the commit that ends a statement's own transaction under a viewer
// (endStatement). The commit runs past the end of the caller's context, as a statement sent
// outside a transaction commits with the statement whatever the caller does next, so this bound
// is what keeps a connection that stopped answering from holding the caller for good.
const statementCommitTimeout = 5 * time.Second

// endStatement ends tx, the transaction of one statement under a viewer that no pipeline carries:
// it commits where the statement succeeded (failed is nil) and answers the commit's error, and
// rolls back where it failed (rollbackBounded). The commit runs on a context that the end of ctx
// does not end, bounded by statementCommitTimeout: pgx closes the connection of a commit whose
// context is cancelled, which would cost the pool that connection and leave the statement's write
// unwritten after it returned.
func endStatement(ctx context.Context, tx pgx.Tx, failed error) error {
	if failed != nil {
		rollbackBounded(ctx, tx)
		return nil
	}
	commit, cancel := context.WithTimeout(context.WithoutCancel(ctx), statementCommitTimeout)
	defer cancel()
	return tx.Commit(commit)
}

// endedWith is the answer of a statement whose result was tag and failed, once its end answered
// ended (statementEnd): the statement's own error where it failed, else the end's.
func endedWith(tag pgconn.CommandTag, failed, ended error) (pgconn.CommandTag, error) {
	if failed != nil {
		return tag, failed
	}
	if ended != nil {
		return pgconn.CommandTag{}, ended
	}
	return tag, nil
}

// queryViewed is Query under a viewer: sql in a pipeline (sendPipeline), or, where its arguments
// name a mode (pipelines), in a transaction of its own. The rows hold the connection, and the
// caller counts as holding it, until they end, as a cursor outside a transaction does
// (trackedRows); their end ends the pipeline or the transaction (statementRows).
func (p *Pool) queryViewed(ctx context.Context, settings *viewerSettings, sql string, args []any) (pgx.Rows, error) {
	if !pipelines(args) {
		tx, err := p.beginOwn(ctx, pgx.TxOptions{}, settings)
		if err != nil {
			return nil, err
		}
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			rollbackBounded(ctx, tx)
			return nil, err
		}
		return &statementRows{Rows: rows, statement: &statementTx{ctx: ctx, tx: tx}, release: hold(ctx)}, nil
	}
	pipeline, err := p.sendPipeline(ctx, settings, &pgx.QueuedQuery{SQL: sql, Arguments: args})
	if err != nil {
		return nil, err
	}
	rows, err := pipeline.results.Query()
	if err != nil {
		pipeline.end(err)
		return nil, err
	}
	return &statementRows{Rows: rows, statement: pipeline, release: hold(ctx)}, nil
}

// statementRows is the rows of Query under a viewer. Their end - an explicit Close, a Next that
// runs out of rows, or a Scan or Values error, which pgx treats as fatal and closes the rows on -
// ends the statement (statementEnd), and then clears the caller's mark. The end's error, the
// commit's, is the rows' error (Err), so a caller that reads every row and then checks Err learns
// that its statement's write did not land. Its four methods repeat trackedRows' on purpose: a
// trackedRows whose release is end would cost a method value, one allocation, on every Query.
type statementRows struct {
	pgx.Rows
	statement statementEnd
	release   func()
	ended     bool
	err       error
}

// end closes the rows, which a pipeline reads past before its commit's result, and ends the
// statement.
func (r *statementRows) end() {
	if r.ended {
		return
	}
	r.ended = true
	r.Rows.Close()
	r.err = r.statement.end(r.Rows.Err())
	if r.release != nil {
		r.release()
	}
}

func (r *statementRows) Close() {
	r.end()
}

func (r *statementRows) Next() bool {
	if r.Rows.Next() {
		return true
	}
	r.end()
	return false
}

func (r *statementRows) Scan(dest ...any) error {
	err := r.Rows.Scan(dest...)
	if err != nil {
		r.end()
	}
	return err
}

func (r *statementRows) Values() ([]any, error) {
	values, err := r.Rows.Values()
	if err != nil {
		r.end()
	}
	return values, err
}

func (r *statementRows) Err() error {
	if err := r.Rows.Err(); err != nil {
		return err
	}
	return r.err
}

// queryRowViewed is QueryRow under a viewer: sql in a pipeline (sendPipeline), or, where its
// arguments name a mode (pipelines), in a transaction of its own; the row's Scan ends either
// (statementRow).
func (p *Pool) queryRowViewed(ctx context.Context, settings *viewerSettings, sql string, args []any) pgx.Row {
	if !pipelines(args) {
		tx, err := p.beginOwn(ctx, pgx.TxOptions{}, settings)
		if err != nil {
			return errRow{err: err}
		}
		return statementRow{row: tx.QueryRow(ctx, sql, args...), statement: &statementTx{ctx: ctx, tx: tx}}
	}
	pipeline, err := p.sendPipeline(ctx, settings, &pgx.QueuedQuery{SQL: sql, Arguments: args})
	if err != nil {
		return errRow{err: err}
	}
	return statementRow{row: pipeline.results.QueryRow(), statement: pipeline}
}

// statementRow is the row of QueryRow under a viewer. Its Scan ends the statement (statementEnd)
// once pgx's row has read past it: as one that ran where it answered a row or pgx.ErrNoRows, since
// a statement that matched no row still ran, answering the end's error, the commit's, before
// ErrNoRows; as one that failed on any other error, which it answers.
type statementRow struct {
	row       pgx.Row
	statement statementEnd
}

func (r statementRow) Scan(dest ...any) error {
	err := r.row.Scan(dest...)
	failed := err
	if errors.Is(err, pgx.ErrNoRows) {
		failed = nil
	}
	if ended := r.statement.end(failed); failed == nil && ended != nil {
		return ended
	}
	return err
}

// execViewed is Exec under a viewer: sql in a pipeline (sendPipeline), or, where its arguments name
// a mode (pipelines), in a transaction of its own, ended once the statement returns.
func (p *Pool) execViewed(ctx context.Context, settings *viewerSettings, sql string, args []any) (pgconn.CommandTag, error) {
	if !pipelines(args) {
		tx, err := p.beginOwn(ctx, pgx.TxOptions{}, settings)
		if err != nil {
			return pgconn.CommandTag{}, err
		}
		tag, err := tx.Exec(ctx, sql, args...)
		return endedWith(tag, err, endStatement(ctx, tx, err))
	}
	pipeline, err := p.sendPipeline(ctx, settings, &pgx.QueuedQuery{SQL: sql, Arguments: args})
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	tag, err := pipeline.results.Exec()
	return endedWith(tag, err, pipeline.end(err))
}

// errBatchBeginsTransaction is a request pool refusing a batch under a viewer that begins a
// transaction of its own (pgx.Batch.BeginTx): the batch runs inside the pool's own transaction,
// and pgx refuses such a batch inside one.
var errBatchBeginsTransaction = errors.New("store: a batch under a viewer runs in the request pool's transaction, so it cannot begin one of its own (pgx.Batch.BeginTx)")

// sendBatchViewed is SendBatch under a viewer: batch's statements in a pipeline (sendPipeline),
// which the batch's Close ends (statementBatch). An empty batch sends nothing, so it goes to pgx as
// it is and opens no transaction. A batch whose first statement begins a transaction, as the one
// pgx.Batch.BeginTx queues does, is refused (errBatchBeginsTransaction) before any SQL.
func (p *Pool) sendBatchViewed(ctx context.Context, settings *viewerSettings, batch *pgx.Batch) pgx.BatchResults {
	if batch.Len() == 0 {
		return p.pool.SendBatch(ctx, batch)
	}
	if beginsTransaction(batch.QueuedQueries[0].SQL) {
		return errBatchResults{err: errBatchBeginsTransaction}
	}
	pipeline, err := p.sendPipeline(ctx, settings, batch.QueuedQueries...)
	if err != nil {
		return errBatchResults{err: err}
	}
	return &statementBatch{pipeline: pipeline, unread: batch.Len()}
}

// beginsTransaction reports whether sql's first word begins a transaction: begin, or start (start
// transaction).
func beginsTransaction(sql string) bool {
	word := strings.TrimLeft(sql, " \t\r\n")
	if end := strings.IndexAny(word, " \t\r\n;"); end >= 0 {
		word = word[:end]
	}
	return strings.EqualFold(word, "begin") || strings.EqualFold(word, "start")
}

// statementBatch is the results of SendBatch under a viewer: the caller's results of its pipeline,
// read in order. A read past them is refused, as pgx refuses one past a batch's end, since the
// commit's result follows them. Its Close ends the pipeline and answers the batch's first error or
// the commit's.
type statementBatch struct {
	pipeline *statementPipeline
	// unread is how many of the caller's results are left to read.
	unread int
}

// next counts the caller's next result as read, or answers why there is none to read.
func (b *statementBatch) next() error {
	if b.pipeline.ended {
		return errors.New("batch already closed")
	}
	if b.unread == 0 {
		return errors.New("no more results in batch")
	}
	b.unread--
	return nil
}

func (b *statementBatch) Exec() (pgconn.CommandTag, error) {
	if err := b.next(); err != nil {
		return pgconn.CommandTag{}, err
	}
	return b.pipeline.results.Exec()
}

func (b *statementBatch) Query() (pgx.Rows, error) {
	if err := b.next(); err != nil {
		return failedRows(err), err
	}
	return b.pipeline.results.Query()
}

func (b *statementBatch) QueryRow() pgx.Row {
	if err := b.next(); err != nil {
		return errRow{err: err}
	}
	return b.pipeline.results.QueryRow()
}

func (b *statementBatch) Close() error {
	return b.pipeline.end(nil)
}

// Tx is nil: the batch begins no transaction of its own (sendBatchViewed).
func (b *statementBatch) Tx() pgx.Tx { return nil }

// runsAsRequestRole reports whether the transaction begun with s runs as RequestRole: its
// settings statement is the request pool's (asRequestRole), which sets the role first, local to
// the transaction.
func (s *viewerSettings) runsAsRequestRole() bool {
	return s != nil && s.form == asRequestRole
}

// readsEveryRow reports whether the policies of a transaction begun with s pass every row to its
// role by their first two arms, `dispatch_viewer_open() and not dispatch_viewer_private()` in every
// policy (the R5 fast path): whether its viewer reads every row (model.Viewer.ReadsEveryRow), which
// newViewerContext asks once. The settings statement sends those two readers the same two fields
// (settingOpen and settingPrivate, as strconv.FormatBool wrote them), which they parse as booleans,
// so this and the database read one transaction alike, and no statement is sent to ask.
func (s *viewerSettings) readsEveryRow() bool {
	return s != nil && s.everyRow
}

// trackedOf returns the *trackedTx carried by tx (unwrapping a cutTx when present), or nil when tx
// was not opened by Pool.begin, or was opened by it with no settings, hold mark or step to track.
func trackedOf(tx pgx.Tx) *trackedTx {
	if cut, ok := tx.(*cutTx); ok {
		tx = cut.Tx
	}
	tracked, _ := tx.(*trackedTx)
	return tracked
}

// AsOwner runs fn on tx as the table owner where tx runs as dispatch_app, and puts dispatch_app
// back before it returns, also when fn fails; on a transaction of any other role it runs fn and
// changes no role (plan D5).
//
// rule is the owner operation fn makes (OwnerRule). Where ctx carries owner rules (WithOwnerRules)
// that do not name it, AsOwner runs nothing and answers ErrOwnerRuleNotNamed, before it decides
// whether tx needs the switch, so a deployment whose every project is public, where nothing
// switches, refuses it too. A context that carries no rules, the server's own work, checks
// nothing.
//
// A transaction the request pool began says what it runs as and what its policies pass in the
// settings it began with (viewerSettings). One not run as RequestRole runs fn as it is, and so does
// one the system pool began, which carries no settings and runs as the owner already. So does one
// whose viewer is open in a deployment that holds no private project (viewerSettings.readsEveryRow):
// every policy passes every row to dispatch_app there, so the owner would read what the request
// role reads, and the switch would only put statements into a write's window. Any other
// transaction of the request role (a private project exists, or the viewer is not open) sets the
// role to none, local to the transaction, so the role falls back to the session user, the login
// that owns the tables; runs fn; sets RequestRole back, whatever fn answered; and reads
// current_user again. A switch back that fails, or that does not leave tx as RequestRole, fails
// the transaction: AsOwner rolls it back and answers the failure, with fn's error where fn failed,
// so no later statement of the caller's runs as the owner. A switch back fails where fn left the
// transaction aborted, in which nothing runs but its rollback, and where ctx ended before it was
// sent, which pgx answers on the client without sending it, so the transaction would stay open as
// the owner's. fn sees the transaction's own uncommitted writes and takes no second connection. A
// rule that reads through AsOwner again, inside fn, finds the owner role the outer call set and
// switches nothing.
//
// Whether it switches is switchesToOwner's answer, which a write phase's owner section
// (QueueAsOwner) reads too.
func AsOwner(ctx context.Context, tx pgx.Tx, rule OwnerRule, fn func(tx pgx.Tx) error) error {
	if err := checkOwnerRule(ctx, rule); err != nil {
		return err
	}
	return asOwner(ctx, tx, fn)
}

// asOwner is AsOwner once its rule is checked: the switch to the owner, fn, and the switch back.
func asOwner(ctx context.Context, tx pgx.Tx, fn func(tx pgx.Tx) error) error {
	switches, err := switchesToOwner(ctx, tx)
	if err != nil {
		return err
	}
	if !switches {
		return fn(tx)
	}
	tracked := trackedOf(tx)
	if _, err := tx.Exec(ctx, `select set_config('role', 'none', true)`); err != nil {
		return fmt.Errorf("store: run a rule as the owner: %w", err)
	}
	if tracked != nil {
		tracked.inOwner = true
	}
	ruleErr := fn(tx)
	if tracked != nil {
		tracked.inOwner = false
	}
	var back string
	if err := tx.QueryRow(ctx, `select set_config('role', $1, true), current_user::text`, RequestRole).Scan(nil, &back); err != nil {
		rollbackBounded(ctx, tx)
		return errors.Join(ruleErr, fmt.Errorf("store: put %s back after a rule run as the owner: %w; the transaction is rolled back", RequestRole, err))
	}
	if back != RequestRole {
		rollbackBounded(ctx, tx)
		return errors.Join(ruleErr, fmt.Errorf("store: after a rule run as the owner the transaction runs as %q, not %s; it is rolled back", back, RequestRole))
	}
	return ruleErr
}

// switchesToOwner reports whether a statement run as the owner on tx needs tx switched to the
// owner first: whether tx runs as RequestRole under policies that do not pass every row, outside
// a rule AsOwner already runs as the owner (AsOwner). A transaction the pool tracks answers from
// the settings it began with, sending nothing; one it does not track (trackedOf: a system pool's
// under a context that holds no mark or step, or one a test opened on a connection of its own) is
// asked for its role: select current_user.
func switchesToOwner(ctx context.Context, tx pgx.Tx) (bool, error) {
	if tracked := trackedOf(tx); tracked != nil {
		return !tracked.inOwner && tracked.settings.runsAsRequestRole() && !tracked.settings.readsEveryRow(), nil
	}
	var user string
	if err := tx.QueryRow(ctx, `select current_user::text`).Scan(&user); err != nil {
		return false, fmt.Errorf("store: read the role a rule's transaction runs as: %w", err)
	}
	return user == RequestRole, nil
}

// Queryer is what a rule read as the owner sends its statements through (AsOwnerIn): a pool's
// statements and a transaction's alike.
type Queryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// AsOwnerIn runs fn as the table owner on q, for a rule that reads through AsOwner and may be
// handed a pool or a transaction (plan D5).
//
// rule is the owner operation fn makes, which AsOwnerIn checks before any of its three arms runs,
// as AsOwner checks it: where ctx carries owner rules (WithOwnerRules) that do not name it, it runs
// nothing, opens no transaction and answers ErrOwnerRuleNotNamed, whether or not the arm would
// switch the role.
//
// On a transaction it is AsOwner: fn runs on q itself, so it sees that transaction's own
// uncommitted writes and takes no second connection.
//
// On a Pool, fn's statements go through the pool as any of its statements does (Pool.route), each
// in a transaction of its own, and none of them shares a transaction with another: a rule whose
// reads must share one hands AsOwnerIn a transaction. Under a viewer whose transaction AsOwner
// would switch, the request pool begins that transaction with the owner's form of the viewer's
// settings (ownerReadSettingsSQL), which sets the role to none, local to the transaction, where
// the request pool's sets dispatch_app: the statement runs as the login that owns the tables and
// still goes with its begin, settings and commit as one round trip (sendPipeline), and the role
// ends with its transaction, so no statement of the caller's runs as the owner after it. Under any
// other viewer the request pool runs the statement as it runs every one, and with no viewer it
// runs it on the system pool under the system-work mark and refuses it (ErrNoViewer) without; the
// system pool runs it as the owner it runs as, adding no statement. A statement sent through what
// fn was handed after AsOwnerIn returns is refused (errOwnerReadEnded).
//
// Any other q gets a transaction of its own, opened on q (pgx.BeginFunc), in which fn runs as
// AsOwner runs it.
func AsOwnerIn(ctx context.Context, q Queryer, rule OwnerRule, fn func(q Queryer) error) error {
	if err := checkOwnerRule(ctx, rule); err != nil {
		return err
	}
	switch q := q.(type) {
	case pgx.Tx:
		return asOwner(ctx, q, func(tx pgx.Tx) error { return fn(tx) })
	case *Pool:
		owner := &ownerStatements{pool: q}
		defer owner.ended.Store(true)
		return fn(owner)
	case interface {
		Begin(context.Context) (pgx.Tx, error)
	}:
		return pgx.BeginFunc(ctx, q, func(tx pgx.Tx) error {
			return asOwner(ctx, tx, func(tx pgx.Tx) error { return fn(tx) })
		})
	}
	return fmt.Errorf("store: a rule read as the owner runs on a pool or in a transaction, and %T is neither and opens none", q)
}

// errOwnerReadEnded is a statement sent through the pool AsOwnerIn handed a rule (ownerStatements)
// after AsOwnerIn returned: the read as the owner ended with the rule.
var errOwnerReadEnded = errors.New("store: a rule read as the owner sent a statement after store.AsOwnerIn returned")

// ownerStatements is a pool as AsOwnerIn hands it to a rule: Query and QueryRow, each guarded as
// the pool's own are, run the statement as the owner (Pool.route) until AsOwnerIn returns (ended).
type ownerStatements struct {
	pool  *Pool
	ended atomic.Bool
}

func (o *ownerStatements) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := o.pool.guard(ctx); err != nil {
		return nil, err
	}
	if o.ended.Load() {
		return nil, errOwnerReadEnded
	}
	return o.pool.query(ctx, true, sql, args)
}

func (o *ownerStatements) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := o.pool.guard(ctx); err != nil {
		return errRow{err: err}
	}
	if o.ended.Load() {
		return errRow{err: errOwnerReadEnded}
	}
	return o.pool.queryRow(ctx, true, sql, args)
}
