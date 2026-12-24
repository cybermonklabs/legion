package session

import (
	"testing"
	"time"
)

// The tester's attack on #12513's covers rule through the real hourly touch: a record is touched only
// where every reader of the record may read the registration whose heartbeat it takes. A registration
// naming only PRIV under a record naming PRIV and PUB (which a token without PRIV reads, since PUB is
// not private) must leave the record alone; a registration of unknown scope under a record naming PUB
// too. The controls are touched: a public registration (no projects, credential recorded) under a
// record naming PUB, and a registration naming PRIV and PUB under a record naming PUB.
func TestTesterAttackTheTouchTakesOnlyAHeartbeatEveryReaderOfTheRecordMayRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		record     []string
		projects   []string
		credential bool
		touched    bool
	}{
		{"registration_PRIV_under_record_PRIV_PUB", []string{"PRIV", "PUB"}, []string{"PRIV"}, true, false},
		{"registration_of_unknown_scope_under_record_PUB", []string{"PUB"}, nil, false, false},
		{"control_public_registration_under_record_PUB", []string{"PUB"}, nil, true, true},
		{"control_registration_PRIV_PUB_under_record_PUB", []string{"PUB"}, []string{"PRIV", "PUB"}, true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const id = "ses_tester_touch_scope"
			r := newKnownTouchRigListing(t, setupHeldNATS(t).Conn, func(clk *knownClock) func() []ListedSession {
				return func() []ListedSession {
					now := clk.Now().UnixMilli()
					entry := SessionEntry{UpdatedAt: now, Projects: row.projects}
					if row.credential {
						entry.BrokerToken, entry.CredentialAt = true, now
					}
					return []ListedSession{{SessionID: id, Entry: entry}}
				}
			})
			record := KnownSession{
				SessionID: id, Title: "tester record", Topics: []string{"notifications.team.tester-scope"},
				LastSeen:  r.clock.Now().Add(-25 * time.Hour).UnixMilli(),
				Principal: "owner@example.com", PrincipalRecorded: true, Scope: NewKnownScope("owner@example.com", row.record),
			}
			revision := r.put(t, record)
			r.pass(t)
			got := r.read(t, id)
			entry, err := r.kv.Get(id)
			if err != nil {
				t.Fatal(err)
			}
			moved := entry.Revision() != revision || got.LastSeen != record.LastSeen
			t.Logf("%s: record %v, registration %v (credential %t): last_seen %d -> %d, revision %d -> %d", row.name, row.record, row.projects, row.credential, record.LastSeen, got.LastSeen, revision, entry.Revision())
			if moved != row.touched {
				t.Errorf("%s: the touch moved the record %t; want %t", row.name, moved, row.touched)
			}
		})
	}
}
