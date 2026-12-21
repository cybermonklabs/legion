package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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

	"github.com/sjawhar/envoy/poolguard"
)

// ErrNoViewer refuses, before any SQL, a statement under a context with neither a viewer nor the
// system-work mark, so a request path that lost its viewer fails rather than reads as the owner.
var ErrNoViewer = errors.New("store: the request pool runs a statement only under a viewer (store.WithViewer) or, for the server's own work, the system-work mark (store.WithSystemWork), and this context carries neither")

// ErrRequestPoolRefuses is the request pool refusing a connection, a copy or a side pool, on which
// a statement would run outside the viewer's settings.
var ErrRequestPoolRefuses = errors.New("store: the request pool hands out no connection, copy or side pool, since a statement sent on one would run outside the viewer's settings; take it from the system pool")

// Viewer is a request's viewer as the store reads it, which model.Viewer satisfies: the values the
// request role's six settings carry (ViewerSettingsSQL), and whether it reads every row without a
// statement asking what it may see.
type Viewer interface {
	RequestSettings() (sees, hidden []string, person, session string, open, everyProject bool)
	ReadsEveryRow() bool
}

type viewerKey struct{}

type systemWorkKey struct{}

// WithViewer returns ctx carrying viewer: each statement the request pool runs under ctx runs as
// RequestRole with the viewer's settings, computed once here. A viewer whose settings cannot be
// sent is refused at its first statement, before any SQL.
func WithViewer(ctx context.Context, viewer Viewer) context.Context {
	return context.WithValue(ctx, viewerKey{}, newViewerContext(viewer))
}

// ViewerFrom is the viewer ctx carries (WithViewer), and false when it carries none.
func ViewerFrom(ctx context.Context) (Viewer, bool) {
	viewed, ok := ctx.Value(viewerKey{}).(*viewerContext)
	if !ok {
		return nil, false
	}
	return viewed.viewer, true
}

// ViewerSettingsDigest identifies the six values sent to PostgreSQL. An unresolved or invalid
// viewer yields no digest.
func ViewerSettingsDigest(ctx context.Context) (string, bool) {
	viewed, ok := ctx.Value(viewerKey{}).(*viewerContext)
	if !ok || viewed.err != nil {
		return "", false
	}
	hash := sha256.New()
	for _, value := range viewed.settings[asRequestRole].values {
		hash.Write([]byte(value))
		hash.Write([]byte{0})
	}
	var digest [sha256.Size]byte
	return hex.EncodeToString(hash.Sum(digest[:0])), true
}

// WithSystemWork marks ctx as the server's own work: under it, with no viewer, a request pool runs
// a statement on the system pool it was opened beside; a viewer wins over the mark.
func WithSystemWork(ctx context.Context) context.Context {
	return context.WithValue(ctx, systemWorkKey{}, true)
}

// WithoutSystemWork is ctx with the system-work mark cleared. The request wrappers clear it, so a
// request path that lost its viewer is refused (ErrNoViewer) rather than run as the owner,
// whatever base context the request was served on.
func WithoutSystemWork(ctx context.Context) context.Context {
	if !isSystemWork(ctx) {
		return ctx
	}
	return context.WithValue(ctx, systemWorkKey{}, false)
}

func isSystemWork(ctx context.Context) bool {
	marked, _ := ctx.Value(systemWorkKey{}).(bool)
	return marked
}

// RequireViewer refuses (ErrNoViewer) a context with no viewer, whatever its mark: for a read that
// must run under a viewer on a lifetime context, which the mark would otherwise send to the owner.
func RequireViewer(ctx context.Context) error {
	if _, ok := ViewerFrom(ctx); !ok {
		return ErrNoViewer
	}
	return nil
}

// viewerSettingsSelect sets the viewer's settings, each local to the transaction. The reader
// functions (dispatch_viewer_projects and the rest) are their only readers, and a transaction that
// set none reads each one's fail-closed default.
const viewerSettingsSelect = `set_config('dispatch.viewer_sees', $1, true), set_config('dispatch.viewer_person', $2, true), ` +
	`set_config('dispatch.viewer_open', $3, true), set_config('dispatch.viewer_session', $4, true), ` +
	`set_config('dispatch.viewer_hidden', $5, true), set_config('dispatch.viewer_every_project', $6, true)`

// The index of each viewer setting among its settings statement's values, $1 to $6 in order.
const (
	settingSees = iota
	settingPerson
	settingOpen
	settingSession
	settingHidden
	settingEveryProject
	settingCount
)

const requestSettingsSQL = `select set_config('role', '` + RequestRole + `', true), ` + viewerSettingsSelect

