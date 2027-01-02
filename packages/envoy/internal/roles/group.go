package roles

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

// GroupSide is who serves the roles of a group.
type GroupSide string

const (
	GroupListener GroupSide = "listener"
	GroupMoving   GroupSide = "moving"
	GroupService  GroupSide = "service"
)

// Group is the record under bus.RoleGroupSmall or bus.RoleGroupRest. Each time is whole milliseconds,
// zero for none.
//
// While a move is not finished, Goal is the side that it goes to, and Read is how far the mover has read the side that
// it leaves: one sequence for the log of the listeners, or one for each stream of role mail in the order of their
// numbers, and nil before it has read. Place is what the last move says of the listeners' log, and stands after it.
type Group struct {
	Side GroupSide
	// From is the side that a group in GroupMoving leaves, empty for any other.
	From GroupSide
	// StartedAt is when the move that is not finished yet began. The last step of a move, which comes
	// after the change of Side, ends it.
	StartedAt time.Time
	// LeasesLostAt is when the leases were last lost or started empty. No message is lost with them.
	LeasesLostAt time.Time
	// RestoredAt is when another store of the role service, such as the mailboxes, was last restored or made again.
	RestoredAt time.Time
	// Number is higher at each write of the record, and alone says which of two records is the newer one.
	Number uint64
	// Roles are the claim keys of the small group's roles, empty in the other record: a role that the
	// small group does not name belongs to the rest. A person writes this list, so each key names a
	// project.
	Roles []string
	Goal  GroupSide
	Read  []uint64
	Place rolelease.Place
}

// GroupVoidMax is how many void copies a record takes in its Place, so that it fits into the store beside a list of roles.
const GroupVoidMax = 500

const (
	groupVersion     = 1
	groupMoveVersion = 2
	groupNumberMax   = 1<<53 - 1
	groupRolesMax    = 30 << 10
)

// ErrNewerGroup is the error of a record that a later release wrote. This release cannot say who serves the
// group. Each release that adds a field to the record raises its version, so a record of a known version with an
// unknown field is no record at all.
//
// A release that writes a newer form of the record also raises rolerules.RoleRules, so that a deployment can see
// beforehand which listeners read it: one that does not stops the group.
var ErrNewerGroup = errors.New("a later release wrote the record of the group")

var (
	groupTimesFrom = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	groupTimesTo   = time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)
)

type groupWire struct {
	V            int        `json:"v"`
	Side         GroupSide  `json:"side"`
	From         *GroupSide `json:"from"`
	StartedAt    *int64     `json:"started_at"`
	LeasesLostAt *int64     `json:"leases_lost_at"`
	RestoredAt   *int64     `json:"restored_at"`
	Number       uint64     `json:"number"`
	Roles        *[]string  `json:"roles,omitzero"`
	Goal         *GroupSide `json:"goal,omitzero"`
	Read         *[]uint64  `json:"read,omitzero"`
	Place        *placeWire `json:"place,omitzero"`
}

type placeWire struct {
	Number uint64   `json:"number"`
	At     *int64   `json:"at"`
	Void   []string `json:"void"`
}

func (g Group) check(key string) error {
	settled := g.Side == GroupListener || g.Side == GroupService
	switch {
	case key != bus.RoleGroupSmall && key != bus.RoleGroupRest:
		return fmt.Errorf("%q is the key of no group", key)
	case !settled && g.Side != GroupMoving:
		return fmt.Errorf("%q is no side", g.Side)
	case settled && g.From != "":
		return fmt.Errorf("side %s leaves %q", g.Side, g.From)
	case !settled && g.From != GroupListener && g.From != GroupService:
		return fmt.Errorf("a move leaves no side: %q", g.From)
	case !settled && g.StartedAt.IsZero():
		return fmt.Errorf("a move with no start")
	case key == bus.RoleGroupRest && len(g.Roles) > 0:
		return fmt.Errorf("%s names roles", bus.RoleGroupRest)
	case g.Number == 0:
		return fmt.Errorf("it has no number")
	case g.Number > groupNumberMax:
		return fmt.Errorf("number %d is above %d, the largest that every JSON reader keeps", g.Number, uint64(groupNumberMax))
	}
	for _, at := range []time.Time{g.StartedAt, g.LeasesLostAt, g.RestoredAt, g.Place.At} {
		if !at.IsZero() && (at.Before(groupTimesFrom) || at.After(groupTimesTo)) {
			return fmt.Errorf("a time is not in milliseconds: %d would be %s", at.UnixMilli(), at.UTC().Format(time.DateTime))
		}
	}
	size := 0
	for i, role := range g.Roles {
		size += len(role) + len(`"",`)
		claim, err := contracts.RoleClaimOf(role)
		switch {
		case err != nil:
			return err
		case !Valid(claim.Role) || claim.Key != role:
			return fmt.Errorf("%q is no claim key of a role", role)
		case claim.Project == contracts.NoProject:
			return fmt.Errorf("role %q names no project", role)
		case slices.Contains(g.Roles[:i], role):
			return fmt.Errorf("role %q stands twice", role)
		}
	}
	if size > groupRolesMax {
		return fmt.Errorf("its list of roles takes %d bytes, and beside the void copies of a move only %d fit into the store", size, groupRolesMax)
	}
	return errors.Join(g.checkMove(), checkPlace(g.Place))
}

