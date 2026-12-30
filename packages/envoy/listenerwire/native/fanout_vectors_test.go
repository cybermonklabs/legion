//go:build natslive

package native_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func fanoutVectorCodec[T any](decode func([]byte) (T, error), encode func(T) ([]byte, error)) func([]byte) ([]byte, error) {
	return func(raw []byte) ([]byte, error) {
		v, err := decode(raw)
		if err != nil {
			return nil, err
		}
		return encode(v)
	}
}

func TestFanoutSharedVectors(t *testing.T) {
	var vectors struct {
		Headers struct {
			Valid   [][][2]string `json:"valid"`
			Refused [][][2]string `json:"refused"`
		} `json:"headers"`
		Forms map[string]struct {
			Valid   []string `json:"valid"`
			Refused []string `json:"refused"`
		} `json:"forms"`
	}
	readVectors(t, "fanout", &vectors)
	codecs := map[string]func([]byte) ([]byte, error){
		"FanoutRow":    fanoutVectorCodec(native.DecodeFanoutRow, native.FanoutRow.Encode),
		"FanoutPlace":  fanoutVectorCodec(native.DecodeFanoutPlace, native.FanoutPlace.Encode),
		"FanoutOwner":  fanoutVectorCodec(native.DecodeFanoutOwner, native.FanoutOwner.Encode),
		"FanoutBehind": fanoutVectorCodec(native.DecodeFanoutBehind, native.FanoutBehind.Encode),
		"FanoutSign":   fanoutVectorCodec(native.DecodeFanoutSign, native.FanoutSign.Encode),
		"FanoutLoss":   fanoutVectorCodec(native.DecodeFanoutLoss, native.FanoutLoss.Encode),
		"CopyBody":     fanoutVectorCodec(native.DecodeCopyBody, native.CopyBody.Encode),
		"FanoutGap":    fanoutVectorCodec(native.DecodeFanoutGap, native.FanoutGap.Encode),
	}
	for name, codec := range codecs {
		rows, ok := vectors.Forms[name]
		if !ok || len(rows.Valid) == 0 || len(rows.Refused) == 0 {
			t.Fatalf("missing %s vectors", name)
		}
		for _, raw := range rows.Valid {
			got, err := codec([]byte(raw))
			if err != nil || string(got) != raw {
				t.Errorf("%s: got %s (%v), want %s", name, got, err, raw)
			}
		}
		for _, raw := range rows.Refused {
			if got, err := codec([]byte(raw)); err == nil {
				t.Errorf("%s: accepted %s as %s", name, raw, got)
			}
		}
	}
	for _, rows := range []struct {
		lines [][][2]string
		valid bool
	}{{vectors.Headers.Valid, true}, {vectors.Headers.Refused, false}} {
		for _, lines := range rows.lines {
			headers := make(map[string][]string)
			for _, line := range lines {
				headers[line[0]] = append(headers[line[0]], line[1])
			}
			got, err := native.ParseCopyHeader(headers)
			if (err == nil) != rows.valid {
				t.Errorf("header %v: %v", headers, err)
				continue
			}
			if rows.valid && !reflect.DeepEqual(got.Lines(), headers) {
				t.Errorf("header roundtrip %v, want %v", got.Lines(), headers)
			}
		}
	}
}

