package roles

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

func TestGroupRecordsReadBackAsWritten(t *testing.T) {
	started, lost, restored := time.UnixMilli(1798387200123).UTC(), time.UnixMilli(1798387100000).UTC(), time.UnixMilli(1798387000000).UTC()
	for _, tc := range []struct {
		name, key, text string
		group           Group
	}{
		{"the small group on the listener", bus.RoleGroupSmall,
			`{"v":1,"side":"listener","from":null,"started_at":null,"leases_lost_at":null,"restored_at":null,"roles":["legion-acme-acme-12-architect","ACME.reviewer"]}`,
			Group{Side: GroupListener, Roles: []string{"legion-acme-acme-12-architect", "ACME.reviewer"}}},
		{"a small group that names no role yet", bus.RoleGroupSmall,
			`{"v":1,"side":"listener","from":null,"started_at":null,"leases_lost_at":null,"restored_at":null,"roles":[]}`,
			Group{Side: GroupListener, Roles: []string{}}},
		{"a move of the rest to the service", bus.RoleGroupRest,
			`{"v":1,"side":"moving","from":"listener","started_at":1798387200123,"leases_lost_at":null,"restored_at":null}`,
			Group{Side: GroupMoving, From: GroupListener, StartedAt: started}},
		{"a move that copies ahead", bus.RoleGroupRest,
			`{"v":1,"side":"listener","from":null,"started_at":1798387200123,"leases_lost_at":null,"restored_at":null}`,
			Group{Side: GroupListener, StartedAt: started}},
		{"a move that is not finished, after a loss and a restore", bus.RoleGroupRest,
			`{"v":1,"side":"service","from":null,"started_at":1798387200123,"leases_lost_at":1798387100000,"restored_at":1798387000000}`,
			Group{Side: GroupService, StartedAt: started, LeasesLostAt: lost, RestoredAt: restored}},
		{"a move back to the listener", bus.RoleGroupRest,
			`{"v":1,"side":"moving","from":"service","started_at":1798387200123,"leases_lost_at":null,"restored_at":null}`,
			Group{Side: GroupMoving, From: GroupService, StartedAt: started}},
		{"a number, the largest that is taken", bus.RoleGroupSmall,
			`{"v":1,"side":"service","from":null,"started_at":null,"leases_lost_at":null,"restored_at":null,"number":9007199254740991,"roles":["ACME.reviewer"]}`,
			Group{Side: GroupService, Number: 9007199254740991, Roles: []string{"ACME.reviewer"}}},
		{"the first and the last time that is taken", bus.RoleGroupRest,
			`{"v":1,"side":"service","from":null,"started_at":null,"leases_lost_at":1577836800000,"restored_at":4102444800000}`,
			Group{Side: GroupService, LeasesLostAt: groupTimesFrom, RestoredAt: groupTimesTo}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if text, err := EncodeGroup(tc.key, tc.group); err != nil || string(text) != tc.text {
				t.Errorf("EncodeGroup = %s (%v), want %s", text, err, tc.text)
			}
			spaced := strings.ReplaceAll(tc.text, ",\"", ",\n  \"")
			for _, text := range []string{tc.text, spaced} {
				if group, err := DecodeGroup(tc.key, []byte(text)); err != nil || !reflect.DeepEqual(group, tc.group) {
					t.Errorf("DecodeGroup(%s) = %+v (%v), want %+v", text, group, err, tc.group)
				}
			}
		})
	}
}

