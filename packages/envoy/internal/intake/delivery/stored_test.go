package delivery

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"io"
	"maps"
	"math/rand/v2"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"golang.org/x/sync/semaphore"
)

func TestStoredRoundTrip(t *testing.T) {
	received := time.Date(2026, 1, 2, 3, 4, 5, 123456789, time.FixedZone("UTC+2", 2*60*60))
	longHeader := make([]byte, 72<<10)
	_, _ = rand.NewChaCha8([32]byte{1}).Read(longHeader)

	for _, tc := range []struct {
		name string
		body []byte
		id   string
		mime []string
	}{
		{"empty body and header value", nil, "ordinary-id", []string{""}},
		{"odd bytes and repeated values", []byte("\x00\xffinvalid JSON\r\n"), " leading\t\xff\r\n", []string{" a ", "b,c", "\x00\xff"}},
		{"1024 byte sender", []byte("sender boundary"), strings.Repeat("x", 1024), []string{}},
		{"1025 byte sender", []byte("sender over boundary"), strings.Repeat("x", 1025), nil},
		{"12 MiB body and 72 KiB header", bytes.Repeat([]byte("x"), 12<<20), "large-body", []string{string(longHeader)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := http.Header{
				"X-Github-Delivery":                      {tc.id},
				"X-Github-Event":                         {"status"},
				"X-Github-Hook-Id":                       {"123", ""},
				"X-Github-Hook-Installation-Target-Type": {"integration"},
				"X-Github-Hook-Installation-Target-Id":   {"456"},
				"Content-Type":                           tc.mime,
			}
			header := want.Clone()
			header.Set("X-Hub-Signature-256", "github-secret-signature")
			header.Set("X-Slack-Signature", "slack-secret-signature")
			header.Set("X-Slack-Request-Timestamp", "2222345678")
			header.Set("Authorization", "secret-authorization")
			m := (Stored{Route: GitHub, Header: header, Body: tc.body, Received: received}).Message()
			for key, value := range m.Attributes {
				if len(value) == 0 || len(value) > 1024 || strings.ContainsAny(value, "\r\n\t\x00\xff") {
					t.Fatalf("attribute %s has a length of %d bytes or contains bytes the cloud cannot store", key, len(value))
				}
			}
			if len(m.Attributes) != 10 || m.Attributes["route"] != "github" || m.Attributes["event"] != "status" || m.Attributes["received"] != "2026-01-02T01:04:05.123456789Z" {
				t.Fatal("the stored queue metadata does not contain the route, event, time and six kept headers")
			}
			if (tc.name == "empty body and header value" || tc.name == "1024 byte sender") && m.Attributes["id"] != tc.id {
				t.Fatal("a plain sender ID changed in the queue attributes")
			}
			zr, err := gzip.NewReader(bytes.NewReader(m.Data))
			if err != nil {
				t.Fatalf("message data is not gzip: %v", err)
			}
			raw, err := io.ReadAll(zr)
			_ = zr.Close()
			if err != nil || !bytes.Equal(raw, tc.body) {
				t.Fatalf("standard gzip decoded %d bytes, want %d: %v", len(raw), len(tc.body), err)
			}
			for _, secret := range []string{"github-secret-signature", "slack-secret-signature", "2222345678", "secret-authorization"} {
				for _, attr := range m.Attributes {
					if strings.Contains(attr, secret) {
						t.Fatal("an unkept header value was written to a queue attribute")
					}
				}
			}
			m.Attributes["failure"] = "handler refused"
			stored, err := Read(m)
			if err != nil {
				t.Fatal(err)
			}
			if stored.Route != GitHub || !stored.Received.Equal(received) || stored.Received.Location() != time.UTC || stored.Event() != "status" || stored.ID() != tc.id {
				t.Fatal("stored delivery metadata changed during the round trip")
			}
			if !reflect.DeepEqual(stored.Header, want) || !bytes.Equal(stored.Body, tc.body) {
				t.Fatal("stored delivery headers or body changed during the round trip")
			}
			if _, exists := stored.Message().Attributes["failure"]; exists {
				t.Fatal("failure metadata leaked into the reconstructed request")
			}
		})
	}
}

func TestStoredSenderIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, body, id, event string
		route                 Route
		header                http.Header
		wantDeliveryHeader    []string
	}{
		{"github header", `not JSON`, "delivery-001", "push", GitHub, http.Header{"X-GitHub-Delivery": {"delivery-001"}, "x-github-event": {"push"}}, []string{"delivery-001"}},
		{"github without header", `{}`, "body44136fa355b3678a1146ad16f7e8", "push", GitHub, http.Header{"X-Github-Event": {"push"}}, nil},
		{"github with empty header", `abc`, "bodyba7816bf8f01cfea414140de5dae", "", GitHub, http.Header{"X-Github-Delivery": {""}}, []string{""}},
		{"slack sender", `{"type":"event_callback","event_id":"Ev0PV52K21","Event_ID":"wrong","n":1e1000}`, "Ev0PV52K21", "event_callback", Slack, nil, nil},
		{"slack without sender", `{}`, "body44136fa355b3678a1146ad16f7e8", "", Slack, nil, nil},
		{"slack malformed body", `abc`, "bodyba7816bf8f01cfea414140de5dae", "", Slack, nil, nil},
		{"slack escaped keys and duplicate values", `{"ty\u0070e":"event_callback","event_id":1,"event\u005fid":"ID-2"}`, "ID-2", "event_callback", Slack, nil, nil},
		{"slack headers cannot override body", `{"type":"app_rate_limited","event_id":"EvOther"}`, "EvOther", "app_rate_limited", Slack, http.Header{"X-Github-Event": {"workflow_job"}, "X-Github-Delivery": {"gh"}}, []string{"gh"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := Stored{Route: tc.route, Header: tc.header, Body: []byte(tc.body), Received: time.Date(2026, 1, 2, 1, 4, 5, 0, time.UTC)}
			if s.ID() != tc.id || s.Event() != tc.event {
				t.Fatalf("identity = (%q, %q), want (%q, %q)", s.ID(), s.Event(), tc.id, tc.event)
			}
			m := s.Message()
			if m.Attributes["id"] != tc.id || (tc.event != "" && m.Attributes["event"] != tc.event) || m.Attributes["event"] == "" {
				t.Fatal("safe identity or event metadata was lost in the queue attributes")
			}
			m.Attributes["id"] = "advisory-id"
			m.Attributes["event"] = "advisory-event"
			stored, err := Read(m)
			if err != nil {
				t.Fatal(err)
			}
			if stored.ID() != tc.id || stored.Event() != tc.event {
				t.Fatal("reading the message substituted the advisory queue attributes for the delivery identity")
			}
			if !reflect.DeepEqual(stored.Header.Values("X-GitHub-Delivery"), tc.wantDeliveryHeader) {
				t.Fatal("reading changed the presence or value of X-GitHub-Delivery")
			}
		})
	}
}

func TestLaneOfDefaultsToOtherForUnrecognizedInputs(t *testing.T) {
	for _, tc := range []struct {
		route Route
		event string
	}{
		{GitHub, "Status"},
		{GitHub, ""},
		{Slack, "status"},
		{Slack, "event_callback"},
		{"other-route", "check_run"},
	} {
		if got := LaneOf(tc.route, tc.event); got != LaneOther {
			t.Errorf("lane for %s/%s = %s, want %s", tc.route, tc.event, got, LaneOther)
		}
	}
}

func TestReadRejectsMalformedStoredMessage(t *testing.T) {
	wire := Message{
		Data: gzipFixture(t, []byte("fixture body")),
		Attributes: map[string]string{
			"route": "github", "received": "2026-01-02T01:04:05Z",
		},
	}
	got, err := Read(wire)
	if err != nil || string(got.Body) != "fixture body" {
		t.Fatalf("could not read the independently encoded gzip fixture: %v", err)
	}
	for _, tc := range []struct {
		name   string
		mutate func(*Message)
	}{
		{"no attributes", func(m *Message) { m.Attributes = nil }},
		{"unsupported route", func(m *Message) { m.Attributes["route"] = "private-marker" }},
		{"missing received", func(m *Message) { delete(m.Attributes, "received") }},
		{"zero received", func(m *Message) { m.Attributes["received"] = "0001-01-01T00:00:00Z" }},
		{"bad received", func(m *Message) { m.Attributes["received"] = "private-marker" }},
		{"bad header", func(m *Message) { m.Attributes["Content-Type"] = "\x00private-marker" }},
		{"ungzipped body", func(m *Message) { m.Data = []byte("private-marker") }},
		{"truncated gzip", func(m *Message) { m.Data = m.Data[:len(m.Data)-1] }},
		{"bad checksum", func(m *Message) { m.Data[len(m.Data)-8] ^= 1 }},
		{"trailing bytes", func(m *Message) { m.Data = append(m.Data, "private-marker"...) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := Message{Data: bytes.Clone(wire.Data), Attributes: maps.Clone(wire.Attributes)}
			tc.mutate(&m)
			original := Message{Data: bytes.Clone(m.Data), Attributes: maps.Clone(m.Attributes)}
			_, err := Read(m)
			if !errors.Is(err, ErrUnreadable) || strings.Contains(err.Error(), "private-marker") {
				t.Fatalf("unexpected error for malformed delivery: %v", err)
			}
			if !reflect.DeepEqual(m, original) {
				t.Fatal("reading a malformed message changed the bytes or attributes needed to forward it")
			}
		})
	}
}

