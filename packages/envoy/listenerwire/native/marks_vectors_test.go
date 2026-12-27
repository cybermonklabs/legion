//go:build natslive

package native_test

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type markRow struct {
	Name      string      `json:"name"`
	Encoded   *string     `json:"encoded"`
	Hex       *string     `json:"hex"`
	Subject   *string     `json:"subject"`
	Largest   bool        `json:"largest"`
	Splice    *byteSplice `json:"splice"`
	Reason    string      `json:"reason"`
	Field     string      `json:"field"`
	Error     string      `json:"error"`
	WakeField string      `json:"wake_field"`
}

type roleLaneIDRow struct {
	Name                    string `json:"name"`
	Key                     string `json:"key"`
	Operation               string `json:"operation"`
	Session                 string `json:"session"`
	Lane                    string `json:"lane"`
	N                       uint64 `json:"n"`
	Order                   uint64 `json:"order"`
	LeaseStreamID           string `json:"lease_stream_id"`
	OldestPublicationDigest string `json:"oldest_publication_digest"`
	IntervalIndex           uint64 `json:"interval_index"`
	ID                      string `json:"id"`
	DistinctFrom            string `json:"distinct_from"`
}

type markVectors struct {
	Types map[string]struct {
		Valid   []markRow `json:"valid"`
		Refused []markRow `json:"refused"`
	} `json:"types"`
	LaneMsgIDs []struct {
		Name         string   `json:"name"`
		Key          string   `json:"key"`
		Kind         string   `json:"kind"`
		Inputs       []string `json:"inputs"`
		ID           string   `json:"id"`
		DistinctFrom string   `json:"distinct_from"`
	} `json:"lane_msg_ids"`
	LaneMsgIDRefused []struct {
		Name string `json:"name"`
		ID   string `json:"id"`
	} `json:"lane_msg_id_refused"`
	RoleLaneMsgIDs       []roleLaneIDRow `json:"role_lane_msg_ids"`
	RoleLaneMsgIDRefused []struct {
		Name   string          `json:"name"`
		From   string          `json:"from"`
		Change json.RawMessage `json:"change"`
	} `json:"role_lane_msg_id_refused"`
	MarkSubjects struct {
		Valid []struct {
			Subject string `json:"subject"`
			Owner   string `json:"owner"`
			Sid     string `json:"sid"`
		} `json:"valid"`
		Refused []struct {
			Name    string `json:"name"`
			Subject string `json:"subject"`
		} `json:"refused"`
	} `json:"mark_subjects"`
	EndKeys struct {
		Valid []struct {
			Key      string `json:"key"`
			Owner    string `json:"owner"`
			Sid      string `json:"sid"`
			Operator bool   `json:"operator"`
		} `json:"valid"`
		Refused []struct {
			Name string `json:"name"`
			Key  string `json:"key"`
		} `json:"refused"`
	} `json:"end_keys"`
}

func readMarkVectors(t *testing.T) markVectors {
	t.Helper()
	var raw json.RawMessage
	readVectors(t, "marks", &raw)
	var v markVectors
	if err := json.Unmarshal([]byte(expandMarkFills(string(raw))), &v); err != nil {
		t.Fatalf("decode the expanded marks vectors: %v", err)
	}
	return v
}

func (r markRow) body(t *testing.T) []byte {
	t.Helper()
	if r.Hex != nil {
		b, err := hex.DecodeString(*r.Hex)
		if err != nil {
			t.Fatalf("%s: hex %q: %v", r.Name, *r.Hex, err)
		}
		return b
	}
	if r.Encoded == nil {
		t.Fatalf("%s holds neither encoded nor hex", r.Name)
	}
	return spliced(*r.Encoded, r.Splice)
}

func (r markRow) text() string {
	if r.Hex != nil {
		return *r.Hex
	}
	return *r.Encoded
}

func (r markRow) size() int {
	if r.Hex != nil {
		return len(*r.Hex) / 2
	}
	return len(*r.Encoded)
}

