package envoyload

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestTheHarnessCountsEachStoredMessagesEligibleRecipients(t *testing.T) {
	t.Parallel()
	storedAt := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	live := func(id string, topics ...string) SessionRecord {
		return SessionRecord{SessionID: id, Topics: topics, State: SessionLive, ValidRow: true}
	}
	oldRow := func(id, reason string, topics ...string) SessionRecord {
		return SessionRecord{SessionID: id, Topics: topics, State: SessionLive, InvalidReason: reason}
	}
	const (
		push  = "notifications.github.acme.widgets.push"
		squad = "notifications.team.squad"
	)
	for _, row := range []struct {
		name           string
		sessions       []SessionRecord
		roles          []RoleRecord
		msg            StoredMessage
		want           map[string]int
		wantRecipients []string
		wantExcluded   map[string]string
	}{
		{
			name: "sessions whose later record names other topics",
			sessions: []SessionRecord{live("ses_left", push), live("ses_left", squad), live("ses_left_wild", "notifications.github.>"), live("ses_left_wild", squad),
				live("ses_joined", squad), live("ses_joined", push, "notifications.github.>")},
			msg:            StoredMessage{Subject: push},
			want:           map[string]int{RecipientSession: 1},
			wantRecipients: []string{"session/ses_joined"},
		},
		{
			name:           "a session whose topic matches the subject by wildcard",
			sessions:       []SessionRecord{live("ses_follow", "notifications.github.acme.*.push"), live("ses_other", "notifications.github.acme.widgets.pull_request")},
			msg:            StoredMessage{Subject: push},
			want:           map[string]int{RecipientSession: 1},
			wantRecipients: []string{"session/ses_follow"},
		},
		{
			name:           "a session's own agent subject in its old form",
			sessions:       []SessionRecord{live("ses_direct"), live("ses_bystander", "notifications.team.x")},
			msg:            StoredMessage{Subject: contracts.LegacyAgentSubject("ses_direct")},
			want:           map[string]int{RecipientSession: 1},
			wantRecipients: []string{"session/ses_direct"},
		},
		{
			name:           "a session's own agent subject in its project form",
			sessions:       []SessionRecord{live("ses_direct"), live("ses_bystander", "notifications.team.x")},
			msg:            StoredMessage{Subject: contracts.AgentSubject("acme", "ses_direct")},
			want:           map[string]int{RecipientSession: 1},
			wantRecipients: []string{"session/ses_direct"},
		},
		{
			name:     "an agent subject of an id the harness holds no record of invents no session",
			sessions: []SessionRecord{live("ses_direct")},
			msg:      StoredMessage{Subject: contracts.LegacyAgentSubject("ses_nobody")},
		},
		{
			name:           "the sender counts when its session follows the topic",
			sessions:       []SessionRecord{live("ses_sender", squad), live("ses_follow", squad)},
			msg:            StoredMessage{Subject: squad, SenderSession: "ses_sender"},
			want:           map[string]int{RecipientSession: 2},
			wantRecipients: []string{"session/ses_follow", "session/ses_sender"},
		},
		{
			name: "a stopped session whose record and interest are retained still receives",
			sessions: []SessionRecord{{SessionID: "ses_stopped", Topics: []string{squad}, State: SessionStopped,
				Retained: true, ExpiredAt: storedAt.Add(time.Hour), ValidRow: true}},
			msg:            StoredMessage{Subject: squad},
			want:           map[string]int{RecipientSession: 1},
			wantRecipients: []string{"session/ses_stopped"},
		},
		{
			name: "an expired, lapsed, unretained or unknown row receives nothing",
			sessions: []SessionRecord{
				{SessionID: "ses_expired", Topics: []string{squad}, State: SessionExpired, ValidRow: true},
				{SessionID: "ses_lapsed", Topics: []string{squad}, State: SessionStopped, Retained: true, ExpiredAt: storedAt.Add(-time.Second), ValidRow: true},
				{SessionID: "ses_unretained", Topics: []string{squad}, State: SessionStopped, ValidRow: true},
				{SessionID: "ses_unknown", Topics: []string{squad}, ValidRow: true},
				live("ses_follow", squad),
			},
			msg:            StoredMessage{Subject: squad},
			want:           map[string]int{RecipientSession: 1},
			wantRecipients: []string{"session/ses_follow"},
			wantExcluded: map[string]string{
				"session/ses_expired": exclusionExpired, "session/ses_lapsed": exclusionExpired,
				"session/ses_unretained": exclusionNotRetained, "session/ses_unknown": exclusionUnknown,
			},
		},
		{
			name:           "a session two of its topics reach counts once",
			sessions:       []SessionRecord{live("ses_twice", squad, "notifications.team.*")},
			msg:            StoredMessage{Subject: squad},
			want:           map[string]int{RecipientSession: 1},
			wantRecipients: []string{"session/ses_twice"},
		},
		{
			name:           "a role-marked forward counts its holder as role, not as session",
			sessions:       []SessionRecord{live("ses_holder")},
			roles:          []RoleRecord{{Role: "reviewer", HolderSessionID: "ses_holder"}},
			msg:            StoredMessage{Subject: contracts.LegacyAgentSubject("ses_holder"), SenderSession: "ses_writer", RecipientKind: RecipientRole},
			want:           map[string]int{RecipientRole: 1},
			wantRecipients: []string{"role/ses_holder"},
		},
		{
			name:         "a role-marked forward to a session no role record names reaches no holder",
			sessions:     []SessionRecord{live("ses_plain")},
			roles:        []RoleRecord{{Role: "reviewer", HolderSessionID: "ses_holder"}},
			msg:          StoredMessage{Subject: contracts.LegacyAgentSubject("ses_plain"), RecipientKind: RecipientRole},
			wantExcluded: map[string]string{"role/ses_plain": exclusionNotRoleHolder},
		},
		{
			name:           "a role message is owed to the session that held the role when it was stored",
			sessions:       []SessionRecord{live("ses_plain")},
			roles:          []RoleRecord{{Role: "reviewer", HolderSessionID: "ses_plain"}, {Role: "reviewer", HolderSessionID: "ses_holder", Since: storedAt.Add(time.Second)}},
			msg:            StoredMessage{Subject: contracts.LegacyAgentSubject("ses_plain"), RecipientKind: RecipientRole, Role: "reviewer"},
			want:           map[string]int{RecipientRole: 1},
			wantRecipients: []string{"role/ses_plain"},
		},
		{
			name:           "a role frame on another session's subject is owed to the holder of when it was stored",
			sessions:       []SessionRecord{live("ses_first"), live("ses_next"), live("ses_other")},
			roles:          []RoleRecord{{Role: "reviewer", HolderSessionID: "ses_first"}, {Role: "reviewer", HolderSessionID: "ses_next", Since: storedAt.Add(time.Second)}},
			msg:            StoredMessage{Subject: contracts.LegacyAgentSubject("ses_other"), RecipientKind: RecipientRole, Role: "reviewer"},
			want:           map[string]int{RecipientRole: 1},
			wantRecipients: []string{"role/ses_first"},
		},
		{
			name:           "a readable role frame on another role holder's subject is owed to its own holder",
			sessions:       []SessionRecord{live("ses_other"), live("ses_holder")},
			roles:          []RoleRecord{{Role: "other", HolderSessionID: "ses_other"}, {Role: "reviewer", HolderSessionID: "ses_holder"}},
			msg:            StoredMessage{Subject: contracts.LegacyAgentSubject("ses_other"), RecipientKind: RecipientRole, Role: "reviewer"},
			want:           map[string]int{RecipientRole: 1},
			wantRecipients: []string{"role/ses_holder"},
		},
		{
			name:           "a decoded forward keeps its subject recipient after its role moves",
			sessions:       []SessionRecord{live("ses_other"), live("ses_holder")},
			roles:          []RoleRecord{{Role: "other", HolderSessionID: "ses_other"}, {Role: "reviewer", HolderSessionID: "ses_holder"}},
			msg:            StoredMessage{Subject: contracts.LegacyAgentSubject("ses_other"), RecipientKind: RecipientRole},
			want:           map[string]int{RecipientRole: 1},
			wantRecipients: []string{"role/ses_other"},
		},
		{
			name:           "a kept copy counts the role's next holder",
			sessions:       []SessionRecord{live("ses_all", "notifications.>")},
			roles:          []RoleRecord{{Role: "planner", KeptCopy: true}},
			msg:            StoredMessage{Subject: bus.KeptRoleSubject("planner"), RecipientKind: RecipientRole},
			want:           map[string]int{RecipientRole: 1},
			wantRecipients: []string{"role/kept:planner"},
		},
		{
			name:         "a copy on the kept lane of a role that keeps none reaches no holder",
			roles:        []RoleRecord{{Role: "planner"}},
			msg:          StoredMessage{Subject: bus.KeptRoleSubject("planner"), RecipientKind: RecipientRole},
			wantExcluded: map[string]string{"role/planner": exclusionNotKept},
		},
		{
			name:         "a kept copy that no listener can read reaches no holder",
			sessions:     []SessionRecord{live("ses_holder")},
			roles:        []RoleRecord{{Role: "planner", HolderSessionID: "ses_holder", KeptCopy: true}},
			msg:          StoredMessage{Subject: bus.KeptRoleSubject("planner"), RecipientKind: RecipientRole, Unreadable: true},
			wantExcluded: map[string]string{"role/planner": "unreadable"},
		},
		{
			name:         "a kept lane's cursor reaches no session that follows everything",
			sessions:     []SessionRecord{live("ses_all", "notifications.>")},
			roles:        []RoleRecord{{Role: "planner", KeptCopy: true}},
			msg:          StoredMessage{Subject: bus.KeptRoleCursorSubject("planner")},
			wantExcluded: map[string]string{"session/ses_all": exclusionPrivateLane},
		},
		{
			name:         "a resume record reaches no session that follows everything",
			sessions:     []SessionRecord{live("ses_all", "notifications.>")},
			msg:          StoredMessage{Subject: bus.SessionResumeSubject("ses_gone")},
			wantExcluded: map[string]string{"session/ses_all": exclusionPrivateLane},
		},
		{
			name:         "a takeover record reaches no session that follows everything",
			sessions:     []SessionRecord{live("ses_all", "notifications.>")},
			msg:          StoredMessage{Subject: bus.TakeoverSubject("reviewer", "ses_old", "1")},
			wantExcluded: map[string]string{"session/ses_all": exclusionPrivateLane},
		},
		{
			name: "an older row following the team topic by wildcards is excluded beside its literal control",
			sessions: []SessionRecord{
				oldRow("ses_old_team", "old_row_full_judgment", "notifications.>", "*.team.>"),
				live("ses_team_literal", "notifications.team.judged-squad"),
			},
			msg:            StoredMessage{Subject: "notifications.team.judged-squad"},
			want:           map[string]int{RecipientSession: 1},
			wantRecipients: []string{"session/ses_team_literal"},
			wantExcluded:   map[string]string{"session/ses_old_team": "old_row_full_judgment"},
		},
		{
			name: "an older row following an exception subject by two wildcard pairs is excluded beside its literal control",
			sessions: []SessionRecord{
				oldRow("ses_old_exceptions", "old_row_full_judgment", bus.ExceptionTopicPrefix+"foo.*", bus.ExceptionTopicPrefix+"*.bar"),
				live("ses_exceptions_literal", bus.ExceptionTopicPrefix+"foo.bar"),
			},
			msg:            StoredMessage{Subject: bus.ExceptionTopicPrefix + "foo.bar"},
			want:           map[string]int{RecipientSession: 1},
			wantRecipients: []string{"session/ses_exceptions_literal"},
			wantExcluded:   map[string]string{"session/ses_old_exceptions": "old_row_full_judgment"},
		},
		{
			name: "an older row following a controller lane without its role is excluded beside its literal control",
			sessions: []SessionRecord{
				oldRow("ses_old_controller", "controller_lane_without_role", contracts.LegionNoticeTopicPrefix+"acme"+contracts.ControllerNoticeSuffix),
				live("ses_controller", contracts.LegionNoticeTopicPrefix+"acme"+contracts.ControllerNoticeSuffix),
			},
			msg:            StoredMessage{Subject: contracts.LegionNoticeTopicPrefix + "acme" + contracts.ControllerNoticeSuffix},
			want:           map[string]int{RecipientSession: 1},
			wantRecipients: []string{"session/ses_controller"},
			wantExcluded:   map[string]string{"session/ses_old_controller": "controller_lane_without_role"},
		},
		{
			name:         "a corrupt row receives nothing even on its own agent subject",
			sessions:     []SessionRecord{{SessionID: "ses_corrupt", State: SessionLive}},
			msg:          StoredMessage{Subject: contracts.LegacyAgentSubject("ses_corrupt")},
			wantExcluded: map[string]string{"session/ses_corrupt": exclusionInvalidRow},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ledger := NewRecipientLedger()
			for _, s := range row.sessions {
				ledger.PutSession(s)
			}
			for _, r := range row.roles {
				ledger.PutRole(r)
			}
			msg := row.msg
			msg.StoredAt = storedAt
			got := ledger.EligibleRecipients(msg)

			want := map[string]int{RecipientSession: 0, RecipientRole: 0, RecipientServiceDurable: 0}
			maps.Copy(want, row.want)
			if !maps.Equal(got.ByKind, want) {
				t.Errorf("ByKind = %v, want %v", got.ByKind, want)
			}
			var recipients []string
			for _, r := range got.Recipients {
				recipients = append(recipients, r.Kind+"/"+r.ID)
			}
			if !slices.Equal(recipients, row.wantRecipients) {
				t.Errorf("Recipients = %q, want %q", recipients, row.wantRecipients)
			}
			excluded := map[string]string{}
			for _, x := range got.Exclusions {
				excluded[x.Kind+"/"+x.ID] = x.Reason
			}
			wantExcluded := row.wantExcluded
			if wantExcluded == nil {
				wantExcluded = map[string]string{}
			}
			if !maps.Equal(excluded, wantExcluded) || len(got.Exclusions) != len(excluded) {
				t.Errorf("Exclusions = %+v, want %v", got.Exclusions, wantExcluded)
			}
		})
	}
}

