package model

import (
	"encoding/base64"
	"encoding/json"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	sentComment = "0b3f6a52-6f0e-4c0e-9a51-3a1c3a0e7b10"
	sentTarget  = "session:ses_target"
)

type commentSend struct {
	comment string
	target  string
	attempt int
	mode    string
	first   *Event
	retry   bool
	number  *int
	version *time.Time
}

func (s commentSend) members() (contracts.DispatchCommentDelivery, error) {
	return CommentDeliveryMembers(s.comment, s.target, s.attempt, s.mode, s.first, s.retry, s.number, s.version)
}

func (s commentSend) made(t *testing.T) contracts.DispatchCommentDelivery {
	t.Helper()
	delivery, err := s.members()
	if err != nil {
		t.Fatalf("the members of %+v: %v", s, err)
	}
	return delivery
}

func instant(t *testing.T, spelling string) *time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339Nano, spelling)
	if err != nil {
		t.Fatalf("parse %q: %v", spelling, err)
	}
	return &at
}

func decoded(t *testing.T, value any) any {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %+v: %v", value, err)
	}
	var read any
	if err := json.Unmarshal(encoded, &read); err != nil {
		t.Fatalf("decode %s: %v", encoded, err)
	}
	return read
}

func tupleOf(t *testing.T, prefix, id string) string {
	t.Helper()
	encoded, found := strings.CutPrefix(id, prefix)
	if !found {
		t.Fatalf("%q does not open with %q", id, prefix)
	}
	tuple, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatalf("decode %q: %v", id, err)
	}
	return string(tuple)
}

func TestAPostsSendKeyFollowsTheFormItRecorded(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, form, mode, want string
	}{
		{"no form, in its mention's mode", "", "btw", "post-1:session:ses_a:btw"},
		{"no form, a Retry in another mode", "", "steer", "post-1:session:ses_a:btw"},
		{"a comment, in its mention's mode", SendKeyFormComment, "btw", "post-1:session:ses_a:btw"},
		{"a comment, a Retry in another mode", SendKeyFormComment, "steer", "post-1:session:ses_a:btw"},
		{"a message in steer", SendKeyFormMessage, "steer", "post-1:steer"},
		{"a message, a Retry in aside", SendKeyFormMessage, "aside", "post-1:aside"},
	} {
		if got := PostSendKey("post-1", "session:ses_a", row.mode, "btw", row.form); got != row.want {
			t.Errorf("%s: PostSendKey() = %q, want %q", row.name, got, row.want)
		}
	}
}

func TestATextVersionIsItsEditsMicrosecondWhateverTheSpelling(t *testing.T) {
	t.Parallel()
	recorded := Comment{EditedAt: new("2026-12-27T04:16:02.697697Z")}
	for _, row := range []struct {
		name    string
		version *time.Time
		want    string
	}{
		{"never edited", nil, ""},
		{"edited at the epoch", new(time.Unix(0, 0)), "0"},
		{"a comment's recorded edit", instant(t, *recorded.EditedAt), "1798344962697697"},
		{"the same edit as a time", new(time.Date(2026, time.December, 27, 4, 16, 2, 697_697_000, time.UTC)), "1798344962697697"},
		{"the same edit east of UTC", instant(t, "2026-12-27T09:46:02.697697+05:30"), "1798344962697697"},
		{"the same edit west of UTC", instant(t, "2026-12-26T20:16:02.697697-08:00"), "1798344962697697"},
		{"an edit a microsecond later", instant(t, "2026-12-27T04:16:02.697698Z"), "1798344962697698"},
		{"an edit on a whole second", instant(t, "2026-12-27T04:16:02Z"), "1798344962000000"},
	} {
		if got := DeliveryTextVersion(row.version); got != row.want {
			t.Errorf("%s: DeliveryTextVersion() = %q, want %q", row.name, got, row.want)
		}
	}
}

