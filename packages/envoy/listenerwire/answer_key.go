package listenerwire

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	"strings"
	"unicode/utf8"
)

const (
	AnswerCommentReply = "dispatch.comment_reply"
	AnswerMessageReply = "dispatch.message_reply"
	AnswerEnvoySend    = "envoy.send"
	AnswerEnvoyPublish = "envoy.publish"
)

// AnswerKeyCapability is the capability a writer declares in its listener registration when the
// code that sends its replies sends AnswerKey with each reply to an AnswerOrigin. Dispatch moves a
// role between writers only when both declare it.
const AnswerKeyCapability = "answer_key/v1"

// AnswerOrigin identifies the original delivery and its one permitted reply destination.
type AnswerOrigin struct {
	Recipient string `json:"recipient"`
	Delivery  string `json:"delivery"`
	Route     string `json:"route"`
	Origin    string `json:"origin"`
}

// Valid reports whether the delivery names its recipient and one supported destination.
func (a AnswerOrigin) Valid() bool {
	if strings.TrimSpace(a.Recipient) == "" || strings.TrimSpace(a.Delivery) == "" || strings.TrimSpace(a.Origin) == "" {
		return false
	}
	switch a.Route {
	case AnswerCommentReply, AnswerMessageReply, AnswerEnvoySend, AnswerEnvoyPublish:
		return a.Key() != ""
	}
	return false
}

// Key derives the reply identity without using the executing runtime's session.
func (a AnswerOrigin) Key() string { return AnswerKey(a.Recipient, a.Delivery, a.Route, a.Origin) }

// AnswerKey returns the prefix of the SHA-256 digest of the compact JSON identity tuple.
// It returns an empty string for invalid UTF-8.
func AnswerKey(recipient, delivery, route, origin string) string {
	b := append(make([]byte, 0, 32+len(recipient)+len(delivery)+len(route)+len(origin)), `["answer/v1"`...)
	for _, value := range [...]string{recipient, delivery, route, origin} {
		var err error
		b, err = jsontext.AppendQuote(append(b, ','), value)
		if err != nil {
			return ""
		}
	}
	digest := sha256.Sum256(append(b, ']'))
	return hex.EncodeToString(digest[:16])
}

const AnswerTerminalWireLimit = 8 << 10

const (
	AnswerTerminalRead = "read"
	AnswerTerminalSeal = "seal"
)

// AnswerTerminalSubject identifies the exact receiving assignment whose writer may be fenced.
type AnswerTerminalSubject struct {
	Assignment string       `json:"assignment"`
	Revision   string       `json:"revision"`
	Question   string       `json:"question"`
	Claim      string       `json:"claim"`
	Session    string       `json:"session"`
	Principal  string       `json:"principal"`
	Attempt    int          `json:"attempt"`
	Origin     AnswerOrigin `json:"answer_origin"`
}

func (s AnswerTerminalSubject) Valid() bool {
	if s.Attempt < 1 || s.Attempt > 1<<31-1 || s.Origin.Recipient != "role:"+s.Claim ||
		(s.Origin.Route != AnswerMessageReply && s.Origin.Route != AnswerCommentReply) || !s.Origin.Valid() {
		return false
	}
	for _, part := range []string{s.Assignment, s.Revision, s.Question, s.Claim, s.Session, s.Principal, s.Origin.Origin, s.Origin.Delivery} {
		if len(part) == 0 || len(part) > 256 || strings.TrimSpace(part) != part || !terminalText(part) {
			return false
		}
	}
	return true
}

// terminalText reports whether part is valid UTF-8 without control characters, so that it keeps
// its bytes through JSON and each character takes at most a few bytes on the wire.
func terminalText(part string) bool {
	if !utf8.ValidString(part) {
		return false
	}
	for _, c := range part {
		if c < 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}

type AnswerTerminalRequest struct {
	Subject   AnswerTerminalSubject `json:"subject"`
	Challenge string                `json:"challenge"`
	Operation string                `json:"operation"`
}

func (r AnswerTerminalRequest) Valid() bool {
	if r.Operation != AnswerTerminalRead && r.Operation != AnswerTerminalSeal {
		return false
	}
	if !r.Subject.Valid() || len(r.Challenge) < 20 || len(r.Challenge) > 64 {
		return false
	}
	for _, c := range r.Challenge {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	wire, err := json.Marshal(r)
	return err == nil && len(wire) <= AnswerTerminalWireLimit
}

type AnswerTerminalResponse struct {
	Request              AnswerTerminalRequest `json:"request"`
	ExitedWithoutRequest bool                  `json:"exited_without_request"`
}