func TestReadRejectsMissingHeaderOverflow(t *testing.T) {
	s := Stored{
		Route:    GitHub,
		Header:   http.Header{"Content-Type": {strings.Repeat("x", 1025)}},
		Body:     []byte("request"),
		Received: time.Date(2026, 1, 2, 1, 4, 5, 0, time.UTC),
	}
	m := s.Message()
	m.Data = gzipFixture(t, s.Body)
	if _, err := Read(m); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("body without the referenced header block was accepted: %v", err)
	}

	m = s.Message()
	delete(m.Attributes, "Content-Type")
	if _, err := Read(m); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("body with unreferenced header values was accepted: %v", err)
	}
}

func TestLogIDBoundsDiagnostics(t *testing.T) {
	atLimit := strings.Repeat("x", 128)
	for _, id := range []string{"", "72d3162e-cc78-11e3-81ab-4c9367dc0909", atLimit} {
		if got := LogID(id); got != id {
			t.Fatalf("log ID for a plain sender changed to %q", got)
		}
	}
	for _, id := range []string{atLimit + "x", "with spaces", "with\nlines", "\xff"} {
		got := LogID(id)
		if len(got) != 71 || !strings.HasPrefix(got, "sha256:") || strings.Contains(got, id) {
			t.Fatalf("unsafe ID produced an invalid log identifier: %q", got)
		}
		if got != LogID(id) || got == LogID(id+"x") {
			t.Fatal("log identifier did not consistently identify the same sender")
		}
	}
}

func TestIsFailureReasonRejectsUnknownText(t *testing.T) {
	for _, v := range []string{"", "http_503", "webhook text\nfrom a private project"} {
		if IsFailureReason(v) {
			t.Fatal("an unknown failure reason was accepted for reporting")
		}
	}
}

func TestReadBoundsDecompressionForEachRoute(t *testing.T) {
	for _, tc := range []struct {
		route string
		limit int
	}{
		{"slack", 1 << 20},
		{"github", 25 << 20},
	} {
		t.Run(tc.route, func(t *testing.T) {
			body := bytes.Repeat([]byte("x"), tc.limit+1)
			m := Message{Data: gzipFixture(t, body[:tc.limit]), Attributes: map[string]string{"route": tc.route, "received": "2026-01-02T01:04:05Z"}}
			got, err := Read(m)
			if err != nil || len(got.Body) != tc.limit {
				t.Fatalf("a body of exactly %d bytes was not read: %v", tc.limit, err)
			}
			m.Data = gzipFixture(t, body)
			got, err = Read(m)
			if !errors.Is(err, ErrUnreadable) || got.Body != nil {
				t.Fatalf("one byte beyond %d expanded bytes was not refused: got %d bytes and %v", tc.limit, len(got.Body), err)
			}
		})
	}
}

func TestBudgetedReadRejectsABodyLargerThanItsGzipSize(t *testing.T) {
	const size = 1024
	data := gzipFixture(t, bytes.Repeat([]byte("x"), size))
	binary.LittleEndian.PutUint32(data[len(data)-4:], size-1)
	m := Message{Data: data, Attributes: map[string]string{"route": "github", "received": "2026-01-02T01:04:05Z"}}
	budget := semaphore.NewWeighted(size)
	got, release, err := ReadBudgeted(t.Context(), m, budget)
	if !errors.Is(err, ErrUnreadable) || got.Body != nil || release != nil {
		t.Fatalf("an incorrect gzip size returned %d body bytes and %v", len(got.Body), err)
	}
	if !budget.TryAcquire(size) {
		t.Fatal("failed decode kept the body reservation")
	}
	budget.Release(size)
}

func gzipFixture(t *testing.T, body []byte) []byte {
	t.Helper()
	var data bytes.Buffer
	w := gzip.NewWriter(&data)
	if _, err := w.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}