func TestAnUnmarkedSendCarriesFourMembersWhateverElseIsKnownOfIt(t *testing.T) {
	t.Parallel()
	want := map[string]any{"attempt": 3.0, "mode": "btw", "comment_id": sentComment, "target": sentTarget}
	for _, row := range []struct {
		name string
		send commentSend
	}{
		{"a first send", commentSend{}},
		{"a numbered Retry of an edited comment", commentSend{retry: true, number: new(7304), version: new(time.Unix(5, 0))}},
		{"a Retry whose number is refused on a marked send", commentSend{retry: true, number: new(0)}},
	} {
		row.send.comment, row.send.target, row.send.attempt, row.send.mode = sentComment, sentTarget, 3, "btw"
		if got := decoded(t, row.send.made(t)); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the members are %v, want %v", row.name, got, want)
		}
	}
}

func TestAMarkedSendNamesItsEventAndItsOwnID(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		number *int
	}{
		{"with no number", nil},
		{"with a number no person's Retry asked for", new(7304)},
	} {
		delivery := commentSend{
			comment: sentComment, target: sentTarget, attempt: 2, mode: "btw",
			first: &Event{ID: 4711}, number: row.number, version: instant(t, "2026-12-27T04:16:02.697697Z"),
		}.made(t)
		if got, want := tupleOf(t, "dispatch-comment:v1:", delivery.EventID),
			`["0b3f6a52-6f0e-4c0e-9a51-3a1c3a0e7b10","session:ses_target",2,"btw","1798344962697697"]`; got != want {
			t.Errorf("%s: the event id holds %s, want %s", row.name, got, want)
		}
		want := map[string]any{
			"attempt": 2.0, "mode": "btw", "comment_id": sentComment, "target": sentTarget,
			"event_key": "dispatch-4711", "event_id": delivery.EventID,
		}
		if got := decoded(t, delivery); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the members are %v, want %v", row.name, got, want)
		}
	}
}

func TestAPersonsRetryCarriesAKeyOfItsOwn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		number  *int
		version *time.Time
		tuple   string
	}{
		{"of a text never edited", nil, nil,
			`["dispatch-4711","session:ses_target","steer","",null]`},
		{"of an edited text", nil, instant(t, "2026-12-27T04:16:02.697697Z"),
			`["dispatch-4711","session:ses_target","steer","1798344962697697",null]`},
		{"with its attempt's number", new(2), nil,
			`["dispatch-4711","session:ses_target","steer","",2]`},
		{"with a number that is not its attempt's", new(7304), instant(t, "2026-12-27T04:16:02.697697Z"),
			`["dispatch-4711","session:ses_target","steer","1798344962697697",7304]`},
	} {
		delivery := commentSend{
			comment: sentComment, target: sentTarget, attempt: 2, mode: "steer",
			first: &Event{ID: 4711}, retry: true, number: row.number, version: row.version,
		}.made(t)
		if got := tupleOf(t, "dispatch-retry:v1:", delivery.RetryKey); got != row.tuple {
			t.Errorf("%s: the retry key holds %s, want %s", row.name, got, row.tuple)
		}
		want := map[string]any{
			"attempt": 2.0, "mode": "steer", "comment_id": sentComment, "target": sentTarget,
			"event_key": "dispatch-4711", "event_id": delivery.EventID, "retry": true, "retry_key": delivery.RetryKey,
		}
		if row.number != nil {
			want["retry_number"] = float64(*row.number)
		}
		if got := decoded(t, delivery); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the members are %v, want %v", row.name, got, want)
		}
	}
}

func TestASendWithNoPositiveAttemptOrRetryNumberIsRefused(t *testing.T) {
	t.Parallel()
	first := &Event{ID: 4711}
	for _, row := range []struct {
		name string
		send commentSend
	}{
		{"an unmarked send of attempt zero", commentSend{comment: sentComment, target: sentTarget, attempt: 0, mode: "steer"}},
		{"a marked send of attempt zero", commentSend{comment: sentComment, target: sentTarget, attempt: 0, mode: "steer", first: first}},
		{"a marked send of a negative attempt", commentSend{comment: sentComment, target: sentTarget, attempt: -1, mode: "steer", first: first}},
		{"a marked send with an unstored first event", commentSend{comment: sentComment, target: sentTarget, attempt: 1, mode: "steer", first: &Event{ID: 0}}},
		{"a marked send with no comment", commentSend{comment: "", target: sentTarget, attempt: 1, mode: "steer", first: first}},
		{"a marked send with no target", commentSend{comment: sentComment, target: "", attempt: 1, mode: "steer", first: first}},
		{"a marked send with an unknown mode", commentSend{comment: sentComment, target: sentTarget, attempt: 1, mode: "shout", first: first}},
		{"a Retry numbered zero", commentSend{comment: sentComment, target: sentTarget, attempt: 2, mode: "steer", first: first, retry: true, number: new(0)}},
		{"a Retry with a negative number", commentSend{comment: sentComment, target: sentTarget, attempt: 2, mode: "steer", first: first, retry: true, number: new(-1)}},
	} {
		if delivery, err := row.send.members(); err == nil {
			t.Errorf("%s: the members are %+v, want a refusal", row.name, delivery)
		}
	}
}

