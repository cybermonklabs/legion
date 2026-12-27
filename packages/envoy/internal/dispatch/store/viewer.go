package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	// RequestRole is the role that every statement of a request runs as. It owns no table and
	// cannot bypass row security, so a table's policies decide the rows it reads and writes.
	RequestRole = "dispatch_app"
	// LimitedReaderRole is the role the read-only login is a member of. It holds no privilege: a
	// policy that names it is the one thing that hides a row from that login.
	LimitedReaderRole = "dispatch_row_limited"
)

// ErrNoViewer refuses a statement on a request pool under a context that carries neither a viewer
// (WithViewer, WithViewerSource) nor the mark of the server's own work (WithSystemWork), before any SQL is sent. A
// request path that lost its viewer fails, and never reads as the tables' owner.
var ErrNoViewer = errors.New("store: a statement on the request pool needs its request's viewer (store.WithViewer), or the mark of the server's own work (store.WithSystemWork)")

// ErrNoTransactionViewer refuses a dynamic viewer in a fixed snapshot without its snapshot-local resolver.
var ErrNoTransactionViewer = errors.New("store: a repeatable-read request transaction needs store.WithTransactionViewerSource")

// ErrRequestPoolRefuses refuses a connection, a copy or a separate pool asked of a request pool:
// a statement sent on one would run outside its request's viewer.
var ErrRequestPoolRefuses = errors.New("store: the request pool hands out no connection, copy or separate pool, since a statement on one would run outside its request's viewer: take it from the system pool")

<<<<<<< 05a4f6ee
// Viewer is what one request's caller sees, as the viewer functions of the database read it
// (dispatch_viewer_projects and the others). Sees is every project it sees. EveryProject is whether
// those are every project, which its settings carry as EveryProjectTarget before them. Open is a full
// member, who also reads each row that belongs to no project. HeldTo is the one project the caller's
// credential is held to, and empty for a credential held to none.
||||||| d853902591c6066fe414bd7f2036c97f2a665487
// Viewer is the transaction-local identity used by the database's viewer functions.
// Sees contains every admitted project; Open admits unscoped rows; HeldTo is the credential's single-project scope.
=======
// Viewer is what one request's caller sees, as the viewer functions of the database read it
// (dispatch_viewer_projects and the others). Sees is every project it sees. Open is a full member,
// who also reads each row that belongs to no project. HeldTo is the one project the caller's
// credential is held to, and empty for a credential held to none.
>>>>>>> origin/legion/i19-e812
type Viewer struct {
	Sees            []string
	EveryProject    bool
	Person, Session string
	HeldTo          string
	Open            bool
}

// PreparedViewer is a Viewer as the settings of a transaction carry it.
type PreparedViewer struct {
	settings [settingCount]string
	args     []any
}

<<<<<<< 05a4f6ee
// Prepare makes viewer's settings once, for the statements of one request. It refuses a viewer that
// a Postgres setting cannot carry, and one whose projects name EveryProjectTarget, which
// Viewer.EveryProject alone gives.
||||||| d853902591c6066fe414bd7f2036c97f2a665487
// Prepare validates viewer and prepares its five settings for reuse.
=======
// Prepare makes viewer's settings once, for the statements of one request. It refuses a viewer that
// a Postgres setting cannot carry.
>>>>>>> origin/legion/i19-e812
func Prepare(viewer Viewer) (*PreparedViewer, error) {
<<<<<<< 05a4f6ee
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	prepared := &PreparedViewer{settings: [settingCount]string{
		settingSees: strings.Join(viewer.Sees, ","), settingPerson: viewer.Person,
		settingSession: viewer.Session, settingHeldTo: viewer.HeldTo, settingOpen: strconv.FormatBool(viewer.Open),
	}}
=======
	prepared := &PreparedViewer{settings: [settingCount]string{
		settingSees:    strings.Join(viewer.Sees, ","),
		settingPerson:  viewer.Person,
		settingSession: viewer.Session,
		settingHeldTo:  viewer.HeldTo,
		settingOpen:    strconv.FormatBool(viewer.Open),
	}}
>>>>>>> origin/legion/i19-e812
	for _, key := range viewer.Sees {
		if key == EveryProjectTarget {
			return nil, fmt.Errorf("store: the viewer's projects name %q, the reserved key of a viewer that sees every project", key)
		}
		if strings.Contains(key, ",") {
			return nil, fmt.Errorf("store: the viewer names the project key %q, and a setting that joins keys with commas cannot carry it", key)
		}
	}
	sees := viewer.Sees
	if viewer.EveryProject {
		sees = slices.Concat([]string{EveryProjectTarget}, sees)
	}
	prepared := &PreparedViewer{settings: [settingCount]string{
		settingSees:    strings.Join(sees, ","),
		settingPerson:  viewer.Person,
		settingSession: viewer.Session,
		settingHeldTo:  viewer.HeldTo,
		settingOpen:    strconv.FormatBool(viewer.Open),
	}}
	prepared.args = make([]any, settingCount)
	for index, value := range prepared.settings {
		if strings.IndexByte(value, 0) >= 0 {
			return nil, fmt.Errorf("store: the viewer's setting %d holds a NUL byte, which no Postgres setting can carry", index+1)
		}
		prepared.args[index] = value
	}
	return prepared, nil
}

// ViewerSource answers the viewer that a statement sent under ctx runs under.
type ViewerSource func(ctx context.Context) (*PreparedViewer, error)

// TransactionViewerSource resolves one explicit transaction's viewer in that transaction.
// Its returned context carries transaction-local caller state; failure rolls back before BeginTx returns.
type TransactionViewerSource func(context.Context, pgx.Tx, pgx.TxOptions) (context.Context, *PreparedViewer, error)