// ownerReadSettingsSQL is the settings statement of AsOwnerIn's statements on a request pool: role
// none falls back to the session user, the login that owns the tables, for that transaction alone.
const ownerReadSettingsSQL = `select set_config('role', 'none', true), ` + viewerSettingsSelect

// ownerSettingsSQL is the test-only owner pool's (OpenRequestPoolAsOwnerForTest): no role.
const ownerSettingsSQL = `select ` + viewerSettingsSelect

// ViewerSettingsSQL is the request role's settings statement for viewer and its arguments. It
// checks nothing: the pools that send it refuse a viewer it cannot carry (settingValues).
func ViewerSettingsSQL(viewer Viewer) (string, []any) {
	values, _ := settingValues(viewer)
	return requestSettingsSQL, settingArgs(&values)
}

// settingsForm is which settings statement a request pool's transactions begin with.
type settingsForm int

const (
	asRequestRole settingsForm = iota
	asOwnerRead
	asOwnerForTest
	settingsForms
)

var settingsSQL = [settingsForms]string{
	asRequestRole:  requestSettingsSQL,
	asOwnerRead:    ownerReadSettingsSQL,
	asOwnerForTest: ownerSettingsSQL,
}

// viewerSettings is one viewer's settings statement in one form, sent first in each transaction a
// pool opens under that viewer. args are values as the statement's arguments, made once a viewer:
// pgx reads them and copies nothing back, so every statement of the viewer's request shares them.
type viewerSettings struct {
	form     settingsForm
	values   [settingCount]string
	args     []any
	everyRow bool
}

// viewerContext is what WithViewer keeps: the viewer's settings in each form, computed once, or
// err, why they cannot be sent, which route answers before any SQL.
type viewerContext struct {
	viewer   Viewer
	settings [settingsForms]viewerSettings
	err      error
}

func newViewerContext(viewer Viewer) *viewerContext {
	viewed := &viewerContext{viewer: viewer}
	values, err := settingValues(viewer)
	if err != nil {
		viewed.err = err
		return viewed
	}
	args, everyRow := settingArgs(&values), viewer.ReadsEveryRow()
	for form := range settingsForms {
		viewed.settings[form] = viewerSettings{form: form, values: values, args: args, everyRow: everyRow}
	}
	return viewed
}

func settingArgs(values *[settingCount]string) []any {
	args := make([]any, settingCount)
	for index, value := range values {
		args[index] = value
	}
	return args
}

// settingValues is viewer's six settings, or why the statement cannot carry them whole.
func settingValues(viewer Viewer) ([settingCount]string, error) {
	sees, hidden, person, session, open, everyProject := viewer.RequestSettings()
	values := [settingCount]string{
		settingSees:         strings.Join(sees, ","),
		settingPerson:       person,
		settingOpen:         strconv.FormatBool(open),
		settingSession:      session,
		settingHidden:       strings.Join(hidden, ","),
		settingEveryProject: strconv.FormatBool(everyProject),
	}
	for _, list := range [...]struct {
		setting string
		keys    []string
	}{{"dispatch.viewer_sees", sees}, {"dispatch.viewer_hidden", hidden}} {
		for _, key := range list.keys {
			if strings.Contains(key, ",") {
				return values, fmt.Errorf("store: the viewer's %s names a project key %q holding a comma, which the setting, a list joined with commas, cannot carry", list.setting, key)
			}
		}
	}
	for index, value := range values {
		if strings.IndexByte(value, 0) >= 0 {
			return values, fmt.Errorf("store: the viewer's setting $%d holds a NUL byte, which no setting can carry", index+1)
		}
	}
	return values, nil
}

func (s *viewerSettings) queue(batch *pgx.Batch) {
	batch.Queue(settingsSQL[s.form], s.args...)
}

// beginWith is the begin query of a transaction under these settings, each value written in as a
// literal, so the begin and the settings go as one round trip. pgx sends a query with no arguments
// by the simple protocol (pgx.Conn.BeginTx through pgx.Conn.Exec), which runs its statements in
// turn and answers the first error. Each placeholder, $1 to $settingCount, is one digit.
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

// writeBegin writes options' begin query (pgx.TxOptions.BeginQuery), else the one pgx writes.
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

// quoteLiteral writes value as an escape string literal (E'...') with each quote and backslash
// doubled: in such a literal a backslash escapes whatever standard_conforming_strings says. Neither
// byte occurs inside a multi-byte UTF-8 character, the encoding of every Dispatch connection, so
// the value is copied byte by byte.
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