type markCodec struct {
	maxBytes  int
	roundTrip func(r markRow, body []byte) ([]byte, error)
}

func markRoundTrip[T any](decode func([]byte) (T, error), encode func(T) ([]byte, error)) func(markRow, []byte) ([]byte, error) {
	return func(_ markRow, body []byte) ([]byte, error) {
		value, err := decode(body)
		if err != nil {
			return nil, err
		}
		return encode(value)
	}
}

func subjectOf(r markRow) string {
	if r.Subject == nil {
		return ""
	}
	return *r.Subject
}

var markCodecs = map[string]markCodec{
	"MarkSource": {native.MarkSourceMaxBytes, func(r markRow, body []byte) ([]byte, error) {
		m, err := native.DecodeMarkSource(subjectOf(r), body)
		if err != nil {
			return nil, err
		}
		return native.EncodeMarkSource(m)
	}},
	"MarkRecord":           {native.MarkRecordMaxBytes, markRoundTrip(native.DecodeMarkRecord, native.EncodeMarkRecord)},
	"MarkCopy":             {native.MarkCopyMaxBytes, markRoundTrip(native.DecodeMarkCopy, native.EncodeMarkCopy)},
	"MarkEnd":              {native.MarkEndMaxBytes, markRoundTrip(native.DecodeMarkEnd, native.EncodeMarkEnd)},
	"EndAnswered":          {native.EndAnsweredMaxBytes, markRoundTrip(native.DecodeEndAnswered, native.EncodeEndAnswered)},
	"LaneMessage":          {native.LaneMessageMaxBytes, markRoundTrip(native.DecodeLaneMessage, native.EncodeLaneMessage)},
	"MarkHeld":             {native.MarkHeldMaxBytes, markRoundTrip(native.DecodeMarkHeld, native.EncodeMarkHeld)},
	"Held":                 {native.HeldMaxBytes, markRoundTrip(native.DecodeHeld, native.EncodeHeld)},
	"IdentityRecord":       {native.IdentityRecordMaxBytes, markRoundTrip(native.DecodeIdentityRecord, native.EncodeIdentityRecord)},
	"FanoutIdentityRecord": {native.FanoutIdentityRecordMaxBytes, markRoundTrip(native.DecodeFanoutIdentityRecord, native.EncodeFanoutIdentityRecord)},
	"MarksReconciled":      {native.MarksReconciledMaxBytes, markRoundTrip(native.DecodeMarksReconciled, native.EncodeMarksReconciled)},
	"ReconcileGen":         {native.ReconcileGenMaxBytes, markRoundTrip(native.DecodeReconcileGen, native.EncodeReconcileGen)},
	"FanoutFence":          {native.FanoutFenceMaxBytes, markRoundTrip(native.DecodeFanoutFence, native.EncodeFanoutFence)},
	"WakeKeyValue":         {native.WakeKeyValueMaxBytes, markRoundTrip(native.DecodeWakeKeyValue, native.EncodeWakeKeyValue)},
	"MarksRepairPartition": {native.MarksRepairPartitionMaxBytes, markRoundTrip(native.DecodeMarksRepairPartition, native.EncodeMarksRepairPartition)},
	"MarksRepair":          {native.MarksRepairMaxBytes, markRoundTrip(native.DecodeMarksRepair, native.EncodeMarksRepair)},
	"MoveBackRequest":      {native.MoveBackRequestMaxBytes, markRoundTrip(native.DecodeMoveBackRequest, native.EncodeMoveBackRequest)},
	"MoveBackReply":        {native.MoveBackReplyMaxBytes, markRoundTrip(native.DecodeMoveBackReply, native.EncodeMoveBackReply)},
}

func encodedOf(r markRow, encoded []byte) string {
	if r.Hex != nil {
		return hex.EncodeToString(encoded)
	}
	return string(encoded)
}

func minValidRows(name string) int {
	if name == "Held" {
		return 1
	}
	return 2
}

