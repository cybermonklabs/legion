package roleturn

import (
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestOriginalSenderKeyRecoversSenderIdentity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		dedupeKey string
		msgID     string
		role      string
		want      string
	}{
		{
			name:      "kept publish key",
			dedupeKey: "publish.legion-outbox:17",
			msgID:     "publish.legion-outbox:17:notifications.envoy.kept.role.INFRA.controller",
			role:      "INFRA.controller",
			want:      "legion-outbox:17",
		},
		{
			name:      "forward-only publish key",
			dedupeKey: "envoy.role.forward.publish.legion-outbox:17",
			msgID:     "envoy.caller.envoy.role.forward.publish.legion-outbox:17:notifications.agent.ses_holder",
			role:      "INFRA.controller",
			want:      "legion-outbox:17",
		},
		{
			name:      "legacy publish takeover spelling",
			dedupeKey: "publish.ee947d7b1257ca48884220c58c70975b",
			msgID:     "publish.legion-outbox:17:notifications.envoy.kept.role.INFRA.controller:frame:41",
			role:      "INFRA.controller",
			want:      "legion-outbox:17",
		},
		{
			name:      "dispatch publish takeover spelling",
			dedupeKey: "publish.takeover.ee947d7b1257ca48884220c58c70975b",
			msgID:     "publish.legion-outbox:17:notifications.envoy.kept.role.INFRA.controller:frame:41",
			role:      "INFRA.controller",
			want:      "legion-outbox:17",
		},
		{
			name:      "recover takeover before stripping forward and publish prefixes",
			dedupeKey: "agent.takeover.b7c2f158970d04982a2fb588e63b378a",
			msgID:     "envoy.role.forward.publish.legion-outbox:17:notifications.envoy.kept.role.INFRA.controller:frame:41",
			role:      "INFRA.controller",
			want:      "legion-outbox:17",
		},
		{
			name:      "direct session takeover keeps full sender key",
			dedupeKey: "agent.takeover.d44d1d5bf7a70be7f37d090b73ad9055",
			msgID:     "agent.ses_sender.retry-key:notifications.envoy.kept.role.INFRA.controller:frame:41",
			role:      "INFRA.controller",
			want:      "agent.ses_sender.retry-key",
		},
		{
			name:      "daemon row takeover keeps full row key",
			dedupeKey: "agent.takeover.6a6edc773d7ecbcec1d8db4f4cdb518d",
			msgID:     "legion-outbox:17:notifications.envoy.kept.role.INFRA.controller:frame:41",
			role:      "INFRA.controller",
			want:      "legion-outbox:17",
		},
		{
			name:      "wrong takeover hash keeps envelope identity",
			dedupeKey: "agent.takeover.00000000000000000000000000000000",
			msgID:     "agent.ses_sender.retry-key:notifications.envoy.kept.role.INFRA.controller:frame:41",
			role:      "INFRA.controller",
			want:      "agent.takeover.00000000000000000000000000000000",
		},
		{
			name:      "wrong publish takeover hash still strips only envelope prefix",
			dedupeKey: "publish.takeover.00000000000000000000000000000000",
			msgID:     "publish.legion-outbox:17:notifications.envoy.kept.role.INFRA.controller:frame:41",
			role:      "INFRA.controller",
			want:      "takeover.00000000000000000000000000000000",
		},
		{
			name:      "wrong takeover sequence",
			dedupeKey: "publish.takeover.ee947d7b1257ca48884220c58c70975b",
			msgID:     "publish.legion-outbox:17:notifications.envoy.kept.role.INFRA.controller:frame:42",
			role:      "INFRA.controller",
			want:      "takeover.ee947d7b1257ca48884220c58c70975b",
		},
		{
			name:      "wrong takeover role",
			dedupeKey: "publish.takeover.ee947d7b1257ca48884220c58c70975b",
			msgID:     "publish.legion-outbox:17:notifications.envoy.kept.role.INFRA.controller:frame:41",
			role:      "INFRA.reviewer",
			want:      "takeover.ee947d7b1257ca48884220c58c70975b",
		},
		{
			name:      "missing takeover message id",
			dedupeKey: "publish.takeover.ee947d7b1257ca48884220c58c70975b",
			role:      "INFRA.controller",
			want:      "takeover.ee947d7b1257ca48884220c58c70975b",
		},
		{
			name:      "malformed takeover sequence",
			dedupeKey: "publish.takeover.ee947d7b1257ca48884220c58c70975b",
			msgID:     "publish.legion-outbox:17:notifications.envoy.kept.role.INFRA.controller:frame:not-a-sequence",
			role:      "INFRA.controller",
			want:      "takeover.ee947d7b1257ca48884220c58c70975b",
		},
		{
			name:      "overflowing takeover sequence",
			dedupeKey: "publish.takeover.ee947d7b1257ca48884220c58c70975b",
			msgID:     "publish.legion-outbox:17:notifications.envoy.kept.role.INFRA.controller:frame:18446744073709551616",
			role:      "INFRA.controller",
			want:      "takeover.ee947d7b1257ca48884220c58c70975b",
		},
		{
			name:      "trailing bytes after takeover sequence",
			dedupeKey: "publish.takeover.ee947d7b1257ca48884220c58c70975b",
			msgID:     "publish.legion-outbox:17:notifications.envoy.kept.role.INFRA.controller:frame:41:extra",
			role:      "INFRA.controller",
			want:      "takeover.ee947d7b1257ca48884220c58c70975b",
		},
		{
			name:      "prefixes are stripped once in forward then publish order",
			dedupeKey: "envoy.role.forward.publish.envoy.role.forward.publish.retry-key",
			want:      "envoy.role.forward.publish.retry-key",
		},
		{
			name:      "publish before forward does not restart normalization",
			dedupeKey: "publish.envoy.role.forward.publish.retry-key",
			want:      "envoy.role.forward.publish.retry-key",
		},
		{
			name:      "forward prefix is removed only once",
			dedupeKey: "envoy.role.forward.envoy.role.forward.publish.retry-key",
			want:      "envoy.role.forward.publish.retry-key",
		},
		{
			name:      "publish prefix is removed only once",
			dedupeKey: "publish.publish.retry-key",
			want:      "publish.retry-key",
		},
		{
			name:      "direct session key is entire",
			dedupeKey: "agent.ses_sender.retry-key",
			msgID:     "envoy.caller.agent.ses_sender.retry-key:notifications.agent.ses_holder",
			want:      "agent.ses_sender.retry-key",
		},
		{
			name:      "forwarded direct session key is entire",
			dedupeKey: "envoy.role.forward.agent.ses_sender.retry-key",
			want:      "agent.ses_sender.retry-key",
		},
		{
			name:      "daemon row ignores transformed message id and content digest",
			dedupeKey: "legion-outbox:17",
			msgID:     "legion-outbox:17#aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa:notifications.envoy.kept.role.INFRA.controller",
			role:      "INFRA.controller",
			want:      "legion-outbox:17",
		},
		{
			name:      "generated key remains usable",
			dedupeKey: "envoy.generated.0123456789abcdef",
			msgID:     "unrelated:notifications.agent.ses_holder",
			want:      "envoy.generated.0123456789abcdef",
		},
		{
			name:      "unverified frame-shaped message id does not replace own key",
			dedupeKey: "own-key",
			msgID:     "another-key:notifications.envoy.kept.role.INFRA.controller:frame:41",
			role:      "INFRA.controller",
			want:      "own-key",
		},
		{
			name:  "empty key stays empty despite message id",
			msgID: "another-key:notifications.envoy.kept.role.INFRA.controller:frame:41",
			role:  "INFRA.controller",
			want:  "",
		},
		{
			name:      "publish prefix alone becomes empty",
			dedupeKey: "publish.",
			want:      "",
		},
		{
			name:      "forward prefix alone becomes empty",
			dedupeKey: "envoy.role.forward.",
			want:      "",
		},
		{
			name:      "forward and publish prefixes alone become empty",
			dedupeKey: "envoy.role.forward.publish.",
			want:      "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			item := contracts.Envelope{
				EventID:        "evt-original-sender-key",
				DedupeKey:      tc.dedupeKey,
				PayloadSummary: "the summary does not select the sender key",
				Payload:        "the content does not select the sender key",
			}
			if got := OriginalSenderKey(item, tc.msgID, tc.role); got != tc.want {
				t.Fatalf("OriginalSenderKey(%q, %q, %q) = %q, want %q", tc.dedupeKey, tc.msgID, tc.role, got, tc.want)
			}
			item.PayloadSummary = "a different summary"
			item.Payload = "different content"
			if got := OriginalSenderKey(item, tc.msgID, tc.role); got != tc.want {
				t.Fatalf("sender key after changing content = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestOriginalEnvelopePreservesPrefixesAndNonKeyFields(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		dedupeKey string
		msgID     string
		role      string
		want      string
	}{
		{
			name:      "kept envelope retains publish prefix",
			dedupeKey: "publish.legion-outbox:17",
			msgID:     "publish.legion-outbox:17:notifications.envoy.kept.role.INFRA.controller",
			role:      "INFRA.controller",
			want:      "publish.legion-outbox:17",
		},
		{
			name:      "forward retains both prefixes",
			dedupeKey: "envoy.role.forward.publish.legion-outbox:17",
			msgID:     "envoy.caller.envoy.role.forward.publish.legion-outbox:17:notifications.agent.ses_holder",
			role:      "INFRA.controller",
			want:      "envoy.role.forward.publish.legion-outbox:17",
		},
		{
			name:      "legacy takeover recovers publish prefix",
			dedupeKey: "publish.ee947d7b1257ca48884220c58c70975b",
			msgID:     "publish.legion-outbox:17:notifications.envoy.kept.role.INFRA.controller:frame:41",
			role:      "INFRA.controller",
			want:      "publish.legion-outbox:17",
		},
		{
			name:      "dispatch takeover recovers publish prefix",
			dedupeKey: "publish.takeover.ee947d7b1257ca48884220c58c70975b",
			msgID:     "publish.legion-outbox:17:notifications.envoy.kept.role.INFRA.controller:frame:41",
			role:      "INFRA.controller",
			want:      "publish.legion-outbox:17",
		},
		{
			name:      "takeover recovers both prefixes without stripping",
			dedupeKey: "agent.takeover.b7c2f158970d04982a2fb588e63b378a",
			msgID:     "envoy.role.forward.publish.legion-outbox:17:notifications.envoy.kept.role.INFRA.controller:frame:41",
			role:      "INFRA.controller",
			want:      "envoy.role.forward.publish.legion-outbox:17",
		},
		{
			name:      "wrong hash retains exact envelope key",
			dedupeKey: "publish.takeover.00000000000000000000000000000000",
			msgID:     "publish.legion-outbox:17:notifications.envoy.kept.role.INFRA.controller:frame:41",
			role:      "INFRA.controller",
			want:      "publish.takeover.00000000000000000000000000000000",
		},
		{
			name:      "wrong role retains exact envelope key",
			dedupeKey: "publish.takeover.ee947d7b1257ca48884220c58c70975b",
			msgID:     "publish.legion-outbox:17:notifications.envoy.kept.role.INFRA.controller:frame:41",
			role:      "INFRA.reviewer",
			want:      "publish.takeover.ee947d7b1257ca48884220c58c70975b",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			item := contracts.Envelope{
				Format:           1,
				EventID:          "evt-original-envelope",
				Source:           "dispatch",
				SourceEventID:    "source-event",
				SourceSession:    "ses_sender",
				SourceDedupeKey:  "upstream-key",
				Topic:            "notifications.agent.ses_holder",
				DedupeKey:        tc.dedupeKey,
				IssuedAt:         1800000000000,
				ExpiresAt:        new(int64(1800000060000)),
				KeptAt:           new(int64(1800000001000)),
				HolderEpoch:      new(int64(7)),
				HolderGeneration: new(int64(3)),
				ReadState:        new("unread"),
				OriginalCopy: contracts.EnvelopeOriginalCopy{
					StreamID: "original-stream",
					Sequence: 29,
				},
				MentionDedupeKeys: map[string]string{"ses_holder": "mention-key"},
				Role:              "INFRA.controller",
				PayloadSummary:    "original summary",
				PayloadRef:        "payload-reference",
				Payload:           "original payload",
				TraceID:           "original-trace",
				Sender: &contracts.EnvelopeSender{
					SessionID: "ses_sender",
					Machine:   "sender-machine",
					Cwd:       "/work/project",
					Title:     "sender title",
					Roles:     []string{"INFRA.reviewer"},
				},
				InReplyTo:   "previous-event",
				Supersedes:  "superseded-event",
				Urgency:     "urgent",
				GithubEvent: "pull_request",
				GithubBody:  "original github body",
				GithubBodyOmitted: &contracts.EnvelopeGithubBodyOmitted{
					BodyOmitted: "oversized",
					BodyBytes:   1024,
					Event:       "pull_request",
					Delivery:    "delivery-id",
					Repository:  "example/project",
				},
			}
			want := item
			want.DedupeKey = tc.want
			if got := OriginalEnvelope(item, tc.msgID, tc.role); !reflect.DeepEqual(got, want) {
				t.Fatalf("OriginalEnvelope = %+v, want %+v", got, want)
			}
			if item.DedupeKey != tc.dedupeKey {
				t.Fatalf("input dedupe key changed to %q, want %q", item.DedupeKey, tc.dedupeKey)
			}
		})
	}
}

