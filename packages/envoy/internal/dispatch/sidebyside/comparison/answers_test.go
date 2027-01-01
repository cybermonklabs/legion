package comparison

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/continuation"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside"
)

var runStart = time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

func onePlainRequest() *Context {
	run := New()
	run.SetWindow(Base, 0, Window{runStart, runStart.Add(time.Second)})
	run.SetWindow(Head, 0, Window{runStart.Add(2 * time.Second), runStart.Add(3 * time.Second)})
	return run
}

func answered(t *testing.T, c *Context, at int, left, right Answer) []Difference {
	t.Helper()
	c.SetRequest(c.route, at)
	found, err := c.Answers(left, right)
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func stored(c *Context, at int, shapes map[string]Table, left, right []Change) []Difference {
	c.SetRequest(c.route, at)
	return c.Rows(shapes, left, right)
}

func published(c *Context, at int, left, right sidebyside.Published) []Difference {
	c.SetRequest(c.route, at)
	return c.Published(left, right)
}

func jsonAnswer(status int, body string) Answer {
	return Answer{Status: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: []byte(body)}
}

func TestAnAnswerThatDiffersInOneBodyFieldIsNamedByItsPointer(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	got := answered(t, run, 0,
		jsonAnswer(200, `{"key":"ACME-1","fields":{"title":"one","labels":["a","b"]},"count":3}`),
		jsonAnswer(200, `{"key":"ACME-1","fields":{"title":"one","labels":["a","c"]},"count":3}`))
	want := []Difference{{Request: 0, Where: "body /fields/labels/1", Base: `"b"`, Head: `"c"`}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestAMemberOneSideLacksIsNamed(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	got := answered(t, run, 0, jsonAnswer(200, `{"a":1,"b":2}`), jsonAnswer(200, `{"a":1}`))
	want := []Difference{{Request: 0, Where: "body /b", Base: "2", Head: "(absent)"}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestAStatusThatDiffersIsNamed(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	got := answered(t, run, 0, jsonAnswer(201, `{}`), jsonAnswer(200, `{}`))
	want := []Difference{{Request: 0, Where: "status", Base: "201", Head: "200"}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestTheDateAndTraceHeadersAreLeftOutAndEveryOtherHeaderIsCompared(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	left, right := jsonAnswer(200, `{}`), jsonAnswer(200, `{}`)
	left.Header.Set("Date", "Sun, 27 Dec 2026 10:00:00 GMT")
	right.Header.Set("Date", "Sun, 27 Dec 2026 10:00:02 GMT")
	left.Header.Set("Traceparent", "00-aaaa-01")
	right.Header.Set("Traceparent", "00-bbbb-01")
	left.Header.Set("Cache-Control", "private, no-cache")
	right.Header.Set("Cache-Control", "no-store")
	right.Header.Set("Vary", "Cookie")
	got := answered(t, run, 0, left, right)
	want := []Difference{
		{Request: 0, Where: "header Cache-Control", Base: "private, no-cache", Head: "no-store"},
		{Request: 0, Where: "header Vary", Base: "(absent)", Head: "Cookie"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestAGeneratedIDMatchesThroughOneMapAcrossAnswers(t *testing.T) {
	t.Parallel()
	const (
		baseID  = "5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01"
		headID  = "9d7e3b14-21c3-4a6f-8e2d-77c1b0a4f902"
		otherID = "c3f1a2b4-5d6e-4f70-8a9b-0c1d2e3f4a5b"
	)
	run := onePlainRequest()
	run.SetWindow(Base, 1, Window{runStart.Add(4 * time.Second), runStart.Add(5 * time.Second)})
	run.SetWindow(Head, 1, Window{runStart.Add(6 * time.Second), runStart.Add(7 * time.Second)})
	created := answered(t, run, 0,
		jsonAnswer(201, `{"id":"`+baseID+`","url":"/api/v2/going-runs/`+baseID+`"}`),
		jsonAnswer(201, `{"id":"`+headID+`","url":"/api/v2/going-runs/`+headID+`"}`))
	if len(created) != 0 {
		t.Fatalf("the answer that creates the id: %+v, want no difference", created)
	}
	read := answered(t, run, 1, jsonAnswer(200, `{"run":"`+baseID+`"}`), jsonAnswer(200, `{"run":"`+otherID+`"}`))
	want := []Difference{{Request: 1, Where: "body /run", Base: `"` + baseID + `"`, Head: `"` + otherID + `"`}}
	if !slices.Equal(read, want) {
		t.Fatalf("a later Answer that names another id: got %+v, want %+v", read, want)
	}
}

func TestALocationHeaderMatchesTheIDsItNames(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	left, right := jsonAnswer(201, `{"id":"5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01"}`), jsonAnswer(201, `{"id":"9d7e3b14-21c3-4a6f-8e2d-77c1b0a4f902"}`)
	left.Header.Set("Location", "/api/v2/asks/5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01")
	right.Header.Set("Location", "/api/v2/asks/9d7e3b14-21c3-4a6f-8e2d-77c1b0a4f902")
	if got := answered(t, run, 0, left, right); len(got) != 0 {
		t.Fatalf("got %+v, want no difference", got)
	}
}

// Two generated ids match only as ids of one form: a head that makes a token of another prefix, or hex
// digits where the base makes a UUID, answers its callers another kind of value.
func TestAGeneratedIDOfAnotherFormIsADifference(t *testing.T) {
	t.Parallel()
	const uuid, digest, short = "5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01", "d4f1e37a1035c27a45613e0ccb8e90bde5c2d66dcccbc5e2791399841fff5100",
		"d4f1e37a1035c27a45613e0ccb8e90bd"
	access, refresh := "ghu_"+strings.Repeat("16", 18), "ghr_"+strings.Repeat("77", 18)
	for _, tc := range []struct{ name, left, right string }{
		{"hex digits for a UUID", uuid, digest},
		{"a shorter digest", digest, short},
		{"a token for a UUID", uuid, access},
		{"a token of another prefix", access, refresh},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			namedOnly(t, answered(t, onePlainRequest(), 0, jsonAnswer(200, `{"id":"`+tc.left+`"}`), jsonAnswer(200, `{"id":"`+tc.right+`"}`)), "body /id")
		})
	}
}

func TestTwoBaseIDsCannotMeetOneHeadID(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	got := answered(t, run, 0,
		jsonAnswer(200, `["5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01","c3f1a2b4-5d6e-4f70-8a9b-0c1d2e3f4a5b"]`),
		jsonAnswer(200, `["9d7e3b14-21c3-4a6f-8e2d-77c1b0a4f902","9d7e3b14-21c3-4a6f-8e2d-77c1b0a4f902"]`))
	want := []Difference{{Request: 0, Where: "body /1", Base: `"c3f1a2b4-5d6e-4f70-8a9b-0c1d2e3f4a5b"`, Head: `"9d7e3b14-21c3-4a6f-8e2d-77c1b0a4f902"`}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestAnIDBothSidesAnsweredAlikeCannotLaterMeetAnother(t *testing.T) {
	t.Parallel()
	const (
		seeded = "5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01"
		other  = "9d7e3b14-21c3-4a6f-8e2d-77c1b0a4f902"
	)
	run := onePlainRequest()
	run.SetWindow(Base, 1, Window{runStart.Add(4 * time.Second), runStart.Add(5 * time.Second)})
	run.SetWindow(Head, 1, Window{runStart.Add(6 * time.Second), runStart.Add(7 * time.Second)})
	if got := answered(t, run, 0, jsonAnswer(200, `{"id":"`+seeded+`"}`), jsonAnswer(200, `{"id":"`+seeded+`"}`)); len(got) != 0 {
		t.Fatalf("the same id on both sides: got %+v, want no difference", got)
	}
	got := answered(t, run, 1, jsonAnswer(200, `{"parent":"`+seeded+`"}`), jsonAnswer(200, `{"parent":"`+other+`"}`))
	want := []Difference{{Request: 1, Where: "body /parent", Base: `"` + seeded + `"`, Head: `"` + other + `"`}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestATimeEachServerMadeAtItsBootMatches(t *testing.T) {
	t.Parallel()
	run := New()
	run.SetBootWindow(Base, Window{runStart.Add(-time.Minute), runStart.Add(-50 * time.Second)})
	run.SetBootWindow(Head, Window{runStart.Add(-58 * time.Second), runStart.Add(-40 * time.Second)})
	run.SetWindow(Base, 0, Window{runStart, runStart.Add(time.Second)})
	run.SetWindow(Head, 0, Window{runStart.Add(2 * time.Second), runStart.Add(3 * time.Second)})
	booted := func(at time.Duration) string { return runStart.Add(at).Format(time.RFC3339Nano) }
	if got := answered(t, run, 0, jsonAnswer(200, `{"t":"`+booted(-55*time.Second)+`"}`), jsonAnswer(200, `{"t":"`+booted(-45*time.Second)+`"}`)); len(got) != 0 {
		t.Fatalf("times each made at its boot: got %+v, want no difference", got)
	}
	if got := answered(t, run, 0, jsonAnswer(200, `{"t":"`+booted(-55*time.Second)+`"}`), jsonAnswer(200, `{"t":"`+booted(2*time.Second)+`"}`)); len(got) != 1 {
		t.Fatalf("a time made at the base's boot and in the head's request 0: got %+v, want one difference", got)
	}
}

// Requests that take a few milliseconds each: a time made in request 0 on the head, 1 ms after it
// started, lies within any slack of the head's request 1, and must still be placed in request 0. So
// must a time that lies within the slack of a boot that request 0 followed at once.
func TestATimeIsPlacedInTheRequestWhoseWindowHoldsItHoweverShortTheWindows(t *testing.T) {
	t.Parallel()
	run := New()
	ms := func(n int) time.Time { return runStart.Add(time.Duration(n) * time.Millisecond) }
	run.SetWindow(Base, 0, Window{ms(0), ms(22)})
	run.SetWindow(Head, 0, Window{ms(23), ms(53)})
	run.SetWindow(Base, 1, Window{ms(57), ms(73)})
	run.SetWindow(Head, 1, Window{ms(74), ms(90)})
	got := answered(t, run, 1,
		jsonAnswer(200, `{"since":"`+ms(1).Format(time.RFC3339Nano)+`"}`),
		jsonAnswer(200, `{"since":"`+ms(24).Format(time.RFC3339Nano)+`"}`))
	if len(got) != 0 {
		t.Fatalf("a time made in request 0 on each side: got %+v, want no difference", got)
	}
	booted := New()
	booted.SetBootWindow(Base, Window{ms(-1000), ms(-1)})
	booted.SetBootWindow(Head, Window{ms(-900), ms(-1)})
	booted.SetWindow(Base, 0, Window{ms(0), ms(22)})
	booted.SetWindow(Head, 0, Window{ms(0), ms(90)})
	made := func(at int) Answer { return jsonAnswer(200, `{"made":"`+ms(at).Format(time.RFC3339Nano)+`"}`) }
	if got := answered(t, booted, 0, made(1), made(80)); len(got) != 0 {
		t.Fatalf("a time made in request 0 on each side, right after the boot: got %+v, want no difference", got)
	}
	if got := answered(t, booted, 0, made(-20), made(80)); len(got) != 1 {
		t.Fatalf("a time made at the base's boot and in the head's request 0: got %+v, want one difference", got)
	}
}

func TestATimeMadeInTheSameRequestOnEachSideMatches(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	run.SetWindow(Base, 1, Window{runStart.Add(4 * time.Second), runStart.Add(5 * time.Second)})
	run.SetWindow(Head, 1, Window{runStart.Add(6 * time.Second), runStart.Add(7 * time.Second)})
	same := answered(t, run, 1,
		jsonAnswer(200, `{"made":"2026-12-27T10:00:00.5Z","now":"2026-12-27T10:00:04.25Z"}`),
		jsonAnswer(200, `{"made":"2026-12-27T10:00:02.75Z","now":"2026-12-27T10:00:06.5Z"}`))
	if len(same) != 0 {
		t.Fatalf("times made within the same request: got %+v, want no difference", same)
	}
	other := answered(t, run, 1,
		jsonAnswer(200, `{"made":"2026-12-27T10:00:00.5Z"}`),
		jsonAnswer(200, `{"made":"2026-12-27T10:00:06.5Z"}`))
	want := []Difference{{Request: 1, Where: "body /made", Base: `"2026-12-27T10:00:00.5Z"`, Head: `"2026-12-27T10:00:06.5Z"`}}
	if !slices.Equal(other, want) {
		t.Fatalf("a time made in request 0 on the base and in request 1 on the head: got %+v, want %+v", other, want)
	}
}

func TestATimeBeforeTheRunMustBeEqual(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	got := answered(t, run, 0, jsonAnswer(200, `{"t":"2026-12-26T09:00:00Z"}`), jsonAnswer(200, `{"t":"2026-12-26T09:00:01Z"}`))
	if len(got) != 1 || got[0].Where != "body /t" {
		t.Fatalf("got %+v, want one difference at /t", got)
	}
}

func TestAFutureTimeMatchesByItsDistanceFromTheRequestThatMadeIt(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	week := 7 * 24 * time.Hour
	same := answered(t, run, 0,
		jsonAnswer(200, `{"expires_at":"`+runStart.Add(week+200*time.Millisecond).Format(time.RFC3339Nano)+`"}`),
		jsonAnswer(200, `{"expires_at":"`+runStart.Add(2*time.Second+week+300*time.Millisecond).Format(time.RFC3339Nano)+`"}`))
	if len(same) != 0 {
		t.Fatalf("a week from the same request: got %+v, want no difference", same)
	}
	day := 24 * time.Hour
	shorter := answered(t, run, 0,
		jsonAnswer(200, `{"expires_at":"`+runStart.Add(week).Format(time.RFC3339Nano)+`"}`),
		jsonAnswer(200, `{"expires_at":"`+runStart.Add(2*time.Second+day).Format(time.RFC3339Nano)+`"}`))
	if len(shorter) != 1 || shorter[0].Where != "body /expires_at" {
		t.Fatalf("a week on the base and a day on the head: got %+v, want one difference at /expires_at", shorter)
	}
}

// A request that writes a time into its own past, such as a test hook that ages a row to now()
// less a second, can land it at another step of the run on each side. It matches by how far before
// the request it lies, give or take the request's span on the two sides.
func TestATimeARequestWritesIntoItsPastMatchesByItsDistanceBeforeTheRequest(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	run.SetWindow(Base, 1, Window{runStart.Add(4 * time.Second), runStart.Add(5 * time.Second)})
	run.SetWindow(Head, 1, Window{runStart.Add(6 * time.Second), runStart.Add(7 * time.Second)})
	at := func(d time.Duration) string {
		return `{"validated_at":"` + runStart.Add(d).Format(time.RFC3339Nano) + `"}`
	}
	if got := answered(t, run, 1, jsonAnswer(200, at(900*time.Millisecond)), jsonAnswer(200, at(3300*time.Millisecond))); len(got) != 0 {
		t.Fatalf("3.2 s before request 1 on each side, in request 0 on the base and after it on the head: got %+v, want no difference", got)
	}
	nearer := answered(t, run, 1, jsonAnswer(200, at(900*time.Millisecond)), jsonAnswer(200, at(5500*time.Millisecond)))
	if len(nearer) != 1 || nearer[0].Where != "body /validated_at" {
		t.Fatalf("3.2 s before request 1 on the base and 0.5 s on the head: got %+v, want one difference at /validated_at", nearer)
	}
}

func TestABodyThatIsNotJSONIsComparedAsText(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	left := Answer{Status: 200, Header: http.Header{"Content-Type": {"text/markdown"}}, Body: []byte("# One\n\nline\n")}
	right := Answer{Status: 200, Header: http.Header{"Content-Type": {"text/markdown"}}, Body: []byte("# One\n\nother line\n")}
	want := []Difference{{Request: 0, Where: "body", Base: "# One\n\nline\n", Head: "# One\n\nother line\n"}}
	if got := answered(t, run, 0, left, right); !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

// The relay publishes an envelope on its own schedule after the write commits, so the moment it
// stamps (issued_at) can fall at the end of one request on one side and at the start of the next on
// the other; the envelope is still compared, member by member, in the read that returned it.
func TestAnEnvelopesPublishMomentIsLeftOutAndItsOtherMembersCompared(t *testing.T) {
	t.Parallel()
	run := New()
	ms := func(n int64) time.Time { return runStart.Add(time.Duration(n) * time.Millisecond) }
	run.SetWindow(Base, 0, Window{ms(0), ms(17)})
	run.SetWindow(Head, 0, Window{ms(20), ms(84)})
	run.SetWindow(Base, 1, Window{ms(90), ms(118)})
	run.SetWindow(Head, 1, Window{ms(120), ms(180)})
	envelope := func(issued int64, topic string) json.RawMessage {
		return json.RawMessage(`{"issued_at":` + strconv.FormatInt(ms(issued).UnixMilli(), 10) + `,"topic":"` + topic + `"}`)
	}
	got := published(run, 1,
		sidebyside.Published{Outbox: []json.RawMessage{envelope(92, "notifications.dispatch.issue.ACME-1")}},
		sidebyside.Published{Outbox: []json.RawMessage{envelope(100, "notifications.dispatch.issue.ACME-2")}})
	want := []Difference{{Request: 1, Where: "published outbox /0/topic", Base: `"notifications.dispatch.issue.ACME-1"`, Head: `"notifications.dispatch.issue.ACME-2"`}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestAnEnvelopeOnlyOneSidePublishedIsNamedByItsLaneAndPlace(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	got := published(run, 0,
		sidebyside.Published{Outbox: []json.RawMessage{
			json.RawMessage(`{"topic":"notifications.dispatch.issue.ACME-1.comment","payload":{"body":"hello"}}`),
			json.RawMessage(`{"topic":"notifications.dispatch.issue.ACME-1.updated","payload":{}}`),
		}},
		sidebyside.Published{Outbox: []json.RawMessage{
			json.RawMessage(`{"topic":"notifications.dispatch.issue.ACME-1.comment","payload":{"body":"hello"}}`),
		}})
	want := []Difference{{Request: 0, Where: "published outbox /1",
		Base: `{"payload":{},"topic":"notifications.dispatch.issue.ACME-1.updated"}`, Head: Absent}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

// A side that alone leaves a rebuilt document's settlement to the resumption pass has forgotten to
// begin one.
func TestASettlementOnlyOneSideHadToResumeIsADifference(t *testing.T) {
	t.Parallel()
	const base1, base2 = "0c5f2e5e-6f0b-4b0e-9d55-0a8f5f1f7a01", "0c5f2e5e-6f0b-4b0e-9d55-0a8f5f1f7a02"
	const head1, head2 = "7d1b9a34-2c1e-4f43-8a56-1f0e6b2c9b01", "7d1b9a34-2c1e-4f43-8a56-1f0e6b2c9b02"
	const where, begun = "the settlement of a document", "begun by the server"
	for name, sides := range map[string]struct {
		base, head []string
		want       []Difference
	}{
		"neither":               {},
		"both, one document":    {base: []string{base1}, head: []string{head1}},
		"both, in two orders":   {base: []string{base1, base2}, head: []string{head2, head1}},
		"the base alone":        {base: []string{base1}, want: []Difference{{Where: where, Base: "resumed for " + base1, Head: begun}}},
		"the head alone":        {head: []string{head1}, want: []Difference{{Where: where, Base: begun, Head: "resumed for " + head1}}},
		"the head one more":     {base: []string{base1}, head: []string{head2, head1}, want: []Difference{{Where: where, Base: begun, Head: "resumed for " + head2}}},
		"each another document": {base: []string{base1}, head: []string{head2}, want: []Difference{{Where: where, Base: "resumed for " + base1, Head: begun}, {Where: where, Base: begun, Head: "resumed for " + head2}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := onePlainRequest()
			if !run.sameString(base1, head1) || !run.sameString(base2, head2) {
				t.Fatal("the documents of the two sides do not pair")
			}
			if got := published(run, 0, sidebyside.Published{Resumed: sides.base}, sidebyside.Published{Resumed: sides.head}); !slices.Equal(got, sides.want) {
				t.Errorf("got %+v, want %+v", got, sides.want)
			}
		})
	}
	run := onePlainRequest()
	if got := published(run, 0, sidebyside.Published{Resumed: []string{base1}}, sidebyside.Published{Resumed: []string{head1}}); got != nil {
		t.Errorf("a document no row named before differs: %+v", got)
	}
}

func hexOf(text string) string { return `\x` + hex.EncodeToString([]byte(text)) }

func TestAStoredAnswerOfBytesIsComparedAsTheJSONItHolds(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	kept := func(id, at, state string) Change {
		return Change{Table: "request_keys", Op: "INSERT", New: row("key", "k1",
			"response", hexOf(`{"id":"`+id+`","at":"`+at+`","state":"`+state+`"}`))}
	}
	shapes := map[string]Table{"request_keys": {Key: []string{"key"}}}
	same := stored(run, 0, shapes,
		[]Change{kept("5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01", "2026-12-27T10:00:00.5Z", "open")},
		[]Change{kept("9d7e3b14-21c3-4a6f-8e2d-77c1b0a4f902", "2026-12-27T10:00:02.5Z", "open")})
	if len(same) != 0 {
		t.Fatalf("the same answer stored as bytes, its id and time each side's own: got %+v, want no difference", same)
	}
	other := stored(run, 0, shapes,
		[]Change{kept("c3f1a2b4-5d6e-4f70-8a9b-0c1d2e3f4a5b", "2026-12-27T10:00:00.5Z", "open")},
		[]Change{kept("0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d", "2026-12-27T10:00:02.5Z", "closed")})
	if len(other) != 1 || other[0].Where != "table request_keys column response" {
		t.Fatalf("an answer stored with another state: got %+v, want one difference in the response column", other)
	}
}

func TestANumberOfEpochMillisecondsIsPlacedAsATime(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	millis := func(at time.Duration) string { return strconv.FormatInt(runStart.Add(at).UnixMilli(), 10) }
	if got := answered(t, run, 0, jsonAnswer(200, `{"issued_at":`+millis(300*time.Millisecond)+`}`), jsonAnswer(200, `{"issued_at":`+millis(2400*time.Millisecond)+`}`)); len(got) != 0 {
		t.Fatalf("milliseconds each side stamped within its request: got %+v, want no difference", got)
	}
	if got := answered(t, run, 0, jsonAnswer(200, `{"issued_at":`+millis(300*time.Millisecond)+`}`), jsonAnswer(200, `{"issued_at":`+millis(-time.Hour)+`}`)); len(got) != 1 {
		t.Fatalf("milliseconds stamped before the run on the head: got %+v, want one difference", got)
	}
}

func TestADurationTheServerMeasuredIsLeftOut(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	if got := answered(t, run, 0, jsonAnswer(200, `{"calls":[{"elapsed_ms":5,"queued_ms":0,"tokens":3}]}`), jsonAnswer(200, `{"calls":[{"elapsed_ms":6,"queued_ms":1,"tokens":3}]}`)); len(got) != 0 {
		t.Fatalf("durations each server measured: got %+v, want no difference", got)
	}
	got := stored(run, 0, nil,
		[]Change{{Table: "ask_rewrites", Op: "INSERT", New: row("calls", []any{map[string]any{"elapsed_ms": 5, "tokens": 3}})}},
		[]Change{{Table: "ask_rewrites", Op: "INSERT", New: row("calls", []any{map[string]any{"elapsed_ms": 1, "tokens": 4}})}})
	if len(got) != 1 || got[0].Where != "table ask_rewrites column calls" {
		t.Fatalf("a stored call that differs in its tokens: got %+v, want one difference in calls", got)
	}
}

// Each side answers a 304 with the ETag of its own body, which the 200 before it has paired. The 304 shows no
// body, so equal bodies are no reason to hold its tags equal, and a tag that the 200 did not show differs.
func TestANotModifiedAnswerMatchesItsTagAsTheBodyBeforeItDid(t *testing.T) {
	t.Parallel()
	tagged := func(status int, tag, body string) Answer {
		return Answer{Status: status, Header: http.Header{"Etag": {tag}}, Body: []byte(body)}
	}
	const (
		baseID, headID   = "c3f1a2b4-5d6e-4f70-8a9b-0c1d2e3f4a5b", "9d7e3b14-21c3-4a6f-8e2d-77c1b0a4f902"
		baseTag, headTag = `"fa612cbacf47976e02225809ebac0dcb1ccc25a7115248056d92d497bc9f6e70"`, `"1a3537461c2565e23ccaf658d986b955385a58babd75c02c8e499756dab7f764"`
		otherTag         = `"2de5d192a0736fd0368ecb437fef90280be234b9e63fc80b9fb9e646866989bb"`
		sharedTag        = `"77e5d192a0736fd0368ecb437fef90280be234b9e63fc80b9fb9e646866989bb"`
	)
	run := onePlainRequest()
	run.SetRequest("GET /api/v2/issues/{key}/workflow", 0)
	if found := answered(t, run, 0, tagged(200, baseTag, `{"id":"`+baseID+`"}`), tagged(200, headTag, `{"id":"`+headID+`"}`)); len(found) != 0 {
		t.Fatalf("the two bodies: %+v, want no difference", found)
	}
	if found := answered(t, run, 0, tagged(304, baseTag, ""), tagged(304, headTag, "")); len(found) != 0 {
		t.Errorf("each side's own tag: %+v, want no difference", found)
	}
	want := []Difference{{Request: 0, Where: "header Etag", Base: baseTag, Head: otherTag}}
	if found := answered(t, run, 0, tagged(304, baseTag, ""), tagged(304, otherTag, "")); !slices.Equal(found, want) {
		t.Errorf("a tag that no body had: %+v, want %+v", found, want)
	}
	namedOnly(t, answered(t, run, 0, tagged(200, sharedTag, `{"id":"ACME-1"}`), tagged(200, sharedTag, `{"id":"ACME-1"}`)))
	namedOnly(t, answered(t, run, 0, tagged(304, sharedTag, ""), tagged(304, otherTag, "")), "header Etag")
}

// Each side keeps a continued list of its own, so the two page tokens name two lists by random ids and
// two expiries, and only the place in the list must be equal.
func TestAPageTokenMatchesByItsPlaceAndItsList(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 30, 3, 0, 0, 0, time.UTC)
	mine, theirs, other := uuid.New(), uuid.New(), uuid.New()
	link := func(id uuid.UUID, place uint32, expires time.Time) Answer {
		got := jsonAnswer(200, `[]`)
		token := continuation.Token{ID: id, Place: place, Expires: expires}.Encode()
		got.Header = http.Header{"Link": {`</api/v2/issues?limit=1&page_token=` + token + `>; rel="next"`}}
		return got
	}
	for name, tc := range map[string]struct {
		later Answer
		want  []string
	}{
		"the same list":  {link(theirs, 2, start.Add(continuation.Life+50*time.Millisecond)), nil},
		"another place":  {link(theirs, 3, start.Add(continuation.Life+50*time.Millisecond)), []string{"header Link"}},
		"another list":   {link(other, 2, start.Add(continuation.Life+50*time.Millisecond)), []string{"header Link"}},
		"another expiry": {link(theirs, 2, start.Add(2*continuation.Life)), []string{"header Link"}},
	} {
		c := New()
		for at := range 2 {
			span := time.Duration(at) * time.Second
			c.SetWindow(Base, at, Window{start.Add(span), start.Add(span + 100*time.Millisecond)})
			c.SetWindow(Head, at, Window{start.Add(span), start.Add(span + 100*time.Millisecond)})
		}
		namedOnly(t, answered(t, c, 0, link(mine, 1, start.Add(continuation.Life)), link(theirs, 1, start.Add(continuation.Life+50*time.Millisecond))))
		if got := answered(t, c, 1, link(mine, 2, start.Add(continuation.Life)), tc.later); len(got) != len(tc.want) {
			t.Errorf("%s: differences %+v, want them at %q", name, got, tc.want)
		}
	}
}

// A cursor of a list names the state that the list was read in, so each side's holds times and ids of its own.
func TestACursorIsComparedByTheObjectItHolds(t *testing.T) {
	t.Parallel()
	const mine, theirs = "c3f1a2b4-5d6e-4f70-8a9b-0c1d2e3f4a5b", "9d7e3b14-21c3-4a6f-8e2d-77c1b0a4f902"
	held := func(id, at, branch string) string {
		return `{"Branch":"` + branch + `","Source":"3` + at + `/` + id + `"}`
	}
	page := func(form *base64.Encoding, cursor string) Answer {
		return jsonAnswer(200, `{"cursor":"`+form.EncodeToString([]byte(cursor))+`"}`)
	}
	const baseTime, headTime = "2026-12-27 10:00:00.5001+00", "2026-12-27 10:00:02.5002+00"
	left := page(base64.RawURLEncoding, held(mine, baseTime, "ACME-11"))
	for name, tc := range map[string]struct {
		right Answer
		equal bool
	}{
		"each side's own id and time": {page(base64.RawURLEncoding, held(theirs, headTime, "ACME-11")), true},
		"another branch":              {page(base64.RawURLEncoding, held(theirs, headTime, "ACME-12")), false},
		"a time before the run":       {page(base64.RawURLEncoding, held(theirs, "2026-12-26 10:00:02.5002+00", "ACME-11")), false},
		"a padded form of base64":     {page(base64.URLEncoding, held(theirs, headTime, "ACME-11")), false},
		"no object":                   {page(base64.RawURLEncoding, `{"Branch":`), false},
	} {
		got := answered(t, onePlainRequest(), 0, left, tc.right)
		if tc.equal && len(got) != 0 || !tc.equal && (len(got) != 1 || got[0].Where != "body /cursor") {
			t.Errorf("%s: differences %+v, want equal %v, and a difference at the cursor alone", name, got, tc.equal)
		}
	}
}
