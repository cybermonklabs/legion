// Package creationhold decides whether a writer may give a document its first widened content,
// the content a block schema element's content_versions entry introduces: not while a live server
// process reads below this release's schema version (the roll), and not while a Legion daemon that
// legion_settings names cannot be shown to read it (the daemon term). It also records each
// daemon's declaration of the contract it reads, and writes the two log lines c-daemons-first
// reads: a change of a daemon's declaration and the landing of a document's first widened content.
package creationhold

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ErrUnread is wrapped by every error Read returns: a writer refuses the first widened content
// when the hold cannot be read, as when it holds.
var ErrUnread = errors.New("the creation hold could not be read")

// ErrHeld is what a HeldError is (errors.Is).
var ErrHeld = errors.New("creation of a document's first widened content is held")

// Hold is one read of what holds creation.
type Hold struct {
	// At is the time the read judged the daemons' leases by: the now Read was given.
	At time.Time
	// Roll is whether a live server process registered a schema version below the version Read
	// was given.
	Roll bool
	// Rows is each daemon legion_settings names, by project.
	Rows []DaemonRow
	// Declared is every recorded declaration, of a named daemon or not, by project.
	Declared []Declaration
}

// DaemonRow is one daemon legion_settings names: the daemon of session legion-daemon:<Project>.
type DaemonRow struct {
	Project string
	// Contract is the number its record holds, nil where it has no record or its latest request
	// carried no header.
	Contract *int
	// Lapsed is whether its record holds GateBlocksFromDispatch or above and no request renewed it
	// for more than two lease periods before At.
	Lapsed bool
}

// Declaration is one row of legion_daemon_declarations.
type Declaration struct {
	Project string
	// Contract is the declared number, nil for a request that carried no header.
	Contract *int
}

// Cause is why a named daemon holds creation.
type Cause string

const (
	// CauseNone is a daemon with no record, or whose latest request carried no header: it has not
	// told Dispatch that it reads lists.
	CauseNone Cause = "none"
	// CauseBelow is a daemon whose latest request declared a number below GateBlocksFromDispatch.
	CauseBelow Cause = "below"
	// CauseLapsed is a daemon at GateBlocksFromDispatch or above whose record lapsed.
	CauseLapsed Cause = "lapsed"
)

// Holding is a named daemon that holds creation, with its cause.
type Holding struct {
	Project string
	Cause   Cause
	// Contract is the number a CauseBelow daemon declared, and 0 for the other causes.
	Contract int
}

func (r DaemonRow) holding() (Holding, bool) {
	switch {
	case r.Contract == nil:
		return Holding{Project: r.Project, Cause: CauseNone}, true
	case *r.Contract < GateBlocksFromDispatch:
		return Holding{Project: r.Project, Cause: CauseBelow, Contract: *r.Contract}, true
	case r.Lapsed:
		return Holding{Project: r.Project, Cause: CauseLapsed}, true
	}
	return Holding{}, false
}

// Holding is each named daemon that holds creation, by project.
func (h Hold) Holding() []Holding {
	var holding []Holding
	for _, row := range h.Rows {
		if daemon, holds := row.holding(); holds {
			holding = append(holding, daemon)
		}
	}
	return holding
}

// Held is whether the roll or a named daemon holds creation.
func (h Hold) Held() bool {
	return h.Roll || slices.ContainsFunc(h.Rows, func(row DaemonRow) bool {
		_, holds := row.holding()
		return holds
	})
}

// Err is nil where creation is allowed, and otherwise a *HeldError carrying h.
func (h Hold) Err() error {
	if !h.Held() {
		return nil
	}
	return &HeldError{Hold: h}
}

// HeldError is a writer's refusal of a document's first widened content while Hold holds it.
type HeldError struct {
	Hold Hold
}

// Error names what holds creation without naming a project, since a caller that does not see a
// daemon's project may read it.
func (e *HeldError) Error() string {
	text := ErrHeld.Error()
	if e.Hold.Roll {
		text += ": a live server process reads below this release"
	}
	if daemons := len(e.Hold.Holding()); daemons > 0 {
		text += fmt.Sprintf("; named Legion daemons not shown to read it: %d", daemons)
	}
	return text
}

func (e *HeldError) Is(target error) bool { return target == ErrHeld }

// For is the hold as viewer is shown it (Hold.For).
func (e *HeldError) For(viewer model.Viewer) Shown { return e.Hold.For(viewer) }

// State is the creation hold's state as a caller is shown it.
type State string

const (
	StateAllowed State = "allowed"
	// StateUnread is a hold that could not be read, which holds creation as a hold does.
	StateUnread State = "unread"
	StateHeld   State = "held"
)

// ShownDaemon is a holding daemon as a caller that sees its project is shown it.
type ShownDaemon struct {
	Project string `json:"project"`
	Cause   Cause  `json:"cause"`
	// Declared is the number of a CauseBelow daemon, and absent for the other causes.
	Declared *int `json:"declared,omitempty"`
}

// Shown is the creation hold's one tagged form, wherever it travels: {"state":"allowed"},
// {"state":"unread"}, or {"state":"held","roll":…,"daemons":[…],"hidden":…}, where Hidden says a
// daemon of a project the caller does not see holds creation, and Daemons leaves it out.
type Shown struct {
	State   State
	Roll    bool
	Daemons []ShownDaemon
	Hidden  bool
}

