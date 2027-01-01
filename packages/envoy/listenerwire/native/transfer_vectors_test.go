//go:build natslive

package native_test

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type transferVector struct {
	recordVector
	ReadsAsUnknown bool `json:"reads_as_unknown"`
}

func (v transferVector) encoding() string {
	if !v.ReadsAsUnknown {
		return v.Value
	}
	return `{"v":2,"state":"unknown","session":"` + v.SID + `"}`
}

type transferVectors struct {
	Valid        []transferVector `json:"valid"`
	Refused      []refusedVector  `json:"refused"`
	ListedTopics []struct {
		Name   string   `json:"name"`
		Topics []string `json:"topics"`
		Bytes  int      `json:"bytes"`
	} `json:"listed_topics"`
	TransferKeys []struct {
		Name    string `json:"name"`
		SID     string `json:"sid"`
		Key     string `json:"key"`
		Subject string `json:"subject"`
	} `json:"transfer_keys"`
	TransferKeyRefused []struct {
		Name string `json:"name"`
		SID  string `json:"sid"`
	} `json:"transfer_key_refused"`
}

func readTransferVectors(t *testing.T) transferVectors {
	t.Helper()
	var vectors transferVectors
	readVectors(t, "transfer", &vectors)
	return vectors
}

func transferFields(t native.Transfer) map[string]any {
	m := map[string]any{"v": float64(native.TransferVersion), "state": string(t.State), "session": t.SessionID}
	if t.State == native.TransferUnknown {
		return m
	}
	at := func(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }
	m["transfer"], m["to"], m["opened_at"], m["run"], m["log"] = t.TransferID, string(t.To), at(t.OpenedAt), t.Run, t.Log
	if t.State == native.TransferOpen {
		m["step"], m["step_since"], m["path_link"] = string(t.Step), at(t.StepSince), t.PathLink
	}
	if t.Request != nil {
		m["request"] = map[string]any{"to": string(t.Request.To), "after": t.Request.After}
	}
	if t.Delete {
		m["delete"] = true
	}
	if t.Kept {
		m["kept"] = true
	}
	if c := t.Change; c != nil {
		change := map[string]any{"transfer": c.TransferID, "place": float64(c.Place), "link": c.Link, "at": at(c.At), "side": string(c.Side)}
		if s := c.Start; s != nil {
			change["start"], change["source"], change["log"] = float64(s.Seq), string(s.Source), s.Log
			change["floor_unknown"], change["topics"] = s.Reason != "", texts(s.Topics)
			if s.Reason != "" {
				change["reason"] = string(s.Reason)
			}
			if len(s.Lost) > 0 {
				change["lost"] = losses(s.Lost)
			}
		}
		m["change"] = change
	}
	return m
}

func losses(lost []native.TransferLoss) []any {
	var all []any
	for _, loss := range lost {
		each := map[string]any{"since": loss.Since.UTC().Format(time.RFC3339Nano)}
		if loss.OpenStart {
			each["open_start"] = true
		}
		if loss.AccessFacts != nil {
			var facts any
			if err := json.Unmarshal(loss.AccessFacts, &facts); err != nil {
				facts = err
			}
			each["access_facts"] = facts
		}
		all = append(all, each)
	}
	return all
}

func TestTransferVectors(t *testing.T) {
	t.Parallel()
	vectors := readTransferVectors(t)
	for _, row := range vectors.Valid {
		transfer, err := native.DecodeTransfer([]byte(row.Value))
		if err != nil {
			t.Errorf("%s: DecodeTransfer = %v", row.Name, err)
			continue
		}
		if got, want := transferFields(transfer), fields(t, row.Record); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: DecodeTransfer read %v, want %v", row.Name, got, want)
		}
		if raw, err := native.EncodeTransfer(transfer); err != nil || string(raw) != row.encoding() {
			t.Errorf("%s: EncodeTransfer = %s, %v; want %s", row.Name, raw, err, row.encoding())
		}
	}
	for _, row := range vectors.Refused {
		if transfer, err := native.DecodeTransfer(row.body()); !refusedFor(err, row.Reason) {
			t.Errorf("%s: DecodeTransfer = %+v, %v; want a refusal %s", row.Name, transfer, err, row.Reason)
		}
	}
	for _, row := range vectors.TransferKeys {
		key, err := native.TransferKey(row.SID)
		subject, subjectErr := native.TransferKeySubject(row.SID)
		if err != nil || subjectErr != nil || key != row.Key || key != row.SID || subject != row.Subject || len(subject) > native.SubjectMaxBytes {
			t.Errorf("%s: TransferKey, TransferKeySubject = %q, %q (%v, %v); want %q, %q within %d bytes", row.Name, key, subject, err, subjectErr, row.Key, row.Subject, native.SubjectMaxBytes)
		}
		if project, _, ok := contracts.SubjectProject(subject); project != contracts.NoProject || !ok {
			t.Errorf("SubjectProject(%q) = %q, %t; want no project", subject, project, ok)
		}
	}
	for _, row := range vectors.TransferKeyRefused {
		if key, err := native.TransferKey(row.SID); err == nil {
			t.Errorf("%s: TransferKey = %q, want a refusal", row.Name, key)
		}
		if subject, err := native.TransferKeySubject(row.SID); err == nil {
			t.Errorf("%s: TransferKeySubject = %q, want a refusal", row.Name, subject)
		}
	}
}