func textOf(s string) *string {
	return &s
}

func largestRecord(t *testing.T, v markVectors) native.MarkRecord {
	t.Helper()
	for _, row := range v.Types["MarkRecord"].Valid {
		if row.Largest {
			record, err := native.DecodeMarkRecord(row.body(t))
			if err != nil {
				t.Fatalf("the largest record: %v", err)
			}
			return record
		}
	}
	t.Fatal("no largest record vector")
	return native.MarkRecord{}
}

func TestEveryMarkVectorRoundTrips(t *testing.T) {
	t.Parallel()
	v := readMarkVectors(t)
	tables := make([]string, 0, len(v.Types))
	for name := range v.Types {
		tables = append(tables, name)
	}
	slices.Sort(tables)
	want := slices.Clone(native.MarkWireTypes)
	slices.Sort(want)
	if !slices.Equal(tables, want) {
		t.Fatalf("the vectors hold tables %v, want one for each of MarkWireTypes %v", tables, want)
	}
	for _, name := range native.MarkWireTypes {
		codec, ok := markCodecs[name]
		if !ok {
			t.Fatalf("no codec for %s", name)
		}
		table := v.Types[name]
		atLeast(t, name+" valid rows", len(table.Valid), minValidRows(name))
		atLeast(t, name+" refused rows", len(table.Refused), 3)
		t.Run(name, func(t *testing.T) {
			for _, row := range table.Valid {
				t.Run("valid "+row.Name, func(t *testing.T) {
					encoded, err := codec.roundTrip(row, row.body(t))
					if err != nil {
						t.Fatalf("round trip: %v", err)
					}
					if got := encodedOf(row, encoded); got != row.text() {
						t.Fatalf("encoded\n%s\nwant\n%s", got, row.text())
					}
				})
			}
			for _, row := range table.Refused {
				t.Run("refused "+row.Name, func(t *testing.T) {
					var err error
					switch name {
					case "MarkRecord":
						_, err = native.DecodeMarkRecord(row.body(t))
					case "MarkCopy":
						_, err = native.DecodeMarkCopy(row.body(t))
					case "LaneMessage":
						var message native.LaneMessage
						message, err = native.DecodeLaneMessage(row.body(t))
						if err != nil && message != (native.LaneMessage{}) {
							t.Fatalf("refused input returned partial lane evidence: %+v", message)
						}
					default:
						_, err = codec.roundTrip(row, row.body(t))
					}
					if err == nil {
						t.Fatalf("taken, want refused: %s", row.Reason)
					}
					requireMarkRefusal(t, row, err)
				})
				refuseAtEncode(t, name, table.Valid, row)
			}
		})
	}

	t.Run("a current ended state holds the record's N", func(t *testing.T) {
		row := markRowNamed(t, v.Types["MarkRecord"].Valid, "an ended mark with its snapshot")
		record, err := native.DecodeMarkRecord(row.body(t))
		if err != nil {
			t.Fatal(err)
		}
		if record.Ended == nil {
			t.Fatal("the valid row holds no ended state")
		}
		for _, endCase := range []string{native.MarkEndCaseA, native.MarkEndCaseB, native.MarkEndCaseC, native.MarkEndCaseM} {
			for _, mismatch := range []struct {
				name string
				n    uint64
				wire string
			}{
				{"below", 2, `"n":2`},
				{"above", 4, `"n":4`},
			} {
				t.Run("case "+endCase+" ended N "+mismatch.name, func(t *testing.T) {
					ended := *record.Ended
					ended.Case, ended.N = endCase, mismatch.n
					mismatched := record
					mismatched.Ended = &ended
					copy := native.MarkCopy{Record: &mismatched}
					raw := strings.Replace(row.text(), `"case":"a","n":3`, `"case":"`+endCase+`",`+mismatch.wire, 1)
					refusal := markRow{Field: "state.ended.n", Reason: "state.ended.n is not the record's n"}

					t.Run("refused at record decode", func(t *testing.T) {
						if _, err := native.DecodeMarkRecord([]byte(raw)); err == nil {
							t.Fatal("taken, want refused")
						} else {
							requireMarkRefusal(t, refusal, err)
						}
					})
					t.Run("refused at record encode", func(t *testing.T) {
						if encoded, err := native.EncodeMarkRecord(mismatched); err == nil {
							t.Fatalf("written as %s, want refused", encoded)
						} else {
							requireMarkRefusal(t, refusal, err)
						}
					})
					t.Run("refused at copy decode", func(t *testing.T) {
						if _, err := native.DecodeMarkCopy([]byte(`{"record":` + raw + `}`)); err == nil {
							t.Fatal("taken, want refused")
						} else {
							requireMarkRefusal(t, refusal, err)
						}
					})
					t.Run("refused at copy encode", func(t *testing.T) {
						if encoded, err := native.EncodeMarkCopy(copy); err == nil {
							t.Fatalf("written as %s, want refused", encoded)
						} else {
							requireMarkRefusal(t, refusal, err)
						}
					})
				})
			}
		}
	})

	t.Run("a bad publication_id keeps the subject's owner and session and the body's other fields", func(t *testing.T) {
		rows := 0
		for _, row := range v.Types["MarkSource"].Refused {
			if row.Error != "bad_publication_id" {
				continue
			}
			rows++
			_, err := native.DecodeMarkSource(subjectOf(row), row.body(t))
			var bad *native.ErrBadPublicationID
			if !errors.As(err, &bad) {
				t.Fatalf("%s: refused with %v", row.Name, err)
			}
			var sent struct {
				Actor             string  `json:"actor"`
				N                 uint64  `json:"n"`
				BindingGeneration uint64  `json:"binding_generation"`
				Host              *string `json:"host"`
			}
			if err := json.Unmarshal(row.body(t), &sent); err != nil {
				t.Fatalf("%s: %v", row.Name, err)
			}
			want := native.MarkSource{Owner: "legion", Session: "ses_mark_a", Actor: sent.Actor, N: sent.N, BindingGeneration: sent.BindingGeneration, Host: sent.Host}
			if bad.Owner != "legion" || bad.Session != "ses_mark_a" || !reflect.DeepEqual(bad.Mark, want) {
				t.Fatalf("%s: kept %+v, want owner legion, session ses_mark_a and %+v", row.Name, bad, want)
			}
		}
		atLeast(t, "bad publication_id rows", rows, 4)
	})

	t.Run("each encode builder and wire-only entry names a refused row", func(t *testing.T) {
		requireEachRefusalEntryNamesARow(t, v)
	})

	t.Run("an encoder refuses an earlier end with no time and a term with no identity", func(t *testing.T) {
		largest := largestRecord(t, v)
		for name, change := range map[string]func(*native.MarkRecord){
			"an earlier end with no time": func(r *native.MarkRecord) {
				r.PriorEnds = slices.Clone(r.PriorEnds)
				r.PriorEnds[0].At = time.Time{}
			},
			"a term with no identity": func(r *native.MarkRecord) { r.Term.StreamID = "" },
		} {
			record := largest
			change(&record)
			if encoded, err := native.EncodeMarkRecord(record); err == nil {
				t.Errorf("%s: written as %d bytes, want refused", name, len(encoded))
			}
		}
	})

	t.Run("each LaneMsgID form gives its vector's id at its inputs, which ParseLaneMsgID reads back", func(t *testing.T) {
		atLeast(t, "lane_msg_ids", len(v.LaneMsgIDs), 11)
		ids := map[string]string{}
		for _, row := range v.LaneMsgIDs {
			key, err := hex.DecodeString(row.Key)
			if err != nil {
				t.Fatalf("%s: key: %v", row.Name, err)
			}
			id := native.LaneMsgID(key, row.Kind, row.Inputs...)
			if id != row.ID {
				t.Errorf("%s: id %s, want %s", row.Name, id, row.ID)
			}
			kind, part, err := native.ParseLaneMsgID(id)
			if err != nil || kind != row.Kind || native.FanoutMsgIDPrefix+kind+":"+part != id {
				t.Errorf("%s: ParseLaneMsgID = %q, %q, %v", row.Name, kind, part, err)
			}
			ids[row.Name] = id
		}
		pairs := 0
		for _, row := range v.LaneMsgIDs {
			if row.DistinctFrom == "" {
				continue
			}
			pairs++
			if other, ok := ids[row.DistinctFrom]; !ok || other == ids[row.Name] {
				t.Errorf("%s: id %s, the same as %q's (%v)", row.Name, ids[row.Name], row.DistinctFrom, ok)
			}
		}
		atLeast(t, "lane_msg_ids pairs", pairs, 2)
		for _, row := range v.LaneMsgIDRefused {
			if kind, part, err := native.ParseLaneMsgID(row.ID); err == nil || kind != "" || part != "" {
				t.Errorf("%s: ParseLaneMsgID = %q, %q, %v; want error and zero values", row.Name, kind, part, err)
			}
		}
	})

	t.Run("ParseMarkSubject takes the owner form alone", func(t *testing.T) {
		for _, row := range v.MarkSubjects.Valid {
			owner, sid, err := native.ParseMarkSubject(row.Subject)
			if err != nil || owner != row.Owner || sid != row.Sid {
				t.Errorf("ParseMarkSubject(%.60s) = %q, %.20q, %v", row.Subject, owner, sid, err)
			}
			if subject, err := native.MarkSubject(row.Owner, row.Sid); err != nil || subject != row.Subject {
				t.Errorf("MarkSubject(%q, %.20q) = %.60s, %v", row.Owner, row.Sid, subject, err)
			}
		}
		for _, row := range v.MarkSubjects.Refused {
			if owner, sid, err := native.ParseMarkSubject(row.Subject); err == nil {
				t.Errorf("%s: taken as %q, %.20q", row.Name, owner, sid)
			}
		}
	})

	t.Run("ParseEndKey takes an owner's end key and an operator's", func(t *testing.T) {
		for _, row := range v.EndKeys.Valid {
			key, err := native.ParseEndKey(row.Key)
			if want := (native.EndKey{Owner: row.Owner, Session: row.Sid, Operator: row.Operator}); err != nil || key != want {
				t.Errorf("ParseEndKey(%.60s) = %+v, %v", row.Key, key, err)
			}
			if built, err := native.MarkEndKey(row.Owner, row.Sid, row.Operator); err != nil || built != row.Key {
				t.Errorf("MarkEndKey(%q, %.20q, %v) = %.60s, %v", row.Owner, row.Sid, row.Operator, built, err)
			}
		}
		for _, row := range v.EndKeys.Refused {
			if key, err := native.ParseEndKey(row.Key); err == nil {
				t.Errorf("%s: taken as %+v", row.Name, key)
			}
		}
	})
}

