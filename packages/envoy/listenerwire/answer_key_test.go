package listenerwire

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestAnswerKeyDerivation(t *testing.T) {
	raw, err := os.ReadFile("testdata/answer_keys.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors []struct{ Recipient, Delivery, Route, Origin, Key string }
	if err := json.Unmarshal(raw, &vectors); err != nil {
		t.Fatal(err)
	}
	if len(vectors) != 20 {
		t.Fatalf("read %d vectors, want 20", len(vectors))
	}
	for _, v := range vectors {
		if got := AnswerKey(v.Recipient, v.Delivery, v.Route, v.Origin); got != v.Key {
			t.Errorf("key for %q %q %q %q = %s, want %s", v.Recipient, v.Delivery, v.Route, v.Origin, got, v.Key)
		}
	}
}

// The Oh My Pi writer, the harness and Dispatch must quote every character the same way, so the
// key pins the raw form of U+2028, U+2029 and the HTML characters, which JSON encoders may escape.
func TestAnswerKeyKeepsLineSeparatorsAndHTMLCharactersRaw(t *testing.T) {
	const want = "4241935804c3370a98d0ce9d01898764"
	if got := AnswerKey("role:a\u2028b", "delivery\u2029one", AnswerMessageReply, "origin<&>"); got != want {
		t.Fatalf("key = %s, want %s", got, want)
	}
}

func TestAnswerKeyRefusesInvalidUTF8(t *testing.T) {
	for i, fields := range [][4]string{
		{"role:\xff", "delivery", AnswerMessageReply, "origin"},
		{"role:tester", "delivery\xc3", AnswerMessageReply, "origin"},
		{"role:tester", "delivery", AnswerMessageReply, "origin\xed\xa0\x80"},
	} {
		if got := AnswerKey(fields[0], fields[1], fields[2], fields[3]); got != "" {
			t.Errorf("case %d: key = %q, want empty for invalid UTF-8", i, got)
		}
		origin := AnswerOrigin{Recipient: fields[0], Delivery: fields[1], Route: fields[2], Origin: fields[3]}
		if origin.Valid() {
			t.Errorf("case %d: origin with invalid UTF-8 is valid", i)
		}
	}
}

func TestAnswerOriginValid(t *testing.T) {
	base := AnswerOrigin{Recipient: "role:tester", Delivery: "m-1:steer", Route: AnswerMessageReply, Origin: "m-1"}
	for _, route := range []string{AnswerCommentReply, AnswerMessageReply, AnswerEnvoySend, AnswerEnvoyPublish} {
		origin := base
		origin.Route = route
		if !origin.Valid() {
			t.Errorf("route %s: valid origin refused", route)
		}
	}
	for name, change := range map[string]func(*AnswerOrigin){
		"no recipient":     func(o *AnswerOrigin) { o.Recipient = "" },
		"blank recipient":  func(o *AnswerOrigin) { o.Recipient = " \t" },
		"no delivery":      func(o *AnswerOrigin) { o.Delivery = "" },
		"no destination":   func(o *AnswerOrigin) { o.Origin = "" },
		"unknown route":    func(o *AnswerOrigin) { o.Route = "dispatch.issue_comment" },
		"route with space": func(o *AnswerOrigin) { o.Route = AnswerMessageReply + " " },
	} {
		origin := base
		change(&origin)
		if origin.Valid() {
			t.Errorf("%s: origin is valid", name)
		}
	}
	if base.Key() != AnswerKey(base.Recipient, base.Delivery, base.Route, base.Origin) {
		t.Error("Key does not derive from the four origin fields")
	}
}

func validTerminalRequest() AnswerTerminalRequest {
	return AnswerTerminalRequest{
		Subject: AnswerTerminalSubject{
			Assignment: "assignment-1", Revision: "revision-1", Question: "question-1", Claim: "tester",
			Session: "session-1", Principal: "principal-1", Attempt: 1,
			Origin: AnswerOrigin{Recipient: "role:tester", Delivery: "m-1:steer", Route: AnswerMessageReply, Origin: "m-1"},
		},
		Challenge: "abcdefghijklmnopqrst-_09",
		Operation: AnswerTerminalRead,
	}
}

func TestAnswerTerminalRequestValid(t *testing.T) {
	if r := validTerminalRequest(); !r.Valid() {
		t.Fatal("valid terminal request refused")
	}
	seal := validTerminalRequest()
	seal.Operation = AnswerTerminalSeal
	seal.Subject.Origin.Route = AnswerCommentReply
	if !seal.Valid() {
		t.Fatal("valid seal request for a comment reply refused")
	}
	long := strings.Repeat("a", 256)
	for name, change := range map[string]func(*AnswerTerminalRequest){
		"unknown operation":     func(r *AnswerTerminalRequest) { r.Operation = "drain" },
		"attempt zero":          func(r *AnswerTerminalRequest) { r.Subject.Attempt = 0 },
		"attempt too large":     func(r *AnswerTerminalRequest) { r.Subject.Attempt = 1 << 31 },
		"recipient not claim":   func(r *AnswerTerminalRequest) { r.Subject.Origin.Recipient = "role:other" },
		"session recipient":     func(r *AnswerTerminalRequest) { r.Subject.Origin.Recipient = "session:session-1" },
		"envoy route":           func(r *AnswerTerminalRequest) { r.Subject.Origin.Route = AnswerEnvoySend },
		"invalid origin":        func(r *AnswerTerminalRequest) { r.Subject.Origin.Origin = "" },
		"empty field":           func(r *AnswerTerminalRequest) { r.Subject.Question = "" },
		"field over 256 bytes":  func(r *AnswerTerminalRequest) { r.Subject.Assignment = long + "a" },
		"field with space edge": func(r *AnswerTerminalRequest) { r.Subject.Session = " session-1" },
		"field with newline":    func(r *AnswerTerminalRequest) { r.Subject.Revision = "revision\n1" },
		"field with control":    func(r *AnswerTerminalRequest) { r.Subject.Principal = "principal\x01" },
		"field with delete":     func(r *AnswerTerminalRequest) { r.Subject.Principal = "principal\x7f" },
		"field invalid UTF-8":   func(r *AnswerTerminalRequest) { r.Subject.Session = "\xff" },
		"challenge too short":   func(r *AnswerTerminalRequest) { r.Challenge = strings.Repeat("a", 19) },
		"challenge too long":    func(r *AnswerTerminalRequest) { r.Challenge = strings.Repeat("a", 65) },
		"challenge outside set": func(r *AnswerTerminalRequest) { r.Challenge = "abcdefghijklmnopqrs.t" },
		"challenge non-ASCII":   func(r *AnswerTerminalRequest) { r.Challenge = "abcdefghijklmnopqrstü" },
	} {
		r := validTerminalRequest()
		change(&r)
		if r.Valid() {
			t.Errorf("%s: terminal request is valid", name)
		}
	}
	at := validTerminalRequest()
	at.Subject.Assignment = long
	if !at.Valid() {
		t.Error("field of exactly 256 bytes refused")
	}
}

// Every field can be valid on its own while the request as a whole exceeds the wire limit,
// because JSON escapes some characters into several bytes.
func TestAnswerTerminalRequestFitsTheWireLimit(t *testing.T) {
	r := validTerminalRequest()
	wide := strings.Repeat("<", 256)
	r.Subject.Assignment, r.Subject.Revision, r.Subject.Question = wide, wide, wide
	r.Subject.Session, r.Subject.Principal = wide, wide
	r.Subject.Origin.Delivery, r.Subject.Origin.Origin = wide, wide
	if !r.Subject.Valid() {
		t.Fatal("subject with wide fields refused; the case no longer reaches the size check")
	}
	wire, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if len(wire) <= AnswerTerminalWireLimit {
		t.Fatalf("case is %d bytes, within the %d-byte limit; it no longer tests the limit", len(wire), AnswerTerminalWireLimit)
	}
	if r.Valid() {
		t.Errorf("request of %d bytes is valid, over the %d-byte wire limit", len(wire), AnswerTerminalWireLimit)
	}
}