func TestAGroupRecordThatIsNotWholeIsRefused(t *testing.T) {
	const (
		small = `{"v":1,"side":"listener","from":null,"started_at":null,"leases_lost_at":null,"restored_at":null,"roles":["ACME.reviewer"]}`
		rest  = `{"v":1,"side":"moving","from":"listener","started_at":1798387200123,"leases_lost_at":null,"restored_at":null}`
	)
	for key, text := range map[string]string{bus.RoleGroupSmall: small, bus.RoleGroupRest: rest} {
		if _, err := DecodeGroup(key, []byte(text)); err != nil {
			t.Fatalf("the record that each case changes is refused itself: %v", err)
		}
	}
	for _, tc := range []struct{ name, key, text, old, new string }{
		{"another version", bus.RoleGroupSmall, small, `"v":1`, `"v":2`},
		{"an unknown field", bus.RoleGroupSmall, small, `"v":1`, `"v":1,"note":"x"`},
		{"a field twice", bus.RoleGroupSmall, small, `"v":1`, `"v":1,"v":1`},
		{"a field in other letters", bus.RoleGroupSmall, small, `"side"`, `"Side"`},
		{"no restored_at", bus.RoleGroupSmall, small, `"restored_at":null,`, ``},
		{"no leases_lost_at", bus.RoleGroupSmall, small, `"leases_lost_at":null,`, ``},
		{"a time of 0", bus.RoleGroupSmall, small, `"restored_at":null`, `"restored_at":0`},
		{"a time in seconds", bus.RoleGroupSmall, small, `"restored_at":null`, `"restored_at":1798387200`},
		{"a time in microseconds", bus.RoleGroupSmall, small, `"restored_at":null`, `"restored_at":1798387200123456`},
		{"a time in nanoseconds", bus.RoleGroupSmall, small, `"restored_at":null`, `"restored_at":1798387200123456789`},
		{"a time before the first", bus.RoleGroupSmall, small, `"restored_at":null`, `"restored_at":1577836799999`},
		{"a time after the last", bus.RoleGroupSmall, small, `"restored_at":null`, `"restored_at":4102444800001`},
		{"a time as text", bus.RoleGroupSmall, small, `"restored_at":null`, `"restored_at":"1798387200123"`},
		{"a number of 0", bus.RoleGroupSmall, small, `"restored_at":null`, `"restored_at":null,"number":0`},
		{"no number that says so", bus.RoleGroupSmall, small, `"restored_at":null`, `"restored_at":null,"number":null`},
		{"a number below 0", bus.RoleGroupSmall, small, `"restored_at":null`, `"restored_at":null,"number":-1`},
		{"a number above the largest", bus.RoleGroupSmall, small, `"restored_at":null`, `"restored_at":null,"number":9007199254740992`},
		{"a number as text", bus.RoleGroupSmall, small, `"restored_at":null`, `"restored_at":null,"number":"1"`},
		{"an unknown side", bus.RoleGroupRest, rest, `"side":"moving"`, `"side":"dispatch"`},
		{"a side that leaves one while it does not move", bus.RoleGroupSmall, small, `"from":null`, `"from":"service"`},
		{"a move that leaves no side", bus.RoleGroupRest, rest, `"from":"listener"`, `"from":null`},
		{"a move that leaves itself", bus.RoleGroupRest, rest, `"from":"listener"`, `"from":"moving"`},
		{"a start in seconds", bus.RoleGroupRest, rest, `"started_at":1798387200123`, `"started_at":1798387200`},
		{"a move with no start", bus.RoleGroupRest, rest, `"started_at":1798387200123`, `"started_at":null`},
		{"the small group with no roles field", bus.RoleGroupSmall, small, `,"roles":["ACME.reviewer"]`, ``},
		{"the small group with null roles", bus.RoleGroupSmall, small, `["ACME.reviewer"]`, `null`},
		{"a role that is no claim key", bus.RoleGroupSmall, small, `"ACME.reviewer"`, `"group.rest"`},
		{"a role with a space", bus.RoleGroupSmall, small, `"ACME.reviewer"`, `"ACME.re viewer"`},
		{"a role of no project", bus.RoleGroupSmall, small, `"ACME.reviewer"`, `"reviewer"`},
		{"a role of no project that says so", bus.RoleGroupSmall, small, `"ACME.reviewer"`, `"_.reviewer"`},
		{"a role under another project than its name says", bus.RoleGroupSmall, small, `"ACME.reviewer"`, `"OTHER.legion-acme-acme-12-architect"`},
		{"a role under the project that its name says", bus.RoleGroupSmall, small, `"ACME.reviewer"`, `"ACME.legion-acme-acme-12-architect"`},
		{"a role twice", bus.RoleGroupSmall, small, `"ACME.reviewer"`, `"ACME.reviewer","ACME.reviewer"`},
		{"roles in the other group", bus.RoleGroupRest, rest, `"restored_at":null`, `"restored_at":null,"roles":[]`},
		{"the key of no group", "group.other", rest, ``, ``},
		{"a claim", bus.RoleGroupSmall, small, small, `{"holder_session_id":"ses_a"}`},
		{"a second value", bus.RoleGroupRest, rest, rest, rest + `{}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(tc.text, tc.old) {
				t.Fatalf("the whole record holds no %s", tc.old)
			}
			text := strings.Replace(tc.text, tc.old, tc.new, 1)
			if group, err := DecodeGroup(tc.key, []byte(text)); err == nil {
				t.Errorf("DecodeGroup(%s, %s) = %+v, want a refusal", tc.key, text, group)
			}
		})
	}
	for _, bad := range []struct {
		name, key string
		group     Group
	}{
		{"no side", bus.RoleGroupSmall, Group{}},
		{"a move with no start", bus.RoleGroupSmall, Group{Side: GroupMoving, From: GroupListener}},
		{"a time in 1970", bus.RoleGroupSmall, Group{Side: GroupListener, LeasesLostAt: time.UnixMilli(1798387200)}},
		{"a number above the largest", bus.RoleGroupRest, Group{Side: GroupListener, Number: 9007199254740992}},
		{"a role with a space", bus.RoleGroupSmall, Group{Side: GroupListener, Roles: []string{"ACME.re viewer"}}},
		{"roles in the other group", bus.RoleGroupRest, Group{Side: GroupListener, Roles: []string{"ACME.reviewer"}}},
	} {
		if text, err := EncodeGroup(bad.key, bad.group); err == nil {
			t.Errorf("EncodeGroup of %s = %s, want a refusal", bad.name, text)
		}
	}
}

func TestARecordOfALaterReleaseIsToldApart(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		newer      bool
	}{
		{"the next version", `{"v":2}`, true},
		{"a later version with fields that nobody knows", `{"v":7,"side":{"of":"dispatch"},"note":"x"}`, true},
		{"this version with an unknown field", `{"v":1,"side":"listener","from":null,"started_at":null,"leases_lost_at":null,"restored_at":null,"note":"x"}`, false},
		{"an earlier version", `{"v":0}`, false},
		{"no version", `{"side":"listener"}`, false},
		{"a version as text", `{"v":"2"}`, false},
		{"a later version in half a value", `{"v":2`, false},
	} {
		if group, err := DecodeGroup(bus.RoleGroupRest, []byte(tc.text)); err == nil || errors.Is(err, ErrNewerGroup) != tc.newer {
			t.Errorf("%s: DecodeGroup = %+v (%v), want a refusal, and one of a later release: %t", tc.name, group, err, tc.newer)
		}
	}
}

func TestTheKeysOfTheGroupsAreNoClaims(t *testing.T) {
	if got, want := [...]string{bus.RoleGroupSmall, bus.RoleGroupRest, bus.RoleGroupKeys}, [...]string{"group.small", "group.rest", "group.*"}; got != want {
		t.Errorf("the keys of the groups are %q, want %q", got, want)
	}
	for _, key := range []string{bus.RoleGroupSmall, bus.RoleGroupRest} {
		if ValidClaimKey(key) {
			t.Errorf("%s is the claim key of a role", key)
		}
	}
}

// hears gives m what the first store alone says, as a read of both stores does.
func hears(m *GroupMemory, key string, revision uint64, text []byte) error {
	join, err := m.Join(key), m.Ask(0, key)(revision, text)
	if group, unreadable := DecodeGroup(key, text); err == nil && unreadable == nil {
		join(GroupAnswer{Said: GroupGood, Revision: revision, Group: group}, GroupAnswer{Said: GroupUnread})
	}
	return err
}

func TestAnOlderRecordOfAGroupIsFollowedOnlyWithALaterNote(t *testing.T) {
	early, late := time.UnixMilli(1798387100000).UTC(), time.UnixMilli(1798387200000).UTC()
	seen := Group{Side: GroupService, LeasesLostAt: early, RestoredAt: early}
	other := func(change func(g *Group)) *Group {
		g := seen
		g.Side = GroupListener
		change(&g)
		return &g
	}
	for _, tc := range []struct {
		name     string
		revision uint64
		group    *Group
		want     error
	}{
		{"the same one", 9, &seen, nil},
		{"a newer one", 10, other(func(*Group) {}), nil},
		{"an older one", 8, other(func(*Group) {}), ErrOlderGroup},
		{"an older one with an earlier loss", 8, other(func(g *Group) { g.LeasesLostAt = early.Add(-time.Minute) }), ErrOlderGroup},
		{"one with a later loss in a store that was made again", 1, other(func(g *Group) { g.LeasesLostAt = late }), nil},
		{"one with a later restore in a store that was set back", 1, other(func(g *Group) { g.RestoredAt = late }), nil},
		{"none", 0, nil, ErrOlderGroup},
		{"an older one that nobody can decode", 8, &Group{}, ErrOlderGroup},
		{"a newer one that nobody can decode", 10, &Group{}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var memory GroupMemory
			text := func(g *Group) []byte {
				if g == nil {
					return nil
				}
				text, err := EncodeGroup(bus.RoleGroupRest, *g)
				if err != nil {
					return []byte("{}")
				}
				return text
			}
			asked := memory.Ask(0, bus.RoleGroupRest)
			if err := hears(&memory, bus.RoleGroupRest, 9, text(&seen)); err != nil {
				t.Fatalf("the first record is judged as %v", err)
			}
			if err := hears(&memory, bus.RoleGroupSmall, tc.revision, text(tc.group)); err != nil {
				t.Errorf("the other group's record is judged by this one: %v", err)
			}
			if err := asked(tc.revision, text(tc.group)); err != nil {
				t.Errorf("a record that was asked for before the first one came is judged as %v", err)
			}
			if err := memory.Ask(1, bus.RoleGroupRest)(tc.revision, text(tc.group)); err != nil {
				t.Errorf("the other store's record is judged by this one's: %v", err)
			}
			if err := hears(&memory, bus.RoleGroupRest, tc.revision, text(tc.group)); !errors.Is(err, tc.want) {
				t.Errorf("the record is judged as %v, want %v", err, tc.want)
			}
		})
	}
}