func requireMarkRefusal(t *testing.T, row markRow, err error) {
	t.Helper()
	if !strings.Contains(err.Error(), row.Reason) || !strings.Contains(err.Error(), row.Field) {
		t.Fatalf("refused with %q, want its field %q and its reason %q", err, row.Field, row.Reason)
	}
	var bad *native.ErrBadPublicationID
	if errors.As(err, &bad) != (row.Error == "bad_publication_id") {
		t.Fatalf("refused with %T (%v), want ErrBadPublicationID only for error %q", err, err, row.Error)
	}
}

func TestMarkRecordMaxBytesIsTheLargestVector(t *testing.T) {
	t.Parallel()
	v := readMarkVectors(t)
	for _, name := range native.MarkWireTypes {
		codec := markCodecs[name]
		var largest []markRow
		for _, row := range v.Types[name].Valid {
			if row.Largest {
				largest = append(largest, row)
			}
			if row.size() > codec.maxBytes {
				t.Errorf("%s: %s is %d bytes, past its MaxBytes %d", name, row.Name, row.size(), codec.maxBytes)
			}
		}
		if len(largest) != 1 {
			t.Fatalf("%s: %d rows marked largest, want 1", name, len(largest))
		}
		if got := largest[0].size(); got != codec.maxBytes {
			t.Errorf("%s: the largest vector is %d bytes, its MaxBytes %d", name, got, codec.maxBytes)
		}
	}
}