func TestASendsIDsDifferWhereItsPartsDo(t *testing.T) {
	t.Parallel()
	send := commentSend{
		comment: sentComment, target: sentTarget, attempt: 2, mode: "steer",
		first: &Event{ID: 4711}, retry: true, version: instant(t, "2026-12-27T04:16:02.697697Z"),
	}
	base := send.made(t)
	for _, row := range []struct {
		name             string
		change           func(*commentSend)
		newID, newRetryK bool
	}{
		{"another comment", func(s *commentSend) { s.comment = "5d0c2f1e-1f6b-4a55-8f0e-6b1f0d9a7c22" }, true, false},
		{"another target", func(s *commentSend) { s.target = "role:controller" }, true, true},
		{"another attempt", func(s *commentSend) { s.attempt = 3 }, true, false},
		{"another mode", func(s *commentSend) { s.mode = "btw" }, true, true},
		{"another first event", func(s *commentSend) { s.first = &Event{ID: 4712} }, false, true},
		{"a number", func(s *commentSend) { s.number = new(7304) }, false, true},
		{"an edit a microsecond later", func(s *commentSend) { s.version = instant(t, "2026-12-27T04:16:02.697698Z") }, true, true},
		{"a text never edited", func(s *commentSend) { s.version = nil }, true, true},
		{"the same edit in another zone", func(s *commentSend) { s.version = instant(t, "2026-12-27T09:46:02.697697+05:30") }, false, false},
	} {
		changed := send
		row.change(&changed)
		got := changed.made(t)
		if differs := got.EventID != base.EventID; differs != row.newID {
			t.Errorf("%s: a new event id = %v, want %v", row.name, differs, row.newID)
		}
		if differs := got.RetryKey != base.RetryKey; differs != row.newRetryK {
			t.Errorf("%s: a new retry key = %v, want %v", row.name, differs, row.newRetryK)
		}
	}

	never, epoch := send, send
	never.version, epoch.version = nil, new(time.Unix(0, 0))
	if a, b := never.made(t), epoch.made(t); a.EventID == b.EventID || a.RetryKey == b.RetryKey {
		t.Errorf("a text never edited and one edited at the epoch share an id: %+v and %+v", a, b)
	}
}

func TestASendsEventIDGivesBackItsTextVersion(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		version *time.Time
	}{
		{"never edited", nil},
		{"edited at the epoch", new(time.Unix(0, 0))},
		{"edited before the epoch", new(time.Unix(-3, 250_000))},
		{"edited at a microsecond", instant(t, "2026-12-27T04:16:02.697697Z")},
		{"edited in another zone", instant(t, "2026-12-27T09:46:02.697697+05:30")},
	} {
		delivery := commentSend{
			comment: sentComment, target: sentTarget, attempt: 2, mode: "steer",
			first: &Event{ID: 4711}, version: row.version,
		}.made(t)
		got, err := CommentDeliveryEventVersion(delivery.EventID)
		switch {
		case err != nil:
			t.Errorf("%s: CommentDeliveryEventVersion(): %v", row.name, err)
		case row.version == nil && got != nil:
			t.Errorf("%s: the version is %s, want none", row.name, got)
		case row.version != nil && (got == nil || !got.Equal(*row.version) || got.Location() != time.UTC):
			t.Errorf("%s: the version is %v, want %s in UTC", row.name, got, row.version.UTC())
		}
	}
}

