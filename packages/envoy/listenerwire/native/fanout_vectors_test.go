//go:build natslive

package native_test

import (
	"encoding/json"
	"reflect"
	"strconv"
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
	HeaderValues struct {
		Refused []fanoutHeaderValue `json:"refused"`
	} `json:"header_values"`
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

type fanoutHeaderValue struct {
	MailboxID string `json:"mailbox_id"`
	Before    string `json:"before"`
	LogSeq    string `json:"log_seq"`
	LogID     string `json:"log_id"`
	ListSeq   string `json:"list_seq"`
	MessageID string `json:"message_id"`
	Kind      string `json:"kind"`
	LogTime   string `json:"log_time"`
	Change    string `json:"change"`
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

func fanoutBodyCodec(kind string) func([]byte) ([]byte, error) {
	if kind == native.CopyKindProjectRemoved {
		return fanoutVectorCodec(native.DecodeRemovalBody, native.RemovalBody.Encode)
	}
	return fanoutVectorCodec(
		func(raw []byte) (native.CopyBody, error) { return native.DecodeCopyBody(kind, raw) },
		func(body native.CopyBody) ([]byte, error) { return body.Encode(kind) },
	)
}

func TestFanoutCopyBodyVectors(t *testing.T) {
	vectors := readFanoutVectors(t)
	for _, v := range vectors.Bodies.Valid {
		if got, err := fanoutBodyCodec(v.Kind)([]byte(v.Text)); err != nil || string(got) != v.Text {
			t.Errorf("%s: got %s (%v), want %s", v.Kind, got, err, v.Text)
		}
	}
	for _, v := range vectors.Bodies.Refused {
		if got, err := fanoutBodyCodec(v.Kind)([]byte(v.Text)); err == nil {
			t.Errorf("%s: accepted %s as %s", v.Kind, v.Text, got)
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
			if !rows.valid {
				continue
			}
			if encoded, err := got.Encode(); err != nil || !reflect.DeepEqual(encoded, headers) {
				t.Errorf("header roundtrip %v (%v), want %v", encoded, err, headers)
			}
		}
	}
}

func TestFanoutCopyHeaderEncodeRefusesTheSharedValues(t *testing.T) {
	vectors := readFanoutVectors(t)
	if len(vectors.HeaderValues.Refused) == 0 {
		t.Fatal("missing header value vectors")
	}
	number := func(text string) uint64 {
		if text == "" {
			return 0
		}
		n, err := strconv.ParseUint(text, 10, 64)
		if err != nil {
			t.Fatalf("vector number %q: %v", text, err)
		}
		return n
	}
	for _, v := range vectors.HeaderValues.Refused {
		var logTime int64
		if v.LogTime != "" {
			var err error
			if logTime, err = strconv.ParseInt(v.LogTime, 10, 64); err != nil {
				t.Fatalf("vector time %q: %v", v.LogTime, err)
			}
		}
		header := native.CopyHeader{
			MailboxID: v.MailboxID, MailboxBefore: number(v.Before), LogSeq: number(v.LogSeq), LogID: v.LogID,
			ListSeq: number(v.ListSeq), MessageID: v.MessageID, Kind: v.Kind, LogTime: logTime, Change: number(v.Change),
		}
		if lines, err := header.Encode(); err == nil {
			t.Errorf("%+v encoded as %v", header, lines)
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
	const seq = uint64(native.JSONSequenceMax)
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
	logSign := native.FanoutSign{Store: store, Bucket: store, Seq: u, PublicationDigest: digest, StoredAt: ns}
	entrySign := native.FanoutSign{Store: store, Bucket: store, Seq: u, WriteID: id, StoredAt: ns}
	shorter := len(`"publication_digest":"`+digest+`"`) - len(`"write_id":"`+id+`"`)
	for _, v := range []struct {
		name   string
		max    int
		encode func() ([]byte, error)
	}{
		{"row", native.FanoutRowMaxBytes, native.FanoutRow{Copy: u, StoredAt: ns, MailboxID: store, MessageID: digest, LogID: store, LogSeq: u, LogTime: ns, Change: u, FromChange: u, List: entry, PreviousList: entry, RemovalSeq: u, Steps: steps, SubagentBeforeList: &native.FanoutSubagentBeforeList{LogSeq: u, StoredAt: ns}, ReadyOwed: &native.FanoutListID{LogSeq: u, WriteID: id}}.Encode},
		{"place", native.FanoutPlaceMaxBytes, native.FanoutPlace{LogID: store, LogSeq: u, LogAt: ns, MailboxID: store, MailboxSeq: u, NamedSeq: u, NamedLogID: store, NamedAt: ns, EmptyAt: ns, Stopped: &native.FanoutStop{Cause: native.FanoutStopMailboxesFull, Since: ns}}.Encode},
		{"owner", native.FanoutOwnerMaxBytes, native.FanoutOwner{Process: strings.Repeat("\"", native.FanoutProcessMaxBytes)}.Encode},
		{"behind", native.FanoutBehindMaxBytes, native.FanoutBehind{LogID: store, LogSeq: u, List: json.RawMessage(`{"a":"` + strings.Repeat("l", native.SessionListMaxBytes-8) + `"}`), ListLogSeq: u, ListLogID: store, ListWriteID: id, ListCountFrom: u, Change: u, Reason: native.FanoutBehindRightsNotReadable, NewSession: &native.FanoutNewSession{Counts: counts, LogFirst: u}}.Encode},
		{"copy or log sign", native.FanoutSignMaxBytes, logSign.Encode},
		{"row-entry sign", native.FanoutSignMaxBytes - shorter, entrySign.Encode},
		{"loss", native.FanoutLossMaxBytes, native.FanoutLoss{Value: id, Before: id, Through: u, At: u, StreamID: strings.Repeat("s", native.StreamIDMaxBytes)}.Encode},
		{"gap", native.FanoutGapMaxBytes, native.FanoutGap{Reason: native.FanoutGapChainNotReadable, LastLostLogSeq: u, Since: native.JSONSequenceMax}.Encode},
		{"copy body", native.CopyBodyMaxBytes, func() ([]byte, error) { return body.Encode(native.CopyKindMessage) }},
		{"removal body", native.RemovalBodyMaxBytes, native.RemovalBody{FirstAt: native.JSONSequenceMax, OriginProject: "A123456789"}.Encode},
	} {
		if raw, err := v.encode(); err != nil || len(raw) != v.max {
			t.Errorf("%s: size %d (%v), want %d", v.name, len(raw), err, v.max)
		}
	}
	for _, sign := range []native.FanoutSign{logSign, entrySign} {
		raw, err := sign.Encode()
		if got, decodeErr := native.DecodeFanoutSign(raw); err != nil || decodeErr != nil || got != sign {
			t.Errorf("sign %+v read back as %+v (%v, %v)", sign, got, err, decodeErr)
		}
	}
	largest := native.CopyHeader{MailboxID: store, MailboxBefore: seq, LogSeq: seq, LogID: store, ListSeq: seq, MessageID: digest, Kind: native.CopyKindProjectRemoved, LogTime: ns, Change: u}
	gap := native.CopyHeader{MailboxID: store, MailboxBefore: seq, LogID: store, MessageID: digest, Kind: native.CopyKindGap, Change: u}
	for _, h := range []struct {
		value native.CopyHeader
		max   int
	}{{largest, native.CopyHeaderBlockMaxBytes}, {gap, native.FanoutGapHeaderMaxBytes}} {
		encoded, err := h.value.Encode()
		if err != nil {
			t.Fatalf("header %+v: %v", h.value, err)
		}
		var lines native.Headers
		for name, values := range encoded {
			for _, value := range values {
				lines = append(lines, native.HeaderField{Name: name, Value: value})
			}
		}
		raw, err := native.EncodeHeaderBlock(lines)
		if err != nil || len(raw) != h.max {
			t.Errorf("header: size %d (%v), want %d", len(raw), err, h.max)
		}
		if got, err := native.ParseCopyHeader(encoded); err != nil || got != h.value {
			t.Errorf("header %+v read back as %+v (%v)", h.value, got, err)
		}
	}
	for _, past := range []native.CopyHeader{
		{MailboxID: store, MailboxBefore: seq + 1, LogSeq: seq, LogID: store, ListSeq: seq, MessageID: digest, Kind: native.CopyKindMessage, LogTime: ns, Change: u},
		{MailboxID: store, MailboxBefore: seq, LogSeq: seq + 1, LogID: store, ListSeq: seq, MessageID: digest, Kind: native.CopyKindMessage, LogTime: ns, Change: u},
		{MailboxID: store, MailboxBefore: seq, LogSeq: seq, LogID: store, ListSeq: seq + 1, MessageID: digest, Kind: native.CopyKindMessage, LogTime: ns, Change: u},
	} {
		if lines, err := past.Encode(); err == nil {
			t.Errorf("a number past 2^53 - 1 encoded as %v", lines)
		}
	}
	sid := strings.Repeat("s", native.NativeSessionIDMaxBytes)
	last := native.FanoutSlices - 1
	if row, err := native.FanoutRowKey(last, sid); err != nil || len(row) != native.FanoutKeyMaxBytes {
		t.Errorf("the longest key is %d bytes (%v), want %d", len(row), err, native.FanoutKeyMaxBytes)
	}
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
	id := strings.Repeat("f", 32)
	for name, encode := range map[string]func() ([]byte, error){
		"copy fields before the first copy": native.FanoutRow{LogID: store, StoredAt: 1}.Encode,
		"steps before the first copy":       native.FanoutRow{LogID: store, Steps: []uint64{1}}.Encode,
		"a gap flag before the first copy":  native.FanoutRow{LogID: store, Gap: true}.Encode,
		"a source time in a gap row":        native.FanoutRow{Copy: 1, Gap: true, StoredAt: 1, MailboxID: store, MessageID: digest, LogID: store, LogSeq: 1, LogTime: 1}.Encode,
		"a log time with no log message":    native.FanoutPlace{LogID: store, LogAt: 1, MailboxID: store}.Encode,
		"a sign with a digest and a writer": native.FanoutSign{Store: store, Bucket: store, Seq: 1, PublicationDigest: digest, WriteID: id}.Encode,
		"a sign with neither":               native.FanoutSign{Store: store, Bucket: store, Seq: 1}.Encode,
		"a removal as a message body": func() ([]byte, error) {
			return native.CopyBody{FirstAt: 1, OriginProject: "ACME"}.Encode(native.CopyKindProjectRemoved)
		},
		"a gap header with a source": func() ([]byte, error) {
			lines, err := native.CopyHeader{MailboxID: store, LogSeq: 1, LogID: store, MessageID: digest, Kind: native.CopyKindGap}.Encode()
			return []byte(strings.Join(lines[native.CopyHeaderLogSeq], ",")), err
		},
	} {
		if raw, err := encode(); err == nil {
			t.Errorf("%s: encoded as %s", name, raw)
		}
	}
}