func TestAnOwnerFormWakeNamesOnlyTheSessionAndTime(t *testing.T) {
	t.Parallel()
	v := readMarkVectors(t)
	var fields []string
	for _, row := range v.Types["LaneMessage"].Refused {
		if row.WakeField == "" {
			continue
		}
		fields = append(fields, row.WakeField)
		message, err := native.DecodeLaneMessage(row.body(t))
		if err == nil || !strings.Contains(err.Error(), row.WakeField) {
			t.Errorf("%s: decoded %+v (%v), want refused for its field %s", row.Name, message, err, row.WakeField)
		}
	}
	slices.Sort(fields)
	if want := []string{"contexts", "position", "project", "role"}; !slices.Equal(fields, want) {
		t.Fatalf("the wake refusals name %v, want %v", fields, want)
	}
	for _, row := range v.Types["LaneMessage"].Valid {
		if !strings.Contains(*row.Encoded, `"marked_mail"`) {
			continue
		}
		message, err := native.DecodeLaneMessage(row.body(t))
		if err != nil {
			t.Fatalf("%s: %v", row.Name, err)
		}
		mail := message.MarkedMail
		if mail == nil || message.MarkAnswer != nil || message.EndAnswer != nil || message.MarksRestored != nil {
			t.Fatalf("%s: decoded %+v, want a wake alone", row.Name, message)
		}
		if mail.Session != "ses_mark_a" || mail.OldestWaitingAt.Format("2006-01-02T15:04:05.999999999Z07:00") != "2026-12-24T10:00:00.123456789Z" {
			t.Fatalf("%s: decoded %+v", row.Name, mail)
		}
	}
}