func TestTakeoverDedupeKeyPreservesStoredSpellings(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		dedupeKey string
		source    string
		want      string
	}{
		{
			name:      "publish key from agent",
			dedupeKey: "publish.legion-outbox:17",
			source:    "agent",
			want:      "publish.ee947d7b1257ca48884220c58c70975b",
		},
		{
			name:      "publish key without source",
			dedupeKey: "publish.legion-outbox:17",
			want:      "publish.ee947d7b1257ca48884220c58c70975b",
		},
		{
			name:      "publish key from dispatch",
			dedupeKey: "publish.legion-outbox:17",
			source:    "dispatch",
			want:      "publish.takeover.ee947d7b1257ca48884220c58c70975b",
		},
		{
			name:      "direct session key",
			dedupeKey: "agent.ses_sender.retry-key",
			source:    "agent",
			want:      "agent.takeover.d44d1d5bf7a70be7f37d090b73ad9055",
		},
		{
			name:      "daemon row key",
			dedupeKey: "legion-outbox:17",
			source:    "dispatch",
			want:      "agent.takeover.6a6edc773d7ecbcec1d8db4f4cdb518d",
		},
		{
			name:      "nested publish prefix is not at start",
			dedupeKey: "envoy.role.forward.publish.legion-outbox:17",
			source:    "dispatch",
			want:      "agent.takeover.b7c2f158970d04982a2fb588e63b378a",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := TakeoverDedupeKey(tc.dedupeKey, tc.source, 41); got != tc.want {
				t.Fatalf("TakeoverDedupeKey(%q, %q, 41) = %q, want %q", tc.dedupeKey, tc.source, got, tc.want)
			}
		})
	}
}