func TestAPerSessionFormReachesTheSessionItNames(t *testing.T) {
	t.Parallel()
	const named, other, role = "ses_named", "ses_other", "reviewer"
	storedAt := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	ledger := NewRecipientLedger()
	for _, id := range []string{named, other} {
		ledger.PutSession(SessionRecord{SessionID: id, State: SessionLive, ValidRow: true})
	}
	ledger.PutRole(RoleRecord{Role: role, HolderSessionID: named, KeptCopy: true})
	subject := func(subject string, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return subject
	}
	for _, row := range []struct {
		form, subject string
		reached       bool
	}{
		{"Dispatch's copy", subject(native.DispatchAgentSubject("INFRA", named)), true},
		{"the merge-state copy", subject(native.MergeStateSubject("acme", "widgets", "7", named)), true},
		{"the broker's wake", subject(native.BrokerWakeSubject(named)), true},
		{"the listener's notice", subject(native.NoticeSubject("INFRA", named)), true},
		{"a form with a token too many", subject(native.NoticeSubject("INFRA", named)) + ".more", false},
	} {
		for kind, want := range map[string]Recipient{
			RecipientSession: {Kind: RecipientSession, ID: named},
			RecipientRole:    {Kind: RecipientRole, ID: named},
		} {
			msg := StoredMessage{Subject: row.subject, StoredAt: storedAt}
			if kind == RecipientRole {
				msg.RecipientKind, msg.Role = RecipientRole, role
			}
			got := ledger.EligibleRecipients(msg).Recipients
			if row.reached && !slices.Equal(got, []Recipient{want}) || !row.reached && len(got) != 0 {
				t.Errorf("%s as a %s message is owed to %+v, want %+v: %t", row.form, kind, got, want, row.reached)
			}
		}
	}
}