func TestAnIDThatNoMarkedSendHasGivesNoTextVersion(t *testing.T) {
	t.Parallel()
	const prefix = "dispatch-comment:v1:"
	holding := func(tuple string) string { return prefix + base64.RawURLEncoding.EncodeToString([]byte(tuple)) }
	const edited = `["c-1","session:s",1,"btw","5"]`

	if version, err := CommentDeliveryEventVersion(holding(edited)); err != nil || version == nil || version.UnixMicro() != 5 {
		t.Fatalf("control: the version of %s is %v, %v; want 5 microseconds past the epoch", edited, version, err)
	}
	if version, err := CommentDeliveryEventVersion(holding(`["c-1","session:s",1,"btw",""]`)); err != nil || version != nil {
		t.Fatalf("control: the version of a text never edited is %v, %v; want none", version, err)
	}

	retried := commentSend{
		comment: sentComment, target: sentTarget, attempt: 2, mode: "steer", first: &Event{ID: 4711}, retry: true,
	}.made(t)
	for _, row := range []struct{ name, id string }{
		{"no id", ""},
		{"an event's own id", "dispatch-4711"},
		{"an id the listener made", "9c1f3b0e-52b4-4d1a-8f8d-2f6b6d0c9a11"},
		{"a Retry's key", retried.RetryKey},
		{"the prefix alone", prefix},
		{"a later prefix", "dispatch-comment:v2:" + strings.TrimPrefix(holding(edited), prefix)},
		{"no base64", prefix + "%%%"},
		{"padded base64", prefix + base64.URLEncoding.EncodeToString([]byte(edited))},
		{"a line break after the id", holding(edited) + "\n"},
		{"no JSON", holding("c-1")},
		{"an object", holding(`{"comment":"c-1"}`)},
		{"four parts", holding(`["c-1","session:s",1,"btw"]`)},
		{"six parts", holding(`["c-1","session:s",1,"btw","5","6"]`)},
		{"spaced JSON", holding(`["c-1", "session:s", 1, "btw", "5"]`)},
		{"a null comment", holding(`[null,"session:s",1,"btw","5"]`)},
		{"an empty comment", holding(`["","session:s",1,"btw","5"]`)},
		{"an empty target", holding(`["c-1","",1,"btw","5"]`)},
		{"an unknown mode", holding(`["c-1","session:s",1,"shout","5"]`)},
		{"attempt zero", holding(`["c-1","session:s",0,"btw","5"]`)},
		{"an attempt that is a string", holding(`["c-1","session:s","1","btw","5"]`)},
		{"a version that is a number", holding(`["c-1","session:s",1,"btw",5]`)},
		{"a version with a leading zero", holding(`["c-1","session:s",1,"btw","05"]`)},
		{"a version with a plus sign", holding(`["c-1","session:s",1,"btw","+5"]`)},
		{"a version with a space", holding(`["c-1","session:s",1,"btw"," 5"]`)},
		{"a negative zero version", holding(`["c-1","session:s",1,"btw","-0"]`)},
		{"a version that is a time", holding(`["c-1","session:s",1,"btw","1970-01-01T00:00:00Z"]`)},
		{"a version past 64 bits", holding(`["c-1","session:s",1,"btw","9223372036854775808"]`)},
	} {
		if version, err := CommentDeliveryEventVersion(row.id); err == nil || version != nil {
			t.Errorf("%s: CommentDeliveryEventVersion(%q) = %v, %v; want an error alone", row.name, row.id, version, err)
		}
	}
}

func TestASendsIDsNeedNoQuotingAndKeepTheirParts(t *testing.T) {
	t.Parallel()
	const target = `role:"night shift" [eu] 'a',|<b>???~~~`
	delivery := commentSend{
		comment: sentComment, target: target, attempt: 2, mode: "steer",
		first: &Event{ID: 4711}, retry: true, number: new(7304), version: new(time.Unix(0, 0)),
	}.made(t)
	bare := regexp.MustCompile(`^[A-Za-z0-9:_-]+$`)
	for _, row := range []struct {
		name, prefix, id string
		want             []any
	}{
		{"the event id", "dispatch-comment:v1:", delivery.EventID, []any{sentComment, target, 2.0, "steer", "0"}},
		{"the retry key", "dispatch-retry:v1:", delivery.RetryKey, []any{"dispatch-4711", target, "steer", "0", 7304.0}},
	} {
		if !bare.MatchString(row.id) {
			t.Errorf("%s is %q, which holds a character outside %s", row.name, row.id, bare)
		}
		var got []any
		if err := json.Unmarshal([]byte(tupleOf(t, row.prefix, row.id)), &got); err != nil || !reflect.DeepEqual(got, row.want) {
			t.Errorf("%s holds %v (%v), want %v", row.name, got, err, row.want)
		}
	}
	if _, err := CommentDeliveryEventVersion(delivery.EventID); err != nil {
		t.Errorf("the event id does not read back: %v", err)
	}
}