func TestTakeoverFrameParsesOnlyTheNamedRolesFinalFrame(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		msgID string
		role  string
		key   string
		seq   uint64
		ok    bool
	}{
		{
			name:  "key retains colons",
			msgID: "publish.legion-outbox:17:notifications.envoy.kept.role.INFRA.controller:frame:41",
			role:  "INFRA.controller",
			key:   "publish.legion-outbox:17",
			seq:   41,
			ok:    true,
		},
		{
			name:  "last matching frame suffix",
			msgID: "key:notifications.envoy.kept.role.INFRA.controller:frame:7:notifications.envoy.kept.role.INFRA.controller:frame:41",
			role:  "INFRA.controller",
			key:   "key:notifications.envoy.kept.role.INFRA.controller:frame:7",
			seq:   41,
			ok:    true,
		},
		{
			name:  "zero sequence",
			msgID: "key:notifications.envoy.kept.role.INFRA.controller:frame:0",
			role:  "INFRA.controller",
			key:   "key",
			seq:   0,
			ok:    true,
		},
		{
			name:  "largest sequence",
			msgID: "key:notifications.envoy.kept.role.INFRA.controller:frame:18446744073709551615",
			role:  "INFRA.controller",
			key:   "key",
			seq:   18446744073709551615,
			ok:    true,
		},
		{
			name:  "different role",
			msgID: "key:notifications.envoy.kept.role.INFRA.controller:frame:41",
			role:  "INFRA.reviewer",
		},
		{
			name:  "empty original key",
			msgID: ":notifications.envoy.kept.role.INFRA.controller:frame:41",
			role:  "INFRA.controller",
		},
		{
			name:  "missing frame sequence",
			msgID: "key:notifications.envoy.kept.role.INFRA.controller:frame:",
			role:  "INFRA.controller",
		},
		{
			name:  "negative frame sequence",
			msgID: "key:notifications.envoy.kept.role.INFRA.controller:frame:-1",
			role:  "INFRA.controller",
		},
		{
			name:  "overflowing frame sequence",
			msgID: "key:notifications.envoy.kept.role.INFRA.controller:frame:18446744073709551616",
			role:  "INFRA.controller",
		},
		{
			name:  "trailing frame suffix",
			msgID: "key:notifications.envoy.kept.role.INFRA.controller:frame:41:extra",
			role:  "INFRA.controller",
		},
		{
			name:  "forward message id",
			msgID: "key:notifications.agent.ses_holder",
			role:  "INFRA.controller",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			key, seq, ok := TakeoverFrame(tc.msgID, tc.role)
			if key != tc.key || seq != tc.seq || ok != tc.ok {
				t.Fatalf("TakeoverFrame(%q, %q) = (%q, %d, %t), want (%q, %d, %t)", tc.msgID, tc.role, key, seq, ok, tc.key, tc.seq, tc.ok)
			}
		})
	}
}