func TestAMessageIsOwedToWhoFollowedItWhenItWasStored(t *testing.T) {
	t.Parallel()
	const id, former, next, both = "ses_moves", "notifications.team.former", "notifications.team.next", "notifications.team.both"
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	at := func(ms int) time.Time { return start.Add(time.Duration(ms) * time.Millisecond) }
	ledger := NewRecipientLedger()
	ledger.PutSession(SessionRecord{SessionID: id, Topics: []string{former, both}, State: SessionLive, ValidRow: true, AskedAt: at(100), Since: at(110)})
	ledger.PutSession(SessionRecord{SessionID: id, Topics: []string{both, next}, State: SessionLive, ValidRow: true, AskedAt: at(200), Since: at(210)})
	ledger.PutSession(SessionRecord{SessionID: id, State: SessionLive, ValidRow: true, AskedAt: at(300), Since: at(310)})
	const none, owed, unsure = "none", "owed", "unsure"
	for _, row := range []struct {
		subject string
		at      int
		want    string
	}{
		{former, 99, none}, {former, 105, unsure}, {former, 150, owed}, {former, 199, owed}, {former, 205, unsure}, {former, 250, none},
		{next, 150, none}, {next, 205, unsure}, {next, 250, owed}, {next, 305, unsure}, {next, 350, none},
		{both, 150, owed}, {both, 205, owed}, {both, 250, owed}, {both, 350, none},
		{contracts.LegacyAgentSubject(id), 99, none}, {contracts.LegacyAgentSubject(id), 105, unsure}, {contracts.LegacyAgentSubject(id), 350, owed},
	} {
		msg := StoredMessage{StreamSeq: 7, Subject: row.subject, StoredAt: at(row.at)}
		result, got := ledger.EligibleRecipients(msg), none
		switch {
		case len(result.Recipients) == 1 && result.Recipients[0].Unsure:
			got = unsure
		case len(result.Recipients) == 1:
			got = owed
		}
		if got != row.want || result.ByKind[RecipientSession] != len(result.Recipients) {
			t.Errorf("%s stored at %d ms is %s (%+v), want %s", row.subject, row.at, got, result.Recipients, row.want)
		}
		frame := []FrameTranscript{{SessionID: id, StreamSeq: 7, ReceivedAt: at(row.at + 1)}}
		received := (DeliveryAccounting{}).CountStorageToReceipt([]StoredMessage{msg}, ledger, frame)
		missed := (DeliveryAccounting{}).CountStorageToReceipt([]StoredMessage{msg}, ledger, nil)
		want := map[string][2]StorageToReceiptSummary{
			none:   {{Stored: 1}, {Stored: 1}},
			owed:   {{Stored: 1, Eligible: 1, Delivered: 1}, {Stored: 1, Eligible: 1, Lost: 1}},
			unsure: {{Stored: 1, Eligible: 1, Delivered: 1}, {Stored: 1, Eligible: 1, Undecided: 1}},
		}[row.want]
		received.StorageToReceipt, missed.StorageToReceipt = LatencySummary{}, LatencySummary{}
		if received != want[0] || missed != want[1] {
			t.Errorf("%s stored at %d ms counts %+v received and %+v missed, want %+v", row.subject, row.at, received, missed, want)
		}
	}
}