func (g Group) checkMove() error {
	stores := 1
	if g.Goal == GroupListener {
		stores = int(topology.RoleMailStreams)
	}
	switch {
	case g.Goal == "" && g.Read == nil:
		return nil
	case g.StartedAt.IsZero():
		return errors.New("a move that has not started has a goal, or has read something")
	case g.Goal != GroupListener && g.Goal != GroupService:
		return fmt.Errorf("a move goes to %q", g.Goal)
	case g.Goal == g.From:
		return fmt.Errorf("a move goes to side %s, which it leaves", g.Goal)
	case g.Read != nil && len(g.Read) != stores:
		return fmt.Errorf("a move to side %s has read %d stores of messages, not %d", g.Goal, len(g.Read), stores)
	case slices.ContainsFunc(g.Read, func(number uint64) bool { return number > groupNumberMax }):
		return fmt.Errorf("a move has read up to a number above %d", uint64(groupNumberMax))
	}
	return nil
}

func checkPlace(p rolelease.Place) error {
	switch {
	case (p.Number == 0) != p.At.IsZero():
		return errors.New("a place has a number without a time, or a time without a number")
	case p.Number > groupNumberMax:
		return fmt.Errorf("the place %d is above %d", p.Number, uint64(groupNumberMax))
	case len(p.Void) > GroupVoidMax:
		return fmt.Errorf("%d copies are void, and a note takes %d", len(p.Void), GroupVoidMax)
	}
	for i, id := range p.Void {
		if _, err := native.ParsePublicationDigest(id); err != nil {
			return fmt.Errorf("%q is no id of a copy", id)
		}
		if slices.Contains(p.Void[:i], id) {
			return fmt.Errorf("the void copy %s stands twice", id)
		}
	}
	return nil
}

func milliseconds(at time.Time) *int64 {
	if at.IsZero() {
		return nil
	}
	return new(at.UnixMilli())
}

func atMilliseconds(ms *int64) time.Time {
	if ms == nil {
		return time.Time{}
	}
	return time.UnixMilli(*ms).UTC()
}

func orZero[T any](value *T) T {
	if value == nil {
		return *new(T)
	}
	return *value
}

// EncodeGroup is the text of g under key, bus.RoleGroupSmall or bus.RoleGroupRest. It refuses a
// record that DecodeGroup refuses. A record that says nothing of Goal, Read and Place has the first version, so that
// each release reads it that was made before a group could move.
func EncodeGroup(key string, g Group) ([]byte, error) {
	if err := g.check(key); err != nil {
		return nil, fmt.Errorf("role group %s: %w", key, err)
	}
	wire := groupWire{
		V: groupVersion, Side: g.Side,
		StartedAt: milliseconds(g.StartedAt), LeasesLostAt: milliseconds(g.LeasesLostAt), RestoredAt: milliseconds(g.RestoredAt),
		Number: g.Number,
	}
	if g.From != "" {
		wire.From = &g.From
	}
	if key == bus.RoleGroupSmall {
		wire.Roles = &g.Roles
	}
	if g.Goal != "" {
		wire.V, wire.Goal = groupMoveVersion, &g.Goal
	}
	if g.Read != nil {
		wire.V, wire.Read = groupMoveVersion, &g.Read
	}
	if p := g.Place; !p.Equal(rolelease.Place{}) {
		wire.V, wire.Place = groupMoveVersion, &placeWire{Number: p.Number, At: milliseconds(p.At), Void: p.Void}
	}
	return json.Marshal(wire)
}

// DecodeGroup reads the record under key. It refuses an unknown or a missing field, so a reader never
// takes a record that it understands in part. The error of a record of a later version is ErrNewerGroup.
func DecodeGroup(key string, raw []byte) (Group, error) {
	var version struct {
		V int64 `json:"v"`
	}
	if err := json.Unmarshal(raw, &version); err == nil && version.V > groupMoveVersion {
		return Group{}, fmt.Errorf("role group %s: %w: version %d", key, ErrNewerGroup, version.V)
	}
	var wire groupWire
	if err := json.Unmarshal(raw, &wire, json.RejectUnknownMembers(true)); err != nil {
		return Group{}, fmt.Errorf("role group %s: %w", key, err)
	}
	if wire.V != groupVersion && wire.V != groupMoveVersion {
		return Group{}, fmt.Errorf("role group %s: unknown version %d", key, wire.V)
	}
	g := Group{
		Side: wire.Side, From: orZero(wire.From),
		StartedAt: atMilliseconds(wire.StartedAt), LeasesLostAt: atMilliseconds(wire.LeasesLostAt), RestoredAt: atMilliseconds(wire.RestoredAt),
		Number: wire.Number, Roles: orZero(wire.Roles), Goal: orZero(wire.Goal), Read: orZero(wire.Read),
	}
	if p := wire.Place; p != nil {
		g.Place = rolelease.Place{Number: p.Number, At: atMilliseconds(p.At), Void: p.Void}
	}
	written, err := EncodeGroup(key, g)
	if err != nil {
		return Group{}, err
	}
	stored, want := slices.Clone(jsontext.Value(raw)), jsontext.Value(written)
	if stored.Canonicalize() != nil || want.Canonicalize() != nil || !bytes.Equal(stored, want) {
		return Group{}, fmt.Errorf("role group %s: a field is missing or empty, or is none of version %d", key, wire.V)
	}
	return g, nil
}