// beginOwn opens a transaction on p's own connections, begun with settings in the same round trip
// where given. A settings statement that fails fails the begin, and pgxpool closes the connection
// rather than give it back inside the failed transaction.
func (p *Pool) beginOwn(ctx context.Context, options pgx.TxOptions, settings *viewerSettings) (pgx.Tx, error) {
	if settings != nil {
		options.BeginQuery = settings.beginWith(options)
	}
	return p.pool.BeginTx(ctx, options)
}

// BeginViewed opens a transaction on pool, a system or a request pool, that runs as RequestRole
// under viewer whatever viewer or mark ctx carries, with the settings sent in its begin. AsOwner
// reads its settings as it reads those of a transaction Pool.BeginTx opens under a viewer.
func BeginViewed(ctx context.Context, pool *Pool, viewer Viewer, options pgx.TxOptions) (pgx.Tx, error) {
	if err := pool.guard(ctx); err != nil {
		return nil, err
	}
	viewed := newViewerContext(viewer)
	if viewed.err != nil {
		return nil, viewed.err
	}
	return pool.begin(ctx, &viewed.settings[asRequestRole], options)
}

// A request pool runs each statement of Query, QueryRow and Exec, and each batch of SendBatch,
// under a viewer as one pipelined batch on one connection: the begin, the settings, the statements
// and the commit. The commit goes with the statement, as on the system pool, so a Scan that fails
// on the client does not undo a write the server made. A statement that fails leaves the
// transaction failed, so the pool rolls it back on the same connection before it gives the
// connection back. The transaction takes no BeforeCommit step: a keyed write's step commits with
// the transaction its writer opened.
//
// pgx reads no mode or result format among a queued statement's arguments (pgx.Batch.Queue), so a
// statement naming one (pipelines), or bound at a cut (pool_cut.go), runs in a transaction of its
// own instead, begun with the settings (beginOwn): two round trips more than on the system pool.

// pipelines reports whether a statement of args can go in a pipeline: pgx reads only a
// pgx.QueryRewriter among a queued statement's leading arguments, not a mode or a result format.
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

// statementPipeline is one pipelined round trip (sendPipeline), holding its connection until end.
type statementPipeline struct {
	ctx     context.Context
	conn    *pgxpool.Conn
	results pgx.BatchResults
	ended   bool
	err     error
}

// pipelineBegin and pipelineCommit frame a pipeline; RequestPipeline recognizes one by them.
const (
	pipelineBegin  = "begin"
	pipelineCommit = "commit"
)

// sendPipeline sends the begin, settings, queued and the commit as one batch on a connection of p,
// and reads the begin's and the settings' results, leaving the caller's and then the commit's.
func (p *Pool) sendPipeline(ctx context.Context, settings *viewerSettings, queued ...*pgx.QueuedQuery) (*statementPipeline, error) {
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

// RequestPipeline is the caller's statements of batch, and whether batch is a request pool's
// pipeline (sendPipeline), so a tracer reads what a pool with no viewer would have sent. Any other
// batch answers its own statements and false.
func RequestPipeline(batch *pgx.Batch) ([]*pgx.QueuedQuery, bool) {
	queued := batch.QueuedQueries
	if len(queued) < 4 || queued[0].SQL != pipelineBegin || !slices.Contains(settingsSQL[:], queued[1].SQL) ||
		queued[len(queued)-1].SQL != pipelineCommit {
		return queued, false
	}
	return queued[2 : len(queued)-1], true
}

// end closes the batch, which reads what is left, the commit's result included, and answers the
// first error, the failed statement's among them, so its argument is not read. On an error it
// rolls back what the transaction left open before it gives the connection back.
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

// rollback rolls back what a failed pipeline left open: the server ran nothing after the failure,
// the commit included. It sends nothing on an idle or a closed connection; pgxpool closes one
// given back inside a transaction, as one whose rollback failed is.
func (s *statementPipeline) rollback() {
	conn := s.conn.Conn()
	if conn.IsClosed() || conn.PgConn().TxStatus() == 'I' {
		return
	}
	rollback, cancel := context.WithTimeout(context.WithoutCancel(s.ctx), rollbackTimeout)
	defer cancel()
	_, _ = conn.Exec(rollback, "rollback")
}

// statementEnd ends one statement a request pool runs under a viewer once its results are read:
// failed is the statement's error, and it answers the commit's.
type statementEnd interface {
	end(failed error) error
}

// statementTx is the own transaction of a statement no pipeline carries (pipelines).
type statementTx struct {
	ctx context.Context
	tx  pgx.Tx
}

func (s *statementTx) end(failed error) error {
	return endStatement(s.ctx, s.tx, failed)
}

// statementCommitTimeout bounds the commit of a statement's own transaction (endStatement), which
// runs past the end of the caller's context, so a connection that stopped answering cannot hold
// the caller for good.
const statementCommitTimeout = 5 * time.Second

// endStatement commits tx where the statement succeeded and rolls it back where it failed. The
// commit runs on a context the end of ctx does not end: pgx closes the connection of a commit whose
// context is cancelled, and the statement's write would stay unwritten after it returned.
func endStatement(ctx context.Context, tx pgx.Tx, failed error) error {
	if failed != nil {
		rollbackBounded(ctx, tx)
		return nil
	}
	commit, cancel := context.WithTimeout(context.WithoutCancel(ctx), statementCommitTimeout)
	defer cancel()
	return tx.Commit(commit)
}

// endedWith answers the statement's own error where it failed, else its end's.
func endedWith(tag pgconn.CommandTag, failed, ended error) (pgconn.CommandTag, error) {
	if failed != nil {
		return tag, failed
	}
	if ended != nil {
		return pgconn.CommandTag{}, ended
	}
	return tag, nil
}

// queryViewed is Query under a viewer. The rows hold the connection, and the caller counts as
// holding it, until their end ends the statement (statementRows).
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
		return &statementRows{Rows: rows, statement: &statementTx{ctx: ctx, tx: tx}, release: poolguard.Hold(ctx)}, nil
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
	return &statementRows{Rows: rows, statement: pipeline, release: poolguard.Hold(ctx)}, nil
}

