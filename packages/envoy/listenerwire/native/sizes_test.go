package native_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// wide is n bytes of a character JSON writes as two, the most a bounded text field's JSON holds.
func wide(n int) string {
	return strings.Repeat(`"`, n)
}

// longestSessionID is a session id at NativeSessionIDMaxBytes, whose characters JSON writes as they
// are.
var longestSessionID = strings.Repeat("s", native.NativeSessionIDMaxBytes)

// capabilityWord is the i-th capability word of PresenceCapabilityMaxBytes characters.
func capabilityWord(i int) string {
	return string(rune('a'+i)) + strings.Repeat("z", native.PresenceCapabilityMaxBytes-1)
}

func maximalPresence() native.Presence {
	capabilities := make([]string, native.PresenceCapabilitiesMax)
	for i := range capabilities {
		capabilities[i] = capabilityWord(i)
	}
	return native.Presence{
		SessionID:        longestSessionID,
		ClientInstanceID: wide(native.PresenceClientInstanceIDMaxBytes),
		Plugin:           wide(native.PresencePluginMaxBytes),
		PluginVersion:    wide(native.PresencePluginVersionMaxBytes),
		MachineID:        wide(native.PresenceMachineIDMaxBytes),
		Host:             wide(native.PresenceHostMaxBytes),
		Dir:              wide(native.PresenceDirMaxBytes),
		Title:            wide(native.PresenceTitleMaxBytes),
		Capabilities:     capabilities,
		TmuxPlace: &native.TmuxPlace{
			Socket:      wide(native.PresenceTmuxNameMaxBytes),
			ServerPID:   wide(native.PresenceTmuxNameMaxBytes),
			SessionName: wide(native.PresenceTmuxNameMaxBytes),
			WindowID:    wide(native.PresenceTmuxNameMaxBytes),
			WindowIndex: native.PresenceTmuxIndexMax,
			WindowName:  wide(native.PresenceTmuxNameMaxBytes),
			PaneID:      wide(native.PresenceTmuxNameMaxBytes),
			PaneIndex:   native.PresenceTmuxIndexMax,
			Layout:      wide(native.PresenceTmuxLayoutMaxBytes),
		},
	}
}

// longestStreamID is a stream identity at StreamIDMaxBytes, whose characters JSON writes as they
// are.
var longestStreamID = strings.Repeat("s", native.StreamIDMaxBytes)

func maximalPosition() native.NativePosition {
	ctx := strings.Repeat("f", 64)
	mailbox, err := native.SessionMailboxSubject(longestSessionID, ctx)
	if err != nil {
		panic(err)
	}
	return native.NativePosition{
		MailboxStreamID:    longestStreamID,
		MailboxSubject:     mailbox,
		MailboxSeq:         native.JSONSequenceMax,
		RegistrationSeq:    native.JSONSequenceMax,
		RegistrationStream: strings.Repeat("f", 64),
		ReadSeq:            native.JSONSequenceMax,
		SourceStreamID:     longestStreamID,
		SourceSeq:          native.JSONSequenceMax,
		AccountedSeq:       native.JSONSequenceMax,
		AccountedAt:        time.Date(2999, 12, 31, 23, 59, 59, 123456789, time.UTC),
		Outcome:            native.OutcomeRegistered,
		Repeats:            native.JSONSequenceMax,
	}
}

// Each encoded maximum is the length of its maximal record's encoding, and a record one byte or one
// element past a bound is refused, so no writer stores a record past the maximum the provisioning
// sized its bucket by.
func TestEachRecordsEncodedMaximumIsItsMaximalRecordsLength(t *testing.T) {
	t.Parallel()
	presence, err := native.EncodePresence(maximalPresence())
	if err != nil {
		t.Fatalf("EncodePresence(maximal) = %v", err)
	}
	if len(presence) != native.PresenceMaxBytes {
		t.Errorf("the maximal presence encodes to %d bytes, want PresenceMaxBytes = %d", len(presence), native.PresenceMaxBytes)
	}
	position, err := native.EncodeNativePosition(maximalPosition())
	if err != nil {
		t.Fatalf("EncodeNativePosition(maximal) = %v", err)
	}
	if len(position) != native.PositionMaxBytes {
		t.Errorf("the maximal native position encodes to %d bytes, want PositionMaxBytes = %d", len(position), native.PositionMaxBytes)
	}
	legacy, err := native.EncodeLegacyPosition(native.LegacyPosition{SourceStreamID: longestStreamID, SourceSeq: native.JSONSequenceMax})
	if err != nil || len(legacy) >= native.PositionMaxBytes {
		t.Errorf("the maximal legacy position encodes to %d bytes, %v; want fewer than PositionMaxBytes", len(legacy), err)
	}

	for name, mutate := range map[string]func(*native.Presence){
		"session id":         func(p *native.Presence) { p.SessionID += "s" },
		"client instance id": func(p *native.Presence) { p.ClientInstanceID += `"` },
		"dir":                func(p *native.Presence) { p.Dir += `"` },
		"title":              func(p *native.Presence) { p.Title += `"` },
		"capability count":   func(p *native.Presence) { p.Capabilities = append(p.Capabilities, "x") },
		"capability word":    func(p *native.Presence) { p.Capabilities[0] += "z" },
		"tmux layout":        func(p *native.Presence) { p.TmuxPlace.Layout += `"` },
		"tmux index":         func(p *native.Presence) { p.TmuxPlace.PaneIndex++ },
	} {
		over := maximalPresence()
		mutate(&over)
		if raw, err := native.EncodePresence(over); err == nil {
			t.Errorf("EncodePresence with its %s one past its bound = %d bytes, want a refusal", name, len(raw))
		}
	}
	over := maximalPosition()
	over.Repeats++
	if raw, err := native.EncodeNativePosition(over); err == nil {
		t.Errorf("EncodeNativePosition with repeats past JSONSequenceMax = %d bytes, want a refusal", len(raw))
	}
}