func TestWithdrawnFrameReadsOnlyVerifiedWithdrawalMarks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		dedupeKey string
		msgID     string
		role      string
		seq       uint64
		ok        bool
	}{
		{
			name:      "ordinary direct session takeover hash",
			dedupeKey: "withdrawn.agent.takeover.d44d1d5bf7a70be7f37d090b73ad9055",
			msgID:     "agent.ses_sender.retry-key:notifications.envoy.kept.role.INFRA.controller:frame:41",
			role:      "INFRA.controller",
			seq:       41,
			ok:        true,
		},
		{
			name:      "ordinary publish takeover hash",
			dedupeKey: "withdrawn.publish.ee947d7b1257ca48884220c58c70975b",
			msgID:     "publish.legion-outbox:17:notifications.envoy.kept.role.INFRA.controller:frame:41",
			role:      "INFRA.controller",
			seq:       41,
			ok:        true,
		},
		{
			name:      "dispatch publish takeover hash",
			dedupeKey: "withdrawn.publish.takeover.ee947d7b1257ca48884220c58c70975b",
			msgID:     "publish.legion-outbox:17:notifications.envoy.kept.role.INFRA.controller:frame:41",
			role:      "INFRA.controller",
			seq:       41,
			ok:        true,
		},
		{
			name:      "wrong hash",
			dedupeKey: "withdrawn.publish.takeover.00000000000000000000000000000000",
			msgID:     "publish.legion-outbox:17:notifications.envoy.kept.role.INFRA.controller:frame:41",
			role:      "INFRA.controller",
		},
		{
			name:      "wrong frame sequence",
			dedupeKey: "withdrawn.publish.takeover.ee947d7b1257ca48884220c58c70975b",
			msgID:     "publish.legion-outbox:17:notifications.envoy.kept.role.INFRA.controller:frame:42",
			role:      "INFRA.controller",
		},
		{
			name:      "wrong role",
			dedupeKey: "withdrawn.publish.takeover.ee947d7b1257ca48884220c58c70975b",
			msgID:     "publish.legion-outbox:17:notifications.envoy.kept.role.INFRA.controller:frame:41",
			role:      "INFRA.reviewer",
		},
		{
			name:      "bare prefix under an ordinary kept message id",
			dedupeKey: "withdrawn.",
			msgID:     "publish.legion-outbox:17:notifications.envoy.kept.role.INFRA.controller",
			role:      "INFRA.controller",
		},
		{
			name:      "bare prefix under a takeover message id",
			dedupeKey: "withdrawn.",
			msgID:     "publish.legion-outbox:17:notifications.envoy.kept.role.INFRA.controller:frame:41",
			role:      "INFRA.controller",
		},
		{
			name:      "verified hash without a message id",
			dedupeKey: "withdrawn.publish.takeover.ee947d7b1257ca48884220c58c70975b",
			role:      "INFRA.controller",
		},
		{
			name:      "takeover copy without the withdrawal prefix",
			dedupeKey: "publish.takeover.ee947d7b1257ca48884220c58c70975b",
			msgID:     "publish.legion-outbox:17:notifications.envoy.kept.role.INFRA.controller:frame:41",
			role:      "INFRA.controller",
		},
		{
			name:      "repeated withdrawal prefix",
			dedupeKey: "withdrawn.withdrawn.publish.takeover.ee947d7b1257ca48884220c58c70975b",
			msgID:     "publish.legion-outbox:17:notifications.envoy.kept.role.INFRA.controller:frame:41",
			role:      "INFRA.controller",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			seq, ok := WithdrawnFrame(tc.dedupeKey, tc.msgID, tc.role)
			if seq != tc.seq || ok != tc.ok {
				t.Fatalf("WithdrawnFrame(%q, %q, %q) = (%d, %t), want (%d, %t)", tc.dedupeKey, tc.msgID, tc.role, seq, ok, tc.seq, tc.ok)
			}
		})
	}
}
