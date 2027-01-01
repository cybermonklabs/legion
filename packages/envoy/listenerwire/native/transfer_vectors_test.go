//go:build natslive

package native_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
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
	m := map[string]any{"v": float64(t.Version()), "state": string(t.State), "session": t.SessionID}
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
	if t.Change != nil {
		m["change"] = changeFields(*t.Change)
	}
	if t.Before != nil {
		m["before"] = changeFields(*t.Before)
	}
	return m
}

func changeFields(c native.TransferChange) map[string]any {
	at := func(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }
	change := map[string]any{"transfer": c.TransferID, "place": float64(c.Place), "link": c.Link, "at": at(c.At), "side": string(c.Side)}
	s := c.Start
	if s == nil {
		return change
	}
	change["start"], change["source"], change["log"] = float64(s.Seq), string(s.Source), s.Log
	change["floor_unknown"], change["topics"] = s.Reason != "", texts(s.Topics)
	if c.Continues != 0 {
		change["continues"] = float64(c.Continues)
	}
	if !s.At.IsZero() {
		change["start_at"] = at(s.At)
	}
	if s.Reason != "" {
		change["reason"] = string(s.Reason)
	}
	if len(s.Lost) > 0 {
		change["lost"] = losses(s.Lost)
	}
	if s.Back != nil {
		change["back"] = backFields(*s.Back)
	}
	return change
}

