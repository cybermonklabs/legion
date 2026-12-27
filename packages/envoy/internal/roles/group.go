package roles

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// The keys of the two records that say who serves a role, beside the claims in bus.RoleClaimBucket.
// GroupKeys is the subject filter of both. No claim has such a key (ValidClaimKey).
const (
	GroupSmall = "group.small"
	GroupRest  = "group.rest"
	GroupKeys  = "group.*"
)

// GroupSide is who serves the roles of a group.
type GroupSide string

const (
	GroupListener GroupSide = "listener"
	GroupMoving   GroupSide = "moving"
	GroupService  GroupSide = "service"
)

// Group is the record under GroupSmall or GroupRest. Each time is whole milliseconds, zero for none.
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
	// Roles are the claim keys of GroupSmall's roles, empty for GroupRest: a role that GroupSmall does
	// not name belongs to GroupRest. A person writes this list, so each key names a project.
	Roles []string
}

const groupVersion = 1

type groupWire struct {
	V            int        `json:"v"`
	Side         GroupSide  `json:"side"`
	From         *GroupSide `json:"from"`
	StartedAt    *int64     `json:"started_at"`
	LeasesLostAt *int64     `json:"leases_lost_at"`
	RestoredAt   *int64     `json:"restored_at"`
	Roles        *[]string  `json:"roles,omitzero"`
}

func (g Group) check(key string) error {
	settled := g.Side == GroupListener || g.Side == GroupService
	switch {
	case key != GroupSmall && key != GroupRest:
		return fmt.Errorf("%q is the key of no group", key)
	case !settled && g.Side != GroupMoving:
		return fmt.Errorf("%q is no side", g.Side)
	case settled && g.From != "":
		return fmt.Errorf("side %s leaves %q", g.Side, g.From)
	case !settled && g.From != GroupListener && g.From != GroupService:
		return fmt.Errorf("a move leaves no side: %q", g.From)
	case !settled && g.StartedAt.IsZero():
		return fmt.Errorf("a move with no start")
	case key == GroupRest && len(g.Roles) > 0:
		return fmt.Errorf("%s names roles", GroupRest)
	}
	for _, at := range []time.Time{g.StartedAt, g.LeasesLostAt, g.RestoredAt} {
		if year := at.Year(); !at.IsZero() && (year < 2020 || year > 2100) {
			return fmt.Errorf("%s is no time of this system, so its unit is wrong", at.UTC().Format(time.DateTime))
		}
	}
	for _, role := range g.Roles {
		claim, err := contracts.RoleClaimOf(role)
		switch {
		case err != nil:
			return err
		case !ValidClaimKey(role) || claim.Key != role:
			return fmt.Errorf("%q is no claim key of a role", role)
		case claim.Project == contracts.NoProject:
			return fmt.Errorf("role %q names no project", role)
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

// EncodeGroup is the text of g under key, GroupSmall or GroupRest. It refuses a record that
// DecodeGroup refuses.
func EncodeGroup(key string, g Group) ([]byte, error) {
	if err := g.check(key); err != nil {
		return nil, fmt.Errorf("role group %s: %w", key, err)
	}
	wire := groupWire{
		V: groupVersion, Side: g.Side,
		StartedAt: milliseconds(g.StartedAt), LeasesLostAt: milliseconds(g.LeasesLostAt), RestoredAt: milliseconds(g.RestoredAt),
	}
	if g.From != "" {
		wire.From = &g.From
	}
	if key == GroupSmall {
		wire.Roles = &g.Roles
	}
	return json.Marshal(wire)
}

// DecodeGroup reads the record under key. It refuses an unknown or a missing field, so a reader never
// takes a record that it understands in part.
func DecodeGroup(key string, raw []byte) (Group, error) {
	var wire groupWire
	if err := json.Unmarshal(raw, &wire); err != nil {
		return Group{}, fmt.Errorf("role group %s: %w", key, err)
	}
	if wire.V != groupVersion {
		return Group{}, fmt.Errorf("role group %s: unknown version %d", key, wire.V)
	}
	g := Group{
		Side: wire.Side, From: orZero(wire.From),
		StartedAt: atMilliseconds(wire.StartedAt), LeasesLostAt: atMilliseconds(wire.LeasesLostAt), RestoredAt: atMilliseconds(wire.RestoredAt),
		Roles: orZero(wire.Roles),
	}
	written, err := EncodeGroup(key, g)
	if err != nil {
		return Group{}, err
	}
	stored, want := slices.Clone(jsontext.Value(raw)), jsontext.Value(written)
	if stored.Canonicalize() != nil || want.Canonicalize() != nil || !bytes.Equal(stored, want) {
		return Group{}, fmt.Errorf("role group %s: a field is unknown, missing or empty", key)
	}
	return g, nil
}
