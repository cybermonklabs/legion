package listenerwire

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"strings"
)

const (
	AnswerCommentReply = "dispatch.comment_reply"
	AnswerMessageReply = "dispatch.message_reply"
	AnswerEnvoySend    = "envoy.send"
	AnswerEnvoyPublish = "envoy.publish"
)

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