func TestARoleMessageIsOwedToTheHolderOfWhenItWasStored(t *testing.T) {
	t.Parallel()
	const role = "reviewer"
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	at := func(ms int) time.Time { return start.Add(time.Duration(ms) * time.Millisecond) }
	ledger := NewRecipientLedger()
	for _, id := range []string{"ses_first", "ses_next"} {
		ledger.PutSession(SessionRecord{SessionID: id, State: SessionLive, ValidRow: true})
	}
	ledger.PutRole(RoleRecord{Role: role, HolderSessionID: "ses_first", KeptCopy: true})
	ledger.PutRole(RoleRecord{Role: role, HolderSessionID: "ses_next", AskedAt: at(200), Since: at(210), KeptCopy: true})
	for _, row := range []struct {
		subject string
		at      int
		want    string
	}{
		{"ses_next", 150, "ses_first"}, {"ses_next", 205, "ses_next"}, {"ses_next", 250, "ses_next"},
		{"ses_first", 150, "ses_first"}, {"ses_first", 205, "ses_first"}, {"ses_first", 250, "ses_next"},
	} {
		msg := StoredMessage{Subject: contracts.LegacyAgentSubject(row.subject), RecipientKind: RecipientRole, Role: role, StoredAt: at(row.at)}
		got := ledger.EligibleRecipients(msg).Recipients
		if len(got) != 1 || got[0].ID != row.want {
			t.Errorf("a role message on %s's subject stored at %d ms is owed to %+v, want %s", row.subject, row.at, got, row.want)
		}
	}
}
