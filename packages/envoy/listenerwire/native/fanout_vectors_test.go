//go:build natslive

package native_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type fanoutVectors struct {
	StoreIdentities struct {
		Valid   []string `json:"valid"`
		Refused []string `json:"refused"`
	} `json:"store_identities"`
	Headers struct {
		Valid   [][][2]string `json:"valid"`
		Refused [][][2]string `json:"refused"`
	} `json:"headers"`
	Bodies struct {
		Valid   []fanoutBodyVector `json:"valid"`
		Refused []fanoutBodyVector `json:"refused"`
	} `json:"bodies"`
	Forms map[string]struct {
		Valid   []string `json:"valid"`
		Refused []string `json:"refused"`
	} `json:"forms"`
	BehindLists struct {
		Valid   []string `json:"valid"`
		Refused []string `json:"refused"`
	} `json:"behind_lists"`
	Keys struct {
		Valid   []fanoutKeyVector `json:"valid"`
		Refused []fanoutKeyVector `json:"refused"`
	} `json:"keys"`
}

type fanoutBodyVector struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

type fanoutKeyVector struct {
	Kind    string `json:"kind"`
	Slice   int    `json:"slice"`
	Session string `json:"session"`
	Store   string `json:"store"`
	Key     string `json:"key"`
}

func fanoutVectorCodec[T any](decode func([]byte) (T, error), encode func(T) ([]byte, error)) func([]byte) ([]byte, error) {
	return func(raw []byte) ([]byte, error) {
		v, err := decode(raw)
		if err != nil {
			return nil, err
		}
		return encode(v)
	}
}

func readFanoutVectors(t *testing.T) fanoutVectors {
	t.Helper()
	var vectors fanoutVectors
	readVectors(t, "fanout", &vectors)
	return vectors
}

func TestFanoutFormVectors(t *testing.T) {
	vectors := readFanoutVectors(t)
	codecs := map[string]func([]byte) ([]byte, error){
		"FanoutRow":    fanoutVectorCodec(native.DecodeFanoutRow, native.FanoutRow.Encode),
		"FanoutPlace":  fanoutVectorCodec(native.DecodeFanoutPlace, native.FanoutPlace.Encode),
		"FanoutOwner":  fanoutVectorCodec(native.DecodeFanoutOwner, native.FanoutOwner.Encode),
		"FanoutBehind": fanoutVectorCodec(native.DecodeFanoutBehind, native.FanoutBehind.Encode),
		"FanoutSign":   fanoutVectorCodec(native.DecodeFanoutSign, native.FanoutSign.Encode),
		"FanoutLoss":   fanoutVectorCodec(native.DecodeFanoutLoss, native.FanoutLoss.Encode),
		"FanoutGap":    fanoutVectorCodec(native.DecodeFanoutGap, native.FanoutGap.Encode),
	}
	if len(vectors.Forms) != len(codecs) {
		t.Fatalf("the shared vectors hold %d forms, the test reads %d", len(vectors.Forms), len(codecs))
	}
	for name, codec := range codecs {
		rows, ok := vectors.Forms[name]
		if !ok || len(rows.Valid) == 0 || len(rows.Refused) == 0 {
			t.Fatalf("missing %s vectors", name)
		}
		for _, raw := range rows.Valid {
			if got, err := codec([]byte(raw)); err != nil || string(got) != raw {
				t.Errorf("%s: got %s (%v), want %s", name, got, err, raw)
			}
		}
		for _, raw := range rows.Refused {
			if got, err := codec([]byte(raw)); err == nil {
				t.Errorf("%s: accepted %s as %s", name, raw, got)
			}
		}
	}
}

func TestFanoutCopyBodyVectors(t *testing.T) {
	vectors := readFanoutVectors(t)
	for _, v := range vectors.Bodies.Valid {
		body, err := native.DecodeCopyBody(v.Kind, []byte(v.Text))
		if err != nil {
			t.Errorf("%s %s: %v", v.Kind, v.Text, err)
			continue
		}
		if got, err := body.Encode(v.Kind); err != nil || string(got) != v.Text {
			t.Errorf("%s: got %s (%v), want %s", v.Kind, got, err, v.Text)
		}
	}
	for _, v := range vectors.Bodies.Refused {
		if body, err := native.DecodeCopyBody(v.Kind, []byte(v.Text)); err == nil {
			t.Errorf("%s: accepted %s as %+v", v.Kind, v.Text, body)
		}
	}
}