func TestACommentsFrameCarriesItsEventWholeBesideItsDelivery(t *testing.T) {
	t.Parallel()
	issue, session := "CORE-1", "ses_target"
	body := "@ses_target please look\n\n" + strings.Repeat("The second paragraph. ", 200)
	payload := CommentEventPayload{
		Comment: Comment{
			ID: sentComment, IssueKey: &issue, Author: Actor{Kind: "user", ID: "alice"}, Body: body,
			EditedAt: new("2026-12-27T04:16:02.697697Z"), CreatedAt: time.Date(2026, time.December, 27, 4, 0, 0, 0, time.UTC),
			Mentions:   []Mention{{Target: sentTarget, Delivery: "btw", SessionID: &session}},
			Deliveries: []CommentDelivery{},
		},
	}
	stored, isObject := decoded(t, payload).(map[string]any)
	if !isObject {
		t.Fatalf("the payload %+v is no object", payload)
	}
	stored["later_member"] = []any{"kept"}
	delivery := commentSend{
		comment: sentComment, target: sentTarget, attempt: 2, mode: "steer", first: &Event{ID: 4711}, retry: true, number: new(7304),
	}.made(t)

	for _, row := range []struct {
		name    string
		id      int64
		payload any
	}{
		{"a stored event", 4711, stored},
		{"an event made for the send", 0, payload},
	} {
		event := Event{
			ID: row.id, IssueKey: &issue, Project: "CORE", Seq: 9, Type: "comment.created",
			Actor: Actor{Kind: "user", ID: "alice"}, Notify: true,
			CreatedAt: time.Date(2026, time.December, 27, 4, 0, 0, 0, time.UTC), Payload: row.payload,
		}
		before := decoded(t, event)
		encoded, err := CommentDeliveryFrame(event, delivery)
		if err != nil {
			t.Fatalf("%s: CommentDeliveryFrame(): %v", row.name, err)
		}
		var frame map[string]any
		if err := json.Unmarshal(encoded, &frame); err != nil {
			t.Fatalf("%s: decode the frame: %v", row.name, err)
		}
		if want := map[string]any{"event": before, "delivery": decoded(t, delivery)}; !reflect.DeepEqual(frame, want) {
			t.Errorf("%s: the frame is %v, want %v", row.name, frame, want)
		}
		if after := decoded(t, event); !reflect.DeepEqual(after, before) {
			t.Errorf("%s: the event the caller passed is now %v, was %v", row.name, after, before)
		}

		var read struct {
			Event struct {
				ID      int64 `json:"id"`
				Payload struct {
					Body       string `json:"body"`
					Mentions   []any  `json:"mentions"`
					Deliveries []any  `json:"deliveries"`
				} `json:"payload"`
			} `json:"event"`
		}
		if err := json.Unmarshal(encoded, &read); err != nil {
			t.Fatalf("%s: decode the frame's event: %v", row.name, err)
		}
		if got := read.Event; got.ID != row.id || got.Payload.Body != body || len(got.Payload.Mentions) != 1 || got.Payload.Deliveries == nil {
			t.Errorf("%s: the frame's event is %+v, want event %d with the whole body, its mention and an empty list of deliveries",
				row.name, got, row.id)
		}
		if !contracts.DispatchPayloadIsEvent(encoded) {
			t.Errorf("%s: a host does not read %s as an event", row.name, encoded)
		}
	}
}

func TestAnEventThatDoesNotEncodeMakesNoFrame(t *testing.T) {
	t.Parallel()
	frame, err := CommentDeliveryFrame(Event{Payload: make(chan int)}, contracts.DispatchCommentDelivery{})
	if err == nil || frame != nil {
		t.Fatalf("CommentDeliveryFrame() = %q, %v; want an error alone", frame, err)
	}
}