func TestARecordWithNoVisibilityReadsUnknown(t *testing.T) {
	t.Parallel()
	v := readMarkVectors(t)
	var none, empty *markRow
	for i, row := range v.Types["MarkRecord"].Valid {
		switch {
		case none == nil && !strings.Contains(*row.Encoded, `"visibility"`):
			none = &v.Types["MarkRecord"].Valid[i]
		case empty == nil && strings.Contains(*row.Encoded, `"visibility":{"projects":[]}`):
			empty = &v.Types["MarkRecord"].Valid[i]
		}
	}
	if none == nil || empty == nil {
		t.Fatal("the vectors hold no record without visibility or none with an empty project list")
	}
	record, err := native.DecodeMarkRecord(none.body(t))
	if err != nil {
		t.Fatalf("%s: %v", none.Name, err)
	}
	if record.StoredVisibility != nil || record.Visibility().Known {
		t.Fatalf("%s: visibility %+v, Visibility() %+v, want none read as unknown", none.Name, record.StoredVisibility, record.Visibility())
	}
	if encoded, err := native.EncodeMarkRecord(record); err != nil || string(encoded) != *none.Encoded {
		t.Fatalf("%s: encoded %s (%v), want %s", none.Name, encoded, err, *none.Encoded)
	}
	record, err = native.DecodeMarkRecord(empty.body(t))
	if err != nil {
		t.Fatalf("%s: %v", empty.Name, err)
	}
	if got := record.Visibility(); !got.Known || len(got.Projects) != 0 {
		t.Fatalf("%s: Visibility() %+v, want an empty project list", empty.Name, got)
	}
}

