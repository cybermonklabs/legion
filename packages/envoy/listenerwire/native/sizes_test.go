package native_test

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func wide(n int) string {
	return strings.Repeat(`"`, n)
}

var longestSessionID = strings.Repeat("s", native.NativeSessionIDMaxBytes)

func capabilityWord(i int) string {
	return string(rune('a'+i)) + strings.Repeat("z", native.PresenceCapabilityMaxBytes-1)
}

func maximalPresence() native.Presence {
	capabilities := make([]string, native.PresenceCapabilitiesMax)
	for i := range capabilities {
		capabilities[i] = capabilityWord(i)
	}
	atHost := make(map[string]uint64, native.PresenceMailboxesMax)
	for i := range native.PresenceMailboxesMax {
		atHost[fmt.Sprintf("%0*d", native.PresenceMailSessionMaxBytes, i)] = native.JSONSequenceMax
	}
	return native.Presence{
		SessionID:        longestSessionID,
		ClientInstanceID: wide(native.PresenceClientInstanceIDMaxBytes),
		Plugin:           wide(native.PresencePluginMaxBytes),
		PluginVersion:    wide(native.PresencePluginVersionMaxBytes),
		MachineID:        wide(native.PresenceMachineIDMaxBytes),
		Host:             wide(native.PresenceHostMaxBytes),
		MachineLabel:     wide(native.PresenceMachineLabelMaxBytes),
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
		Mail: &native.PresenceMail{MailboxID: strings.Repeat("m", native.PresenceMailIdentityMaxBytes), AtHost: atHost},
	}
}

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

func TestEachRecordsEncodedMaximumIsItsMaximalRecordsLength(t *testing.T) {
	t.Parallel()
	presence, err := native.EncodePresence(maximalPresence())
	if err != nil {
		t.Fatalf("EncodePresence(maximal) = %v", err)
	}
	if len(presence) != native.PresenceMaxBytes {
		t.Errorf("the maximal presence encodes to %d bytes, want PresenceMaxBytes = %d", len(presence), native.PresenceMaxBytes)
	}
	if read, err := native.DecodePresence(presence); err != nil || !reflect.DeepEqual(read, maximalPresence()) {
		t.Errorf("the maximal presence reads back as %+v (mail %+v), %v; want each of its values", read, read.Mail, err)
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
		"machine label":      func(p *native.Presence) { p.MachineLabel += `"` },
		"dir":                func(p *native.Presence) { p.Dir += `"` },
		"title":              func(p *native.Presence) { p.Title += `"` },
		"capability count":   func(p *native.Presence) { p.Capabilities = append(p.Capabilities, "x") },
		"capability word":    func(p *native.Presence) { p.Capabilities[0] += "z" },
		"tmux layout":        func(p *native.Presence) { p.TmuxPlace.Layout += `"` },
		"tmux index":         func(p *native.Presence) { p.TmuxPlace.PaneIndex++ },
		"mailbox identity":   func(p *native.Presence) { p.Mail.MailboxID += "m" },
		"mailbox count":      func(p *native.Presence) { p.Mail.AtHost["ses_a"] = 1 },
		"mailbox session": func(p *native.Presence) {
			p.Mail.AtHost = map[string]uint64{strings.Repeat("s", native.PresenceMailSessionMaxBytes+1): 1}
		},
		"mailbox copy": func(p *native.Presence) { p.Mail.AtHost = map[string]uint64{"ses_a": native.JSONSequenceMax + 1} },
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