// TransactionViewerRestartError requests a new snapshot after bounded work outside the transaction.
// The first Deadline bounds every restart of one Begin call. Expired is its deadline's cause.
// AfterRollback runs only after the failed attempt releases its connection.
type TransactionViewerRestartError struct {
	Deadline      time.Time
	Expired       error
	AfterRollback func(context.Context) error
}

func (*TransactionViewerRestartError) Error() string {
	return "store: the transaction viewer requires a new snapshot"
}

type transactionViewerAttemptKey struct{}

// TransactionViewerWorkContext is the current Begin call's bounded admission context.
// The source must derive a returned transaction context from ctx, not from this temporary bound.
func TransactionViewerWorkContext(ctx context.Context) context.Context {
	if work, ok := ctx.Value(transactionViewerAttemptKey{}).(context.Context); ok {
		return work
	}
	return ctx
}

type scopeKey struct{}
type transactionViewerSourceKey struct{}

type scope struct {
	system bool
	fixed  bool
	viewer ViewerSource
}

// WithViewerSource returns ctx under which each statement of a request pool runs as RequestRole, in
// a transaction that carries the settings of the viewer source answers. A source that fails fails
// the statement, before any SQL of it is sent. The pool asks it while the caller holds no
// connection. It replaces a source or a system-work mark that ctx carries.
func WithViewerSource(ctx context.Context, source ViewerSource) context.Context {
	return context.WithValue(ctx, scopeKey{}, &scope{viewer: source})
}

// WithTransactionViewerSource installs the resolver called at every explicit request transaction boundary.
func WithTransactionViewerSource(ctx context.Context, source TransactionViewerSource) context.Context {
	return context.WithValue(ctx, transactionViewerSourceKey{}, source)
}

// WithViewer installs a fixed viewer, including for standalone callers with no authoritative grant source.
func WithViewer(ctx context.Context, viewer Viewer) context.Context {
	prepared, err := Prepare(viewer)
	return context.WithValue(ctx, scopeKey{}, &scope{fixed: true, viewer: func(context.Context) (*PreparedViewer, error) { return prepared, err }})
}

// WithSystemWork marks ctx as the server's own work: a statement that a request pool is given under
// ctx runs on the system pool beside it, as the tables' owner. It replaces a viewer that ctx
// carries.
func WithSystemWork(ctx context.Context) context.Context {
	return context.WithValue(ctx, scopeKey{}, &scope{system: true})
}

// ViewerPerson answers the person whose viewer a statement sent under ctx runs under, empty for a credential of no
// person. It reports false under the server's own work and where ctx carries no viewer.
func ViewerPerson(ctx context.Context) (person string, carried bool, err error) {
	held, _ := ctx.Value(scopeKey{}).(*scope)
	if held == nil || held.viewer == nil {
		return "", false, nil
	}
	prepared, err := held.viewer(ctx)
	if err != nil || prepared == nil {
		return "", false, err
	}
	return prepared.settings[settingPerson], true, nil
}

// SetViewer replaces all five transaction-local settings without changing the transaction's role.
func SetViewer(ctx context.Context, tx pgx.Tx, viewer Viewer) error {
	prepared, err := Prepare(viewer)
	if err != nil {
		return err
	}
	return installViewer(ctx, tx, &viewerSettings{PreparedViewer: prepared, form: asOwnerForTest})
}

func installViewer(ctx context.Context, tx pgx.Tx, settings *viewerSettings) error {
	for {
		switch wrapped := tx.(type) {
		case *cutTx:
			tx = wrapped.Tx
		case *trackedTx:
			tx = wrapped.Tx
		default:
			batch := &pgx.Batch{QueuedQueries: []*pgx.QueuedQuery{settings.statement()}}
			return tx.SendBatch(ctx, batch).Close()
		}
	}
}

const (
	settingSees = iota
	settingPerson
	settingSession
	settingHeldTo
	settingOpen
	settingCount
)

const viewerSettingsSQL = `set_config('dispatch.viewer_sees', $1, true), set_config('dispatch.viewer_person', $2, true), ` +
	`set_config('dispatch.viewer_session', $3, true), set_config('dispatch.viewer_project', $4, true), ` +
	`set_config('dispatch.viewer_open', $5, true)`

type settingsForm int

const (
	asRequestRole settingsForm = iota
	asOwner
	asOwnerForTest
)

var settingsSQL = [...]string{
	asRequestRole:  `select set_config('role', '` + RequestRole + `', true), ` + viewerSettingsSQL,
	asOwner:        `select set_config('role', 'none', true), ` + viewerSettingsSQL,
	asOwnerForTest: `select ` + viewerSettingsSQL,
}

type viewerSettings struct {
	*PreparedViewer
	form settingsForm
}

func (s *viewerSettings) statement() *pgx.QueuedQuery {
	return &pgx.QueuedQuery{SQL: settingsSQL[s.form], Arguments: s.args}
}

func (s *viewerSettings) beginQuery(options pgx.TxOptions) string {
	literals := make([]string, 0, 2*settingCount)
	for index, value := range s.settings {
		literals = append(literals, "$"+strconv.Itoa(index+1), QuoteLiteral(value))
	}
	return beginSQL(options) + "; " + strings.NewReplacer(literals...).Replace(settingsSQL[s.form])
}

func beginSQL(options pgx.TxOptions) string {
	if options.BeginQuery != "" {
		return options.BeginQuery
	}
	begin := "begin"
	if options.IsoLevel != "" {
		begin += " isolation level " + string(options.IsoLevel)
	}
	if options.AccessMode != "" {
		begin += " " + string(options.AccessMode)
	}
	if options.DeferrableMode != "" {
		begin += " " + string(options.DeferrableMode)
	}
	return begin
}