func TestFanoutMaximumValues(t *testing.T) {
	const u = ^uint64(0)
	const ns = int64(9223372036854775807)
	stream := strings.Repeat("s", 64)
	list := &native.FanoutListEntry{LogSeq: u, FirstSeq: u, WriteID: strings.Repeat("f", 32)}
	steps := make([]uint64, native.FanoutStepsMax)
	for i := range steps {
		steps[i] = u
	}
	values := []struct {
		name   string
		max    int
		encode func() ([]byte, error)
	}{
		{"row", native.FanoutRowMaxBytes, native.FanoutRow{Copy: u, StoredAt: ns, MailboxID: stream, LogID: stream, LogSeq: u, MessageID: strings.Repeat("\"", 256), Change: u, FromChange: u, List: list, PreviousList: list, Steps: steps, SubagentBeforeList: &native.FanoutSubagentBeforeList{LogSeq: u, StoredAt: ns}, ReadyOwed: true}.Encode},
		{"place", native.FanoutPlaceMaxBytes, native.FanoutPlace{LogID: stream, LogSeq: u, LogAt: new(ns), MailboxID: stream, MailboxSeq: u, NamedSeq: u, NamedAt: ns, EmptyAt: ns}.Encode},
		{"owner", native.FanoutOwnerMaxBytes, native.FanoutOwner{Process: strings.Repeat("\"", 256)}.Encode},
		{"behind", native.FanoutBehindMaxBytes, native.FanoutBehind{LogID: stream, LogSeq: u, List: json.RawMessage(`{"a":"` + strings.Repeat("l", native.SessionListMaxBytes-8) + `"}`), Change: u, Reason: native.FanoutBehindRightsNotReadable}.Encode},
		{"sign", native.FanoutSignMaxBytes, native.FanoutSign{Store: stream, Bucket: stream, Seq: u, PublicationDigest: strings.Repeat("f", 64), StoredAt: ns}.Encode},
		{"loss", native.FanoutLossMaxBytes, native.FanoutLoss{Value: strings.Repeat("f", 32), Before: strings.Repeat("f", 32), Through: u, StreamID: stream}.Encode},
		{"gap", native.FanoutGapMaxBytes, native.FanoutGap{Reason: native.FanoutGapSubagentMailBeforeList, LastLostLogSeq: new(u), Since: native.JSONSequenceMax}.Encode},
		{"copy", native.CopyBodyMaxBytes, native.CopyBody{FirstAt: native.JSONSequenceMax, PublicationDigest: strings.Repeat("f", 64), Publisher: native.CopyPublisherLegionDaemon, MentionDedupeKeys: map[string]string{"s": strings.Repeat("m", native.CopyMentionKeysMaxBytes-8)}, OriginSubject: strings.Repeat("\"", native.SubjectMaxBytes), OriginProject: "A123456789", Body: strings.Repeat("b", native.CopyTextMaxBytes-2)}.Encode},
	}
	for _, v := range values {
		raw, err := v.encode()
		if err != nil || len(raw) != v.max {
			t.Errorf("%s: size %d (%v), want %d", v.name, len(raw), err, v.max)
		}
	}
	for _, h := range []struct {
		value native.CopyHeader
		max   int
	}{
		{native.CopyHeader{MailboxID: stream, Before: u, LogSeq: u, LogID: stream, ListSeq: u, MessageID: strings.Repeat("m", native.CopyMessageIDMaxBytes), Kind: native.CopyKindProjectRemoved, LogTime: ns, Change: u}, native.CopyHeaderBlockMaxBytes},
		{native.CopyHeader{MailboxID: stream, Before: u, Kind: native.CopyKindGap}, native.FanoutGapHeaderMaxBytes},
	} {
		var lines native.Headers
		for name, values := range h.value.Lines() {
			for _, value := range values {
				lines = append(lines, native.HeaderField{Name: name, Value: value})
			}
		}
		raw, err := native.EncodeHeaderBlock(lines)
		if err != nil || len(raw) != h.max {
			t.Errorf("header: size %d (%v), want %d", len(raw), err, h.max)
		}
	}
	sid := strings.Repeat("s", native.NativeSessionIDMaxBytes)
	for _, key := range []struct {
		build func() (string, error)
		max   int
	}{
		{func() (string, error) { return native.FanoutRowKey(7, sid) }, native.FanoutRowSubjectMaxBytes},
		{func() (string, error) { return native.FanoutBehindKey(7, sid) }, native.FanoutBehindSubjectMaxBytes},
		{func() (string, error) { return native.FanoutPlaceKey(7) }, native.FanoutPlaceSubjectMaxBytes},
		{func() (string, error) { return native.FanoutOwnerKey(7) }, native.FanoutOwnerSubjectMaxBytes},
		{func() (string, error) { return native.FanoutSignKey(7) }, native.FanoutSignSubjectMaxBytes},
		{func() (string, error) { return native.FanoutLossKey("mailboxes") }, native.FanoutLossSubjectMaxBytes},
		{func() (string, error) { return native.MailKey(strings.Repeat("a", native.MarkOwnerMaxBytes), sid) }, native.FanoutMailSubjectMaxBytes},
	} {
		value, err := key.build()
		if err != nil || len("$KV.envoy_fanout."+value) != key.max {
			t.Errorf("key subject: size %d (%v), want %d", len("$KV.envoy_fanout."+value), err, key.max)
		}
	}
}

func TestFanoutLossKeys(t *testing.T) {
	for _, store := range []string{"log", "mailboxes"} {
		got, err := native.FanoutLossKey(store)
		if err != nil || got != "loss."+store {
			t.Errorf("loss key %q: %q (%v)", store, got, err)
		}
	}
	for _, store := range []string{"", "mailbox", "LOG", "log.other", "log\n"} {
		if _, err := native.FanoutLossKey(store); err == nil {
			t.Errorf("accepted loss store %q", store)
		}
	}
}
