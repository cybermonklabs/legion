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

// RequestRole owns no relation and cannot bypass row security.
const RequestRole = "dispatch_app"

// OpenRole has the rights of RequestRole, and no policy hides a row from it. A request works as it only while the database
// holds nothing that a reader may not see (public.dispatch_role_for_build).
const OpenRole = "dispatch_open"

var requestRoles = []string{RequestRole, OpenRole}

// IsRequestRole reports whether role, the current_user of a statement, is one that a request works as, and so neither the
// tables' owner nor another login.
func IsRequestRole(role string) bool { return slices.Contains(requestRoles, role) }

// LimitedReaderRole identifies the read login without granting it additional privileges.
const LimitedReaderRole = "dispatch_row_limited"

// ErrNoViewer refuses request SQL without a viewer or an explicit system-work context.
var ErrNoViewer = errors.New("store: a statement on the request pool needs its request's viewer (store.WithViewer), or the mark of the server's own work (store.WithSystemWork)")

// ErrNoTransactionViewer refuses a dynamic viewer carried into a fixed content snapshot without a snapshot-local resolver.
var ErrNoTransactionViewer = errors.New("store: a repeatable-read request transaction needs store.WithTransactionViewerSource")

// ErrRequestPoolRefuses prevents SQL from escaping its request's viewer through a raw connection or separate pool.
var ErrRequestPoolRefuses = errors.New("store: the request pool hands out no connection, copy or separate pool, since a statement on one would run outside its request's viewer: take it from the system pool")

// Viewer is the transaction-local identity used by the database's viewer functions.
// Sees contains every admitted project; EveryProject says that those are every project, which the settings carry as
// EveryProjectTarget before them; Open admits unscoped rows; HeldTo is the credential's single-project scope.
type Viewer struct {
	Sees            []string
	EveryProject    bool
	Person, Session string
	HeldTo          string
	Open            bool
}

// PreparedViewer is a validated, immutable transaction-local viewer.
type PreparedViewer struct {
	settings [settingCount]string
	args     []any
}

// Prepare validates viewer and prepares its five settings for reuse. It refuses a viewer whose projects name a reserved
// target: Viewer.EveryProject alone gives EveryProjectTarget, and nothing gives NobodyTarget.
func Prepare(viewer Viewer) (*PreparedViewer, error) {
	for _, key := range viewer.Sees {
		if strings.Contains(key, ",") {
			return nil, fmt.Errorf("store: the viewer names the project key %q, and a setting that joins keys with commas cannot carry it", key)
		}
		if slices.Contains(reservedTargets, key) {
			return nil, fmt.Errorf("store: the viewer names the project key %q, which marks a row that no project places", key)
		}
	}
	sees := viewer.Sees
	if viewer.EveryProject {
		sees = slices.Concat([]string{EveryProjectTarget}, sees)
	}
	prepared := &PreparedViewer{settings: [settingCount]string{
		settingSees: strings.Join(sees, ","), settingPerson: viewer.Person,
		settingSession: viewer.Session, settingHeldTo: viewer.HeldTo, settingOpen: strconv.FormatBool(viewer.Open),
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

// ViewerSource resolves ordinary statement state before acquiring a connection.
type ViewerSource func(context.Context) (*PreparedViewer, error)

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

// WithViewerSource installs an ordinary viewer source, replacing any system-work mark.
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

// WithSystemWork routes SQL given to a request pool through its owner-authorized system pool.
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
	batch := &pgx.Batch{QueuedQueries: []*pgx.QueuedQuery{settings.statement()}}
	return unwrapped(tx).SendBatch(ctx, batch).Close()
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

const buildStep = "1"

// requestRoleSQL asks the database which role this transaction gets, and keeps the answer in the transaction. It stands
// after the viewer's settings, since the answer depends on them.
const requestRoleSQL = `set_config('role', set_config('dispatch.request_role', ` +
	`coalesce(public.dispatch_role_for_build(` + buildStep + `), '` + RequestRole + `'), true), true)`

// MayHideSQL asks public.dispatch_role_for_build whether anything may be hidden from somebody, for the server's own work: the
// step of the build before is answered without a viewer, which that work does not have. In doubt it says yes.
const MayHideSQL = `(coalesce(public.dispatch_role_for_build(1), '` + RequestRole + `') <> 'none')`

// keptRoleSQL takes the role that the transaction got. It does not ask again: a second answer could differ from the first,
// and each question costs a read of the stored switch. A later release's function answers none, the
// tables' owner, for this build's step while that release rolls out. Whatever else stands there gives the role that hides.
const keptRoleSQL = `set_config('role', case current_setting('dispatch.request_role', true) ` +
	`when '` + OpenRole + `' then '` + OpenRole + `' when 'none' then 'none' else '` + RequestRole + `' end, true)`

type settingsForm int

const (
	asRequestRole settingsForm = iota
	asOwner
	asOwnerForTest
)

var settingsSQL = [...]string{
	asRequestRole:  `select ` + viewerSettingsSQL + `, ` + requestRoleSQL,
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