func backFields(b native.TransferBack) map[string]any {
	back := map[string]any{}
	set := func(m map[string]any, key string, value any) {
		switch v := value.(type) {
		case time.Time:
			if !v.IsZero() {
				m[key] = v.UTC().Format(time.RFC3339Nano)
			}
		case uint64:
			if v != 0 {
				m[key] = float64(v)
			}
		case []string:
			if v != nil {
				m[key] = texts(v)
			}
		case string:
			if v != "" {
				m[key] = v
			}
		}
	}
	if owed := b.EndOwed; owed != nil {
		end := map[string]any{"stay": float64(owed.Stay)}
		set(end, "log_id", owed.LogID)
		set(end, "log_seq", owed.LogSeq)
		back["end_owed"] = end
	}
	set(back, "unread_since", b.UnreadSince)
	if l := b.Left; l != nil {
		left := map[string]any{"known": l.Known}
		if l.Known {
			left["messages"] = float64(l.Messages)
		}
		if l.MoreSenders {
			left["more_senders"] = true
		}
		set(left, "oldest_at", l.OldestAt)
		set(left, "sessions", l.Sessions)
		set(left, "more_sessions", l.MoreSessions)
		set(left, "senders", l.Senders)
		set(left, "subagents", l.Subagents)
		set(left, "more_subagents", l.MoreSubagents)
		back["left"] = left
	}
	if w := b.WentTo; w != nil {
		back["went_to"] = map[string]any{"session": w.SessionID}
		set(back["went_to"].(map[string]any), "since", w.Since)
	}
	if p := b.Places; p != nil {
		places := map[string]any{}
		set(places, "since", p.Since)
		set(places, "until", p.Until)
		back["places"] = places
	}
	return back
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
	for _, row := range vectors.Valid {
		version := native.TransferVersion
		if strings.HasPrefix(row.Value, `{"v":3,`) {
			version = native.TransferBackVersion
		}
		other := native.TransferVersion + native.TransferBackVersion - version
		refusal := fmt.Sprintf("version %d of a record that takes version %d", other, version)
		if row.ReadsAsUnknown || strings.Contains(row.Value, `"state":"unknown"`) {
			refusal = fmt.Sprintf("in version %d", other)
		}
		body := strings.Replace(row.Value, fmt.Sprintf(`{"v":%d,`, version), fmt.Sprintf(`{"v":%d,`, other), 1)
		if transfer, err := native.DecodeTransfer([]byte(body)); !refusedFor(err, refusal) {
			t.Errorf("%s: in the other version DecodeTransfer = %+v, %v; want a refusal %s", row.Name, transfer, err, refusal)
		}
	}
	const readsInRandomMapOrder = 64
	for _, row := range vectors.Refused {
		for range readsInRandomMapOrder {
			if transfer, err := native.DecodeTransfer(row.body()); !refusedFor(err, row.Reason) {
				t.Errorf("%s: DecodeTransfer = %+v, %v; want a refusal %s", row.Name, transfer, err, row.Reason)
				break
			}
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
	for left := size - 1; left > 0; {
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

func lossesOf(size int, at time.Time) []native.TransferLoss {
	facts := func(room int) json.RawMessage {
		return json.RawMessage(`{"projects":["` + strings.Repeat("x", room) + `"]}`)
	}
	others := len(`{"since":"","access_facts":},`) + len(at.Format(time.RFC3339Nano)) + len(facts(0))
	return []native.TransferLoss{{Since: at, AccessFacts: facts(size - others)}}
}

func leftOf(size int, at time.Time) *native.TransferLeft {
	named := func() []string {
		names := make([]string, native.LeftNamesMax)
		for i := range names {
			names[i] = strings.Repeat("x", native.LeftNameMaxBytes)
		}
		return names
	}
	left := &native.TransferLeft{
		Known: true, Messages: native.JSONSequenceMax, OldestAt: at, Sessions: named(), MoreSessions: native.JSONSequenceMax,
		Senders: named(), MoreSenders: true, Subagents: named(), MoreSubagents: native.JSONSequenceMax,
	}
	text, _ := json.Marshal(map[string]any{
		"known": true, "messages": left.Messages, "oldest_at": at, "sessions": left.Sessions, "more_sessions": left.MoreSessions,
		"senders": left.Senders, "more_senders": true, "subagents": left.Subagents, "more_subagents": left.MoreSubagents,
	})
	for i, over := 0, size-len(text); over > 0; i++ {
		quotes := min(over, native.LeftNameMaxBytes)
		left.Senders[i] = strings.Repeat(`"`, quotes) + strings.Repeat("x", native.LeftNameMaxBytes-quotes)
		over -= quotes
	}
	return left
}

func TestTheLargestRecordOfEachKindFits(t *testing.T) {
	t.Parallel()
	at := time.Date(2999, 12, 31, 23, 59, 59, 123456789, time.UTC)
	own, other, link, log := strings.Repeat("f", 32), strings.Repeat("e", 32), strings.Repeat("f", 64), strings.Repeat("l", 64)
	change := func(id string, side native.Side, start *native.TransferStart) *native.TransferChange {
		return &native.TransferChange{TransferID: id, Place: native.JSONSequenceMax, Link: link, At: at, Side: side, Start: start}
	}
	start := func(lost []native.TransferLoss, back *native.TransferBack) *native.TransferStart {
		return &native.TransferStart{
			Seq: native.JSONSequenceMax, At: at, Source: native.StartSourceNone, Log: log, Reason: native.FloorUnknownConsumerMissing,
			Topics: topicsOf(native.ListedTopicsMaxBytes), Lost: lost, Back: back,
		}
	}
	back := func(size int, until time.Time) *native.TransferBack {
		return &native.TransferBack{
			EndOwed:     &native.TransferEndOwed{Stay: native.JSONSequenceMax, LogID: strings.Repeat("l", native.SessionStoreIDMaxBytes), LogSeq: native.JSONSequenceMax},
			UnreadSince: at, Left: leftOf(size, at), Places: &native.TransferPlaces{Since: at, Until: until},
			WentTo: &native.TransferWentTo{SessionID: strings.Repeat("s", native.NativeSessionIDMaxBytes), Since: at},
		}
	}
	someLost := []native.TransferLoss{{Since: at, OpenStart: true}}
	open := func(to native.Side, step native.TransferStep, c, before *native.TransferChange) native.Transfer {
		return native.Transfer{
			State: native.TransferOpen, SessionID: strings.Repeat("s", native.NativeSessionIDMaxBytes), TransferID: own, To: to,
			OpenedAt: at, Run: own, Log: log, Step: step, StepSince: at, Request: &native.TransferRequest{To: to, After: link},
			PathLink: link, Delete: step == native.TransferStepDelete, Change: c, Before: before,
		}
	}
	if size := native.LostSize(append(lossesOf(100, at), lossesOf(200, at)...)); size != 300 {
		t.Errorf("LostSize of two losses of 100 and 200 bytes = %d", size)
	}
	for _, row := range []struct {
		name    string
		most    int
		refusal string
		record  func(size int) native.Transfer
	}{
		{"to the new side", native.LostMaxBytes, "lost of more than 16384 bytes", func(size int) native.Transfer {
			return open(native.SideNative, native.TransferStepDelete, change(own, native.SideNative, start(lossesOf(size, at), nil)), nil)
		}},
		{"a way back before its start", native.LostMaxBytes, "lost of more than 16384 bytes", func(size int) native.Transfer {
			return open(native.SideLegacy, native.TransferStepLogins, change(own, native.SideLegacy, nil), change(other, native.SideNative, start(lossesOf(size, at), nil)))
		}},
		{"a way back with its start", native.LeftMaxBytes, "left of more than 16384 bytes", func(size int) native.Transfer {
			return open(native.SideLegacy, native.TransferStepEnd, change(own, native.SideLegacy, start(someLost, back(size, time.Time{}))), nil)
		}},
		{"to the new side after a way back", native.LeftMaxBytes, "left of more than 16384 bytes", func(size int) native.Transfer {
			before := change(other, native.SideLegacy, start(someLost, back(size, at)))
			before.Continues = before.Place - 1
			return open(native.SideNative, native.TransferStepLogins, change(own, native.SideNative, nil), before)
		}},
	} {
		want := row.record(row.most)
		raw, err := native.EncodeTransfer(want)
		if err != nil || len(raw) < 80_000 {
			t.Errorf("%s: EncodeTransfer = %d bytes, %v; want the largest record", row.name, len(raw), err)
			continue
		}
		t.Logf("%s: %d of %d bytes", row.name, len(raw), native.TransferMaxBytes)
		if got, err := native.DecodeTransfer(raw); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: DecodeTransfer does not read the record back: %v", row.name, err)
		}
		if _, err := native.EncodeTransfer(row.record(row.most + 1)); err == nil || !strings.HasSuffix(err.Error(), row.refusal) {
			t.Errorf("%s: one byte more = %v, want the refusal %q", row.name, err, row.refusal)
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
		"a sender that is not UTF-8": func(tr *native.Transfer) {
			tr.Change.Side, tr.To = native.SideLegacy, native.SideLegacy
			tr.Change.Start.Back = &native.TransferBack{Left: &native.TransferLeft{Known: true, Messages: 1, OldestAt: tr.OpenedAt, Senders: []string{"\xff"}}}
		},
		"an unknown count with messages": func(tr *native.Transfer) {
			tr.Change.Side, tr.To = native.SideLegacy, native.SideLegacy
			tr.Change.Start.Back = &native.TransferBack{Left: &native.TransferLeft{Messages: 1}}
		},
		"no opening time": func(tr *native.Transfer) { tr.OpenedAt = time.Time{} },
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