func TestFanoutCopyHeaderVectors(t *testing.T) {
	vectors := readFanoutVectors(t)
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

func TestFanoutStoreIdentityVectors(t *testing.T) {
	vectors := readFanoutVectors(t)
	for _, id := range vectors.StoreIdentities.Valid {
		if !native.ValidStoreIdentity(id) {
			t.Errorf("refused %q", id)
		}
	}
	for _, id := range vectors.StoreIdentities.Refused {
		if native.ValidStoreIdentity(id) {
			t.Errorf("accepted %q", id)
		}
	}
}

func TestFanoutBehindListVectors(t *testing.T) {
	vectors := readFanoutVectors(t)
	mark, err := native.DecodeFanoutBehind([]byte(vectors.Forms["FanoutBehind"].Valid[0]))
	if err != nil {
		t.Fatal(err)
	}
	for _, list := range vectors.BehindLists.Valid {
		mark.List = json.RawMessage(list)
		raw, err := mark.Encode()
		if err != nil {
			t.Errorf("list %q: %v", list, err)
			continue
		}
		if got, err := native.DecodeFanoutBehind(raw); err != nil || string(got.List) != list {
			t.Errorf("list %q came back as %q (%v)", list, got.List, err)
		}
	}
	for _, list := range vectors.BehindLists.Refused {
		mark.List = json.RawMessage(list)
		if raw, err := mark.Encode(); err == nil {
			t.Errorf("list %q encoded as %s", list, raw)
		}
	}
}

func TestFanoutKeyVectors(t *testing.T) {
	vectors := readFanoutVectors(t)
	key := func(v fanoutKeyVector) (string, error) {
		switch v.Kind {
		case "row":
			return native.FanoutRowKey(v.Slice, v.Session)
		case "behind":
			return native.FanoutBehindKey(v.Slice, v.Session)
		case "place":
			return native.FanoutPlaceKey(v.Slice)
		case "owner":
			return native.FanoutOwnerKey(v.Slice)
		case "sign":
			return native.FanoutSignKey(v.Slice)
		case "loss":
			return native.FanoutLossKey(v.Store)
		}
		t.Fatalf("no key of kind %q", v.Kind)
		return "", nil
	}
	for _, v := range vectors.Keys.Valid {
		if got, err := key(v); err != nil || got != v.Key {
			t.Errorf("%+v: %q (%v)", v, got, err)
		}
	}
	for _, v := range vectors.Keys.Refused {
		if got, err := key(v); err == nil {
			t.Errorf("%+v: accepted as %q", v, got)
		}
	}
}

func TestFanoutMaximumValues(t *testing.T) {
	const u = ^uint64(0)
	const ns = int64(9223372036854775807)
	store := strings.Repeat("s", native.StoreIdentityMaxBytes)
	id := strings.Repeat("f", 32)
	digest := strings.Repeat("f", 64)
	entry := &native.FanoutListEntry{LogSeq: u, WriteID: id, FirstSeq: u, WriteBefore: id, StoredAt: ns, LogID: store, RecordsID: store}
	steps := make([]uint64, native.FanoutStepsMax)
	for i := range steps {
		steps[i] = u
	}
	var counts [native.FanoutNewSessionNames]native.FanoutNameCount
	for i := range counts {
		counts[i] = native.FanoutNameCount{Count: u, LastSeq: u}
	}
	body := native.CopyBody{FirstAt: native.JSONSequenceMax, PublicationDigest: digest, Publisher: native.CopyPublisherLegionDaemon, MentionDedupeKeys: map[string]string{"s": strings.Repeat("m", native.CopyMentionKeysMaxBytes-8)}, OriginSubject: strings.Repeat("\"", native.SubjectMaxBytes), OriginProject: "A123456789", Body: strings.Repeat("b", native.CopyTextMaxBytes-2)}
	for _, v := range []struct {
		name   string
		max    int
		encode func() ([]byte, error)
	}{
		{"row", native.FanoutRowMaxBytes, native.FanoutRow{Copy: u, StoredAt: ns, MailboxID: store, MessageID: digest, LogID: store, LogSeq: u, LogTime: ns, Change: u, FromChange: u, List: entry, PreviousList: entry, RemovalSeq: u, Steps: steps, SubagentBeforeList: &native.FanoutSubagentBeforeList{LogSeq: u, StoredAt: ns}, ReadyOwed: &native.FanoutListID{LogSeq: u, WriteID: id}}.Encode},
		{"place", native.FanoutPlaceMaxBytes, native.FanoutPlace{LogID: store, LogSeq: u, LogAt: ns, MailboxID: store, MailboxSeq: u, NamedSeq: u, NamedLogID: store, NamedAt: ns, EmptyAt: ns, Stopped: &native.FanoutStop{Cause: native.FanoutStopMailboxesFull, Since: ns}}.Encode},
		{"owner", native.FanoutOwnerMaxBytes, native.FanoutOwner{Process: strings.Repeat("\"", native.FanoutProcessMaxBytes)}.Encode},
		{"behind", native.FanoutBehindMaxBytes, native.FanoutBehind{LogID: store, LogSeq: u, List: json.RawMessage(`{"a":"` + strings.Repeat("l", native.SessionListMaxBytes-8) + `"}`), ListLogSeq: u, ListLogID: store, ListWriteID: id, ListCountFrom: u, Change: u, Reason: native.FanoutBehindRightsNotReadable, NewSession: &native.FanoutNewSession{Counts: counts, LogFirst: u}}.Encode},
		{"sign", native.FanoutSignMaxBytes, native.FanoutSign{Store: store, Bucket: store, Seq: u, PublicationDigest: digest, StoredAt: ns}.Encode},
		{"loss", native.FanoutLossMaxBytes, native.FanoutLoss{Value: id, Before: id, Through: u, At: u, StreamID: strings.Repeat("s", native.StreamIDMaxBytes)}.Encode},
		{"gap", native.FanoutGapMaxBytes, native.FanoutGap{Reason: native.FanoutGapChainNotReadable, LastLostLogSeq: u, Since: native.JSONSequenceMax}.Encode},
		{"copy body", native.CopyBodyMaxBytes, func() ([]byte, error) { return body.Encode(native.CopyKindMessage) }},
	} {
		if raw, err := v.encode(); err != nil || len(raw) != v.max {
			t.Errorf("%s: size %d (%v), want %d", v.name, len(raw), err, v.max)
		}
	}
	largest := native.CopyHeader{MailboxID: store, Before: u, LogSeq: u, LogID: store, ListSeq: u, MessageID: digest, Kind: native.CopyKindProjectRemoved, LogTime: ns, Change: u}
	gap := native.CopyHeader{MailboxID: store, Before: u, LogID: store, MessageID: digest, Kind: native.CopyKindGap, Change: u}
	for _, h := range []struct {
		value native.CopyHeader
		max   int
	}{{largest, native.CopyHeaderBlockMaxBytes}, {gap, native.FanoutGapHeaderMaxBytes}} {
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
		if got, err := native.ParseCopyHeader(h.value.Lines()); err != nil || got != h.value {
			t.Errorf("header %+v read back as %+v (%v)", h.value, got, err)
		}
	}
	sid := strings.Repeat("s", native.NativeSessionIDMaxBytes)
	last := native.FanoutSlices - 1
	for _, key := range []struct {
		build func() (string, error)
		max   int
	}{
		{func() (string, error) { return native.FanoutRowKey(last, sid) }, native.FanoutRowSubjectMaxBytes},
		{func() (string, error) { return native.FanoutBehindKey(last, sid) }, native.FanoutBehindSubjectMaxBytes},
		{func() (string, error) { return native.FanoutPlaceKey(last) }, native.FanoutPlaceSubjectMaxBytes},
		{func() (string, error) { return native.FanoutOwnerKey(last) }, native.FanoutOwnerSubjectMaxBytes},
		{func() (string, error) { return native.FanoutSignKey(last) }, native.FanoutSignSubjectMaxBytes},
		{func() (string, error) { return native.FanoutLossKey(native.FanoutLossStoreMailboxes) }, native.FanoutLossSubjectMaxBytes},
		{func() (string, error) { return native.MailKey(strings.Repeat("a", native.MarkOwnerMaxBytes), sid) }, native.FanoutMailSubjectMaxBytes},
	} {
		value, err := key.build()
		if subject := "$KV." + native.FanoutBucket + "." + value; err != nil || len(subject) != key.max {
			t.Errorf("key subject: size %d (%v), want %d", len(subject), err, key.max)
		}
	}
}

func TestFanoutEncodeRefusesWhatTheFormDoesNotHold(t *testing.T) {
	store := strings.Repeat("s", 65)
	digest := strings.Repeat("a", 64)
	for name, encode := range map[string]func() ([]byte, error){
		"copy fields before the first copy": native.FanoutRow{LogID: store, StoredAt: 1}.Encode,
		"steps before the first copy":       native.FanoutRow{LogID: store, Steps: []uint64{1}}.Encode,
		"a gap flag before the first copy":  native.FanoutRow{LogID: store, Gap: true}.Encode,
		"a source in a gap row":             native.FanoutRow{Copy: 1, Gap: true, StoredAt: 1, MailboxID: store, MessageID: digest, LogID: store, LogSeq: 1}.Encode,
		"a log time with no log message":    native.FanoutPlace{LogID: store, LogAt: 1, MailboxID: store}.Encode,
		"a message field in a removal body": func() ([]byte, error) {
			return native.CopyBody{FirstAt: 1, OriginProject: "ACME", Body: "x"}.Encode(native.CopyKindProjectRemoved)
		},
	} {
		if raw, err := encode(); err == nil {
			t.Errorf("%s: encoded as %s", name, raw)
		}
	}
}