func closedWith(topics []string) native.Transfer {
	at := time.Date(2999, 12, 31, 23, 59, 59, 123456789, time.UTC)
	return native.Transfer{
		State:      native.TransferClosed,
		SessionID:  strings.Repeat("s", native.NativeSessionIDMaxBytes),
		TransferID: strings.Repeat("f", 32),
		To:         native.SideNative,
		OpenedAt:   at,
		Run:        strings.Repeat("f", 32),
		Log:        "n7Kd2pQwZr9xLmTa",
		Change: &native.TransferChange{
			TransferID: strings.Repeat("f", 32),
			Place:      1,
			Link:       strings.Repeat("f", 64),
			At:         at,
			Side:       native.SideNative,
			Start: &native.TransferStart{
				Seq:    1,
				Source: native.StartSourceNone,
				Log:    "n7Kd2pQwZr9xLmTa",
				Reason: native.FloorUnknownConsumerMissing,
				Topics: topics,
			},
		},
	}
}

func topicsOf(size int) []string {
	const long = 258
	var topics []string
	for left := size; left > 0; {
		next := left
		if left >= 2*long {
			next = long
		} else if left > long {
			next = left - long/2
		}
		head := "notifications.t" + strings.Repeat("i", len(topics)%50) + strings.Repeat("j", len(topics)/50) + "."
		topics = append(topics, head+strings.Repeat("x", next-3-len(head)))
		left -= next
	}
	return topics
}

func TestTheSizeOfListedTopicsIsTheirJSONTexts(t *testing.T) {
	t.Parallel()
	for _, row := range readTransferVectors(t).ListedTopics {
		if got := native.ListedTopicsSize(row.Topics); got != row.Bytes {
			t.Errorf("%s: ListedTopicsSize = %d, want %d", row.Name, got, row.Bytes)
		}
	}
	for size, taken := range map[int]bool{native.ListedTopicsMaxBytes: true, native.ListedTopicsMaxBytes + 1: false} {
		topics := topicsOf(size)
		if got := native.ListedTopicsSize(topics); got != size {
			t.Fatalf("ListedTopicsSize of the topics for %d bytes = %d", size, got)
		}
		raw, err := native.EncodeTransfer(closedWith(topics))
		if (err == nil) != taken {
			t.Errorf("EncodeTransfer with %d topics of %d bytes = %d bytes, %v; want taken %t", len(topics), size, len(raw), err, taken)
		}
	}
}

func TestAListIsBoundedByItsBytesAndNotByItsTopics(t *testing.T) {
	t.Parallel()
	topics := make([]string, 257)
	for i := range topics {
		topics[i] = "notifications.t" + strconv.Itoa(i)
	}
	want := closedWith(topics)
	raw, err := native.EncodeTransfer(want)
	if err != nil {
		t.Fatalf("EncodeTransfer with %d topics = %v", len(topics), err)
	}
	if got, err := native.DecodeTransfer(raw); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("DecodeTransfer = %+v, %v; want the record of %d topics", got, err, len(topics))
	}
}

func TestATransferThatCannotBeReadBackDoesNotEncode(t *testing.T) {
	t.Parallel()
	for name, mutate := range map[string]func(*native.Transfer){
		"the zero transfer":                        func(tr *native.Transfer) { *tr = native.Transfer{} },
		"a state outside the three":                func(tr *native.Transfer) { tr.State = "paused" },
		"an unknown record with more fields":       func(tr *native.Transfer) { tr.State = native.TransferUnknown },
		"a topic that is not UTF-8":                func(tr *native.Transfer) { tr.Change.Start.Topics = []string{"notifications.example.\xff"} },
		"a change of the new side without a start": func(tr *native.Transfer) { tr.Change.Start = nil },
		"no opening time":                          func(tr *native.Transfer) { tr.OpenedAt = time.Time{} },
	} {
		transfer := closedWith(nil)
		mutate(&transfer)
		if raw, err := native.EncodeTransfer(transfer); err == nil {
			t.Errorf("EncodeTransfer with %s = %s, want a refusal", name, raw)
		}
	}
	if raw, err := native.EncodeTransfer(closedWith(nil)); err != nil || !json.Valid(raw) {
		t.Fatalf("EncodeTransfer of the unchanged transfer = %s, %v", raw, err)
	}
}
