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
type Group struct {
	Side GroupSide
	// From is the side that a group in GroupMoving leaves, empty for any other.
	From GroupSide
	// StartedAt is when the move that is not finished yet began. The last step of a move, which comes
	// after the change of Side, ends it.
	StartedAt time.Time
	// LeasesLostAt is when the leases were last lost or started empty. No message is lost with them.
	LeasesLostAt time.Time
	// RestoredAt is when the mailboxes or the links were last restored or made again.
	RestoredAt time.Time
	// Number is higher at each write of the record, and alone says which of two records is the newer one.
	Number uint64
	// Roles are the claim keys of the small group's roles, empty in the other record: a role that the
	// small group does not name belongs to the rest. A person writes this list, so each key names a
	// project.
	Roles []string
}

const (
	groupVersion   = 1
	groupNumberMax = 1<<53 - 1
)

// ErrNewerGroup is the error of a record that a later release wrote. This release cannot say who serves the
// group. Each release that adds a field to the record raises its version, so a record of this version with an
// unknown field is no record at all.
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
	for _, at := range []time.Time{g.StartedAt, g.LeasesLostAt, g.RestoredAt} {
		if !at.IsZero() && (at.Before(groupTimesFrom) || at.After(groupTimesTo)) {
			return fmt.Errorf("a time is not in milliseconds: %d would be %s", at.UnixMilli(), at.UTC().Format(time.DateTime))
		}
	}
	for i, role := range g.Roles {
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
// record that DecodeGroup refuses.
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
	return json.Marshal(wire)
}

// IsGroupRecord says whether raw is a record under key, of this release or of a later one. Any other value is a spoiled
// one, and the record under it counts.
func IsGroupRecord(key string, raw []byte) bool {
	_, err := DecodeGroup(key, raw)
	return err == nil || errors.Is(err, ErrNewerGroup)
}

// DecodeGroup reads the record under key. It refuses an unknown or a missing field, so a reader never
// takes a record that it understands in part. The error of a record of a later version is ErrNewerGroup.
func DecodeGroup(key string, raw []byte) (Group, error) {
	var version struct {
		V int64 `json:"v"`
	}
	if err := json.Unmarshal(raw, &version); err == nil && version.V > groupVersion {
		return Group{}, fmt.Errorf("role group %s: %w: version %d", key, ErrNewerGroup, version.V)
	}
	var wire groupWire
	if err := json.Unmarshal(raw, &wire, json.RejectUnknownMembers(true)); err != nil {
		return Group{}, fmt.Errorf("role group %s: %w", key, err)
	}
	if wire.V != groupVersion {
		return Group{}, fmt.Errorf("role group %s: unknown version %d", key, wire.V)
	}
	g := Group{
		Side: wire.Side, From: orZero(wire.From),
		StartedAt: atMilliseconds(wire.StartedAt), LeasesLostAt: atMilliseconds(wire.LeasesLostAt), RestoredAt: atMilliseconds(wire.RestoredAt),
		Number: wire.Number, Roles: orZero(wire.Roles),
	}
	written, err := EncodeGroup(key, g)
	if err != nil {
		return Group{}, err
	}
	stored, want := slices.Clone(jsontext.Value(raw)), jsontext.Value(written)
	if stored.Canonicalize() != nil || want.Canonicalize() != nil || !bytes.Equal(stored, want) {
		return Group{}, fmt.Errorf("role group %s: a field is missing or empty", key)
	}
	return g, nil
}