// Unread is the form of a hold that could not be read.
func Unread() Shown { return Shown{State: StateUnread} }

func (s Shown) MarshalJSON() ([]byte, error) {
	if s.State != StateHeld {
		return json.Marshal(struct {
			State State `json:"state"`
		}{s.State})
	}
	daemons := s.Daemons
	if daemons == nil {
		daemons = []ShownDaemon{}
	}
	return json.Marshal(struct {
		State   State         `json:"state"`
		Roll    bool          `json:"roll"`
		Daemons []ShownDaemon `json:"daemons"`
		Hidden  bool          `json:"hidden"`
	}{s.State, s.Roll, daemons, s.Hidden})
}

// For is the hold as viewer is shown it: each holding daemon whose project viewer sees, by the
// rule a project read applies to access.Resolve's viewer, and Hidden where any other holds.
func (h Hold) For(viewer model.Viewer) Shown {
	if !h.Held() {
		return Shown{State: StateAllowed}
	}
	shown := Shown{State: StateHeld, Roll: h.Roll}
	for _, daemon := range h.Holding() {
		if !viewer.All && !slices.Contains(viewer.Sees, daemon.Project) {
			shown.Hidden = true
			continue
		}
		named := ShownDaemon{Project: daemon.Project, Cause: daemon.Cause}
		if daemon.Cause == CauseBelow {
			named.Declared = new(daemon.Contract)
		}
		shown.Daemons = append(shown.Daemons, named)
	}
	return shown
}

// Read reads the hold through q, a writer's own transaction or a pool, judging each daemon's lease
// at now: the live fleet against version, this release's schema version, then every recorded
// declaration, then each daemon legion_settings names.
func Read(ctx context.Context, q store.Queryer, version int, now time.Time) (Hold, error) {
	return ReadFailing(ctx, q, version, now, 0)
}

// errReadFailedForTest is the failure of the read ReadFailing fails.
var errReadFailedForTest = errors.New("a test failed this read of the creation hold")

// ReadFailing is Read whose failAt-th read - 1 the live fleet, 2 the recorded declarations, 3 the
// daemons legion_settings names - fails as a read that fails does, ErrUnread, wrapping a test's
// failure, and makes no query; 0 fails none, which is Read. It is the seam a test fails one read
// by (docs' FailCreationHoldRead), so every query that is made still runs through q.
func ReadFailing(ctx context.Context, q store.Queryer, version int, now time.Time, failAt int) (Hold, error) {
	unread := func(err error) (Hold, error) {
		return Hold{}, fmt.Errorf("%w: %w", ErrUnread, err)
	}
	if failAt == 1 {
		return unread(errReadFailedForTest)
	}
	live, err := processes.Live(ctx, q)
	if err != nil {
		return unread(err)
	}
	hold := Hold{At: now, Roll: slices.ContainsFunc(live, func(p processes.Process) bool { return p.SchemaVersion < version })}
	if failAt == 2 {
		return unread(errReadFailedForTest)
	}
	records := map[string]record{}
	hold.Declared, err = readDeclarations(ctx, q, records)
	if err != nil {
		return unread(err)
	}
	if failAt == 3 {
		return unread(errReadFailedForTest)
	}
	named, err := readNamed(ctx, q)
	if err != nil {
		return unread(err)
	}
	lapsedBefore := now.Add(-2 * leasePeriod())
	for _, project := range named {
		stored := records[project]
		hold.Rows = append(hold.Rows, DaemonRow{
			Project:  project,
			Contract: stored.contract,
			Lapsed:   stored.contract != nil && *stored.contract >= GateBlocksFromDispatch && stored.renewedAt.Before(lapsedBefore),
		})
	}
	return hold, nil
}

// record is a declaration's row as the lease reads it.
type record struct {
	contract  *int
	renewedAt time.Time
}

// readDeclarations reads every row of legion_daemon_declarations, by project, and puts each in
// records.
func readDeclarations(ctx context.Context, q store.Queryer, records map[string]record) ([]Declaration, error) {
	rows, err := q.Query(ctx, `select project, contract, renewed_at from legion_daemon_declarations order by project`)
	if err != nil {
		return nil, fmt.Errorf("read the Legion daemons' declarations: %w", err)
	}
	defer rows.Close()
	var declared []Declaration
	for rows.Next() {
		var d Declaration
		var stored record
		if err := rows.Scan(&d.Project, &d.Contract, &stored.renewedAt); err != nil {
			return nil, fmt.Errorf("read the Legion daemons' declarations: %w", err)
		}
		stored.contract = d.Contract
		declared = append(declared, d)
		records[d.Project] = stored
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the Legion daemons' declarations: %w", err)
	}
	return declared, nil
}

// readNamed reads the project of each daemon legion_settings names, by project.
func readNamed(ctx context.Context, q store.Queryer) ([]string, error) {
	rows, err := q.Query(ctx, `select project from legion_settings order by project`)
	if err != nil {
		return nil, fmt.Errorf("read the Legion daemons legion_settings names: %w", err)
	}
	defer rows.Close()
	var named []string
	for rows.Next() {
		var project string
		if err := rows.Scan(&project); err != nil {
			return nil, fmt.Errorf("read the Legion daemons legion_settings names: %w", err)
		}
		named = append(named, project)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the Legion daemons legion_settings names: %w", err)
	}
	return named, nil
}
