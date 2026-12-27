package roles

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestGroupRecordsReadBackAsWritten(t *testing.T) {
	started, lost, restored := time.UnixMilli(1798387200123).UTC(), time.UnixMilli(1798387100000).UTC(), time.UnixMilli(1798387000000).UTC()
	for _, tc := range []struct {
		name, key, text string
		group           Group
	}{
		{"the small group on the listener", GroupSmall,
			`{"v":1,"side":"listener","from":null,"started_at":null,"leases_lost_at":null,"restored_at":null,"roles":["legion-acme-acme-12-architect","ACME.reviewer"]}`,
			Group{Side: GroupListener, Roles: []string{"legion-acme-acme-12-architect", "ACME.reviewer"}}},
		{"a small group that names no role yet", GroupSmall,
			`{"v":1,"side":"listener","from":null,"started_at":null,"leases_lost_at":null,"restored_at":null,"roles":[]}`,
			Group{Side: GroupListener, Roles: []string{}}},
		{"a move of the rest to the service", GroupRest,
			`{"v":1,"side":"moving","from":"listener","started_at":1798387200123,"leases_lost_at":null,"restored_at":null}`,
			Group{Side: GroupMoving, From: GroupListener, StartedAt: started}},
		{"a move that copies ahead", GroupRest,
			`{"v":1,"side":"listener","from":null,"started_at":1798387200123,"leases_lost_at":null,"restored_at":null}`,
			Group{Side: GroupListener, StartedAt: started}},
		{"a move that is not finished, after a loss and a restore", GroupRest,
			`{"v":1,"side":"service","from":null,"started_at":1798387200123,"leases_lost_at":1798387100000,"restored_at":1798387000000}`,
			Group{Side: GroupService, StartedAt: started, LeasesLostAt: lost, RestoredAt: restored}},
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
	for _, tc := range []struct{ name, key, text, old, new string }{
		{"another version", GroupSmall, small, `"v":1`, `"v":2`},
		{"an unknown field", GroupSmall, small, `"v":1`, `"v":1,"note":"x"`},
		{"a field twice", GroupSmall, small, `"v":1`, `"v":1,"v":1`},
		{"a field in other letters", GroupSmall, small, `"side"`, `"Side"`},
		{"no restored_at", GroupSmall, small, `"restored_at":null,`, ``},
		{"no leases_lost_at", GroupSmall, small, `"leases_lost_at":null,`, ``},
		{"a time of 0", GroupSmall, small, `"restored_at":null`, `"restored_at":0`},
		{"a time in seconds", GroupSmall, small, `"restored_at":null`, `"restored_at":1798387200`},
		{"a time in microseconds", GroupSmall, small, `"restored_at":null`, `"restored_at":1798387200123456`},
		{"a time as text", GroupSmall, small, `"restored_at":null`, `"restored_at":"1798387200123"`},
		{"an unknown side", GroupSmall, small, `"listener"`, `"dispatch"`},
		{"a side that leaves one while it does not move", GroupSmall, small, `"from":null`, `"from":"service"`},
		{"a move that leaves no side", GroupRest, rest, `"from":"listener"`, `"from":null`},
		{"a move that leaves itself", GroupRest, rest, `"from":"listener"`, `"from":"moving"`},
		{"a move with no start", GroupRest, rest, `"started_at":1798387200123`, `"started_at":null`},
		{"the small group with no roles field", GroupSmall, small, `,"roles":["ACME.reviewer"]`, ``},
		{"the small group with null roles", GroupSmall, small, `["ACME.reviewer"]`, `null`},
		{"a role that is no claim key", GroupSmall, small, `"ACME.reviewer"`, `"group.rest"`},
		{"a role of no project", GroupSmall, small, `"ACME.reviewer"`, `"reviewer"`},
		{"a role of no project that says so", GroupSmall, small, `"ACME.reviewer"`, `"_.reviewer"`},
		{"a role under another project than its name says", GroupSmall, small, `"ACME.reviewer"`, `"OTHER.legion-acme-acme-12-architect"`},
		{"a role under the project that its name says", GroupSmall, small, `"ACME.reviewer"`, `"ACME.legion-acme-acme-12-architect"`},
		{"roles in the other group", GroupRest, rest, `"restored_at":null`, `"restored_at":null,"roles":[]`},
		{"the key of no group", "group.other", rest, ``, ``},
		{"a claim", GroupSmall, small, small, `{"holder_session_id":"ses_a"}`},
		{"a second value", GroupRest, rest, rest, rest + `{}`},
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
		{"no side", GroupSmall, Group{}},
		{"a move with no start", GroupSmall, Group{Side: GroupMoving, From: GroupListener}},
		{"a role with a space", GroupSmall, Group{Side: GroupListener, Roles: []string{"a b"}}},
		{"roles in the other group", GroupRest, Group{Side: GroupListener, Roles: []string{"ACME.reviewer"}}},
	} {
		if text, err := EncodeGroup(bad.key, bad.group); err == nil {
			t.Errorf("EncodeGroup of %s = %s, want a refusal", bad.name, text)
		}
	}
}

func TestNoRoleHasTheKeyOfAGroup(t *testing.T) {
	for _, key := range []string{GroupSmall, GroupRest} {
		if ValidClaimKey(key) {
			t.Errorf("%s is the claim key of a role", key)
		}
	}
}
