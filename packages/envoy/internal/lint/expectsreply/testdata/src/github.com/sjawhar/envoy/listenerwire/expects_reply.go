// Package listenerwire declares the values of expects_reply.
package listenerwire

// ExpectsReply is what a message says it wants back.
type ExpectsReply string

const (
	// ExpectsReplyNone marshals to the JSON literal false.
	ExpectsReplyNone ExpectsReply = "no-reply"
	// ExpectsReplyOptional marshals to "optional".
	ExpectsReplyOptional ExpectsReply = "optional"
)

// Decode reads its own value, outside the server's tree.
func Decode(word string) ExpectsReply {
	if word == "false" {
		return ExpectsReplyNone // allowed: an identifier, not a selector, outside the server's tree
	}
	return ExpectsReplyOptional
}