func roleLaneID(row roleLaneIDRow) (string, error) {
	key, err := hex.DecodeString(row.Key)
	if err != nil {
		return "", err
	}
	switch row.Operation {
	case "nonewaits":
		return native.RoleNoneWaitsMsgID(key, row.Session, row.Lane, row.N, row.Order, row.LeaseStreamID)
	case "wake":
		return native.RoleWakeMsgID(key, row.Session, row.Lane, row.N, row.OldestPublicationDigest)
	case "unmatched":
		return native.RoleUnmatchedWakeMsgID(key, row.Session, row.Lane, row.N)
	default:
		return native.RoleRestoreWakeMsgID(key, row.Session, row.Lane, row.N, row.IntervalIndex)
	}
}

func TestRoleOwnerLaneMessages(t *testing.T) {
	t.Parallel()
	v := readMarkVectors(t)
	for _, row := range v.Types["LaneMessage"].Valid {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(row.body(t), &fields); err != nil {
			t.Fatal(err)
		}
		if fields["nonewaits"] == nil && fields["wake"] == nil {
			continue
		}
		t.Run(row.Name, func(t *testing.T) {
			message, err := native.DecodeLaneMessage(row.body(t))
			if err != nil {
				t.Fatal(err)
			}
			if message.MarkAnswer != nil || message.EndAnswer != nil || message.MarkedMail != nil || message.MarksRestored != nil {
				t.Fatalf("a role message decoded as a fan-out form: %+v", message)
			}
			if fields["nonewaits"] != nil {
				var want native.RoleNoneWaits
				if err := json.Unmarshal(fields["nonewaits"], &want); err != nil {
					t.Fatal(err)
				}
				if message.NoneWaits == nil || *message.NoneWaits != want || message.Wake != nil {
					t.Fatalf("decoded %+v, want nonewaits %+v alone", message, want)
				}
			} else {
				var want struct {
					Session string `json:"session"`
					At      string `json:"oldest_waiting_at"`
				}
				if err := json.Unmarshal(fields["wake"], &want); err != nil {
					t.Fatal(err)
				}
				if message.Wake == nil || message.Wake.Session != want.Session || message.Wake.OldestWaitingAt.Format(time.RFC3339Nano) != want.At || message.NoneWaits != nil {
					t.Fatalf("decoded %+v, want wake %+v alone", message, want)
				}
			}
		})
	}

	rows := make(map[string]roleLaneIDRow, len(v.RoleLaneMsgIDs))
	for _, row := range v.RoleLaneMsgIDs {
		rows[row.Name] = row
	}
	for _, row := range v.RoleLaneMsgIDs {
		t.Run(row.Name, func(t *testing.T) {
			id, err := roleLaneID(row)
			if err != nil || id != row.ID {
				t.Fatalf("role id = %q, %v; want %q", id, err, row.ID)
			}
			want := "wake"
			if row.Operation == "nonewaits" {
				want = "nonewaits"
			}
			kind, part, err := native.ParseLaneMsgID(id)
			if err != nil || kind != want || native.RoleLaneMsgIDPrefix+kind+":"+part != id {
				t.Fatalf("parsed role id = %q, %q, %v", kind, part, err)
			}
			if row.DistinctFrom != "" {
				other, ok := rows[row.DistinctFrom]
				if !ok {
					t.Fatalf("no distinct_from row %q", row.DistinctFrom)
				}
				otherID, err := roleLaneID(other)
				if err != nil || otherID == id {
					t.Fatalf("distinct_from %q produced %q (%v), want distinct from %q", row.DistinctFrom, otherID, err, id)
				}
			}
		})
	}
	for _, refused := range v.RoleLaneMsgIDRefused {
		t.Run(refused.Name, func(t *testing.T) {
			row, ok := rows[refused.From]
			if !ok {
				t.Fatalf("no source row %q", refused.From)
			}
			if err := json.Unmarshal(refused.Change, &row); err != nil {
				t.Fatal(err)
			}
			if id, err := roleLaneID(row); err == nil || id != "" {
				t.Fatalf("refused inputs returned %q, %v", id, err)
			}
		})
	}
}