// statementRows is the rows of Query under a viewer. Their end - Close, the last Next, or a Scan
// or Values error, on which pgx closes the rows - ends the statement, and Err answers the commit's
// error, so a caller that checks Err learns its write did not land. Its methods repeat
// trackedRows' on purpose: a trackedRows whose release is end would allocate on every Query.
type statementRows struct {
	pgx.Rows
	statement statementEnd
	release   func()
	ended     bool
	err       error
}

// end closes the rows, which the pipeline reads past before the commit's result.
func (r *statementRows) end() {
	if r.ended {
		return
	}
	r.ended = true
	r.Rows.Close()
	r.err = r.statement.end(r.Rows.Err())
	r.release()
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

// queryRowViewed is QueryRow under a viewer; the row's Scan ends the statement (statementRow).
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

// statementRow is the row of QueryRow under a viewer. Its Scan ends the statement, which ran where
// it answered a row or pgx.ErrNoRows, and answers the commit's error before ErrNoRows.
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

// execViewed is Exec under a viewer.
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

// errBatchBeginsTransaction refuses a batch under a viewer that begins a transaction of its own.
var errBatchBeginsTransaction = errors.New("store: a batch under a viewer runs in the request pool's transaction, so it cannot begin one of its own (pgx.Batch.BeginTx)")

// sendBatchViewed is SendBatch under a viewer, whose Close ends the pipeline (statementBatch). An
// empty batch opens no transaction.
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

// beginsTransaction reports whether sql's first word is begin or start.
func beginsTransaction(sql string) bool {
	word := strings.TrimLeft(sql, " \t\r\n")
	if end := strings.IndexAny(word, " \t\r\n;"); end >= 0 {
		word = word[:end]
	}
	return strings.EqualFold(word, "begin") || strings.EqualFold(word, "start")
}

// statementBatch is the caller's results of a pipeline. A read past them is refused, as pgx refuses
// one past a batch's end, since the commit's result follows them.
type statementBatch struct {
	pipeline *statementPipeline
	unread   int
}

func (b *statementBatch) next() error {
	if b.pipeline.ended {
		return errBatchClosed
	}
	if b.unread == 0 {
		return errBatchExhausted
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

// needsOwnerSwitch reports whether a rule run on a transaction begun with s switches to the owner:
// the transaction runs as RequestRole under a viewer that does not read every row
// (Viewer.ReadsEveryRow), since every policy passes such a viewer every row and the owner
// would read what it reads.
func (s *viewerSettings) needsOwnerSwitch() bool {
	return s != nil && s.form == asRequestRole && !s.everyRow
}

// The two statements of an owner section: the switch to the owner, role none falling back to the
// session user that owns the tables, and the switch back, which reads the role it leaves
// (switchedBack).
const (
	switchToOwnerSQL = `select set_config('role', 'none', true)`
	switchBackSQL    = `select set_config('role', $1, true), current_user::text`
)

func switchedBack(back, what string) error {
	if back == RequestRole {
		return nil
	}
	return fmt.Errorf("store: after %s run as the owner the transaction runs as %q, not %s; it is rolled back", what, back, RequestRole)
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

// AsOwner runs fn on tx as the table owner where tx runs as RequestRole, and puts RequestRole back
// before it returns, also when fn fails; on any other transaction it runs fn as it is. It checks
// rule (OwnerRule) against the owner rules ctx carries first, whether or not tx would switch.
//
// A transaction whose viewer reads every row does not switch either: the owner would read the
// same rows, and the switch would only put statements into a write's window. A switch back that
// fails, or that leaves tx as another role, rolls tx back, so no later statement runs as the owner:
// it fails where fn left the transaction aborted, and where ctx ended before it was sent, which pgx
// answers without sending. fn sees the transaction's own writes and takes no second connection. A
// nested AsOwner inside fn switches nothing.
func AsOwner(ctx context.Context, tx pgx.Tx, rule OwnerRule, fn func(tx pgx.Tx) error) error {
	if err := checkOwnerRule(ctx, rule); err != nil {
		return err
	}
	return asOwner(ctx, tx, rule, fn)
}

// asOwner is AsOwner once its rule is checked: the switch to the owner, fn, and the switch back.
func asOwner(ctx context.Context, tx pgx.Tx, rule OwnerRule, fn func(tx pgx.Tx) error) error {
	switches, err := switchesToOwner(ctx, tx, rule == OwnerCreateProject)
	if err != nil {
		return err
	}
	if !switches {
		return fn(tx)
	}
	tracked := trackedOf(tx)
	if _, err := tx.Exec(ctx, switchToOwnerSQL); err != nil {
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
	if err := tx.QueryRow(ctx, switchBackSQL, RequestRole).Scan(nil, &back); err != nil {
		rollbackBounded(ctx, tx)
		return errors.Join(ruleErr, fmt.Errorf("store: put %s back after a rule run as the owner: %w; the transaction is rolled back", RequestRole, err))
	}
	if err := switchedBack(back, "a rule"); err != nil {
		rollbackBounded(ctx, tx)
		return errors.Join(ruleErr, err)
	}
	return ruleErr
}

// switchesToOwner reports whether tx runs as RequestRole under a viewer that does not read every
// row, outside a rule already run as the owner. A transaction the pool tracks answers from its
// settings, sending nothing; any other is asked for current_user.
func switchesToOwner(ctx context.Context, tx pgx.Tx, includeEveryRow bool) (bool, error) {
	if tracked := trackedOf(tx); tracked != nil {
		settings := tracked.settings
		return !tracked.inOwner && settings != nil && settings.form == asRequestRole &&
			(includeEveryRow || settings.needsOwnerSwitch()), nil
	}
	var user string
	if err := tx.QueryRow(ctx, `select current_user::text`).Scan(&user); err != nil {
		return false, fmt.Errorf("store: read the role a rule's transaction runs as: %w", err)
	}
	return user == RequestRole, nil
}

// AsOwnerIn runs fn as the table owner on q, a pool or a transaction, once rule passes as it does
// for AsOwner, before any arm runs. On a transaction it is AsOwner. On a Pool each of fn's
// statements runs in a transaction of its own, so a rule whose reads must share one hands AsOwnerIn
// a transaction. Under a viewer AsOwner would switch, the request pool begins each with the owner's
// settings (ownerReadSettingsSQL), so the role ends with it and no later statement runs as the
// owner; a statement fn sends through the pool after AsOwnerIn returns is refused. Any other q gets
// a transaction of its own (pgx.BeginFunc).
func AsOwnerIn(ctx context.Context, q Queryer, rule OwnerRule, fn func(q Queryer) error) error {
	if err := checkOwnerRule(ctx, rule); err != nil {
		return err
	}
	switch q := q.(type) {
	case pgx.Tx:
		return asOwner(ctx, q, rule, func(tx pgx.Tx) error { return fn(tx) })
	case *Pool:
		owner := &ownerStatements{pool: q}
		defer owner.ended.Store(true)
		return fn(owner)
	case interface {
		Begin(context.Context) (pgx.Tx, error)
	}:
		return pgx.BeginFunc(ctx, q, func(tx pgx.Tx) error {
			return asOwner(ctx, tx, rule, func(tx pgx.Tx) error { return fn(tx) })
		})
	}
	return fmt.Errorf("store: a rule read as the owner runs on a pool or in a transaction, and %T is neither and opens none", q)
}

var errOwnerReadEnded = errors.New("store: a rule read as the owner sent a statement after store.AsOwnerIn returned")

// ownerStatements is a pool as AsOwnerIn hands it to a rule, until AsOwnerIn returns (ended).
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