// The transfer value's maximum is its bound: a committed transfer whose followed subjects bring its
// encoding to exactly TransferMaxBytes is written, and one byte more is refused.
func TestATransferValueIsWrittenUpToItsEncodedMaximum(t *testing.T) {
	t.Parallel()
	transfer := native.Transfer{
		State:                native.TransferCommitted,
		TransferID:           strings.Repeat("a", 32),
		SessionID:            "ses_a",
		SourceStreamID:       "notifications-1",
		TargetProfile:        "native",
		TargetProfileVersion: "v1",
		Commit: &native.TransferCommit{
			Start:      10,
			Transition: native.TransitionIdentity{Place: 7, Digest: strings.Repeat("b", 64), CommittedAt: time.Date(2026, 12, 11, 22, 0, 0, 0, time.UTC)},
		},
	}
	base, err := native.EncodeTransfer(transfer)
	if err != nil {
		t.Fatalf("EncodeTransfer(no followed subject) = %v", err)
	}
	// Each followed subject adds `{"subject":"<subject>","after":10}`, and a comma before every
	// one but the first. Subjects of about 4000 bytes fill the room until what is left fits one
	// subject, which takes it exactly.
	const entryJSON = len(`{"subject":"","after":10}`)
	subject := func(i, n int) string {
		prefix := fmt.Sprintf("notifications.t%06d.", i)
		return prefix + strings.Repeat("x", n-len(prefix))
	}
	var followed []native.FollowedSubject
	used := len(base)
	for i := 0; ; i++ {
		comma := min(i, 1)
		rest := native.TransferMaxBytes - used - comma - entryJSON
		if rest <= 4000 {
			followed = append(followed, native.FollowedSubject{Subject: subject(i, rest), After: 10})
			break
		}
		n := min(4000, rest-comma-entryJSON-30)
		followed = append(followed, native.FollowedSubject{Subject: subject(i, n), After: 10})
		used += comma + entryJSON + n
	}
	transfer.Commit.Followed = followed
	raw, err := native.EncodeTransfer(transfer)
	if err != nil {
		t.Fatalf("EncodeTransfer(maximal) = %v", err)
	}
	if len(raw) != native.TransferMaxBytes {
		t.Fatalf("the maximal transfer encodes to %d bytes, want TransferMaxBytes = %d", len(raw), native.TransferMaxBytes)
	}
	transfer.TargetProfileVersion += "2"
	if raw, err := native.EncodeTransfer(transfer); err == nil {
		t.Errorf("EncodeTransfer one byte past TransferMaxBytes = %d bytes, want a refusal", len(raw))
	}
}

// The presence bucket is ten times the live client instances, each at PresenceMaxBytes, and a size
// past 2^64 - 1 is refused rather than wrapped.
func TestThePresenceBucketIsTenTimesTheLiveInstancesAtTheirMaximum(t *testing.T) {
	t.Parallel()
	got, err := native.PresenceBucketBytes(2443, 3)
	if want := uint64(10 * 2443 * 3 * native.PresenceMaxBytes); err != nil || got != want {
		t.Errorf("PresenceBucketBytes(2443, 3) = %d, %v; want %d", got, err, want)
	}
	if got, err := native.PresenceBucketBytes(1<<40, 1<<20); err == nil {
		t.Errorf("PresenceBucketBytes(2^40, 2^20) = %d, want a refusal of a size past 2^64 - 1", got)
	}
}
